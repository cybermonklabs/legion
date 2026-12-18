package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// The reviewer's launch variables: the recorded pull request head, its base tip, the repository of
// that pull request, which a pod's role-init fetches the two from, and the compiled Git that
// prepared them, which the optional `legion review-read` helper also uses.
const (
	ReviewHeadEnv       = "LEGION_REVIEW_HEAD"
	ReviewBaseEnv       = "LEGION_REVIEW_BASE"
	ReviewRepositoryEnv = "LEGION_REVIEW_REPOSITORY"
	ReviewGitExecEnv    = "LEGION_REVIEW_GIT"
)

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

// PrepareReviewObjects fills missing launch commits in the existing object store. Every Git
// command it starts, the fetch's among them, runs through run. The fetch owns all of its other Git
// metadata and never updates a shared ref.
func PrepareReviewObjects(ctx context.Context, run Runner, dir, base, head string, origin ReviewOrigin) error {
	store, err := openReviewObjectStore(ctx, run, dir)
	if err != nil {
		return err
	}
	defer store.close()
	return store.prepare(ctx, base, head, origin)
}

// PreparePodReviewObjects uses the pod's existing GitHub helper for reviewed, the repository of the
// pull request under review, never a URL from the workspace config: an issue's pull request can
// be of another repository than its shared clone's, and only its own repository holds its commits.
// A zero reviewed is a daemon that names no repository (a release before ReviewRepositoryEnv, which
// a rollback runs), and the fetch reaches the shared clone's repository as that release did.
// Every Git command it starts runs through run. gitBase is the
// git base URL the daemon tells the reviewer (GitBaseURLVariable), "" for GitHub: under a base the
// fetch reaches reviewed there (GitOrigin.URL) and trusts the copy of the origin's CA bundle the
// shared clone keeps (keptOriginCA), where it keeps one. A base ParseGitBaseURL refuses is
// refused, naming the variable.
func PreparePodReviewObjects(ctx context.Context, run Runner, dir string, reviewed ghrepo.Repository, base, head, gitBase string) error {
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
	store, err := openReviewObjectStore(ctx, run, dir)
	if err != nil {
		return err
	}
	defer store.close()
	if reviewed.IsZero() {
		reviewed = store.repo
	}
	return store.prepare(ctx, base, head, OriginWithHelper(origin.URL(reviewed)).Trusting(origin))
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
	result, err := runCommandTimeout(ctx, store.run, args, env, store.metadata, CloneTimeout)
	result.Stderr = cred.scrub(result.Stderr)
	if _, err := checkedResult(args, result, err); err != nil {
		return fmt.Errorf("fetch pinned review commits: %s", cred.scrub(err.Error()))
	}
	return nil
}
