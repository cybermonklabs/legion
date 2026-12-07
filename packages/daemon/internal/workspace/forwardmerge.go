package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// CleanForwardMerge reads in Git whether head, the head pushed over oldHead, is a clean forward
// merge of main, the default branch at origin: a commit with exactly two parents, oldHead and a
// commit main holds, whose tree is the tree `git merge-tree --write-tree` of those two parents
// writes, with that command exiting 0. A merge with an edit inside it, a resolved conflict and a
// commit with one parent are not clean, and answer false with no error.
//
// It reads in a fresh bare repository under stateDir, on the daemon's own disk, which it removes
// when it is done, and reads no role's clone and no Git configuration but its command line's. It
// fetches main first, under a ref of its own, and then head, so the history the two share is
// sent once: the head's fetch negotiates from that ref. A read that fails answers false with its
// error, so a head Git could not read is never clean.
func CleanForwardMerge(ctx context.Context, run Runner, origin ReviewOrigin, stateDir, oldHead, head, main string) (bool, error) {
	if !fullCommitID(oldHead) || !fullCommitID(head) || origin.IsZero() {
		return false, errors.New("a forward-merge read needs two full commit ids and a way to origin")
	}
	dir, err := os.MkdirTemp(stateDir, "forward-merge-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	git := func(args ...string) (Result, error) {
		argv := append([]string{"git", "--git-dir=" + dir}, args...)
		result, err := runCommandTimeout(ctx, run, argv, reviewInspectEnv, dir, CloneTimeout)
		return result, answered(argv, result, err)
	}
	if result, err := git("init", "--bare", "--quiet"); err != nil || result.ExitCode != 0 {
		return false, fmt.Errorf("initialize the forward-merge repository: %v %s", err, result.Stderr)
	}
	ref := "refs/heads/" + main
	if result, err := git("check-ref-format", ref); err != nil || result.ExitCode != 0 {
		return false, fmt.Errorf("invalid default branch %q", main)
	}
	// main is fetched under a ref first: the head's fetch writes no ref (--no-write-fetch-head),
	// so a head fetched first would leave nothing for main's fetch to negotiate from.
	for _, what := range []string{ref + ":refs/heads/main", head} {
		if why := fetchFromOriginInto(ctx, run, origin, dir, dir, nil, what); why != "" {
			return false, errors.New(why)
		}
	}
	result, err := git("show", "--no-patch", "--format=%T %P", head)
	if err != nil || result.ExitCode != 0 {
		return false, fmt.Errorf("read the forward merge's parents: %v %s", err, result.Stderr)
	}
	parts := strings.Fields(result.Stdout)
	if len(parts) != 3 {
		return false, nil
	}
	if parts[2] == oldHead {
		parts[1], parts[2] = parts[2], parts[1]
	}
	if parts[1] != oldHead {
		return false, nil
	}
	// The head's fetch of the whole history brought both parents into this repository.
	for _, parent := range parts[1:] {
		if !fullCommitID(parent) {
			return false, errors.New("git answered a parent that is no full commit id")
		}
	}
	result, err = git("merge-base", "--is-ancestor", parts[2], "refs/heads/main")
	if err != nil || result.ExitCode > 1 {
		return false, fmt.Errorf("read whether main holds the merge's other parent: %v %s", err, result.Stderr)
	}
	if result.ExitCode != 0 {
		return false, nil
	}
	result, err = git("merge-tree", "--write-tree", oldHead, parts[2])
	if err != nil {
		return false, fmt.Errorf("compute the forward merge: %w", err)
	}
	if result.ExitCode != 0 {
		return false, nil
	}
	return strings.TrimSpace(result.Stdout) == parts[0], nil
}
