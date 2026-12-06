package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// CleanForwardMerge computes evidence in a fresh bare repository on daemon-owned disk.
// It reads no role's clone or Git configuration. A failed read is never clean.
func CleanForwardMerge(ctx context.Context, run Runner, origin ReviewOrigin, stateDir, oldHead, head, main string) (bool, error) {
	if !fullCommitID(oldHead) || !fullCommitID(head) || origin.IsZero() {
		return false, errors.New("a forward-merge read needs two full commit ids and an authenticated origin")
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
	// Keep main reachable before fetching the head: --no-write-fetch-head leaves
	// an unreferenced head unavailable to the next fetch's negotiation.
	for _, commit := range []string{ref + ":refs/heads/main", head} {
		if why := fetchFromOriginInto(ctx, run, origin, commit, dir, dir); why != "" {
			return false, errors.New(why)
		}
	}
	result, err := git("show", "--no-patch", "--format=%T %P", head)
	if err != nil || result.ExitCode != 0 {
		return false, fmt.Errorf("read forward-merge parents: %v %s", err, result.Stderr)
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
	// The full head fetch already brought both parents into this fresh repository.
	for _, parent := range parts[1:] {
		if !fullCommitID(parent) {
			return false, errors.New("git returned an invalid parent id")
		}
	}
	result, err = git("merge-base", "--is-ancestor", parts[2], "refs/heads/main")
	if err != nil || result.ExitCode > 1 {
		return false, fmt.Errorf("read the main parent's ancestry: %v %s", err, result.Stderr)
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
