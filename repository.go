package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const metaDir = ".gdr"

type RepoConfig struct {
	Version int                     `json:"version"`
	User    UserConfig              `json:"user"`
	Remotes map[string]RemoteConfig `json:"remotes"`
	Flow    FlowConfig              `json:"flow"`
}

type UserConfig struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

type RemoteConfig struct {
	Server     string `json:"server"`
	Repository string `json:"repository"`
}

type FlowConfig struct {
	Enabled       bool   `json:"enabled"`
	Production    string `json:"production"`
	Development   string `json:"development"`
	FeaturePrefix string `json:"feature_prefix"`
	ReleasePrefix string `json:"release_prefix"`
	HotfixPrefix  string `json:"hotfix_prefix"`
	TagPrefix     string `json:"tag_prefix"`
}

type Commit struct {
	Tree      map[string]string `json:"tree"`
	Parents   []string          `json:"parents,omitempty"`
	Author    string            `json:"author"`
	Email     string            `json:"email"`
	Timestamp int64             `json:"timestamp"`
	Message   string            `json:"message"`
}

type Repository struct {
	Root string
}

func defaultFlow() FlowConfig {
	return FlowConfig{Production: "main", Development: "develop", FeaturePrefix: "feature/", ReleasePrefix: "release/", HotfixPrefix: "hotfix/", TagPrefix: "v"}
}

