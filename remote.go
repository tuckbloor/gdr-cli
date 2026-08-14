package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type GlobalConfig struct {
	Server string `json:"server"`
	Token  string `json:"token"`
}
type apiRepo struct {
	Owner         string            `json:"owner"`
	Name          string            `json:"name"`
	Slug          string            `json:"slug"`
	Visibility    string            `json:"visibility"`
	DefaultBranch string            `json:"default_branch"`
	Refs          map[string]string `json:"refs"`
	Tags          map[string]string `json:"tags"`
	WebURL        string            `json:"web_url"`
}
type objectPayload struct {
	Hash string `json:"hash"`
	Data string `json:"data"`
}
type snapshotResponse struct {
	Repository apiRepo  `json:"repository"`
	Ref        string   `json:"ref"`
	Head       string   `json:"head"`
	Objects    []string `json:"objects"`
}
type missingObjectsResponse struct {
	Missing []string `json:"missing"`
}

func globalConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gdr", "config.json"), nil
}
func loadGlobalConfig() (GlobalConfig, error) {
	var c GlobalConfig
	p, err := globalConfigPath()
	if err != nil {
		return c, err
	}
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}
func saveGlobalConfig(c GlobalConfig) error {
	p, err := globalConfigPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(p, append(b, '\n'), 0600)
}

func apiRequest(method, server, path, token string, body any, out any) error {
	server = strings.TrimRight(server, "/")
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, server+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 90 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("server returned %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			contentType := resp.Header.Get("Content-Type")
			preview := strings.TrimSpace(string(b))
			if len(preview) > 300 {
				preview = preview[:300] + "..."
			}
			return fmt.Errorf("server returned non-JSON response (%s, %s): %s", resp.Status, contentType, preview)
		}
	}
	return nil
}

func cmdLogin(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: gdr login <server> <token>")
	}
	server := strings.TrimRight(args[0], "/")
	token := args[1]
	var me map[string]any
	if err := apiRequest("GET", server, "/api/me", token, nil, &me); err != nil {
		return err
	}
	if err := saveGlobalConfig(GlobalConfig{Server: server, Token: token}); err != nil {
		return err
	}
	fmt.Printf("Logged in to %s\n", server)
	return nil
}

func cmdRemote(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		names := []string{}
		for n := range cfg.Remotes {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			v := cfg.Remotes[n]
			fmt.Printf("%s %s %s\n", n, v.Repository, v.Server)
		}
		return nil
	}
	if len(args) < 3 || args[0] != "add" {
		return errors.New("usage: gdr remote add <name> <owner/repo> [server]")
	}
	name, repo := args[1], args[2]
	if !strings.Contains(repo, "/") {
		return errors.New("repository must be owner/name")
	}
	server := ""
	if len(args) > 3 {
		server = args[3]
	} else {
		g, _ := loadGlobalConfig()
		server = g.Server
	}
	if server == "" {
		return errors.New("server not set; run gdr login or provide server")
	}
	cfg.Remotes[name] = RemoteConfig{Server: strings.TrimRight(server, "/"), Repository: repo}
	if err := saveRepoConfig(r, cfg); err != nil {
		return err
	}
	fmt.Printf("Added remote %s -> %s\n", name, repo)
	return nil
}

func cmdRepo(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: gdr repo <create|list>")
	}
	g, err := loadGlobalConfig()
	if err != nil {
		return err
	}
	if g.Server == "" || g.Token == "" {
		return errors.New("not logged in; run gdr login <server> <token>")
	}
	switch args[0] {
	case "list":
		var out struct {
			Data []apiRepo `json:"data"`
		}
		if err := apiRequest("GET", g.Server, "/api/repositories", g.Token, nil, &out); err != nil {
			return err
		}
		for _, r := range out.Data {
			fmt.Printf("%-30s %-7s %s\n", r.Owner+"/"+r.Slug, r.Visibility, r.WebURL)
		}
		return nil
	case "create":
		if len(args) < 2 {
			return errors.New("usage: gdr repo create <name> [--public|--private]")
		}
		vis := "private"
		for _, a := range args[2:] {
			if a == "--public" {
				vis = "public"
			}
			if a == "--private" {
				vis = "private"
			}
		}
		var repo apiRepo
		if err := apiRequest("POST", g.Server, "/api/repositories", g.Token, map[string]any{"name": args[1], "visibility": vis}, &repo); err != nil {
			return err
		}
		fmt.Printf("Created %s/%s\n%s\n", repo.Owner, repo.Slug, repo.WebURL)
		if local, e := discoverRepo(); e == nil {
			cfg, _ := loadRepoConfig(local)
			cfg.Remotes["origin"] = RemoteConfig{Server: g.Server, Repository: repo.Owner + "/" + repo.Slug}
			_ = saveRepoConfig(local, cfg)
			fmt.Println("Added origin remote.")
		}
		return nil
	default:
		return fmt.Errorf("unknown repo command %q", args[0])
	}
}

