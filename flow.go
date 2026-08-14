package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func flowBranchExists(r *Repository, name string) bool {
	_, err := os.Stat(r.meta("refs", "heads", filepath.FromSlash(name)))
	return err == nil
}

func flowTagExists(r *Repository, name string) bool {
	_, err := os.Stat(r.meta("refs", "tags", filepath.FromSlash(name)))
	return err == nil
}

func flowCreateBranch(r *Repository, name, hash string) error {
	if flowBranchExists(r, name) {
		return fmt.Errorf("branch %q already exists", name)
	}
	return writeRef(r, "refs/heads/"+name, hash)
}

func flowRequireInitialized(r *Repository) (RepoConfig, error) {
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return cfg, err
	}

	if !cfg.Flow.Enabled {
		return cfg, errors.New("GDR Flow is not initialized; run: gdr flow init")
	}

	if !flowBranchExists(r, cfg.Flow.Production) {
		return cfg, fmt.Errorf("production branch %q is missing; run: gdr flow init", cfg.Flow.Production)
	}

	if !flowBranchExists(r, cfg.Flow.Development) {
		return cfg, fmt.Errorf("development branch %q is missing; run: gdr flow init", cfg.Flow.Development)
	}

	return cfg, nil
}

func flowEnsureClean(r *Repository) error {
	clean, err := isClean(r)
	if err != nil {
		return err
	}
	if !clean {
		return errors.New("working tree has changes; commit or restore them before using GDR Flow")
	}
	return nil
}

func flowNormaliseBranchName(prefix, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("branch name cannot be empty")
	}

	branch := name
	if !strings.HasPrefix(branch, prefix) {
		branch = prefix + branch
	}

	if !validBranchName(branch) {
		return "", fmt.Errorf("invalid branch name %q", branch)
	}

	return branch, nil
}

func flowTagName(prefix, version string) string {
	version = strings.TrimSpace(version)
	if prefix == "" || strings.HasPrefix(version, prefix) {
		return version
	}
	return prefix + version
}

func flowInit(r *Repository) error {
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return err
	}

	cfg.Flow = defaultFlow()
	cfg.Flow.Enabled = true

	mainBranch := cfg.Flow.Production
	developBranch := cfg.Flow.Development

	mainExists := flowBranchExists(r, mainBranch)
	developExists := flowBranchExists(r, developBranch)

	var mainHash string
	var developHash string

	if mainExists {
		mainHash, err = readRef(r, "refs/heads/"+mainBranch)
		if err != nil {
			return err
		}
	}

	if developExists {
		developHash, err = readRef(r, "refs/heads/"+developBranch)
		if err != nil {
			return err
		}
	}

	createdMain := false
	createdDevelop := false

	switch {
	case mainExists && developExists:
		// Nothing to create.

	case mainExists && !developExists:
		if err := flowCreateBranch(r, developBranch, mainHash); err != nil {
			return err
		}
		createdDevelop = true

	case !mainExists && developExists:
		if err := flowCreateBranch(r, mainBranch, developHash); err != nil {
			return err
		}
		createdMain = true

	default:
		hash, err := headHash(r)
		if err != nil {
			return err
		}

		if err := flowCreateBranch(r, mainBranch, hash); err != nil {
			return err
		}
		createdMain = true

		if err := flowCreateBranch(r, developBranch, hash); err != nil {
			return err
		}
		createdDevelop = true
	}

	if err := saveRepoConfig(r, cfg); err != nil {
		return err
	}

	fmt.Println("GDR Flow initialized.")
	if createdMain {
		fmt.Printf("Created branch %s.\n", mainBranch)
	} else {
		fmt.Printf("%s exists.\n", mainBranch)
	}
	if createdDevelop {
		fmt.Printf("Created branch %s.\n", developBranch)
	} else {
		fmt.Printf("%s exists.\n", developBranch)
	}

	return nil
}

func flowStartBranch(r *Repository, kind, baseBranch, prefix, name string) error {
	if err := flowEnsureClean(r); err != nil {
		return err
	}

	branch, err := flowNormaliseBranchName(prefix, name)
	if err != nil {
		return err
	}

	if flowBranchExists(r, branch) {
		return fmt.Errorf("%s branch %q already exists", kind, branch)
	}

	baseHash, err := readRef(r, "refs/heads/"+baseBranch)
	if err != nil {
		return err
	}
	if baseHash == "" {
		return fmt.Errorf("base branch %q has no commits; create the first commit before starting a %s", baseBranch, kind)
	}

	if err := flowCreateBranch(r, branch, baseHash); err != nil {
		return err
	}

	if err := checkoutBranch(r, branch); err != nil {
		_ = deleteBranchRef(r, branch)
		return err
	}

	fmt.Printf("Started %s %s from %s.\n", kind, branch, baseBranch)
	return nil
}