func discoverRepo() (*Repository, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	dir := cwd
	for {
		if st, err := os.Stat(filepath.Join(dir, metaDir)); err == nil && st.IsDir() {
			return &Repository{Root: dir}, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil, errors.New("not inside a GDR repository")
}

func (r *Repository) meta(parts ...string) string {
	all := append([]string{r.Root, metaDir}, parts...)
	return filepath.Join(all...)
}

func cmdInit(args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if len(args) > 0 {
		cwd, err = filepath.Abs(args[0])
		if err != nil {
			return err
		}
	}
	if err := os.MkdirAll(cwd, 0755); err != nil {
		return err
	}
	r := &Repository{Root: cwd}
	if _, err := os.Stat(r.meta()); err == nil {
		return errors.New("GDR repository already exists")
	}
	for _, p := range []string{r.meta("objects"), r.meta("refs", "heads"), r.meta("refs", "tags"), r.meta("refs", "remotes", "origin")} {
		if err := os.MkdirAll(p, 0755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(r.meta("HEAD"), []byte("refs/heads/main\n"), 0644); err != nil {
		return err
	}
	if err := os.WriteFile(r.meta("refs", "heads", "main"), []byte(""), 0644); err != nil {
		return err
	}
	if err := writeIndex(r, map[string]string{}); err != nil {
		return err
	}
	u, _ := user.Current()
	name := "GDR User"
	if u != nil && u.Name != "" {
		name = u.Name
	}
	cfg := RepoConfig{Version: 1, User: UserConfig{Name: name}, Remotes: map[string]RemoteConfig{}, Flow: defaultFlow()}
	if err := saveRepoConfig(r, cfg); err != nil {
		return err
	}
	fmt.Printf("Initialized empty GDR repository in %s\n", r.meta())
	return nil
}

func loadRepoConfig(r *Repository) (RepoConfig, error) {
	var cfg RepoConfig
	b, err := os.ReadFile(r.meta("config.json"))
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, err
	}
	if cfg.Remotes == nil {
		cfg.Remotes = map[string]RemoteConfig{}
	}
	if cfg.Flow.Production == "" {
		cfg.Flow = defaultFlow()
	}
	return cfg, nil
}

func saveRepoConfig(r *Repository, cfg RepoConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(r.meta("config.json"), append(b, '\n'), 0644)
}

func hashBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func objectBytes(kind string, payload []byte) []byte {
	b := make([]byte, 0, len(kind)+1+len(payload))
	b = append(b, []byte(kind)...)
	b = append(b, '\n')
	b = append(b, payload...)
	return b
}

func storeObject(r *Repository, raw []byte) (string, error) {
	h := hashBytes(raw)
	dir := r.meta("objects", h[:2])
	path := filepath.Join(dir, h[2:])
	if _, err := os.Stat(path); err == nil {
		return h, nil
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0444); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return h, nil
}

func readRawObject(r *Repository, hash string) ([]byte, error) {
	if len(hash) != 64 {
		return nil, errors.New("invalid object hash")
	}
	return os.ReadFile(r.meta("objects", hash[:2], hash[2:]))
}

func readObject(r *Repository, hash string) (string, []byte, error) {
	raw, err := readRawObject(r, hash)
	if err != nil {
		return "", nil, err
	}
	i := strings.IndexByte(string(raw), '\n')
	if i < 1 {
		return "", nil, errors.New("corrupt GDR object")
	}
	return string(raw[:i]), raw[i+1:], nil
}

func storeBlob(r *Repository, data []byte) (string, error) {
	return storeObject(r, objectBytes("blob", data))
}

func storeCommit(r *Repository, c Commit) (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return storeObject(r, objectBytes("commit", b))
}

func readCommit(r *Repository, hash string) (Commit, error) {
	var c Commit
	if hash == "" {
		c.Tree = map[string]string{}
		return c, nil
	}
	kind, p, err := readObject(r, hash)
	if err != nil {
		return c, err
	}
	if kind != "commit" {
		return c, fmt.Errorf("object %s is %s, not commit", short(hash), kind)
	}
	if err := json.Unmarshal(p, &c); err != nil {
		return c, err
	}
	if c.Tree == nil {
		c.Tree = map[string]string{}
	}
	return c, nil
}

func readIndex(r *Repository) (map[string]string, error) {
	b, err := os.ReadFile(r.meta("index.json"))
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	idx := map[string]string{}
	if len(b) == 0 {
		return idx, nil
	}
	if err := json.Unmarshal(b, &idx); err != nil {
		return nil, err
	}
	return idx, nil
}

func writeIndex(r *Repository, idx map[string]string) error {
	b, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(r.meta("index.json"), append(b, '\n'), 0644)
}

func readHead(r *Repository) (string, error) {
	b, err := os.ReadFile(r.meta("HEAD"))
	if err != nil {
		return "", err
	}

	head := strings.TrimSpace(string(b))
	if head == "" {
		return "", errors.New("corrupt HEAD")
	}

	return head, nil
}

func currentRef(r *Repository) (string, error) {
	head, err := readHead(r)
	if err != nil {
		return "", err
	}

	if !strings.HasPrefix(head, "refs/heads/") {
		return "", errors.New("HEAD is detached; switch to a branch before committing")
	}

	return head, nil
}

func currentBranch(r *Repository) (string, error) {
	head, err := readHead(r)
	if err != nil {
		return "", err
	}

	if !strings.HasPrefix(head, "refs/heads/") {
		return "", nil
	}

	return strings.TrimPrefix(head, "refs/heads/"), nil
}

func readRef(r *Repository, ref string) (string, error) {
	b, err := os.ReadFile(r.meta(filepath.FromSlash(ref)))
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func writeRef(r *Repository, ref, hash string) error {
	if !strings.HasPrefix(ref, "refs/") || strings.Contains(ref, "..") {
		return errors.New("invalid ref")
	}

	oldHash, err := readRef(r, ref)
	if err != nil {
		return err
	}

	path := r.meta(filepath.FromSlash(ref))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(hash+"\n"), 0644); err != nil {
		return err
	}

	// Keep a local recovery trail for branch movements. Reflog failure must
	// never corrupt or block an otherwise valid ref update, so it is reported
	// as a warning while the ref change remains successful.
	if strings.HasPrefix(ref, "refs/heads/") &&
		ref != "refs/heads/__remote_pull__" &&
		oldHash != hash {
		if err := appendRefLog(r, ref, oldHash, hash); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not update reflog for %s: %v\n", ref, err)
		}
	}

	return nil
}

func headHash(r *Repository) (string, error) {
	head, err := readHead(r)
	if err != nil {
		return "", err
	}

	if strings.HasPrefix(head, "refs/heads/") {
		return readRef(r, head)
	}

	if len(head) != 64 {
		return "", errors.New("corrupt detached HEAD")
	}

	if _, err := hex.DecodeString(head); err != nil {
		return "", errors.New("corrupt detached HEAD")
	}

	if _, err := readCommit(r, head); err != nil {
		return "", fmt.Errorf("detached HEAD points to an invalid commit: %w", err)
	}

	return head, nil
}

func headTree(r *Repository) (map[string]string, error) {
	h, err := headHash(r)
	if err != nil {
		return nil, err
	}
	c, err := readCommit(r, h)
	if err != nil {
		return nil, err
	}
	return cloneTree(c.Tree), nil
}

func cloneTree(t map[string]string) map[string]string {
	out := make(map[string]string, len(t))
	for k, v := range t {
		out[k] = v
	}
	return out
}

func normalizePath(r *Repository, path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(r.Root, abs)
	if err != nil {
		return "", err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path is outside repository")
	}
	return filepath.ToSlash(rel), nil
}

type ignoreRule struct {
	pattern  string
	negated  bool
	dirOnly  bool
	anchored bool
	base     string
}

func parseIgnoreFile(filePath, base string) ([]ignoreRule, error) {
	data, err := os.ReadFile(filePath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	content := strings.ReplaceAll(string(data), "\r\n", "\n")
	var rules []ignoreRule

	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}

		// Allow escaped # and ! at the start, otherwise treat them
		// as comment / negation markers.
		if strings.HasPrefix(line, `\#`) {
			line = strings.TrimPrefix(line, `\`)
		} else if strings.HasPrefix(line, "#") {
			continue
		}

		negated := false
		if strings.HasPrefix(line, `\!`) {
			line = strings.TrimPrefix(line, `\`)
		} else if strings.HasPrefix(line, "!") {
			negated = true
			line = strings.TrimPrefix(line, "!")
		}

		line = filepath.ToSlash(strings.TrimSpace(line))
		if line == "" {
			continue
		}

		anchored := strings.HasPrefix(line, "/")
		line = strings.TrimPrefix(line, "/")

		dirOnly := strings.HasSuffix(line, "/")
		line = strings.TrimSuffix(line, "/")

		if line == "" {
			continue
		}

		rules = append(rules, ignoreRule{
			pattern:  line,
			negated:  negated,
			dirOnly:  dirOnly,
			anchored: anchored,
			base:     filepath.ToSlash(strings.Trim(base, "/")),
		})
	}

	return rules, nil
}

func loadIgnoreRules(r *Repository) ([]ignoreRule, error) {
	var rules []ignoreRule

	// Root ignore files apply to the whole repository.
	for _, name := range []string{".gitignore", ".gdrignore"} {
		parsed, err := parseIgnoreFile(filepath.Join(r.Root, name), "")
		if err != nil {
			return nil, err
		}
		rules = append(rules, parsed...)
	}

	return rules, nil
}

func loadIgnoreRulesInDirectory(r *Repository, relDir string) ([]ignoreRule, error) {
	relDir = filepath.ToSlash(strings.TrimPrefix(relDir, "./"))
	if relDir == "." {
		relDir = ""
	}

	dirPath := r.Root
	if relDir != "" {
		dirPath = filepath.Join(r.Root, filepath.FromSlash(relDir))
	}

	var rules []ignoreRule
	for _, name := range []string{".gitignore", ".gdrignore"} {
		parsed, err := parseIgnoreFile(filepath.Join(dirPath, name), relDir)
		if err != nil {
			return nil, err
		}
		rules = append(rules, parsed...)
	}

	return rules, nil
}

func matchIgnoreRule(rule ignoreRule, rel string, isDir bool) bool {
	rel = filepath.ToSlash(rel)
	rel = strings.TrimPrefix(rel, "./")

	if rel == "" || rel == "." {
		return false
	}

	// A nested ignore file only affects paths below its own directory.
	local := rel
	if rule.base != "" {
		if rel == rule.base {
			return false
		}
		prefix := rule.base + "/"
		if !strings.HasPrefix(rel, prefix) {
			return false
		}
		local = strings.TrimPrefix(rel, prefix)
	}

	if local == "" {
		return false
	}

	parts := strings.Split(local, "/")

	// Patterns containing a slash, and leading-slash patterns, are relative
	// to the directory containing the ignore file. A pattern that matches a
	// directory also ignores everything below that directory, even when the
	// pattern itself does not end in a slash (for example /vendor).
	if rule.anchored || strings.Contains(rule.pattern, "/") {
		dirCount := len(parts)
		if !isDir {
			dirCount--
		}

		for i := 1; i <= dirCount; i++ {
			candidate := strings.Join(parts[:i], "/")
			ok, err := path.Match(rule.pattern, candidate)
			if err == nil && ok {
				return true
			}
		}

		if rule.dirOnly {
			return false
		}

		ok, err := path.Match(rule.pattern, local)
		return err == nil && ok
	}

	// A slash-free pattern can match a name at any level below the ignore
	// file that defined it.
	for i, component := range parts {
		ok, err := path.Match(rule.pattern, component)
		if err != nil || !ok {
			continue
		}

		if !rule.dirOnly {
			return true
		}

		if i < len(parts)-1 || isDir {
			return true
		}
	}

	return false
}

func isIgnoredPath(rel string, isDir bool, rules []ignoreRule) bool {
	ignored := false

	for _, rule := range rules {
		if matchIgnoreRule(rule, rel, isDir) {
			ignored = !rule.negated
		}
	}

	return ignored
}

func hasNegatedIgnoreRule(rules []ignoreRule) bool {
	for _, rule := range rules {
		if rule.negated {
			return true
		}
	}
	return false
}

func walkFiles(r *Repository, start string, rules []ignoreRule) ([]string, error) {
	abs := start
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(r.Root, start)
	}

	var files []string
	hasNegation := hasNegatedIgnoreRule(rules)

	err := filepath.WalkDir(abs, func(filePath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(r.Root, filePath)
		if err != nil {
			return err
		}

		relSlash := filepath.ToSlash(rel)

		if d.IsDir() &&
			(relSlash == metaDir ||
				strings.HasPrefix(relSlash, metaDir+"/")) {
			return filepath.SkipDir
		}

		if d.IsDir() && relSlash != "." {
			if isIgnoredPath(relSlash, true, rules) {
				// Keep walking only when a negation rule could re-include a child.
				if !hasNegation {
					return filepath.SkipDir
				}
			}

			// Laravel and many other projects use nested .gitignore files
			// (for example inside storage/). Load those rules before walking
			// the directory's children, while still tracking the ignore file.
			nested, err := loadIgnoreRulesInDirectory(r, relSlash)
			if err != nil {
				return err
			}
			if len(nested) > 0 {
				rules = append(rules, nested...)
				if !hasNegation && hasNegatedIgnoreRule(nested) {
					hasNegation = true
				}
			}
		}

		if d.Type().IsRegular() {
			if isIgnoredPath(relSlash, false, rules) {
				return nil
			}

			files = append(files, relSlash)
		}

		return nil
	})

	sort.Strings(files)
	return files, err
}

func removeIndexedPath(idx map[string]string, rel string) int {
	removed := 0

	if rel == "." {
		return removed
	}

	prefix := strings.TrimSuffix(rel, "/") + "/"

	for p := range idx {
		if p == rel || strings.HasPrefix(p, prefix) {
			delete(idx, p)
			removed++
		}
	}

	return removed
}

func cmdAdd(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}

	if len(args) == 0 {
		return errors.New("usage: gdr add <path|.>")
	}

	idx, err := readIndex(r)
	if err != nil {
		return err
	}

	rules, err := loadIgnoreRules(r)
	if err != nil {
		return err
	}

	staged := 0

	for _, input := range args {
		rel, err := normalizePath(r, input)
		if err != nil {
			return err
		}

		abs := filepath.Join(r.Root, filepath.FromSlash(rel))
		st, statErr := os.Stat(abs)

		if os.IsNotExist(statErr) {
			staged += removeIndexedPath(idx, rel)
			continue
		}

		if statErr != nil {
			return statErr
		}

		// Explicitly adding an ignored path does not override ignore rules.
		// If it was already tracked, remove it from the index as part of
		// enforcing the ignore rule.
		if rel != "." && isIgnoredPath(rel, st.IsDir(), rules) {
			removed := removeIndexedPath(idx, rel)
			staged += removed
			fmt.Printf("Ignored %s\n", rel)
			continue
		}

		var files []string

		if st.IsDir() {
			files, err = walkFiles(r, rel, rules)
			if err != nil {
				return err
			}
		} else {
			files = []string{rel}
		}

		if rel == "." {
			current := map[string]bool{}
			for _, p := range files {
				current[p] = true
			}

			// "gdr add ." synchronises the index with the current
			// non-ignored working tree. This also untracks files that have
			// since become ignored.
			for p := range idx {
				if !current[p] {
					delete(idx, p)
					staged++
				}
			}
		}

		for _, p := range files {
			if p == metaDir || strings.HasPrefix(p, metaDir+"/") {
				continue
			}

			if isIgnoredPath(p, false, rules) {
				continue
			}

			data, err := os.ReadFile(
				filepath.Join(r.Root, filepath.FromSlash(p)),
			)
			if err != nil {
				return err
			}

			h, err := storeBlob(r, data)
			if err != nil {
				return err
			}

			if idx[p] != h {
				idx[p] = h
				staged++
			}
		}
	}

	if err := writeIndex(r, idx); err != nil {
		return err
	}

	resolved, err := markStagedMergeConflicts(r, args)
	if err != nil {
		return err
	}

	fmt.Printf("Staged %d change(s).\n", staged)
	for _, p := range resolved {
		fmt.Printf("Resolved merge conflict: %s\n", p)
	}
	return nil
}

type change struct{ Status, Path string }

func diffTrees(a, b map[string]string) []change {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var names []string
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	out := []change{}
	for _, k := range names {
		av, aok := a[k]
		bv, bok := b[k]
		switch {
		case !aok && bok:
			out = append(out, change{"added", k})
		case aok && !bok:
			out = append(out, change{"deleted", k})
		case av != bv:
			out = append(out, change{"modified", k})
		}
	}
	return out
}

func workingTreeHashes(r *Repository) (map[string]string, error) {
	rules, err := loadIgnoreRules(r)
	if err != nil {
		return nil, err
	}

	files, err := walkFiles(r, ".", rules)
	if err != nil {
		return nil, err
	}

	out := map[string]string{}
	for _, p := range files {
		data, err := os.ReadFile(filepath.Join(r.Root, filepath.FromSlash(p)))
		if err != nil {
			return nil, err
		}
		out[p] = hashBytes(objectBytes("blob", data))
	}

	// Ignored files that are already tracked must still participate in status,
	// checkout cleanliness checks, and historical checkouts. Do not recursively
	// scan ignored directories; read only paths already present in the index.
	idx, err := readIndex(r)
	if err != nil {
		return nil, err
	}
	for p := range idx {
		if _, seen := out[p]; seen {
			continue
		}

		path := filepath.Join(r.Root, filepath.FromSlash(p))
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		if info.IsDir() {
			continue
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		out[p] = hashBytes(objectBytes("blob", data))
	}

	return out, nil
}

func isClean(r *Repository) (bool, error) {
	head, err := headTree(r)
	if err != nil {
		return false, err
	}
	idx, err := readIndex(r)
	if err != nil {
		return false, err
	}
	work, err := workingTreeHashes(r)
	if err != nil {
		return false, err
	}
	return len(diffTrees(head, idx)) == 0 && len(diffTrees(idx, work)) == 0, nil
}

func cmdStatus(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}
	branch, _ := currentBranch(r)
	if branch != "" {
		fmt.Println("On branch", branch)
	} else {
		h, err := headHash(r)
		if err != nil {
			return err
		}
		fmt.Println("HEAD detached at", short(h))
	}

	mergeState, err := readMergeState(r)
	if err != nil {
		return err
	}
	if mergeState != nil {
		fmt.Printf("Merge in progress: %s -> %s\n", mergeState.Source, mergeState.Target)
		if len(mergeState.Conflicts) > 0 {
			fmt.Println("Unresolved conflicts:")
			for _, p := range mergeState.Conflicts {
				fmt.Println("  conflict  ", p)
			}
			fmt.Println("Resolve each file, then run 'gdr add <path>' or choose a side with 'gdr merge --ours/--theirs <path>'.")
		} else {
			fmt.Println("All merge conflicts resolved. Run 'gdr merge --continue'.")
		}
	}

	head, err := headTree(r)
	if err != nil {
		return err
	}
	idx, err := readIndex(r)
	if err != nil {
		return err
	}
	work, err := workingTreeHashes(r)
	if err != nil {
		return err
	}
	staged := diffTrees(head, idx)
	unstaged := diffTrees(idx, work)
	if len(staged) == 0 && len(unstaged) == 0 {
		if mergeState != nil {
			if len(mergeState.Conflicts) > 0 {
				fmt.Println("Merge is waiting for conflict resolution.")
			} else {
				fmt.Println("Merge is ready to continue.")
			}
			return nil
		}
		fmt.Println("Working tree clean")
		return nil
	}
	if len(staged) > 0 {
		fmt.Println("\nStaged changes:")
		for _, c := range staged {
			fmt.Printf("  %-9s %s\n", c.Status, c.Path)
		}
	}
	if len(unstaged) > 0 {
		fmt.Println("\nUnstaged changes:")
		for _, c := range unstaged {
			fmt.Printf("  %-9s %s\n", c.Status, c.Path)
		}
	}
	return nil
}

func resolveDiffTarget(r *Repository, spec string) (string, string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", "", errors.New("empty diff reference")
	}

	if strings.EqualFold(spec, "HEAD") {
		hash, err := headHash(r)
		if err != nil {
			return "", "", err
		}
		if hash == "" {
			return "", "", errors.New("HEAD does not point to a commit")
		}
		return hash, "HEAD", nil
	}

	if validBranchName(spec) {
		branchPath := r.meta("refs", "heads", filepath.FromSlash(spec))
		if st, err := os.Stat(branchPath); err == nil && !st.IsDir() {
			hash, err := readRef(r, "refs/heads/"+spec)
			if err != nil {
				return "", "", err
			}
			if hash == "" {
				return "", "", fmt.Errorf("branch %q does not point to a commit", spec)
			}
			return hash, spec, nil
		}

		tagPath := r.meta("refs", "tags", filepath.FromSlash(spec))
		if st, err := os.Stat(tagPath); err == nil && !st.IsDir() {
			hash, err := readRef(r, "refs/tags/"+spec)
			if err != nil {
				return "", "", err
			}
			if hash == "" {
				return "", "", fmt.Errorf("tag %q does not point to a commit", spec)
			}
			return hash, spec, nil
		}
	}

	hash, err := resolveCommitPrefix(r, spec)
	if err != nil {
		return "", "", fmt.Errorf("unknown branch, tag, or commit %q", spec)
	}
	return hash, short(hash), nil
}

func treeForDiffTarget(r *Repository, spec string) (map[string]string, string, string, error) {
	hash, label, err := resolveDiffTarget(r, spec)
	if err != nil {
		return nil, "", "", err
	}
	c, err := readCommit(r, hash)
	if err != nil {
		return nil, "", "", err
	}
	return c.Tree, hash, label, nil
}

func printDiffChanges(changes []change) {
	for _, c := range changes {
		fmt.Printf("%-9s %s\n", c.Status, c.Path)
	}
}

func printDiffSummary(changes []change) {
	added, modified, deleted := 0, 0, 0
	for _, c := range changes {
		switch c.Status {
		case "added":
			added++
		case "modified":
			modified++
		case "deleted":
			deleted++
		}
	}
	fmt.Printf("%d file(s) changed: %d added, %d modified, %d deleted.\n", len(changes), added, modified, deleted)
}

func cmdDiff(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}

	switch len(args) {
	case 0:
		idx, err := readIndex(r)
		if err != nil {
			return err
		}
		work, err := workingTreeHashes(r)
		if err != nil {
			return err
		}
		changes := diffTrees(idx, work)
		if len(changes) == 0 {
			fmt.Println("No unstaged changes.")
			return nil
		}
		printDiffChanges(changes)
		printDiffSummary(changes)
		return nil

	case 1:
		if args[0] == "--staged" || args[0] == "--cached" {
			head, err := headTree(r)
			if err != nil {
				return err
			}
			idx, err := readIndex(r)
			if err != nil {
				return err
			}
			changes := diffTrees(head, idx)
			if len(changes) == 0 {
				fmt.Println("No staged changes.")
				return nil
			}
			printDiffChanges(changes)
			printDiffSummary(changes)
			return nil
		}

		baseTree, baseHash, baseLabel, err := treeForDiffTarget(r, args[0])
		if err != nil {
			return err
		}
		work, err := workingTreeHashes(r)
		if err != nil {
			return err
		}
		changes := diffTrees(baseTree, work)
		fmt.Printf("Comparing %s (%s) -> working tree\n", baseLabel, short(baseHash))
		if len(changes) == 0 {
			fmt.Println("No differences.")
			return nil
		}
		printDiffChanges(changes)
		printDiffSummary(changes)
		return nil

	case 2:
		leftTree, leftHash, leftLabel, err := treeForDiffTarget(r, args[0])
		if err != nil {
			return err
		}
		rightTree, rightHash, rightLabel, err := treeForDiffTarget(r, args[1])
		if err != nil {
			return err
		}

		changes := diffTrees(leftTree, rightTree)
		fmt.Printf("Comparing %s (%s) -> %s (%s)\n", leftLabel, short(leftHash), rightLabel, short(rightHash))
		if len(changes) == 0 {
			fmt.Println("No differences.")
			return nil
		}
		printDiffChanges(changes)
		printDiffSummary(changes)
		return nil

	default:
		return errors.New("usage: gdr diff [--staged|<ref>|<ref> <ref>]")
	}
}

func resolveResetTarget(r *Repository, spec string) (string, string, map[string]string, error) {
	if strings.TrimSpace(spec) == "" {
		spec = "HEAD"
	}

	hash, label, err := resolveDiffTarget(r, spec)
	if err != nil {
		return "", "", nil, err
	}
	commit, err := readCommit(r, hash)
	if err != nil {
		return "", "", nil, err
	}
	return hash, label, cloneTree(commit.Tree), nil
}

func moveHeadTo(r *Repository, hash string) (string, error) {
	head, err := readHead(r)
	if err != nil {
		return "", err
	}

	if strings.HasPrefix(head, "refs/heads/") {
		if err := writeRef(r, head, hash); err != nil {
			return "", err
		}
		return strings.TrimPrefix(head, "refs/heads/"), nil
	}

	if err := os.WriteFile(r.meta("HEAD"), []byte(hash+"\n"), 0644); err != nil {
		return "", err
	}
	return "detached HEAD", nil
}

func trackedBeforeReset(headTree, indexTree map[string]string) map[string]bool {
	tracked := make(map[string]bool, len(headTree)+len(indexTree))
	for p := range headTree {
		tracked[p] = true
	}
	for p := range indexTree {
		tracked[p] = true
	}
	return tracked
}

func protectUntrackedResetTargets(r *Repository, tracked map[string]bool, targetTree map[string]string) error {
	for p := range targetTree {
		if tracked[p] {
			continue
		}

		fullPath := filepath.Join(r.Root, filepath.FromSlash(p))
		if _, err := os.Stat(fullPath); err == nil {
			return fmt.Errorf("untracked path would be overwritten by reset: %s", p)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func hardResetTree(r *Repository, tracked map[string]bool, targetTree map[string]string) error {
	if err := protectUntrackedResetTargets(r, tracked, targetTree); err != nil {
		return err
	}

	// Preflight all target objects before changing the working tree.
	for p, h := range targetTree {
		kind, _, err := readObject(r, h)
		if err != nil {
			return fmt.Errorf("cannot reset %s: %w", p, err)
		}
		if kind != "blob" {
			return fmt.Errorf("tree object %s is not blob", h)
		}
	}

	removed := 0
	for p := range tracked {
		if _, ok := targetTree[p]; ok {
			continue
		}
		fullPath := filepath.Join(r.Root, filepath.FromSlash(p))
		if err := os.Remove(fullPath); err == nil {
			removed++
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	total := len(targetTree)
	if total > 0 {
		fmt.Printf("Resetting %d file(s)...\n", total)
	}

	processed := 0
	written := 0
	unchanged := 0
	for p, h := range targetTree {
		processed++
		kind, data, err := readObject(r, h)
		if err != nil {
			return err
		}
		if kind != "blob" {
			return fmt.Errorf("tree object %s is not blob", h)
		}

		fullPath := filepath.Join(r.Root, filepath.FromSlash(p))
		if existing, err := os.ReadFile(fullPath); err == nil && bytes.Equal(existing, data) {
			unchanged++
		} else {
			if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
				return err
			}
			if err := os.WriteFile(fullPath, data, 0644); err != nil {
				return err
			}
			written++
		}

		if processed%250 == 0 || processed == total {
			fmt.Printf("Resetting files: %d/%d (%d%%)\n", processed, total, processed*100/total)
		}
	}

	if err := writeIndex(r, cloneTree(targetTree)); err != nil {
		return err
	}

	fmt.Printf("Hard reset complete: %d written, %d unchanged, %d removed.\n", written, unchanged, removed)
	return nil
}

func cmdReset(args []string) error {
	mode := "mixed"
	modeSet := false
	target := "HEAD"
	targetSet := false

	for _, arg := range args {
		switch arg {
		case "--soft", "--mixed", "--hard":
			if modeSet {
				return errors.New("choose only one reset mode: --soft, --mixed, or --hard")
			}
			mode = strings.TrimPrefix(arg, "--")
			modeSet = true
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("unknown reset option %q", arg)
			}
			if targetSet {
				return errors.New("usage: gdr reset [--soft|--mixed|--hard] [<branch|tag|commit|HEAD>]")
			}
			target = arg
			targetSet = true
		}
	}

	r, err := discoverRepo()
	if err != nil {
		return err
	}
	if state, err := readMergeState(r); err != nil {
		return err
	} else if state != nil {
		return errors.New("merge in progress; use 'gdr merge --continue' or 'gdr merge --abort' before reset")
	}

	targetHash, targetLabel, targetTree, err := resolveResetTarget(r, target)
	if err != nil {
		return err
	}

	oldHeadTree, err := headTree(r)
	if err != nil {
		return err
	}
	oldIndex, err := readIndex(r)
	if err != nil {
		return err
	}

	switch mode {
	case "soft":
		// Only move HEAD. The index and working tree stay exactly as they are.
	case "mixed":
		if err := writeIndex(r, cloneTree(targetTree)); err != nil {
			return err
		}
	case "hard":
		tracked := trackedBeforeReset(oldHeadTree, oldIndex)
		if err := hardResetTree(r, tracked, targetTree); err != nil {
			return err
		}
	}

	location, err := moveHeadTo(r, targetHash)
	if err != nil {
		// Mixed reset can safely restore the old index if moving HEAD fails.
		if mode == "mixed" {
			_ = writeIndex(r, oldIndex)
		}
		return err
	}

	fmt.Printf("Reset %s to %s (%s) using %s mode.\n", location, targetLabel, short(targetHash), mode)
	return nil
}

func cmdCommit(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}
	if state, err := readMergeState(r); err != nil {
		return err
	} else if state != nil {
		return errors.New("merge in progress; resolve conflicts and use 'gdr merge --continue', or use 'gdr merge --abort'")
	}

	ref, err := currentRef(r)
	if err != nil {
		return err
	}

	msg := ""
	for i := 0; i < len(args); i++ {
		if (args[i] == "-m" || args[i] == "--message") && i+1 < len(args) {
			msg = args[i+1]
			i++
		}
	}
	if strings.TrimSpace(msg) == "" {
		return errors.New("usage: gdr commit -m \"message\"")
	}
	idx, err := readIndex(r)
	if err != nil {
		return err
	}
	parent, err := headHash(r)
	if err != nil {
		return err
	}
	oldTree, err := headTree(r)
	if err != nil {
		return err
	}
	if len(diffTrees(oldTree, idx)) == 0 {
		return errors.New("nothing staged to commit")
	}
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return err
	}
	parents := []string{}
	if parent != "" {
		parents = []string{parent}
	}
	c := Commit{Tree: cloneTree(idx), Parents: parents, Author: cfg.User.Name, Email: cfg.User.Email, Timestamp: time.Now().Unix(), Message: msg}
	h, err := storeCommit(r, c)
	if err != nil {
		return err
	}
	if err := writeRef(r, ref, h); err != nil {
		return err
	}
	branch, _ := currentBranch(r)
	fmt.Printf("[%s %s] %s\n", branch, short(h), msg)
	return nil
}

func short(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

func cmdLog(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}
	h, err := headHash(r)
	if err != nil {
		return err
	}
	if h == "" {
		fmt.Println("No commits yet.")
		return nil
	}
	for h != "" {
		c, err := readCommit(r, h)
		if err != nil {
			return err
		}
		fmt.Printf("commit %s\nAuthor: %s <%s>\nDate:   %s\n\n    %s\n\n", h, c.Author, c.Email, time.Unix(c.Timestamp, 0).Format(time.RFC1123), c.Message)
		if len(c.Parents) == 0 {
			break
		}
		h = c.Parents[0]
	}
	return nil
}

func validBranchName(name string) bool {
	return name != "" && !strings.HasPrefix(name, "/") && !strings.HasSuffix(name, "/") && !strings.Contains(name, "..") && !strings.ContainsAny(name, " ~^:?*[\\")
}

func listRefs(r *Repository, base string) ([]string, error) {
	root := r.meta(filepath.FromSlash(base))
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

func cmdBranch(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}
	current, _ := currentBranch(r)
	if len(args) == 0 {
		branches, err := listRefs(r, "refs/heads")
		if err != nil {
			return err
		}

		if current == "" {
			h, err := headHash(r)
			if err != nil {
				return err
			}
			fmt.Printf("* (HEAD detached at %s)\n", short(h))
		}

		for _, b := range branches {
			mark := "  "
			if b == current {
				mark = "* "
			}
			fmt.Println(mark + b)
		}
		return nil
	}
	if len(args) == 2 && args[0] == "-d" {
		name := args[1]
		if name == current {
			return errors.New("cannot delete current branch")
		}
		return os.Remove(r.meta("refs", "heads", filepath.FromSlash(name)))
	}
	name := args[0]
	if !validBranchName(name) {
		return errors.New("invalid branch name")
	}
	path := r.meta("refs", "heads", filepath.FromSlash(name))
	if _, err := os.Stat(path); err == nil {
		return errors.New("branch already exists")
	}
	h, err := headHash(r)
	if err != nil {
		return err
	}
	if err := writeRef(r, "refs/heads/"+name, h); err != nil {
		return err
	}
	fmt.Println("Created branch", name)
	return nil
}

func checkoutTree(r *Repository, oldTree, newTree map[string]string) error {
	removed := 0
	for p := range oldTree {
		if _, ok := newTree[p]; !ok {
			if err := os.Remove(filepath.Join(r.Root, filepath.FromSlash(p))); err == nil {
				removed++
			} else if !os.IsNotExist(err) {
				return err
			}
		}
	}

	total := len(newTree)
	if total > 0 {
		fmt.Printf("Checking out %d file(s)...\n", total)
	}

	processed := 0
	written := 0
	unchanged := 0

	for p, h := range newTree {
		processed++

		path := filepath.Join(r.Root, filepath.FromSlash(p))

		// If the object for this path did not change and the working file is
		// still present, there is no reason to read and rewrite it. Checkout
		// callers verify a clean worktree before switching, so this is safe and
		// makes branch/tag switches with large trees significantly quicker.
		if oldHash, ok := oldTree[p]; ok && oldHash == h {
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				unchanged++
				if processed%250 == 0 || processed == total {
					fmt.Printf("Checking out files: %d/%d (%d%%)\n", processed, total, processed*100/total)
				}
				continue
			}
		}

		kind, data, err := readObject(r, h)
		if err != nil {
			return err
		}
		if kind != "blob" {
			return fmt.Errorf("tree object %s is not blob", h)
		}

		// A file can already contain the requested historical blob even when
		// the old commit points somewhere else. Avoid an unnecessary rewrite.
		if existing, err := os.ReadFile(path); err == nil && bytes.Equal(existing, data) {
			unchanged++
		} else {
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			if err := os.WriteFile(path, data, 0644); err != nil {
				return err
			}
			written++
		}

		if processed%250 == 0 || processed == total {
			fmt.Printf("Checking out files: %d/%d (%d%%)\n", processed, total, processed*100/total)
		}
	}

	if err := writeIndex(r, cloneTree(newTree)); err != nil {
		return err
	}

	if total > 0 || removed > 0 {
		fmt.Printf(
			"Checkout complete: %d written, %d unchanged, %d removed.\n",
			written,
			unchanged,
			removed,
		)
	}

	return nil
}

func checkoutBranch(r *Repository, name string) error {
	if !validBranchName(name) {
		return errors.New("invalid branch name")
	}
	target, err := readRef(r, "refs/heads/"+name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(r.meta("refs", "heads", filepath.FromSlash(name))); os.IsNotExist(err) {
		return fmt.Errorf("branch %q does not exist", name)
	}
	clean, err := isClean(r)
	if err != nil {
		return err
	}
	if !clean {
		return errors.New("working tree has changes; commit or stage/restore them before checkout")
	}
	oldTree, err := headTree(r)
	if err != nil {
		return err
	}
	tc, err := readCommit(r, target)
	if err != nil {
		return err
	}
	// protect untracked files that would be overwritten
	work, err := workingTreeHashes(r)
	if err != nil {
		return err
	}
	for p := range tc.Tree {
		if _, tracked := oldTree[p]; !tracked {
			if _, exists := work[p]; exists {
				return fmt.Errorf("untracked file would be overwritten: %s", p)
			}
		}
	}
	if err := checkoutTree(r, oldTree, tc.Tree); err != nil {
		return err
	}
	if err := os.WriteFile(r.meta("HEAD"), []byte("refs/heads/"+name+"\n"), 0644); err != nil {
		return err
	}
	fmt.Println("Switched to branch", name)
	return nil
}

func isHexCommitPrefix(value string) bool {
	if len(value) < 4 || len(value) > 64 {
		return false
	}

	for _, ch := range value {
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
			return false
		}
	}

	return true
}

func resolveCommitPrefix(r *Repository, prefix string) (string, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if !isHexCommitPrefix(prefix) {
		return "", errors.New("commit hash must be 4-64 hexadecimal characters")
	}

	if len(prefix) == 64 {
		if _, err := readCommit(r, prefix); err != nil {
			return "", fmt.Errorf("unknown commit %s", prefix)
		}
		return prefix, nil
	}

	root := r.meta("objects")
	matches := []string{}

	err := filepath.WalkDir(root, func(objectPath string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(root, objectPath)
		if err != nil {
			return err
		}

		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) != 2 {
			return nil
		}

		hash := strings.ToLower(parts[0] + parts[1])
		if len(hash) != 64 || !strings.HasPrefix(hash, prefix) {
			return nil
		}

		if _, err := readCommit(r, hash); err != nil {
			return nil
		}

		matches = append(matches, hash)
		return nil
	})
	if err != nil {
		return "", err
	}

	if len(matches) == 0 {
		return "", fmt.Errorf("unknown commit %s", prefix)
	}
	if len(matches) > 1 {
		return "", fmt.Errorf("ambiguous commit prefix %s", prefix)
	}

	return matches[0], nil
}

func resolveCheckoutTarget(r *Repository, spec string) (string, string, error) {
	if validBranchName(spec) {
		tagPath := r.meta("refs", "tags", filepath.FromSlash(spec))
		if st, err := os.Stat(tagPath); err == nil && !st.IsDir() {
			hash, err := readRef(r, "refs/tags/"+spec)
			if err != nil {
				return "", "", err
			}
			if hash == "" {
				return "", "", fmt.Errorf("tag %q does not point to a commit", spec)
			}
			if _, err := readCommit(r, hash); err != nil {
				return "", "", fmt.Errorf("tag %q points to an invalid commit: %w", spec, err)
			}
			return hash, "tag " + spec, nil
		}
	}

	hash, err := resolveCommitPrefix(r, spec)
	if err != nil {
		return "", "", err
	}

	return hash, "commit " + short(hash), nil
}

func checkoutDetached(r *Repository, hash, label string) error {
	clean, err := isClean(r)
	if err != nil {
		return err
	}
	if !clean {
		return errors.New("working tree has changes; commit or restore them before historical checkout")
	}

	oldTree, err := headTree(r)
	if err != nil {
		return err
	}

	targetCommit, err := readCommit(r, hash)
	if err != nil {
		return err
	}

	work, err := workingTreeHashes(r)
	if err != nil {
		return err
	}

	for p := range targetCommit.Tree {
		if _, tracked := oldTree[p]; !tracked {
			if _, exists := work[p]; exists {
				return fmt.Errorf("untracked file would be overwritten: %s", p)
			}
		}
	}

	if err := checkoutTree(r, oldTree, targetCommit.Tree); err != nil {
		return err
	}

	if err := os.WriteFile(r.meta("HEAD"), []byte(hash+"\n"), 0644); err != nil {
		return err
	}

	fmt.Printf("Checked out %s (%s). HEAD is detached.\n", label, short(hash))
	fmt.Println("Use 'gdr checkout <branch>' to return to a branch.")
	return nil
}

func cmdCheckout(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: gdr checkout <branch|tag|commit>")
	}

	r, err := discoverRepo()
	if err != nil {
		return err
	}
	if state, err := readMergeState(r); err != nil {
		return err
	} else if state != nil {
		return errors.New("merge in progress; use 'gdr merge --continue' or 'gdr merge --abort' before checkout")
	}

	spec := strings.TrimSpace(args[0])
	if spec == "" {
		return errors.New("usage: gdr checkout <branch|tag|commit>")
	}

	if validBranchName(spec) {
		branchPath := r.meta("refs", "heads", filepath.FromSlash(spec))
		if st, err := os.Stat(branchPath); err == nil && !st.IsDir() {
			return checkoutBranch(r, spec)
		}
	}

	hash, label, err := resolveCheckoutTarget(r, spec)
	if err != nil {
		return fmt.Errorf("%q is not a branch, tag, or commit: %w", spec, err)
	}

	return checkoutDetached(r, hash, label)
}

func resolveRevision(r *Repository, spec string) (string, string, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return "", "", errors.New("revision cannot be empty")
	}

	if strings.EqualFold(spec, "HEAD") {
		hash, err := headHash(r)
		if err != nil {
			return "", "", err
		}
		if hash == "" {
			return "", "", errors.New("HEAD does not point to a commit")
		}
		return hash, "HEAD", nil
	}

	if validBranchName(spec) {
		branchPath := r.meta("refs", "heads", filepath.FromSlash(spec))
		if st, err := os.Stat(branchPath); err == nil && !st.IsDir() {
			hash, err := readRef(r, "refs/heads/"+spec)
			if err != nil {
				return "", "", err
			}
			if hash == "" {
				return "", "", fmt.Errorf("branch %q does not point to a commit", spec)
			}
			if _, err := readCommit(r, hash); err != nil {
				return "", "", fmt.Errorf("branch %q points to an invalid commit: %w", spec, err)
			}
			return hash, "branch " + spec, nil
		}

		tagPath := r.meta("refs", "tags", filepath.FromSlash(spec))
		if st, err := os.Stat(tagPath); err == nil && !st.IsDir() {
			hash, err := readRef(r, "refs/tags/"+spec)
			if err != nil {
				return "", "", err
			}
			if hash == "" {
				return "", "", fmt.Errorf("tag %q does not point to a commit", spec)
			}
			if _, err := readCommit(r, hash); err != nil {
				return "", "", fmt.Errorf("tag %q points to an invalid commit: %w", spec, err)
			}
			return hash, "tag " + spec, nil
		}
	}

	hash, err := resolveCommitPrefix(r, spec)
	if err != nil {
		return "", "", err
	}
	return hash, "commit " + short(hash), nil
}

func pathInRestoreScope(filePath, scope string) bool {
	if scope == "." || scope == "" {
		return true
	}
	if filePath == scope {
		return true
	}
	return strings.HasPrefix(filePath, strings.TrimSuffix(scope, "/")+"/")
}

func cmdRestore(args []string) error {
	if len(args) < 3 || args[1] != "--" {
		return errors.New("usage: gdr restore <branch|tag|commit|HEAD> -- <path|.> [path...]")
	}

	r, err := discoverRepo()
	if err != nil {
		return err
	}

	hash, label, err := resolveRevision(r, args[0])
	if err != nil {
		return fmt.Errorf("cannot resolve %q: %w", args[0], err)
	}

	targetCommit, err := readCommit(r, hash)
	if err != nil {
		return err
	}

	idx, err := readIndex(r)
	if err != nil {
		return err
	}

	headTreeNow, err := headTree(r)
	if err != nil {
		return err
	}

	scopes := make([]string, 0, len(args)-2)
	for _, input := range args[2:] {
		rel, err := normalizePath(r, input)
		if err != nil {
			return err
		}
		if rel == "" {
			rel = "."
		}
		scopes = append(scopes, rel)
	}

	selected := map[string]bool{}
	for _, scope := range scopes {
		matched := false
		for p := range targetCommit.Tree {
			if pathInRestoreScope(p, scope) {
				selected[p] = true
				matched = true
			}
		}
		for p := range idx {
			if pathInRestoreScope(p, scope) {
				selected[p] = true
				matched = true
			}
		}
		for p := range headTreeNow {
			if pathInRestoreScope(p, scope) {
				selected[p] = true
				matched = true
			}
		}
		if !matched {
			return fmt.Errorf("path %q does not exist in %s or the current repository", scope, label)
		}
	}

	paths := make([]string, 0, len(selected))
	for p := range selected {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	// Before writing anything, protect genuinely untracked files from being
	// overwritten by files that exist in the historical tree.
	for _, p := range paths {
		if _, targetHasPath := targetCommit.Tree[p]; !targetHasPath {
			continue
		}

		_, trackedInIndex := idx[p]
		_, trackedInHead := headTreeNow[p]
		if trackedInIndex || trackedInHead {
			continue
		}

		fullPath := filepath.Join(r.Root, filepath.FromSlash(p))
		if st, err := os.Stat(fullPath); err == nil && !st.IsDir() {
			return fmt.Errorf("untracked file would be overwritten: %s", p)
		} else if err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	restored := 0
	for _, p := range paths {
		fullPath := filepath.Join(r.Root, filepath.FromSlash(p))
		targetHash, targetHasPath := targetCommit.Tree[p]

		if !targetHasPath {
			if _, err := os.Stat(fullPath); err == nil {
				if err := os.Remove(fullPath); err != nil && !os.IsNotExist(err) {
					return err
				}
				restored++
			} else if err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}

		kind, data, err := readObject(r, targetHash)
		if err != nil {
			return err
		}
		if kind != "blob" {
			return fmt.Errorf("tree object %s for %s is not blob", short(targetHash), p)
		}

		alreadySame := false
		if currentData, err := os.ReadFile(fullPath); err == nil {
			currentHash := hashBytes(objectBytes("blob", currentData))
			alreadySame = currentHash == targetHash
		} else if err != nil && !os.IsNotExist(err) {
			return err
		}

		if alreadySame {
			continue
		}

		if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(fullPath, data, 0644); err != nil {
			return err
		}
		restored++
	}

	fmt.Printf("Restored %d path(s) from %s (%s).\n", restored, label, short(hash))
	fmt.Println("The index was not changed. Run 'gdr add' when you are ready to stage the restored version.")
	return nil
}

func sameTreeState(hashA string, okA bool, hashB string, okB bool) bool {
	if okA != okB {
		return false
	}
	if !okA {
		return true
	}
	return hashA == hashB
}

func commitSubject(message string) string {
	message = strings.TrimSpace(message)
	if message == "" {
		return "commit"
	}
	if i := strings.IndexByte(message, '\n'); i >= 0 {
		message = strings.TrimSpace(message[:i])
	}
	return message
}

func cmdRevert(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: gdr revert <commit>")
	}

	r, err := discoverRepo()
	if err != nil {
		return err
	}

	ref, err := currentRef(r)
	if err != nil {
		return err
	}

	clean, err := isClean(r)
	if err != nil {
		return err
	}
	if !clean {
		return errors.New("working tree has changes; commit or restore them before revert")
	}

	targetHash, err := resolveCommitPrefix(r, strings.TrimSpace(args[0]))
	if err != nil {
		return fmt.Errorf("cannot resolve commit %q: %w", args[0], err)
	}

	targetCommit, err := readCommit(r, targetHash)
	if err != nil {
		return err
	}
	if len(targetCommit.Parents) > 1 {
		return errors.New("reverting merge commits is not supported yet")
	}

	parentTree := map[string]string{}
	if len(targetCommit.Parents) == 1 {
		parentCommit, err := readCommit(r, targetCommit.Parents[0])
		if err != nil {
			return err
		}
		parentTree = parentCommit.Tree
	}

	currentHash, err := headHash(r)
	if err != nil {
		return err
	}
	if currentHash == "" {
		return errors.New("cannot revert without a current commit")
	}

	currentCommit, err := readCommit(r, currentHash)
	if err != nil {
		return err
	}
	newTree := cloneTree(currentCommit.Tree)

	keys := map[string]bool{}
	for p := range parentTree {
		keys[p] = true
	}
	for p := range targetCommit.Tree {
		keys[p] = true
	}
	paths := make([]string, 0, len(keys))
	for p := range keys {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	conflicts := []string{}
	changed := 0
	for _, p := range paths {
		beforeHash, beforeOK := parentTree[p]
		afterHash, afterOK := targetCommit.Tree[p]
		if sameTreeState(beforeHash, beforeOK, afterHash, afterOK) {
			continue
		}

		currentPathHash, currentOK := newTree[p]

		// Apply the inverse only when the current path still matches the state
		// introduced by the commit being reverted.
		if sameTreeState(currentPathHash, currentOK, afterHash, afterOK) {
			if beforeOK {
				newTree[p] = beforeHash
			} else {
				delete(newTree, p)
			}
			changed++
			continue
		}

		// If the path is already back to its pre-commit state, it needs no work.
		if sameTreeState(currentPathHash, currentOK, beforeHash, beforeOK) {
			continue
		}

		conflicts = append(conflicts, p)
	}

	if len(conflicts) > 0 {
		return fmt.Errorf("revert conflict in %d path(s): %s", len(conflicts), strings.Join(conflicts, ", "))
	}
	if changed == 0 || len(diffTrees(currentCommit.Tree, newTree)) == 0 {
		return errors.New("revert would make no changes")
	}

	// Protect untracked files that the revert would create.
	for p := range newTree {
		if _, trackedNow := currentCommit.Tree[p]; trackedNow {
			continue
		}
		fullPath := filepath.Join(r.Root, filepath.FromSlash(p))
		if st, err := os.Stat(fullPath); err == nil {
			if !st.IsDir() {
				return fmt.Errorf("untracked file would be overwritten: %s", p)
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	cfg, err := loadRepoConfig(r)
	if err != nil {
		return err
	}

	subject := commitSubject(targetCommit.Message)
	message := fmt.Sprintf("Revert %q", subject)
	revertCommit := Commit{
		Tree:      cloneTree(newTree),
		Parents:   []string{currentHash},
		Author:    cfg.User.Name,
		Email:     cfg.User.Email,
		Timestamp: time.Now().Unix(),
		Message:   message,
	}

	revertHash, err := storeCommit(r, revertCommit)
	if err != nil {
		return err
	}

	if err := checkoutTree(r, currentCommit.Tree, newTree); err != nil {
		return err
	}
	if err := writeRef(r, ref, revertHash); err != nil {
		_ = checkoutTree(r, newTree, currentCommit.Tree)
		return err
	}

	branch, _ := currentBranch(r)
	fmt.Printf("[%s %s] %s\n", branch, short(revertHash), message)
	fmt.Printf("Reverted commit %s.\n", short(targetHash))
	return nil
}

func ancestors(r *Repository, start string) (map[string]int, error) {
	dist := map[string]int{}
	if start == "" {
		return dist, nil
	}
	q := []string{start}
	dist[start] = 0
	for len(q) > 0 {
		h := q[0]
		q = q[1:]
		c, err := readCommit(r, h)
		if err != nil {
			return nil, err
		}
		for _, p := range c.Parents {
			if _, ok := dist[p]; !ok {
				dist[p] = dist[h] + 1
				q = append(q, p)
			}
		}
	}
	return dist, nil
}

func isAncestor(r *Repository, ancestor, descendant string) (bool, error) {
	if ancestor == "" {
		return true, nil
	}
	a, err := ancestors(r, descendant)
	if err != nil {
		return false, err
	}
	_, ok := a[ancestor]
	return ok, nil
}

func mergeBase(r *Repository, a, b string) (string, error) {
	aa, err := ancestors(r, a)
	if err != nil {
		return "", err
	}
	bb, err := ancestors(r, b)
	if err != nil {
		return "", err
	}
	best := ""
	score := int(^uint(0) >> 1)
	for h, da := range aa {
		if db, ok := bb[h]; ok && da+db < score {
			best = h
			score = da + db
		}
	}
	return best, nil
}

func mergeTrees(base, ours, theirs map[string]string) (map[string]string, []string) {
	keys := map[string]bool{}
	for k := range base {
		keys[k] = true
	}
	for k := range ours {
		keys[k] = true
	}
	for k := range theirs {
		keys[k] = true
	}
	result := map[string]string{}
	conflicts := []string{}
	var names []string
	for k := range keys {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, p := range names {
		b, bok := base[p]
		o, ook := ours[p]
		t, tok := theirs[p]
		switch {
		case ook == tok && (!ook || o == t):
			if ook {
				result[p] = o
			}
		case bok == ook && (!bok || b == o):
			if tok {
				result[p] = t
			}
		case bok == tok && (!bok || b == t):
			if ook {
				result[p] = o
			}
		default:
			conflicts = append(conflicts, p)
		}
	}
	return result, conflicts
}

var errMergeConflictStarted = errors.New("merge conflict started")

type mergeState struct {
	Target    string   `json:"target"`
	Source    string   `json:"source"`
	Ours      string   `json:"ours"`
	Theirs    string   `json:"theirs"`
	Base      string   `json:"base,omitempty"`
	Message   string   `json:"message"`
	Conflicts []string `json:"conflicts"`
}

func mergeStatePath(r *Repository) string {
	return r.meta("MERGE_STATE.json")
}

func readMergeState(r *Repository) (*mergeState, error) {
	data, err := os.ReadFile(mergeStatePath(r))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var state mergeState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("invalid merge state: %w", err)
	}
	sort.Strings(state.Conflicts)
	return &state, nil
}

func writeMergeState(r *Repository, state *mergeState) error {
	if state == nil {
		return errors.New("cannot write empty merge state")
	}
	sort.Strings(state.Conflicts)
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(mergeStatePath(r), data, 0644)
}

func clearMergeState(r *Repository) error {
	err := os.Remove(mergeStatePath(r))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func mergeConflictContainsPath(conflicts []string, p string) bool {
	for _, conflict := range conflicts {
		if conflict == p {
			return true
		}
	}
	return false
}

func mergeInputCoversPath(r *Repository, input, p string) (bool, error) {
	rel, err := normalizePath(r, input)
	if err != nil {
		return false, err
	}
	if rel == "" || rel == "." {
		return true, nil
	}
	rel = strings.TrimSuffix(filepath.ToSlash(rel), "/")
	return p == rel || strings.HasPrefix(p, rel+"/"), nil
}

func hasGDRConflictMarkers(data []byte) bool {
	return bytes.Contains(data, []byte("<<<<<<< GDR ours:")) &&
		bytes.Contains(data, []byte("=======")) &&
		bytes.Contains(data, []byte(">>>>>>> GDR theirs:"))
}

func markStagedMergeConflicts(r *Repository, inputs []string) ([]string, error) {
	state, err := readMergeState(r)
	if err != nil || state == nil || len(state.Conflicts) == 0 {
		return nil, err
	}

	idx, err := readIndex(r)
	if err != nil {
		return nil, err
	}

	resolved := []string{}
	remaining := make([]string, 0, len(state.Conflicts))

	for _, conflict := range state.Conflicts {
		covered := false
		for _, input := range inputs {
			ok, err := mergeInputCoversPath(r, input, conflict)
			if err != nil {
				return nil, err
			}
			if ok {
				covered = true
				break
			}
		}
		if !covered {
			remaining = append(remaining, conflict)
			continue
		}

		fullPath := filepath.Join(r.Root, filepath.FromSlash(conflict))
		data, readErr := os.ReadFile(fullPath)
		indexHash, inIndex := idx[conflict]

		if os.IsNotExist(readErr) {
			if !inIndex {
				resolved = append(resolved, conflict)
				continue
			}
			remaining = append(remaining, conflict)
			continue
		}
		if readErr != nil {
			return nil, readErr
		}
		if hasGDRConflictMarkers(data) {
			remaining = append(remaining, conflict)
			continue
		}

		workHash := hashBytes(objectBytes("blob", data))
		if inIndex && workHash == indexHash {
			resolved = append(resolved, conflict)
			continue
		}

		remaining = append(remaining, conflict)
	}

	if len(resolved) == 0 {
		return nil, nil
	}
	state.Conflicts = remaining
	if err := writeMergeState(r, state); err != nil {
		return nil, err
	}
	sort.Strings(resolved)
	return resolved, nil
}

func readTreeBlob(r *Repository, tree map[string]string, p string) ([]byte, bool, error) {
	hash, ok := tree[p]
	if !ok {
		return nil, false, nil
	}
	kind, data, err := readObject(r, hash)
	if err != nil {
		return nil, false, err
	}
	if kind != "blob" {
		return nil, false, fmt.Errorf("tree object %s for %s is not blob", short(hash), p)
	}
	return data, true, nil
}

func writeWorkingBlob(r *Repository, p string, data []byte) error {
	fullPath := filepath.Join(r.Root, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(fullPath), 0755); err != nil {
		return err
	}
	return os.WriteFile(fullPath, data, 0644)
}

func removeWorkingPath(r *Repository, p string) error {
	err := os.Remove(filepath.Join(r.Root, filepath.FromSlash(p)))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func ensureTrailingNewline(buf *bytes.Buffer, data []byte) {
	buf.Write(data)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		buf.WriteByte('\n')
	}
}

func writeConflictWorkingFile(r *Repository, p, target, source string, baseTree, oursTree, theirsTree map[string]string) (bool, error) {
	baseData, baseOK, err := readTreeBlob(r, baseTree, p)
	if err != nil {
		return false, err
	}
	oursData, oursOK, err := readTreeBlob(r, oursTree, p)
	if err != nil {
		return false, err
	}
	theirsData, theirsOK, err := readTreeBlob(r, theirsTree, p)
	if err != nil {
		return false, err
	}

	binary := (baseOK && bytes.IndexByte(baseData, 0) >= 0) ||
		(oursOK && bytes.IndexByte(oursData, 0) >= 0) ||
		(theirsOK && bytes.IndexByte(theirsData, 0) >= 0)

	if binary {
		switch {
		case oursOK:
			return true, writeWorkingBlob(r, p, oursData)
		case theirsOK:
			return true, writeWorkingBlob(r, p, theirsData)
		default:
			return true, removeWorkingPath(r, p)
		}
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "<<<<<<< GDR ours: %s\n", target)
	if oursOK {
		ensureTrailingNewline(&buf, oursData)
	}
	buf.WriteString("||||||| GDR base\n")
	if baseOK {
		ensureTrailingNewline(&buf, baseData)
	}
	buf.WriteString("=======\n")
	if theirsOK {
		ensureTrailingNewline(&buf, theirsData)
	}
	fmt.Fprintf(&buf, ">>>>>>> GDR theirs: %s\n", source)
	return false, writeWorkingBlob(r, p, buf.Bytes())
}

func protectMergeUntracked(r *Repository, oursTree, theirsTree map[string]string) error {
	for p := range theirsTree {
		if _, tracked := oursTree[p]; tracked {
			continue
		}
		fullPath := filepath.Join(r.Root, filepath.FromSlash(p))
		if st, err := os.Stat(fullPath); err == nil {
			if !st.IsDir() {
				return fmt.Errorf("untracked file would be overwritten by merge: %s", p)
			}
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func applyAutomaticMergeTree(r *Repository, oursTree, mergedTree map[string]string, conflicts []string) error {
	conflictSet := map[string]bool{}
	for _, p := range conflicts {
		conflictSet[p] = true
	}

	keys := map[string]bool{}
	for p := range oursTree {
		keys[p] = true
	}
	for p := range mergedTree {
		keys[p] = true
	}
	paths := make([]string, 0, len(keys))
	for p := range keys {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		if conflictSet[p] {
			continue
		}
		hash, ok := mergedTree[p]
		if !ok {
			if err := removeWorkingPath(r, p); err != nil {
				return err
			}
			continue
		}
		kind, data, err := readObject(r, hash)
		if err != nil {
			return err
		}
		if kind != "blob" {
			return fmt.Errorf("tree object %s for %s is not blob", short(hash), p)
		}
		if err := writeWorkingBlob(r, p, data); err != nil {
			return err
		}
	}
	return nil
}

func mergeIndexWithOursForConflicts(mergedTree, oursTree map[string]string, conflicts []string) map[string]string {
	idx := cloneTree(mergedTree)
	for _, p := range conflicts {
		if hash, ok := oursTree[p]; ok {
			idx[p] = hash
		} else {
			delete(idx, p)
		}
	}
	return idx
}

func createMergeCommit(r *Repository, target, source, ours, theirs, message string, tree map[string]string) (string, error) {
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return "", err
	}
	commit := Commit{
		Tree:      cloneTree(tree),
		Parents:   []string{ours, theirs},
		Author:    cfg.User.Name,
		Email:     cfg.User.Email,
		Timestamp: time.Now().Unix(),
		Message:   message,
	}
	hash, err := storeCommit(r, commit)
	if err != nil {
		return "", err
	}
	if err := writeRef(r, "refs/heads/"+target, hash); err != nil {
		return "", err
	}
	return hash, nil
}

func startMergeWithConflicts(r *Repository, target, source, ours, theirs, base, message string, baseTree, oursTree, theirsTree, mergedTree map[string]string, conflicts []string) error {
	if err := protectMergeUntracked(r, oursTree, theirsTree); err != nil {
		return err
	}

	state := &mergeState{
		Target:    target,
		Source:    source,
		Ours:      ours,
		Theirs:    theirs,
		Base:      base,
		Message:   message,
		Conflicts: append([]string(nil), conflicts...),
	}
	if err := writeMergeState(r, state); err != nil {
		return err
	}

	idx := mergeIndexWithOursForConflicts(mergedTree, oursTree, conflicts)
	if err := writeIndex(r, idx); err != nil {
		_ = clearMergeState(r)
		return err
	}

	if err := applyAutomaticMergeTree(r, oursTree, mergedTree, conflicts); err != nil {
		return fmt.Errorf("merge started but working tree update failed; use 'gdr merge --abort': %w", err)
	}

	binaryConflicts := []string{}
	for _, p := range conflicts {
		binary, err := writeConflictWorkingFile(r, p, target, source, baseTree, oursTree, theirsTree)
		if err != nil {
			return fmt.Errorf("merge started but conflict file update failed; use 'gdr merge --abort': %w", err)
		}
		if binary {
			binaryConflicts = append(binaryConflicts, p)
		}
	}

	fmt.Printf("Merge stopped with %d conflict(s).\n", len(conflicts))
	for _, p := range conflicts {
		fmt.Println("  conflict ", p)
	}
	if len(binaryConflicts) > 0 {
		fmt.Println("Binary conflicts cannot contain text markers. Choose a side with:")
		fmt.Println("  gdr merge --ours <path>")
		fmt.Println("  gdr merge --theirs <path>")
	}
	fmt.Println("Resolve conflicts, run 'gdr add <path>', then run 'gdr merge --continue'.")
	fmt.Println("To cancel the merge, run 'gdr merge --abort'.")
	return nil
}

func cmdMergeStart(r *Repository, source string) error {
	state, err := readMergeState(r)
	if err != nil {
		return err
	}
	if state != nil {
		return errors.New("merge already in progress; use 'gdr merge --continue' or 'gdr merge --abort'")
	}

	target, err := currentBranch(r)
	if err != nil {
		return err
	}
	if target == "" {
		return errors.New("cannot merge while HEAD is detached")
	}
	if source == target {
		fmt.Println("Already up to date.")
		return nil
	}
	if !validBranchName(source) {
		return fmt.Errorf("invalid source branch %q", source)
	}
	sourcePath := r.meta("refs", "heads", filepath.FromSlash(source))
	if st, err := os.Stat(sourcePath); err != nil || st.IsDir() {
		if os.IsNotExist(err) {
			return fmt.Errorf("branch %q does not exist", source)
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("branch %q does not exist", source)
	}

	clean, err := isClean(r)
	if err != nil {
		return err
	}
	if !clean {
		return errors.New("working tree has changes; commit or restore them before merge")
	}

	ours, err := readRef(r, "refs/heads/"+target)
	if err != nil {
		return err
	}
	theirs, err := readRef(r, "refs/heads/"+source)
	if err != nil {
		return err
	}
	if theirs == "" {
		return errors.New("source branch has no commits")
	}
	if ours == theirs {
		fmt.Println("Already up to date.")
		return nil
	}

	theirsCommit, err := readCommit(r, theirs)
	if err != nil {
		return err
	}
	oursTree := map[string]string{}
	if ours != "" {
		oursCommit, err := readCommit(r, ours)
		if err != nil {
			return err
		}
		oursTree = oursCommit.Tree
	}

	fastForward, err := isAncestor(r, ours, theirs)
	if err != nil {
		return err
	}
	if fastForward {
		if err := protectMergeUntracked(r, oursTree, theirsCommit.Tree); err != nil {
			return err
		}
		if err := checkoutTree(r, oursTree, theirsCommit.Tree); err != nil {
			return err
		}
		if err := writeRef(r, "refs/heads/"+target, theirs); err != nil {
			_ = checkoutTree(r, theirsCommit.Tree, oursTree)
			return err
		}
		fmt.Printf("Fast-forwarded %s to %s (%s).\n", target, source, short(theirs))
		return nil
	}

	sourceAlreadyMerged, err := isAncestor(r, theirs, ours)
	if err != nil {
		return err
	}
	if sourceAlreadyMerged {
		fmt.Println("Already up to date.")
		return nil
	}

	base, err := mergeBase(r, ours, theirs)
	if err != nil {
		return err
	}
	baseTree := map[string]string{}
	if base != "" {
		baseCommit, err := readCommit(r, base)
		if err != nil {
			return err
		}
		baseTree = baseCommit.Tree
	}

	mergedTree, conflicts := mergeTrees(baseTree, oursTree, theirsCommit.Tree)
	if len(conflicts) > 0 {
		return startMergeWithConflicts(r, target, source, ours, theirs, base, "Merge "+source+" into "+target, baseTree, oursTree, theirsCommit.Tree, mergedTree, conflicts)
	}

	if err := protectMergeUntracked(r, oursTree, mergedTree); err != nil {
		return err
	}
	message := "Merge " + source + " into " + target
	hash, err := createMergeCommit(r, target, source, ours, theirs, message, mergedTree)
	if err != nil {
		return err
	}
	if err := checkoutTree(r, oursTree, mergedTree); err != nil {
		_ = writeRef(r, "refs/heads/"+target, ours)
		return err
	}
	fmt.Printf("Merged %s into %s (%s)\n", source, target, short(hash))
	return nil
}

func cmdMergeContinue(r *Repository) error {
	state, err := readMergeState(r)
	if err != nil {
		return err
	}
	if state == nil {
		return errors.New("no merge is in progress")
	}
	if len(state.Conflicts) > 0 {
		return fmt.Errorf("cannot continue; %d unresolved conflict(s): %s", len(state.Conflicts), strings.Join(state.Conflicts, ", "))
	}

	branch, err := currentBranch(r)
	if err != nil {
		return err
	}
	if branch != state.Target {
		return fmt.Errorf("merge target changed; expected branch %s", state.Target)
	}
	head, err := headHash(r)
	if err != nil {
		return err
	}
	if head != state.Ours {
		return errors.New("branch moved while merge was in progress; abort the merge before continuing")
	}

	idx, err := readIndex(r)
	if err != nil {
		return err
	}
	work, err := workingTreeHashes(r)
	if err != nil {
		return err
	}
	unstaged := diffTrees(idx, work)
	if len(unstaged) > 0 {
		return errors.New("working tree still has unstaged changes; run 'gdr add <path>' for resolved files")
	}

	hash, err := createMergeCommit(r, state.Target, state.Source, state.Ours, state.Theirs, state.Message, idx)
	if err != nil {
		return err
	}
	if err := clearMergeState(r); err != nil {
		return err
	}
	fmt.Printf("Merge completed: %s into %s (%s)\n", state.Source, state.Target, short(hash))
	return nil
}

func cmdMergeAbort(r *Repository) error {
	state, err := readMergeState(r)
	if err != nil {
		return err
	}
	if state == nil {
		return errors.New("no merge is in progress")
	}

	branch, err := currentBranch(r)
	if err != nil {
		return err
	}
	if branch != state.Target {
		return fmt.Errorf("merge target changed; expected branch %s", state.Target)
	}
	head, err := headHash(r)
	if err != nil {
		return err
	}
	if head != state.Ours {
		return errors.New("branch moved while merge was in progress; refusing to abort automatically")
	}

	oursCommit, err := readCommit(r, state.Ours)
	if err != nil {
		return err
	}
	theirsCommit, err := readCommit(r, state.Theirs)
	if err != nil {
		return err
	}

	touched := map[string]bool{}
	for p := range oursCommit.Tree {
		touched[p] = true
	}
	for p := range theirsCommit.Tree {
		touched[p] = true
	}
	paths := make([]string, 0, len(touched))
	for p := range touched {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, p := range paths {
		hash, ok := oursCommit.Tree[p]
		if !ok {
			if err := removeWorkingPath(r, p); err != nil {
				return err
			}
			continue
		}
		kind, data, err := readObject(r, hash)
		if err != nil {
			return err
		}
		if kind != "blob" {
			return fmt.Errorf("tree object %s for %s is not blob", short(hash), p)
		}
		if err := writeWorkingBlob(r, p, data); err != nil {
			return err
		}
	}

	if err := writeIndex(r, cloneTree(oursCommit.Tree)); err != nil {
		return err
	}
	if err := clearMergeState(r); err != nil {
		return err
	}
	fmt.Printf("Aborted merge of %s into %s. Working tree restored.\n", state.Source, state.Target)
	return nil
}

func cmdMergeChooseSide(r *Repository, side, input string) error {
	state, err := readMergeState(r)
	if err != nil {
		return err
	}
	if state == nil {
		return errors.New("no merge is in progress")
	}

	rel, err := normalizePath(r, input)
	if err != nil {
		return err
	}
	rel = filepath.ToSlash(rel)
	if !mergeConflictContainsPath(state.Conflicts, rel) {
		return fmt.Errorf("%s is not an unresolved merge conflict", rel)
	}

	var commitHash string
	switch side {
	case "ours":
		commitHash = state.Ours
	case "theirs":
		commitHash = state.Theirs
	default:
		return errors.New("merge side must be ours or theirs")
	}

	commit, err := readCommit(r, commitHash)
	if err != nil {
		return err
	}
	idx, err := readIndex(r)
	if err != nil {
		return err
	}

	if hash, ok := commit.Tree[rel]; ok {
		kind, data, err := readObject(r, hash)
		if err != nil {
			return err
		}
		if kind != "blob" {
			return fmt.Errorf("tree object %s for %s is not blob", short(hash), rel)
		}
		if err := writeWorkingBlob(r, rel, data); err != nil {
			return err
		}
		idx[rel] = hash
	} else {
		if err := removeWorkingPath(r, rel); err != nil {
			return err
		}
		delete(idx, rel)
	}
	if err := writeIndex(r, idx); err != nil {
		return err
	}

	remaining := make([]string, 0, len(state.Conflicts)-1)
	for _, p := range state.Conflicts {
		if p != rel {
			remaining = append(remaining, p)
		}
	}
	state.Conflicts = remaining
	if err := writeMergeState(r, state); err != nil {
		return err
	}

	fmt.Printf("Resolved %s using %s.\n", rel, side)
	if len(state.Conflicts) == 0 {
		fmt.Println("All conflicts resolved. Run 'gdr merge --continue'.")
	}
	return nil
}

func mergeInto(r *Repository, target, source, message string) (string, error) {
	th, err := readRef(r, "refs/heads/"+target)
	if err != nil {
		return "", err
	}
	sh, err := readRef(r, "refs/heads/"+source)
	if err != nil {
		return "", err
	}
	if sh == "" {
		return "", errors.New("source branch has no commits")
	}
	if th == sh {
		return th, nil
	}
	ok, err := isAncestor(r, th, sh)
	if err != nil {
		return "", err
	}
	if ok {
		if err := writeRef(r, "refs/heads/"+target, sh); err != nil {
			return "", err
		}
		return sh, nil
	}
	ok, err = isAncestor(r, sh, th)
	if err != nil {
		return "", err
	}
	if ok {
		return th, nil
	}
	base, err := mergeBase(r, th, sh)
	if err != nil {
		return "", err
	}
	bc, err := readCommit(r, base)
	if err != nil {
		return "", err
	}
	tc, err := readCommit(r, th)
	if err != nil {
		return "", err
	}
	sc, err := readCommit(r, sh)
	if err != nil {
		return "", err
	}
	merged, conflicts := mergeTrees(bc.Tree, tc.Tree, sc.Tree)
	if len(conflicts) > 0 {
		sourceLabel := source
		if strings.HasPrefix(message, "Merge ") {
			candidate := strings.TrimSpace(strings.TrimPrefix(message, "Merge "))
			if candidate != "" {
				sourceLabel = candidate
			}
		}
		if err := startMergeWithConflicts(r, target, sourceLabel, th, sh, base, message, bc.Tree, tc.Tree, sc.Tree, merged, conflicts); err != nil {
			return "", err
		}
		return "", errMergeConflictStarted
	}
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return "", err
	}
	c := Commit{Tree: merged, Parents: []string{th, sh}, Author: cfg.User.Name, Email: cfg.User.Email, Timestamp: time.Now().Unix(), Message: message}
	h, err := storeCommit(r, c)
	if err != nil {
		return "", err
	}
	if err := writeRef(r, "refs/heads/"+target, h); err != nil {
		return "", err
	}
	return h, nil
}

func cmdMerge(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}

	switch {
	case len(args) == 1 && args[0] == "--continue":
		return cmdMergeContinue(r)
	case len(args) == 1 && args[0] == "--abort":
		return cmdMergeAbort(r)
	case len(args) == 2 && args[0] == "--ours":
		return cmdMergeChooseSide(r, "ours", args[1])
	case len(args) == 2 && args[0] == "--theirs":
		return cmdMergeChooseSide(r, "theirs", args[1])
	case len(args) == 1 && !strings.HasPrefix(args[0], "-"):
		return cmdMergeStart(r, args[0])
	default:
		return errors.New("usage: gdr merge <branch> | gdr merge --continue | gdr merge --abort | gdr merge --ours <path> | gdr merge --theirs <path>")
	}
}

func cmdTag(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		tags, err := listRefs(r, "refs/tags")
		if err != nil {
			return err
		}
		for _, t := range tags {
			fmt.Println(t)
		}
		return nil
	}
	if len(args) != 1 {
		return errors.New("usage: gdr tag [name]")
	}
	name := args[0]
	if !validBranchName(name) {
		return errors.New("invalid tag name")
	}
	h, err := headHash(r)
	if err != nil {
		return err
	}
	if h == "" {
		return errors.New("no commit to tag")
	}
	if err := writeRef(r, "refs/tags/"+name, h); err != nil {
		return err
	}
	fmt.Println("Created tag", name)
	return nil
}

func cmdConfig(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: gdr config <key> [value]")
	}
	r, err := discoverRepo()
	if err != nil {
		return err
	}
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return err
	}
	key := args[0]
	if len(args) == 1 {
		switch key {
		case "user.name":
			fmt.Println(cfg.User.Name)
		case "user.email":
			fmt.Println(cfg.User.Email)
		default:
			return errors.New("unknown config key")
		}
		return nil
	}
	val := strings.Join(args[1:], " ")
	switch key {
	case "user.name":
		cfg.User.Name = val
	case "user.email":
		cfg.User.Email = val
	default:
		return errors.New("unknown config key")
	}
	return saveRepoConfig(r, cfg)
}

func deleteBranchRef(r *Repository, name string) error {
	return os.Remove(r.meta("refs", "heads", filepath.FromSlash(name)))
}