func remoteFor(r *Repository) (RemoteConfig, GlobalConfig, error) {
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return RemoteConfig{}, GlobalConfig{}, err
	}
	remote, ok := cfg.Remotes["origin"]
	if !ok {
		return RemoteConfig{}, GlobalConfig{}, errors.New("origin remote is not configured")
	}
	g, err := loadGlobalConfig()
	if err != nil {
		return remote, g, err
	}
	if g.Token == "" {
		return remote, g, errors.New("not logged in")
	}
	if remote.Server == "" {
		remote.Server = g.Server
	}
	return remote, g, nil
}
func repoParts(s string) (string, string, error) {
	p := strings.Split(s, "/")
	if len(p) != 2 || p[0] == "" || p[1] == "" {
		return "", "", errors.New("repository must be owner/name")
	}
	return p[0], p[1], nil
}

func collectReachableHashes(r *Repository, head string) ([]string, error) {
	seen := map[string]bool{}
	queue := []string{}
	if head != "" {
		queue = append(queue, head)
	}
	out := []string{}
	for len(queue) > 0 {
		h := queue[0]
		queue = queue[1:]
		if h == "" || seen[h] {
			continue
		}
		if _, err := readRawObject(r, h); err != nil {
			return nil, err
		}
		seen[h] = true
		out = append(out, h)
		c, err := readCommit(r, h)
		if err != nil {
			return nil, err
		}
		for _, bh := range c.Tree {
			if bh == "" || seen[bh] {
				continue
			}
			if _, err := readRawObject(r, bh); err != nil {
				return nil, err
			}
			seen[bh] = true
			out = append(out, bh)
		}
		queue = append(queue, c.Parents...)
	}
	return out, nil
}

// collectCommitAncestors walks commit objects only. It deliberately does not
// visit blobs, so finding the already-known remote history stays quick even
// when an older commit contains thousands of files.
func collectCommitAncestors(r *Repository, head string) (map[string]bool, error) {
	seen := map[string]bool{}

	if head == "" {
		return seen, nil
	}

	queue := []string{head}

	for len(queue) > 0 {
		h := queue[0]
		queue = queue[1:]

		if h == "" || seen[h] {
			continue
		}

		if _, err := readRawObject(r, h); err != nil {
			return nil, fmt.Errorf(
				"remote history commit %s is not available locally; run gdr pull before pushing",
				short(h),
			)
		}

		commit, err := readCommit(r, h)
		if err != nil {
			return nil, err
		}

		seen[h] = true
		queue = append(queue, commit.Parents...)
	}

	return seen, nil
}

// collectPushHashes prepares only the objects introduced since the remote
// branch's current history. This avoids rechecking every historical blob on
// every normal push.
//
// For each new commit we include:
//   - the commit object itself
//   - blobs whose path/hash differs from that commit's first parent
//
// All parent commits that are not already reachable from the remote head are
// also walked, so local-only feature/merge history is still pushed correctly.
func collectPushHashes(
	r *Repository,
	localHead string,
	remoteHead string,
) ([]string, int, error) {
	remoteCommits, err := collectCommitAncestors(r, remoteHead)
	if err != nil {
		return nil, 0, err
	}

	seenCommits := map[string]bool{}
	seenObjects := map[string]bool{}
	hashes := []string{}
	queue := []string{localHead}
	commitCount := 0

	addObject := func(hash string) error {
		if hash == "" || seenObjects[hash] {
			return nil
		}

		if _, err := readRawObject(r, hash); err != nil {
			return err
		}

		seenObjects[hash] = true
		hashes = append(hashes, hash)
		return nil
	}

	for len(queue) > 0 {
		h := queue[0]
		queue = queue[1:]

		if h == "" || seenCommits[h] || remoteCommits[h] {
			continue
		}

		if err := addObject(h); err != nil {
			return nil, commitCount, err
		}

		commit, err := readCommit(r, h)
		if err != nil {
			return nil, commitCount, err
		}

		seenCommits[h] = true
		commitCount++

		var parentTree map[string]string

		if len(commit.Parents) > 0 && commit.Parents[0] != "" {
			parent, err := readCommit(r, commit.Parents[0])
			if err != nil {
				return nil, commitCount, err
			}
			parentTree = parent.Tree
		} else {
			parentTree = map[string]string{}
		}

		for path, blobHash := range commit.Tree {
			if blobHash == "" {
				continue
			}

			if parentTree[path] == blobHash {
				continue
			}

			if err := addObject(blobHash); err != nil {
				return nil, commitCount, err
			}
		}

		queue = append(queue, commit.Parents...)

		if commitCount%250 == 0 {
			fmt.Printf(
				"Scanning new history: %d commit(s)...\n",
				commitCount,
			)
		}
	}

	return hashes, commitCount, nil
}