func flowMergeIntoBranch(r *Repository, targetBranch, sourceBranch string) (string, error) {
	current, err := currentBranch(r)
	if err != nil {
		return "", err
	}

	if current != targetBranch {
		if err := checkoutBranch(r, targetBranch); err != nil {
			return "", err
		}
	}

	if err := cmdMerge([]string{sourceBranch}); err != nil {
		return "", err
	}

	return headHash(r)
}

func flowDeleteRemoteBranchIfPresent(r *Repository, branch string) {
	cfg, err := loadRepoConfig(r)
	if err != nil {
		fmt.Printf("Warning: could not check remote branch %s: %v\n", branch, err)
		return
	}

	remote, ok := cfg.Remotes["origin"]
	if !ok || strings.TrimSpace(remote.Repository) == "" {
		return
	}

	g, err := loadGlobalConfig()
	if err != nil {
		fmt.Printf("Warning: could not check remote branch %s: %v\n", branch, err)
		return
	}

	if remote.Server == "" {
		remote.Server = g.Server
	}

	if remote.Server == "" || g.Token == "" {
		return
	}

	owner, repo, err := repoParts(remote.Repository)
	if err != nil {
		fmt.Printf("Warning: could not check remote branch %s: %v\n", branch, err)
		return
	}

	path := "/api/repositories/" +
		url.PathEscape(owner) + "/" +
		url.PathEscape(repo)

	var info apiRepo
	if err := apiRequest(
		"GET",
		remote.Server,
		path,
		g.Token,
		nil,
		&info,
	); err != nil {
		fmt.Printf("Warning: could not check remote branch %s: %v\n", branch, err)
		return
	}

	if info.Refs == nil || info.Refs[branch] == "" {
		return
	}

	if err := cmdDeleteRemoteBranch(branch); err != nil {
		fmt.Printf("Warning: could not delete remote branch %s: %v\n", branch, err)
	}
}

func flowFeatureStart(r *Repository, cfg RepoConfig, name string) error {
	return flowStartBranch(r, "feature", cfg.Flow.Development, cfg.Flow.FeaturePrefix, name)
}

func flowFeatureFinish(r *Repository, cfg RepoConfig, name string) error {
	if err := flowEnsureClean(r); err != nil {
		return err
	}

	branch, err := flowNormaliseBranchName(cfg.Flow.FeaturePrefix, name)
	if err != nil {
		return err
	}
	if !flowBranchExists(r, branch) {
		return fmt.Errorf("feature branch %q does not exist", branch)
	}

	if _, err := flowMergeIntoBranch(r, cfg.Flow.Development, branch); err != nil {
		return err
	}

	flowDeleteRemoteBranchIfPresent(r, branch)

	if err := deleteBranchRef(r, branch); err != nil {
		return err
	}

	fmt.Printf("Finished feature %s and merged it into %s.\n", branch, cfg.Flow.Development)
	return nil
}

func flowReleaseStart(r *Repository, cfg RepoConfig, version string) error {
	return flowStartBranch(r, "release", cfg.Flow.Development, cfg.Flow.ReleasePrefix, version)
}

func flowReleaseFinish(r *Repository, cfg RepoConfig, version string) error {
	if err := flowEnsureClean(r); err != nil {
		return err
	}

	branch, err := flowNormaliseBranchName(cfg.Flow.ReleasePrefix, version)
	if err != nil {
		return err
	}
	if !flowBranchExists(r, branch) {
		return fmt.Errorf("release branch %q does not exist", branch)
	}

	tag := flowTagName(cfg.Flow.TagPrefix, version)
	if tag == "" {
		return errors.New("release tag cannot be empty")
	}
	if !validBranchName(tag) {
		return fmt.Errorf("invalid release tag %q", tag)
	}
	if flowTagExists(r, tag) {
		return fmt.Errorf("tag %q already exists", tag)
	}

	mainHash, err := flowMergeIntoBranch(r, cfg.Flow.Production, branch)
	if err != nil {
		return err
	}

	if _, err := flowMergeIntoBranch(r, cfg.Flow.Development, branch); err != nil {
		return err
	}

	if err := writeRef(r, "refs/tags/"+tag, mainHash); err != nil {
		return err
	}

	if err := cmdPushTags(); err != nil {
		fmt.Printf(
			"Warning: release tag %s was created locally but could not be pushed: %v\n",
			tag,
			err,
		)
		fmt.Println("Run 'gdr push --tags' to retry the tag push.")
	}

	flowDeleteRemoteBranchIfPresent(r, branch)

	if err := deleteBranchRef(r, branch); err != nil {
		return err
	}

	fmt.Printf("Finished release %s.\n", branch)
	fmt.Printf("Merged into %s and %s.\n", cfg.Flow.Production, cfg.Flow.Development)
	fmt.Printf("Created tag %s.\n", tag)
	return nil
}

