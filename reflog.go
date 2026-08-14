package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type reflogEntry struct {
	Timestamp int64
	OldHash   string
	NewHash   string
}

func reflogPath(r *Repository, ref string) (string, error) {
	if !strings.HasPrefix(ref, "refs/heads/") || strings.Contains(ref, "..") {
		return "", errors.New("reflog supports local branches only")
	}
	return r.meta("logs", filepath.FromSlash(ref)), nil
}

func appendRefLog(r *Repository, ref, oldHash, newHash string) error {
	if oldHash == newHash {
		return nil
	}

	path, err := reflogPath(r, ref)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	if oldHash == "" {
		oldHash = strings.Repeat("0", 64)
	}
	if newHash == "" {
		newHash = strings.Repeat("0", 64)
	}

	_, err = fmt.Fprintf(f, "%d\t%s\t%s\n", time.Now().Unix(), oldHash, newHash)
	return err
}

func readReflog(r *Repository, ref string) ([]reflogEntry, error) {
	path, err := reflogPath(r, ref)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	entries := make([]reflogEntry, 0)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		parts := strings.Split(line, "\t")
		if len(parts) != 3 {
			continue
		}

		ts, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			continue
		}

		entries = append(entries, reflogEntry{
			Timestamp: ts,
			OldHash:   parts[1],
			NewHash:   parts[2],
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return entries, nil
}

func reflogHashDisplay(hash string) string {
	if hash == "" || hash == strings.Repeat("0", 64) {
		return "(none)"
	}
	return short(hash)
}

func reflogChangeKind(r *Repository, oldHash, newHash string) string {
	zero := strings.Repeat("0", 64)
	if oldHash == "" || oldHash == zero {
		return "created"
	}
	if newHash == "" || newHash == zero {
		return "deleted"
	}

	if ok, err := isAncestor(r, oldHash, newHash); err == nil && ok {
		return "advanced"
	}
	if ok, err := isAncestor(r, newHash, oldHash); err == nil && ok {
		return "rewound"
	}
	return "rewritten"
}

func cmdReflog(args []string) error {
	if len(args) > 1 {
		return errors.New("usage: gdr reflog [branch]")
	}

	r, err := discoverRepo()
	if err != nil {
		return err
	}

	branch := ""
	if len(args) == 1 {
		branch = strings.TrimSpace(args[0])
		if branch == "" || !validBranchName(branch) {
			return errors.New("invalid branch name")
		}
	} else {
		branch, err = currentBranch(r)
		if err != nil {
			return err
		}
		if branch == "" {
			return errors.New("HEAD is detached; specify a branch: gdr reflog <branch>")
		}
	}

	ref := "refs/heads/" + branch
	entries, err := readReflog(r, ref)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		fmt.Printf("No reflog entries for %s yet.\n", branch)
		return nil
	}

	fmt.Printf("Reflog for %s:\n", branch)
	index := 0
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		kind := reflogChangeKind(r, e.OldHash, e.NewHash)
		when := time.Unix(e.Timestamp, 0).Format("02 Jan 2006 15:04:05")

		fmt.Printf(
			"%s@{%d}  %s -> %s  %-9s  %s\n",
			branch,
			index,
			reflogHashDisplay(e.OldHash),
			reflogHashDisplay(e.NewHash),
			kind,
			when,
		)
		index++
	}

	fmt.Println("Recover an earlier branch position with: gdr reset --hard <hash>")
	return nil
}