func uploadRawObject(server, path, token, hash string, raw []byte) error {
	const chunkSize = 2 * 1024 * 1024
	base := strings.TrimRight(server, "/") + path + "/objects/" + url.PathEscape(hash)
	client := &http.Client{Timeout: 10 * time.Minute}

	// Keep ordinary objects as one raw request. Anything large is uploaded in
	// small chunks so GDR does not depend on PHP/Apache request-size settings.
	if len(raw) <= chunkSize {
		req, err := http.NewRequest("PUT", base, bytes.NewReader(raw))
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("server returned %s while uploading object %s: %s", resp.Status, short(hash), strings.TrimSpace(string(b)))
		}
		return nil
	}

	total := (len(raw) + chunkSize - 1) / chunkSize
	for i := 0; i < total; i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > len(raw) {
			end = len(raw)
		}
		req, err := http.NewRequest("PUT", fmt.Sprintf("%s/chunks/%d", base, i), bytes.NewReader(raw[start:end]))
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		b, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return readErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("server returned %s while uploading object %s chunk %d/%d: %s", resp.Status, short(hash), i+1, total, strings.TrimSpace(string(b)))
		}
		fmt.Printf("  large object %s: chunk %d/%d\n", short(hash), i+1, total)
	}

	var out map[string]any
	return apiRequest("POST", server, path+"/objects/"+url.PathEscape(hash)+"/complete", token, map[string]any{"chunks": total}, &out)
}

