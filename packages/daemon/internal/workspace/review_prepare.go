package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The reviewer's launch variables: the recorded pull request head, its base tip, and the compiled
// Git that prepared them, which the optional `legion review-read` helper also uses.
const (
	ReviewHeadEnv    = "LEGION_REVIEW_HEAD"
	ReviewBaseEnv    = "LEGION_REVIEW_BASE"
	ReviewGitExecEnv = "LEGION_REVIEW_GIT"
)

// reviewFetchRefs names checked snapshots in the read's own Git directory.
const reviewFetchRefs = "refs/legion/fetch/"

var errIncompleteReviewSnapshot = errors.New("incomplete review snapshot")

// ReviewOrigin holds the forge URL and the read credential used to fill missing review objects.
type ReviewOrigin struct {
	URL        string
	credential func() (remote, error)
}

func (o ReviewOrigin) IsZero() bool { return o.credential == nil }

// Trusting is o with origin's CA pair (GitOrigin.CAPair) added to the environment of each
// credential o makes, so its fetch trusts the bundle for origin's base alone: o itself where origin
// names no bundle, and the zero ReviewOrigin, which fetches nothing, stays zero.
func (o ReviewOrigin) Trusting(origin GitOrigin) ReviewOrigin {
	if _, ok := origin.CAPair(); !ok || o.IsZero() {
		return o
	}
	credential := o.credential
	return ReviewOrigin{URL: o.URL, credential: func() (remote, error) {
		made, err := credential()
		if err != nil {
			return remote{}, err
		}
		made.env = origin.trust(made.env)
		return made, nil
	}}
}

// OriginWithToken obtains a read lease only when a fetch needs it.
func OriginWithToken(url string, token func() (string, error), credentialDir string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		value, err := token()
		if err != nil {
			return remote{}, err
		}
		return newProvisioningCredential(credentialDir, value)
	}}
}

// OriginWithHelper uses the role's GitHub credential without reading workspace configuration.
func OriginWithHelper(url string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		return remote{env: []string{
			"GIT_ASKPASS=",
			"GIT_TERMINAL_PROMPT=0",
			"GIT_CONFIG_COUNT=4",
			"GIT_CONFIG_KEY_0=credential.helper",
			"GIT_CONFIG_VALUE_0=",
			"GIT_CONFIG_KEY_1=credential.https://github.com.helper",
			"GIT_CONFIG_VALUE_1=" + GitHubCredentialHelper,
			"GIT_CONFIG_KEY_2=credential.useHttpPath",
			"GIT_CONFIG_VALUE_2=true",
			"GIT_CONFIG_KEY_3=credential.interactive",
			"GIT_CONFIG_VALUE_3=false",
		}}, nil
	}}
}

// PrepareReviewObjects fills missing launch commits in the existing object store, in head's object
// format (reviewFormat). Every Git command it starts, the fetch's among them, runs through run. The
// fetch owns all of its other Git metadata and never updates a shared ref.
func PrepareReviewObjects(ctx context.Context, run Runner, dir, base, head string, origin ReviewOrigin) error {
	format, err := reviewFormat(base, head)
	if err != nil {
		return err
	}
	store, err := openReviewObjectStore(ctx, run, dir, format)
	if err != nil {
		return err
	}
	defer store.close()
	return store.prepare(ctx, base, head, origin)
}

// PreparePodReviewObjects uses the pod's existing GitHub helper for the repository in the
// workspace layout, never a URL from the workspace config, in head's object format (reviewFormat).
// Every Git command it starts runs through run. gitBase is the git base URL the daemon tells the
// reviewer (GitBaseURLVariable), "" for GitHub: under a base the fetch reaches the repository there
// (GitOrigin.URL) and trusts the copy of the origin's CA bundle the shared clone keeps
// (keptOriginCA), where it keeps one. A base ParseGitBaseURL refuses is refused, naming the
// variable.
func PreparePodReviewObjects(ctx context.Context, run Runner, dir, base, head, gitBase string) error {
	var origin GitOrigin
	if gitBase != "" {
		var err error
		if origin.Base, err = ParseGitBaseURL(gitBase); err != nil {
			return fmt.Errorf("%s %w", GitBaseURLVariable, err)
		}
		workspace, err := layoutWorkspace(dir)
		if err != nil {
			return err
		}
		origin.CAFile, _ = keptOriginCA(workspace.Clone)
	}
	format, err := reviewFormat(base, head)
	if err != nil {
		return err
	}
	store, err := openReviewObjectStore(ctx, run, dir, format)
	if err != nil {
		return err
	}
	defer store.close()
	return store.prepare(ctx, base, head, OriginWithHelper(origin.URL(store.repo)).Trusting(origin))
}

