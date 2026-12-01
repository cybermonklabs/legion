package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

const ReviewBaseEnv = "LEGION_REVIEW_BASE"
const ReviewGitExecEnv = "LEGION_REVIEW_GIT"

// PrepareReviewObjects fills missing launch commits in the existing object store. Every Git
// command it starts, the fetch's among them, runs through run. The fetch owns all of its other Git
// metadata and never updates a shared ref.
func PrepareReviewObjects(ctx context.Context, run Runner, git, dir, base, head string, origin ReviewOrigin) error {
	store, err := openReviewObjectStore(ctx, run, git, dir, reviewStagingRoot)
	if err != nil {
		return err
	}
	defer store.close()
	return store.prepare(ctx, base, head, origin)
}

// PreparePodReviewObjects uses the pod's existing GitHub helper for the repository in the
// workspace layout, never a URL from the workspace config. Every Git command it starts runs through
// run, and its Git metadata is made under tempDir (newReviewStaging).
func PreparePodReviewObjects(ctx context.Context, run Runner, git, dir, base, head, tempDir string) error {
	store, err := openReviewObjectStore(ctx, run, git, dir, tempDir)
	if err != nil {
		return err
	}
	defer store.close()
	return store.prepare(ctx, base, head, OriginWithHelper(GitHubURL(store.repo)))
}

func (store *reviewObjectStore) prepare(ctx context.Context, base, head string, origin ReviewOrigin) error {
	if !reviewround.IsHead(base) || !reviewround.IsHead(head) {
		return fmt.Errorf("review needs full base and head commit IDs, got %q and %q", base, head)
	}

	ids := [2]string{base, head}
	tips := ids[:]
	if base == head {
		tips = tips[:1]
	}
	var missing [2]string
	var have string
	n := 0
	for _, id := range tips {
		result, err := store.gitRun(ctx, store.objects, "", "cat-file", "-e", id)
		if err != nil {
			return err
		}
		if result.ExitCode != 0 {
			missing[n] = id
			n++
		} else {
			have = id
		}
	}
	if n != 0 {
		targets := missing[:n]
		refetch := false
		havePinned := have != ""
		if !havePinned {
			have = reviewNegotiationTip(filepath.Dir(store.objects))
		}
		// A complete local endpoint can reduce the transfer. Negotiation
		// does not establish evidence for the review.
		if have != "" {
			result, err := store.gitRun(ctx, store.objects, "", "rev-list", "--quiet", "--objects", have, "--")
			if err != nil {
				return err
			}
			if result.ExitCode != 0 {
				have = ""
				if havePinned {
					targets, refetch = tips, true
				}
			}
		}
		if err := store.fetchCommits(ctx, origin, targets, have, refetch); err != nil {
			return err
		}
	}
	_, err := store.mergeBase(ctx, base, head)
	if n == 0 && errors.Is(err, errIncompleteReviewWalk) && ctx.Err() == nil {
		if err := store.fetchCommits(ctx, origin, tips, "", true); err != nil {
			return err
		}
		_, err = store.mergeBase(ctx, base, head)
	}
	return err
}

func (store *reviewObjectStore) fetchCommits(ctx context.Context, origin ReviewOrigin, ids []string, have string, refetch bool) error {
	if origin.IsZero() {
		return fmt.Errorf("review commits %s are missing and no fetch is configured", strings.Join(ids, ", "))
	}
	protocol := "https"
	if filepath.IsAbs(origin.URL) {
		protocol = "file"
	} else if !strings.HasPrefix(origin.URL, "https://") {
		return fmt.Errorf("review origin is not HTTPS or a local repository")
	}
	cred, err := origin.credential()
	if err != nil {
		return fmt.Errorf("prepare the read credential for the pinned review commits: %w", err)
	}
	defer func() { _ = cred.remove() }()

	args := make([]string, 0, len(isolatedGit)+12+len(ids))
	args = append(args, isolatedGit...)
	args = append(args, "--git-dir="+store.metadata, "-c", "core.hooksPath="+os.DevNull, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-gc", "--recurse-submodules=no")
	if refetch {
		// These tips exist but their ancestry does not. Do not offer them
		// as complete history to the remote.
		args = append(args, "--refetch")
	} else if have != "" {
		args = append(args, "--negotiation-tip="+have)
	}
	args = append(args, "--", origin.URL)
	args = append(args, ids...)
	env := []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG=" + os.DevNull,
		"GIT_DIR=" + store.metadata, "GIT_COMMON_DIR=" + store.metadata,
		"GIT_OBJECT_DIRECTORY=" + store.objects, "GIT_NO_REPLACE_OBJECTS=1",
		"GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=" + protocol,
	}
	result, err := runCommandTimeout(ctx, store.run, args, append(env, cred.env...), store.metadata, CloneTimeout)
	result.Stderr = cred.scrub(result.Stderr)
	if _, err := checkedResult(args, result, err); err != nil {
		return fmt.Errorf("fetch pinned review commits: %s", cred.scrub(err.Error()))
	}
	return nil
}