func uploadMissingObjects(r *Repository, server, path, token string, hashes []string) error {
	if len(hashes) == 0 {
		fmt.Println("Remote already has all required objects.")
		return nil
	}

	fmt.Printf(
		"Uploading %d object(s)...\n",
		len(hashes),
	)

	const maxBatchRawBytes = 2 * 1024 * 1024
	const largeObjectThreshold = 2 * 1024 * 1024

	uploaded := 0
	batch := make([]objectPayload, 0, 128)
	batchRawBytes := 0

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		var out map[string]any
		if err := apiRequest("POST", server, path+"/objects", token, map[string]any{"objects": batch}, &out); err != nil {
			return err
		}
		uploaded += len(batch)
		fmt.Printf("Uploading objects: %d/%d (%d%%)\n", uploaded, len(hashes), uploaded*100/len(hashes))
		batch = batch[:0]
		batchRawBytes = 0
		return nil
	}

	for _, h := range hashes {
		raw, err := readRawObject(r, h)
		if err != nil {
			return err
		}
		if len(raw) > largeObjectThreshold {
			if err := flush(); err != nil {
				return err
			}
			if err := uploadRawObject(server, path, token, h, raw); err != nil {
				return err
			}
			uploaded++
			fmt.Printf("Uploading objects: %d/%d (%d%%) (large object %s, %.1f MB)\n", uploaded, len(hashes), uploaded*100/len(hashes), short(h), float64(len(raw))/(1024*1024))
			continue
		}
		if batchRawBytes+len(raw) > maxBatchRawBytes && len(batch) > 0 {
			if err := flush(); err != nil {
				return err
			}
		}
		batch = append(batch, objectPayload{Hash: h, Data: base64.StdEncoding.EncodeToString(raw)})
		batchRawBytes += len(raw)
		if len(batch) >= 128 {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

func cmdDeleteRemoteBranch(branch string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}

	remote, g, err := remoteFor(r)
	if err != nil {
		return err
	}

	owner, repo, err := repoParts(remote.Repository)
	if err != nil {
		return err
	}

	path := "/api/repositories/" +
		url.PathEscape(owner) + "/" +
		url.PathEscape(repo) +
		"/branches/delete"

	payload := map[string]any{
		"branch": branch,
	}

	var res map[string]any

	if err := apiRequest(
		"POST",
		remote.Server,
		path,
		g.Token,
		payload,
		&res,
	); err != nil {
		return err
	}

	_ = os.Remove(
		r.meta("refs", "remotes", "origin", branch),
	)

	fmt.Printf(
		"Deleted remote branch %s.\n",
		branch,
	)

	return nil
}

func cmdPushTags() error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}

	remote, g, err := remoteFor(r)
	if err != nil {
		return err
	}

	owner, repo, err := repoParts(remote.Repository)
	if err != nil {
		return err
	}

	tags, err := listRefs(r, "refs/tags")
	if err != nil {
		return err
	}

	if len(tags) == 0 {
		fmt.Println("No tags to push.")
		return nil
	}

	path := "/api/repositories/" +
		url.PathEscape(owner) + "/" +
		url.PathEscape(repo)

	seen := map[string]bool{}
	var hashes []string

	for _, tag := range tags {
		hash, err := readRef(r, "refs/tags/"+tag)
		if err != nil {
			return err
		}

		if hash == "" {
			continue
		}

		reachable, err := collectReachableHashes(r, hash)
		if err != nil {
			return err
		}

		for _, objectHash := range reachable {
			if seen[objectHash] {
				continue
			}

			seen[objectHash] = true
			hashes = append(hashes, objectHash)
		}
	}

	fmt.Printf(
		"Checking %d tagged object(s) against remote...\n",
		len(hashes),
	)

	var missing missingObjectsResponse

	if err := apiRequest(
		"POST",
		remote.Server,
		path+"/objects/missing",
		g.Token,
		map[string]any{
			"hashes": hashes,
		},
		&missing,
	); err != nil {
		return err
	}

	fmt.Printf(
		"Remote needs %d object(s).\n",
		len(missing.Missing),
	)

	if err := uploadMissingObjects(
		r,
		remote.Server,
		path,
		g.Token,
		missing.Missing,
	); err != nil {
		return err
	}

	for _, tag := range tags {
		hash, err := readRef(
			r,
			"refs/tags/"+tag,
		)
		if err != nil {
			return err
		}

		if hash == "" {
			continue
		}

		payload := map[string]any{
			"name":        tag,
			"commit_hash": hash,
		}

		var response map[string]any

		if err := apiRequest(
			"POST",
			remote.Server,
			path+"/tags",
			g.Token,
			payload,
			&response,
		); err != nil {
			return fmt.Errorf(
				"could not push tag %s: %w",
				tag,
				err,
			)
		}

		fmt.Printf(
			"Pushed tag %s (%s).\n",
			tag,
			short(hash),
		)
	}

	return nil
}