// prepare fills the shared object store with base and head, which reviewFormat has read as full
// IDs, where it lacks either or their ancestry.
func (store *reviewObjectStore) prepare(ctx context.Context, base, head string, origin ReviewOrigin) error {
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
	refetched := false
	if n != 0 {
		targets := missing[:n]
		refetch := false
		// A writable clone's refs alone do not prove its snapshots are still present.
		tip, err := store.markFetchBase(ctx, "tip", reviewNegotiationTip(filepath.Dir(store.objects)))
		if err != nil {
			return err
		}
		if have == "" {
			have = tip
		} else if have != tip {
			checked, err := store.markFetchBase(ctx, "have", have)
			if err != nil {
				return err
			}
			if checked == "" {
				have, targets, refetch = "", tips, true
			}
		}
		refetched = refetch
		if err := store.fetchCommits(ctx, origin, targets, have, refetch); err != nil {
			// A negotiated fetch can fail if a snapshot's ancestor is missing. Do not retry
			// credential failures, commands without an exit status, or timeouts.
			var rejected *reviewNegotiatedFetchError
			if !errors.As(err, &rejected) || ctx.Err() != nil {
				return err
			}
			// Git keeps a pack refused by its connectivity check. Retry only if the
			// requested commits arrived, not for an unrelated failure that brought nothing.
			for _, id := range targets {
				result, checkErr := store.gitRun(ctx, store.objects, "", "cat-file", "-e", id)
				if checkErr != nil || result.ExitCode != 0 {
					return err
				}
			}
			if err := store.fetchCommits(ctx, origin, tips, "", true); err != nil {
				return err
			}
			refetched = true
		}
	}
	err := store.verifyReviewSnapshots(ctx, base, head)
	if !refetched && (errors.Is(err, errIncompleteReviewWalk) || errors.Is(err, errIncompleteReviewSnapshot)) && ctx.Err() == nil {
		if n == 0 {
			if _, err := store.markFetchBase(ctx, "tip", reviewNegotiationTip(filepath.Dir(store.objects))); err != nil {
				return err
			}
		}
		if err := store.fetchCommits(ctx, origin, tips, "", true); err != nil {
			return err
		}
		err = store.verifyReviewSnapshots(ctx, base, head)
	}
	return err
}

// verifyReviewSnapshots checks the recorded snapshots, their ancestry, and the merge-base snapshot
// needed for a review diff.
func (store *reviewObjectStore) verifyReviewSnapshots(ctx context.Context, base, head string) error {
	started := time.Now()
	mergeBase, err := store.mergeBase(ctx, base, head)
	fmt.Fprintf(os.Stderr, "review preparation: merge-base took %s\n", time.Since(started))
	if err != nil {
		return err
	}
	result, err := store.gitRun(ctx, store.objects, "", "rev-list", "--quiet", "--objects", "--no-walk", base, head, mergeBase, "--")
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return fmt.Errorf("%w: %s", errIncompleteReviewSnapshot, strings.TrimSpace(result.Stderr))
	}
	return nil
}

// markFetchBase checks a snapshot without walking its history before using it as a fetch boundary.
// It returns an empty ID if the commit or an object in its tree is missing.
func (store *reviewObjectStore) markFetchBase(ctx context.Context, name, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	result, err := store.gitRun(ctx, store.objects, "", "rev-list", "--quiet", "--objects", "--no-walk", id, "--")
	if err != nil || result.ExitCode != 0 {
		return "", err
	}
	result, err = store.gitRun(ctx, store.objects, "", "update-ref", reviewFetchRefs+name, id)
	if err != nil || result.ExitCode != 0 {
		return "", err
	}
	return id, nil
}

// reviewNegotiatedFetchError is a negotiated Git fetch that exited unsuccessfully, rather than
// a credential failure or a command that timed out or could not return an exit status.
type reviewNegotiatedFetchError struct{ err error }

func (e *reviewNegotiatedFetchError) Error() string { return e.err.Error() }
func (e *reviewNegotiatedFetchError) Unwrap() error { return e.err }

// fetchCommits fetches ids from origin into the shared object store, through the reader's own Git
// command line and environment (reviewGit, env) and the read credential's variables, reaching
// origin by its URL's protocol alone. GIT_CONFIG is no part of that environment: Git reads it in
// `git config` alone.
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

	args := make([]string, 0, len(reviewGit)+12+len(ids))
	args = append(args, reviewGit...)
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
	env := slices.Concat(store.env(store.objects), []string{"GIT_ALLOW_PROTOCOL=" + protocol}, cred.env)
	result, runErr := runCommandTimeout(ctx, store.run, args, env, store.metadata, CloneTimeout)
	result.Stderr = cred.scrub(result.Stderr)
	if _, err := checkedResult(args, result, runErr); err != nil {
		fetchErr := fmt.Errorf("fetch pinned review commits: %s", cred.scrub(err.Error()))
		if have != "" && !refetch && runErr == nil && !result.TimedOut && result.ExitCode != 0 {
			return &reviewNegotiatedFetchError{fetchErr}
		}
		return fetchErr
	}
	return nil
}