func flowHotfixStart(r *Repository, cfg RepoConfig, name string) error {
	return flowStartBranch(r, "hotfix", cfg.Flow.Production, cfg.Flow.HotfixPrefix, name)
}

func flowHotfixFinish(r *Repository, cfg RepoConfig, name string) error {
	if err := flowEnsureClean(r); err != nil {
		return err
	}

	branch, err := flowNormaliseBranchName(cfg.Flow.HotfixPrefix, name)
	if err != nil {
		return err
	}
	if !flowBranchExists(r, branch) {
		return fmt.Errorf("hotfix branch %q does not exist", branch)
	}

	if _, err := flowMergeIntoBranch(r, cfg.Flow.Production, branch); err != nil {
		return err
	}

	if _, err := flowMergeIntoBranch(r, cfg.Flow.Development, branch); err != nil {
		return err
	}

	flowDeleteRemoteBranchIfPresent(r, branch)

	if err := deleteBranchRef(r, branch); err != nil {
		return err
	}

	fmt.Printf("Finished hotfix %s and merged it into %s and %s.\n", branch, cfg.Flow.Production, cfg.Flow.Development)
	return nil
}

func flowPrintBranchState(r *Repository, label, branch string) error {
	if !flowBranchExists(r, branch) {
		fmt.Printf("%s: %s (missing)\n", label, branch)
		return nil
	}

	hash, err := readRef(r, "refs/heads/"+branch)
	if err != nil {
		return err
	}
	if hash == "" {
		fmt.Printf("%s: %s (no commits)\n", label, branch)
		return nil
	}

	fmt.Printf("%s: %s (%s)\n", label, branch, short(hash))
	return nil
}

func flowStatus(r *Repository) error {
	cfg, err := loadRepoConfig(r)
	if err != nil {
		return err
	}

	fmt.Printf("Flow enabled: %t\n", cfg.Flow.Enabled)

	current, err := currentBranch(r)
	if err == nil && current != "" {
		fmt.Printf("Current branch: %s\n", current)
	}

	if err := flowPrintBranchState(r, "Production", cfg.Flow.Production); err != nil {
		return err
	}
	if err := flowPrintBranchState(r, "Development", cfg.Flow.Development); err != nil {
		return err
	}

	branches, err := listRefs(r, "refs/heads")
	if err != nil {
		return err
	}

	var active []string
	for _, branch := range branches {
		if strings.HasPrefix(branch, cfg.Flow.FeaturePrefix) ||
			strings.HasPrefix(branch, cfg.Flow.ReleasePrefix) ||
			strings.HasPrefix(branch, cfg.Flow.HotfixPrefix) {
			active = append(active, branch)
		}
	}

	sort.Strings(active)
	if len(active) == 0 {
		fmt.Println("Active flow branches: none")
		return nil
	}

	fmt.Println("Active flow branches:")
	for _, branch := range active {
		fmt.Println("  " + branch)
	}
	return nil
}

func flowUsage() error {
	return errors.New(
		"usage:\n" +
			"  gdr flow init\n" +
			"  gdr flow status\n" +
			"  gdr flow feature start <name>\n" +
			"  gdr flow feature finish <name>\n" +
			"  gdr flow release start <version>\n" +
			"  gdr flow release finish <version>\n" +
			"  gdr flow hotfix start <name>\n" +
			"  gdr flow hotfix finish <name>",
	)
}

func cmdFlow(args []string) error {
	r, err := discoverRepo()
	if err != nil {
		return err
	}

	if len(args) == 1 {
		switch args[0] {
		case "init":
			return flowInit(r)
		case "status":
			return flowStatus(r)
		default:
			return flowUsage()
		}
	}

	if len(args) != 3 {
		return flowUsage()
	}

	cfg, err := flowRequireInitialized(r)
	if err != nil {
		return err
	}

	group := args[0]
	action := args[1]
	name := args[2]

	switch group {
	case "feature":
		switch action {
		case "start":
			return flowFeatureStart(r, cfg, name)
		case "finish":
			return flowFeatureFinish(r, cfg, name)
		}

	case "release":
		switch action {
		case "start":
			return flowReleaseStart(r, cfg, name)
		case "finish":
			return flowReleaseFinish(r, cfg, name)
		}

	case "hotfix":
		switch action {
		case "start":
			return flowHotfixStart(r, cfg, name)
		case "finish":
			return flowHotfixFinish(r, cfg, name)
		}
	}

	return flowUsage()
}