func cmdPush(args []string) error {
	if len(args) == 2 && args[0] == "--delete" {
		return cmdDeleteRemoteBranch(args[1])
	}

	if len(args) == 1 && args[0] == "--tags" {
		return cmdPushTags()
	}

	force := false
	branch := ""

	for _, arg := range args {
		switch arg {
		case "--force", "-f":
			force = true
		default:
			if strings.HasPrefix(arg, "-") {
				return fmt.Errorf("unknown push option %q", arg)
			}
			if branch != "" {
				return errors.New("usage: gdr push [--force|-f] [branch]")
			}
			branch = arg
		}
	}

	r, err := discoverRepo()
	if err != nil {
		return err
	}

	remote, g, err := remoteFor(r)
	if err != nil {
		return err
	}

	if branch == "" {
		branch, _ = currentBranch(r)
	}

	if branch == "" {
		return errors.New("cannot push while HEAD is detached; checkout a branch first")
	}

	h, err := readRef(r, "refs/heads/"+branch)
	if err != nil {
		return err
	}

	if h == "" {
		return errors.New("nothing to push")
	}

	owner, repo, err := repoParts(remote.Repository)
	if err != nil {
		return err
	}

	fmt.Printf(
		"Preparing push to %s/%s (%s)...\n",
		owner,
		repo,
		branch,
	)

	var info apiRepo

	path := "/api/repositories/" +
		url.PathEscape(owner) + "/" +
		url.PathEscape(repo)

	fmt.Println("Reading remote branch state...")

	if err := apiRequest(
		"GET",
		remote.Server,
		path,
		g.Token,
		nil,
		&info,
	); err != nil {
		return err
	}

	expected := info.Refs[branch]

	if expected == h {
		_ = writeRef(
			r,
			"refs/remotes/origin/"+branch,
			h,
		)

		fmt.Println("Everything up to date.")
		return nil
	}

	if expected == "" {
		fmt.Println("Remote branch does not exist yet; preparing initial branch push...")
	} else {
		fmt.Printf(
			"Remote %s is at %s. Scanning new local history...\n",
			branch,
			short(expected),
		)

		fastForward, err := isAncestor(
			r,
			expected,
			h,
		)
		if err != nil {
			return fmt.Errorf(
				"cannot verify remote history locally; run 'gdr pull' before pushing: %w",
				err,
			)
		}

		if !fastForward && !force {
			return fmt.Errorf(
				"non-fast-forward push rejected: remote %s is at %s and local %s is at %s; pull first or explicitly use 'gdr push --force %s'",
				branch,
				short(expected),
				branch,
				short(h),
				branch,
			)
		}

		if !fastForward && force {
			fmt.Printf(
				"WARNING: force push requested. Remote %s will move from %s to %s.\n",
				branch,
				short(expected),
				short(h),
			)
			fmt.Println("Force push is protected by the remote state just read; it will fail if the remote changes before update.")
		}
	}

	hashes, commitCount, err := collectPushHashes(
		r,
		h,
		expected,
	)
	if err != nil {
		return err
	}

	fmt.Printf(
		"Prepared %d new commit(s), %d candidate object(s).\n",
		commitCount,
		len(hashes),
	)

	if len(hashes) > 0 {
		fmt.Printf(
			"Checking remote for %d candidate object(s)...\n",
			len(hashes),
		)
	}

	var missing missingObjectsResponse

	if len(hashes) > 0 {
		if err := apiRequest(
			"POST",
			remote.Server,
			path+"/objects/missing",
			g.Token,
			map[string]any{
				"hashes": hashes,
			},
			&missing,
		); err != nil {
			return err
		}
	}

	fmt.Printf(
		"Remote needs %d object(s).\n",
		len(missing.Missing),
	)

	if err := uploadMissingObjects(
		r,
		remote.Server,
		path,
		g.Token,
		missing.Missing,
	); err != nil {
		return err
	}

	payload := map[string]any{
		"branch":       branch,
		"head":         h,
		"expected_old": expected,
		"force":        force,
	}

	var res map[string]any

	if force {
		fmt.Printf(
			"Force updating remote branch %s...\n",
			branch,
		)
	} else {
		fmt.Printf(
			"Updating remote branch %s...\n",
			branch,
		)
	}

	if err := apiRequest(
		"POST",
		remote.Server,
		path+"/push",
		g.Token,
		payload,
		&res,
	); err != nil {
		return err
	}

	_ = writeRef(
		r,
		"refs/remotes/origin/"+branch,
		h,
	)

	if force {
		fmt.Printf(
			"Force pushed %s (%s).\n",
			branch,
			short(h),
		)
	} else {
		fmt.Printf(
			"Pushed %s (%s).\n",
			branch,
			short(h),
		)
	}

	return nil
}

func storeRemoteObjects(r *Repository, objs []objectPayload) error {
	for _, o := range objs {
		raw, err := base64.StdEncoding.DecodeString(o.Data)
		if err != nil {
			return err
		}
		if hashBytes(raw) != o.Hash {
			return fmt.Errorf("object hash mismatch for %s", o.Hash)
		}
		h, err := storeObject(r, raw)
		if err != nil {
			return err
		}
		if h != o.Hash {
			return errors.New("object storage hash mismatch")
		}
	}
	return nil
}

func downloadRemoteObject(server, path, token, hash string) ([]byte, error) {
	endpoint := strings.TrimRight(server, "/") + path + "/objects/" + url.PathEscape(hash)

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+token)

	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := strings.TrimSpace(string(raw))
		if message == "" {
			message = resp.Status
		}
		return nil, fmt.Errorf(
			"server returned %s while downloading object %s: %s",
			resp.Status,
			short(hash),
			message,
		)
	}

	if hashBytes(raw) != hash {
		return nil, fmt.Errorf("object hash mismatch for %s", hash)
	}

	return raw, nil
}

func localObjectExists(r *Repository, hash string) bool {
	if len(hash) != 64 {
		return false
	}

	_, err := os.Stat(r.meta("objects", hash[:2], hash[2:]))
	return err == nil
}

func downloadAndStoreRemoteObject(
	r *Repository,
	server string,
	path string,
	token string,
	hash string,
) error {
	if hash == "" {
		return nil
	}

	if localObjectExists(r, hash) {
		return nil
	}

	raw, err := downloadRemoteObject(server, path, token, hash)
	if err != nil {
		return err
	}

	storedHash, err := storeObject(r, raw)
	if err != nil {
		return err
	}

	if storedHash != hash {
		return fmt.Errorf("stored object hash mismatch for %s", hash)
	}

	if !localObjectExists(r, hash) {
		return fmt.Errorf("object %s was downloaded but not stored locally", short(hash))
	}

	return nil
}

func downloadRemoteRoots(
	r *Repository,
	server string,
	path string,
	token string,
	roots map[string]string,
) error {
	queue := []string{}
	rootNames := make([]string, 0, len(roots))

	for name, hash := range roots {
		if hash == "" {
			continue
		}
		rootNames = append(rootNames, name)
	}

	sort.Strings(rootNames)

	for _, name := range rootNames {
		queue = append(queue, roots[name])
	}

	if len(queue) == 0 {
		return nil
	}

	fmt.Printf(
		"Fetching history for %d remote ref(s)...\n",
		len(rootNames),
	)

	seenCommits := map[string]bool{}
	seenObjects := map[string]bool{}
	downloaded := 0

	ensureObject := func(hash string) error {
		if hash == "" || seenObjects[hash] {
			return nil
		}

		seenObjects[hash] = true

		if localObjectExists(r, hash) {
			return nil
		}

		if err := downloadAndStoreRemoteObject(
			r,
			server,
			path,
			token,
			hash,
		); err != nil {
			return err
		}

		downloaded++

		if downloaded%100 == 0 {
			fmt.Printf(
				"Downloaded %d new object(s)...\n",
				downloaded,
			)
		}

		return nil
	}

	for len(queue) > 0 {
		commitHash := queue[0]
		queue = queue[1:]

		if commitHash == "" || seenCommits[commitHash] {
			continue
		}

		if err := ensureObject(commitHash); err != nil {
			return fmt.Errorf(
				"failed to download commit %s: %w",
				short(commitHash),
				err,
			)
		}

		commit, err := readCommit(r, commitHash)
		if err != nil {
			return fmt.Errorf(
				"failed to read commit %s: %w",
				short(commitHash),
				err,
			)
		}

		seenCommits[commitHash] = true

		for _, blobHash := range commit.Tree {
			if err := ensureObject(blobHash); err != nil {
				return fmt.Errorf(
					"failed to download object %s: %w",
					short(blobHash),
					err,
				)
			}
		}

		for _, parent := range commit.Parents {
			if parent == "" || seenCommits[parent] {
				continue
			}

			queue = append(queue, parent)
		}
	}

	if downloaded == 0 {
		fmt.Println("All remote objects already exist locally.")
	} else {
		fmt.Printf(
			"Downloaded %d new object(s).\n",
			downloaded,
		)
	}

	return nil
}

func remoteRoots(info apiRepo) map[string]string {
	roots := map[string]string{}

	for branch, hash := range info.Refs {
		if hash == "" {
			continue
		}

		roots["branch:"+branch] = hash
	}

	for tag, hash := range info.Tags {
		if hash == "" {
			continue
		}

		roots["tag:"+tag] = hash
	}

	return roots
}

func validateRemoteTags(
	r *Repository,
	tags map[string]string,
) error {
	for name, remoteHash := range tags {
		localHash, err := readRef(
			r,
			"refs/tags/"+name,
		)
		if err != nil {
			return err
		}

		if localHash != "" &&
			remoteHash != "" &&
			localHash != remoteHash {
			return fmt.Errorf(
				"tag %s differs locally (%s) and remotely (%s); tags are immutable",
				name,
				short(localHash),
				short(remoteHash),
			)
		}
	}

	return nil
}

func syncRemoteTrackingBranches(
	r *Repository,
	refs map[string]string,
) error {
	existing, err := listRefs(
		r,
		"refs/remotes/origin",
	)
	if err != nil {
		return err
	}

	for _, branch := range existing {
		if _, ok := refs[branch]; ok {
			continue
		}

		if err := os.Remove(
			r.meta(
				"refs",
				"remotes",
				"origin",
				filepath.FromSlash(branch),
			),
		); err != nil && !os.IsNotExist(err) {
			return err
		}
	}

	for branch, hash := range refs {
		if err := writeRef(
			r,
			"refs/remotes/origin/"+branch,
			hash,
		); err != nil {
			return err
		}
	}

	return nil
}

func syncRemoteTags(
	r *Repository,
	tags map[string]string,
) error {
	if err := validateRemoteTags(r, tags); err != nil {
		return err
	}

	for name, hash := range tags {
		if hash == "" {
			continue
		}

		if err := writeRef(
			r,
			"refs/tags/"+name,
			hash,
		); err != nil {
			return err
		}
	}

	return nil
}

func createCloneLocalBranches(
	r *Repository,
	refs map[string]string,
) error {
	for branch, hash := range refs {
		if err := writeRef(
			r,
			"refs/heads/"+branch,
			hash,
		); err != nil {
			return err
		}
	}

	return nil
}

func cloneDefaultBranch(info apiRepo) string {
	branch := info.DefaultBranch

	if branch != "" {
		if _, ok := info.Refs[branch]; ok {
			return branch
		}
	}

	names := make([]string, 0, len(info.Refs))

	for name := range info.Refs {
		names = append(names, name)
	}

	sort.Strings(names)

	if len(names) > 0 {
		return names[0]
	}

	if branch != "" {
		return branch
	}

	return "main"
}

func cmdClone(args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New(
			"usage: gdr clone <owner/repo> [directory]",
		)
	}

	g, err := loadGlobalConfig()
	if err != nil {
		return err
	}

	if g.Server == "" || g.Token == "" {
		return errors.New("not logged in")
	}

	owner, repo, err := repoParts(args[0])
	if err != nil {
		return err
	}

	dir := repo

	if len(args) == 2 {
		dir = args[1]
	}

	if _, err := os.Stat(dir); err == nil {
		return errors.New("destination already exists")
	}

	basePath := "/api/repositories/" +
		url.PathEscape(owner) + "/" +
		url.PathEscape(repo)

	var info apiRepo

	fmt.Printf(
		"Reading remote refs for %s...\n",
		args[0],
	)

	if err := apiRequest(
		"GET",
		g.Server,
		basePath,
		g.Token,
		nil,
		&info,
	); err != nil {
		return err
	}

	if info.Refs == nil {
		info.Refs = map[string]string{}
	}

	if info.Tags == nil {
		info.Tags = map[string]string{}
	}

	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	old, err := os.Getwd()
	if err != nil {
		return err
	}

	if err := os.Chdir(dir); err != nil {
		return err
	}

	defer os.Chdir(old)

	if err := cmdInit(nil); err != nil {
		return err
	}

	r, err := discoverRepo()
	if err != nil {
		return err
	}

	cfg, err := loadRepoConfig(r)
	if err != nil {
		return err
	}

	cfg.Remotes["origin"] = RemoteConfig{
		Server:     g.Server,
		Repository: owner + "/" + repo,
	}

	if err := saveRepoConfig(r, cfg); err != nil {
		return err
	}

	if err := downloadRemoteRoots(
		r,
		g.Server,
		basePath,
		g.Token,
		remoteRoots(info),
	); err != nil {
		return err
	}

	if err := syncRemoteTrackingBranches(
		r,
		info.Refs,
	); err != nil {
		return err
	}

	if err := syncRemoteTags(
		r,
		info.Tags,
	); err != nil {
		return err
	}

	if err := createCloneLocalBranches(
		r,
		info.Refs,
	); err != nil {
		return err
	}

	branch := cloneDefaultBranch(info)
	head := info.Refs[branch]

	/*
	 * cmdInit creates an empty main branch. Remove it when the
	 * remote does not actually have main and another default branch
	 * is being checked out.
	 */
	if branch != "main" {
		if _, ok := info.Refs["main"]; !ok {
			_ = os.Remove(
				r.meta("refs", "heads", "main"),
			)
		}
	}

	if _, ok := info.Refs[branch]; !ok {
		if err := writeRef(
			r,
			"refs/heads/"+branch,
			"",
		); err != nil {
			return err
		}
	}

	if err := os.WriteFile(
		r.meta("HEAD"),
		[]byte("refs/heads/"+branch+"\n"),
		0644,
	); err != nil {
		return err
	}

	if head != "" {
		commit, err := readCommit(r, head)
		if err != nil {
			return err
		}

		if err := checkoutTree(
			r,
			map[string]string{},
			commit.Tree,
		); err != nil {
			return err
		}
	}

	fmt.Printf(
		"Fetched %d branch(es) and %d tag(s).\n",
		len(info.Refs),
		len(info.Tags),
	)

	if head == "" {
		fmt.Printf(
			"Cloned empty repository %s into %s\n",
			args[0],
			dir,
		)
		return nil
	}

	fmt.Printf(
		"Cloned %s into %s on %s (%s)\n",
		args[0],
		dir,
		branch,
		short(head),
	)

	return nil
}

func cmdPull(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}

	clean, err := isClean(r)
	if err != nil {
		return err
	}

	if !clean {
		return errors.New("working tree has changes")
	}

	remote, g, err := remoteFor(r)
	if err != nil {
		return err
	}

	current, err := currentBranch(r)
	if err != nil {
		return err
	}

	if current == "" {
		return errors.New(
			"HEAD is detached; switch to a branch before pulling",
		)
	}

	branch := current

	if len(args) > 0 {
		branch = args[0]
	}

	if branch != current {
		return fmt.Errorf(
			"cannot pull %s while %s is checked out; switch to %s first",
			branch,
			current,
			branch,
		)
	}

	owner, repo, err := repoParts(
		remote.Repository,
	)
	if err != nil {
		return err
	}

	basePath := "/api/repositories/" +
		url.PathEscape(owner) + "/" +
		url.PathEscape(repo)

	var info apiRepo

	fmt.Println("Reading all remote branches and tags...")

	if err := apiRequest(
		"GET",
		remote.Server,
		basePath,
		g.Token,
		nil,
		&info,
	); err != nil {
		return err
	}

	if info.Refs == nil {
		info.Refs = map[string]string{}
	}

	if info.Tags == nil {
		info.Tags = map[string]string{}
	}

	remoteHead, exists := info.Refs[branch]

	if !exists {
		return fmt.Errorf(
			"remote branch %s does not exist",
			branch,
		)
	}

	if err := validateRemoteTags(
		r,
		info.Tags,
	); err != nil {
		return err
	}

	if err := downloadRemoteRoots(
		r,
		remote.Server,
		basePath,
		g.Token,
		remoteRoots(info),
	); err != nil {
		return err
	}

	if err := syncRemoteTrackingBranches(
		r,
		info.Refs,
	); err != nil {
		return err
	}

	if err := syncRemoteTags(
		r,
		info.Tags,
	); err != nil {
		return err
	}

	fmt.Printf(
		"Synced %d remote branch(es) and %d tag(s).\n",
		len(info.Refs),
		len(info.Tags),
	)

	if remoteHead == "" {
		fmt.Println("Remote branch is empty.")
		return nil
	}

	local, err := readRef(
		r,
		"refs/heads/"+branch,
	)
	if err != nil {
		return err
	}

	oldTree, err := headTree(r)
	if err != nil {
		return err
	}

	if local == remoteHead {
		fmt.Println("Everything up to date.")
		return nil
	}

	if local == "" {
		if err := writeRef(
			r,
			"refs/heads/"+branch,
			remoteHead,
		); err != nil {
			return err
		}

		commit, err := readCommit(
			r,
			remoteHead,
		)
		if err != nil {
			return err
		}

		if err := checkoutTree(
			r,
			oldTree,
			commit.Tree,
		); err != nil {
			return err
		}

		fmt.Printf(
			"Updated %s to %s\n",
			branch,
			short(remoteHead),
		)

		return nil
	}

	ok, err := isAncestor(
		r,
		local,
		remoteHead,
	)
	if err != nil {
		return err
	}

	if ok {
		if err := writeRef(
			r,
			"refs/heads/"+branch,
			remoteHead,
		); err != nil {
			return err
		}

		commit, err := readCommit(
			r,
			remoteHead,
		)
		if err != nil {
			return err
		}

		if err := checkoutTree(
			r,
			oldTree,
			commit.Tree,
		); err != nil {
			return err
		}

		fmt.Printf(
			"Fast-forwarded %s to %s\n",
			branch,
			short(remoteHead),
		)

		return nil
	}

	/*
	 * The remote-tracking ref is already updated. Merge its commit
	 * into the checked-out local branch without changing any other
	 * local branch.
	 */
	temp := "__remote_pull__"

	if err := writeRef(
		r,
		"refs/heads/"+temp,
		remoteHead,
	); err != nil {
		return err
	}

	defer os.Remove(
		r.meta("refs", "heads", temp),
	)

	h, err := mergeInto(
		r,
		branch,
		temp,
		"Merge origin/"+branch,
	)
	if err != nil {
		if errors.Is(err, errMergeConflictStarted) {
			return nil
		}
		return err
	}

	commit, err := readCommit(r, h)
	if err != nil {
		return err
	}

	if err := checkoutTree(
		r,
		oldTree,
		commit.Tree,
	); err != nil {
		return err
	}

	fmt.Printf(
		"Merged origin/%s into %s\n",
		branch,
		branch,
	)

	return nil
}
