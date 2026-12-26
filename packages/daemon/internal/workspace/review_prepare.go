package workspace

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ReviewHeadEnv    = "LEGION_REVIEW_HEAD"
	ReviewBaseEnv    = "LEGION_REVIEW_BASE"
	ReviewGitExecEnv = "LEGION_REVIEW_GIT"
)

var errIncompleteReviewSnapshot = errors.New("incomplete review snapshot")

type MissingReviewHead struct {
	Head string
	Err  error
}

func (e *MissingReviewHead) Error() string {
	return fmt.Sprintf("the requested checkout revision %s is unavailable: %v", e.Head, e.Err)
}

func (e *MissingReviewHead) Unwrap() error { return e.Err }

func (e *MissingReviewHead) CheckoutMismatchRevision() string { return e.Head }

type ReviewOrigin struct {
	URL        string
	credential func() (remote, error)
}

func (o ReviewOrigin) IsZero() bool { return o.credential == nil }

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

func OriginWithToken(url string, token func() (string, error), credentialDir string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		value, err := token()
		if err != nil {
			return remote{}, err
		}
		return newProvisioningCredential(credentialDir, value)
	}}
}

func OriginWithHelper(url string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		return remote{env: appendGitConfig([]string{
			"GIT_ASKPASS=",
			"GIT_TERMINAL_PROMPT=0",
		}, 0, [][2]string{
			{"credential.helper", ""},
			{"credential.https://github.com.helper", ""},
			{"credential.https://github.com.helper", GitHubCredentialHelper},
			{"credential.useHttpPath", "true"},
			{"credential.interactive", "false"},
		})}, nil
	}}
}

func PrepareReviewObjects(ctx context.Context, run Runner, dir, base, head string, origin ReviewOrigin) error {
	format, ok := reviewFormatOf(head)
	if !ok || base != "" && !format.valid(base) {
		return fmt.Errorf("review needs full base and head commit IDs of one object format, got %q and %q", base, head)
	}
	store, err := openReviewObjectStore(ctx, run, dir, format)
	if err != nil {
		return err
	}
	defer store.close()
	return store.prepare(ctx, base, head, origin)
}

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
	located, err := layoutWorkspace(dir)
	if err != nil {
		return err
	}
	return PrepareReviewObjects(ctx, run, dir, base, head, OriginWithHelper(origin.URL(located.Repo)).Trusting(origin))
}

func (store *reviewObjectStore) prepare(ctx context.Context, base, head string, origin ReviewOrigin) error {
	if !store.format.valid(head) || base != "" && !store.format.valid(base) {
		return fmt.Errorf("review needs full base and head commit IDs, got %q and %q", base, head)
	}

	ids := [2]string{base, head}
	tips := ids[:]
	if base == "" || base == head {
		tips = ids[1:]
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
	ctx, cancel := context.WithTimeout(ctx, CloneTimeout)
	defer cancel()
	if n != 0 {
		tip, err := store.reviewFetchTip(ctx, have)
		if err != nil {
			return err
		}
		if err := store.fetchAbsentCommits(ctx, origin, missing[:n], tip, 1); err != nil {
			if slices.Contains(missing[:n], head) && isMissingReviewHead(origin, head, err) {
				return &MissingReviewHead{Head: head, Err: fmt.Errorf("prepare review from %s to %s: %w", base, head, err)}
			}
			return fmt.Errorf("prepare review from %s to %s: %w", base, head, err)
		}
	}
	if base == "" {
		args := []string{"cat-file", "-e", head + "^{commit}"}
		result, err := store.gitRun(ctx, store.objects, "", args...)
		if err != nil || result.ExitCode == 0 {
			return err
		}
		_, err = checkedResult(args, result, nil)
		if result.ExitCode == 1 || strings.Contains(result.Stderr, "Not a valid object name "+head) {
			return &MissingReviewHead{Head: head, Err: err}
		}
		return err
	}

	var repaired map[string]bool
	var repairTip string
	checkedRepairTip := false
	repairDepth := 16
	for {
		err := store.verifyReviewSnapshots(ctx, base, head)
		var incomplete *reviewIncompleteObjects
		if !errors.As(err, &incomplete) || ctx.Err() != nil {
			return err
		}
		if repaired == nil {
			repaired = make(map[string]bool)
		}
		for _, id := range incomplete.ids {
			if repaired[id] {
				return fmt.Errorf("fetch did not repair review commit %s: %w", id, err)
			}
			repaired[id] = true
		}
		if errors.Is(err, errIncompleteReviewWalk) {
			if !checkedRepairTip {
				tip, err := store.reviewFetchTip(ctx, "")
				if err != nil {
					return err
				}
				repairTip, checkedRepairTip = tip, true
			}
			if err := store.fetchAbsentCommits(ctx, origin, incomplete.ids, repairTip, repairDepth); err != nil {
				return err
			}
			repairDepth = min(repairDepth*2, store.limits.readObjects)
		} else if err := store.fetchCommits(ctx, origin, reviewFetch{ids: incomplete.ids, depth: 1, refetch: true}); err != nil {
			return err
		}
	}
}

func isMissingReviewHead(origin ReviewOrigin, head string, err error) bool {
	return origin.IsZero() || strings.Contains(err.Error(), "not our ref "+head) ||
		strings.Contains(err.Error(), "couldn't find remote ref "+head)
}

type reviewIncompleteObjects struct {
	ids   []string
	cause error
}

func (e *reviewIncompleteObjects) Error() string {
	return fmt.Sprintf("%v at %s", e.cause, strings.Join(e.ids, ", "))
}

func (e *reviewIncompleteObjects) Unwrap() error { return e.cause }

func (store *reviewObjectStore) verifyReviewSnapshots(ctx context.Context, base, head string) error {
	started := time.Now()
	mergeBase, err := store.mergeBase(ctx, base, head)
	fmt.Fprintf(os.Stderr, "review preparation: merge-base took %s\n", time.Since(started))
	if err != nil {
		return err
	}
	ids := [3]string{base, mergeBase, head}
	tips := slices.Compact(ids[:])
	result, err := store.checkReviewSnapshots(ctx, tips, CloneTimeout)
	if err != nil {
		return err
	}
	if result.ExitCode == 0 {
		return nil
	}
	var missing []string
	for _, id := range tips {
		result, err := store.checkReviewSnapshots(ctx, []string{id}, CloneTimeout)
		if err != nil {
			return err
		}
		if result.ExitCode != 0 {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &reviewIncompleteObjects{missing, errIncompleteReviewSnapshot}
}

func (store *reviewObjectStore) checkReviewSnapshots(ctx context.Context, tips []string, timeout time.Duration) (Result, error) {
	args := slices.Concat(reviewGit, []string{"rev-list", "--quiet", "--objects", "--no-walk"}, tips, []string{"--"})
	result, err := runCommandTimeout(ctx, store.run, args, store.env(store.objects), store.metadata, timeout)
	return result, answered(args, result, err)
}

func (store *reviewObjectStore) reviewFetchTip(ctx context.Context, pinned string) (string, error) {
	for i := range 2 {
		id := pinned
		if i == 1 {
			id = reviewNegotiationTip(filepath.Dir(store.objects), store.format)
			if id == pinned {
				break
			}
		}
		if id == "" {
			continue
		}
		result, err := store.checkReviewSnapshots(ctx, []string{id}, store.run.Timeout())
		if result.TimedOut && ctx.Err() == nil {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if result.ExitCode == 0 {
			return id, nil
		}
	}
	return "", nil
}

func (store *reviewObjectStore) fetchAbsentCommits(ctx context.Context, origin ReviewOrigin, ids []string, have string, depth int) error {
	err := store.fetchCommits(ctx, origin, reviewFetch{ids: ids, have: have, depth: depth})
	var rejected *reviewNegotiatedFetchError
	if !errors.As(err, &rejected) || ctx.Err() != nil {
		return err
	}
	for _, id := range ids {
		result, checkErr := store.gitRun(ctx, store.objects, "", "cat-file", "-e", id)
		if checkErr != nil || result.ExitCode != 0 {
			if have == "" {
				return err
			}
			return store.fetchAbsentCommits(ctx, origin, ids, "", depth)
		}
	}
	return nil
}

type reviewFetch struct {
	ids     []string
	have    string
	depth   int
	refetch bool
}

type reviewNegotiatedFetchError struct{ err error }

func (e *reviewNegotiatedFetchError) Error() string { return e.err.Error() }
func (e *reviewNegotiatedFetchError) Unwrap() error { return e.err }

func (store *reviewObjectStore) fetchCommits(ctx context.Context, origin ReviewOrigin, fetch reviewFetch) error {
	if origin.IsZero() {
		return fmt.Errorf("review commits %s are missing and no fetch is configured", strings.Join(fetch.ids, ", "))
	}
	protocol, err := reviewOriginProtocol(origin)
	if err != nil {
		return err
	}
	cred, err := origin.credential()
	if err != nil {
		return fmt.Errorf("prepare the read credential for the pinned review commits: %w", err)
	}
	defer func() { _ = cred.remove() }()

	args := make([]string, 0, len(reviewGit)+16+len(fetch.ids))
	args = append(args, reviewGit...)
	args = append(args, "--git-dir="+store.metadata, "-c", "core.hooksPath="+os.DevNull)
	if fetch.have == "" {
		args = append(args, "-c", "fetch.negotiationAlgorithm=noop")
	}
	args = append(args, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-gc", "--recurse-submodules=no")
	if fetch.refetch {
		args = append(args, "--refetch")
	}
	if fetch.depth > 0 {
		args = append(args, "--depth="+strconv.Itoa(fetch.depth))
	}
	if fetch.have != "" {
		args = append(args, "--negotiation-tip="+fetch.have)
	}
	args = append(args, "--", origin.URL)
	args = append(args, fetch.ids...)
	env := slices.Concat(store.env(store.objects), []string{"GIT_ALLOW_PROTOCOL=" + protocol}, cred.env)
	result, runErr := runCommandTimeout(ctx, store.run, args, env, store.metadata, CloneTimeout)
	if err := os.Remove(store.shallow); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear the review fetch boundary: %w", err)
	}
	result.Stderr = cred.scrub(result.Stderr)
	if _, err := checkedResult(args, result, runErr); err != nil {
		fetchErr := fmt.Errorf("fetch pinned review commits: %s", cred.scrub(err.Error()))
		if fetch.have != "" && runErr == nil && !result.TimedOut && result.ExitCode != 0 {
			return &reviewNegotiatedFetchError{fetchErr}
		}
		return fetchErr
	}
	return nil
}

func reviewOriginProtocol(origin ReviewOrigin) (string, error) {
	switch {
	case filepath.IsAbs(origin.URL):
		return "file", nil
	case strings.HasPrefix(origin.URL, "https://"):
		return "https", nil
	default:
		return "", errors.New("review origin is not HTTPS or a local repository")
	}
}

func (store *reviewObjectStore) checkoutCommits(ctx context.Context, origin ReviewOrigin, target Checkout) (head, base string, err error) {
	if target.Commit != "" && !store.format.valid(target.Commit) {
		return "", "", fmt.Errorf("checkout needs a full commit ID, got %q", target.Commit)
	}
	ctx, cancel := context.WithTimeout(ctx, CloneTimeout)
	defer cancel()
	ref, err := store.checkoutRef(ctx, target.Ref)
	if err != nil {
		return "", "", err
	}
	baseRef, err := store.checkoutRef(ctx, target.Base)
	if err != nil {
		return "", "", err
	}
	tips, err := store.checkoutTips(ctx, origin, ref, baseRef)
	if err != nil {
		return "", "", err
	}
	tip := tips[ref]
	head, base = cmp.Or(target.Commit, tip), tips[baseRef]
	var absent []string
	for _, id := range []string{tip, head, base} {
		if id == "" || slices.Contains(absent, id) {
			continue
		}
		result, err := store.gitRun(ctx, store.objects, "", "cat-file", "-e", id+"^{commit}")
		if err != nil {
			return "", "", err
		}
		if result.ExitCode != 0 {
			absent = append(absent, id)
		}
	}
	if len(absent) > 0 {
		have, err := store.reviewFetchTip(ctx, "")
		if err != nil {
			return "", "", err
		}
		if err := store.fetchAbsentCommits(ctx, origin, absent, have, 0); err != nil {
			if slices.Contains(absent, head) && isMissingReviewHead(origin, head, err) {
				return "", "", &MissingReviewHead{Head: head, Err: err}
			}
			return "", "", err
		}
	}
	if tip != "" && head != tip {
		if _, err := store.gitOK(ctx, store.objects, "", "merge-base", "--is-ancestor", head, tip); err != nil {
			return "", "", fmt.Errorf("checkout commit %s is not reachable from %s: %w", head, target.Ref, err)
		}
	}
	if head, err = store.checkoutCommitID(ctx, head); err != nil {
		return "", "", err
	}
	if base, err = store.checkoutCommitID(ctx, base); err != nil {
		return "", "", err
	}
	return head, base, nil
}

func (store *reviewObjectStore) checkoutCommitID(ctx context.Context, id string) (string, error) {
	if id == "" {
		return "", nil
	}
	resolved, err := store.gitOK(ctx, store.objects, "", "rev-parse", "--verify", id+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resolved.Stdout), nil
}

func (store *reviewObjectStore) checkoutRef(ctx context.Context, name string) (string, error) {
	if name == "" || name == "HEAD" {
		return name, nil
	}
	if format, ok := reviewFormatOf(name); ok {
		if format != store.format {
			return "", fmt.Errorf("checkout ID %q does not match the clone's %s object format", name, store.format.name)
		}
		return name, nil
	}
	ref := name
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	if _, err := store.gitOK(ctx, store.objects, "", "check-ref-format", ref); err != nil {
		return "", fmt.Errorf("invalid checkout ref %q: %w", name, err)
	}
	return ref, nil
}

func (store *reviewObjectStore) checkoutTips(ctx context.Context, origin ReviewOrigin, refs ...string) (map[string]string, error) {
	tips := make(map[string]string, len(refs))
	var listed []string
	for _, ref := range refs {
		if store.format.valid(ref) {
			tips[ref] = ref
		} else if ref != "" {
			listed = append(listed, ref)
		}
	}
	if len(listed) == 0 {
		return tips, nil
	}
	if origin.IsZero() {
		return nil, fmt.Errorf("the checkout names %s and no fetch is configured", strings.Join(listed, ", "))
	}
	protocol, err := reviewOriginProtocol(origin)
	if err != nil {
		return nil, err
	}
	cred, err := origin.credential()
	if err != nil {
		return nil, fmt.Errorf("prepare the read credential for the checkout's refs: %w", err)
	}
	defer func() { _ = cred.remove() }()
	args := slices.Concat(reviewGit, []string{"--git-dir=" + store.metadata, "ls-remote", "--", origin.URL}, listed)
	env := slices.Concat(store.env(store.objects), []string{"GIT_ALLOW_PROTOCOL=" + protocol}, cred.env)
	result, runErr := store.run.Run(ctx, Command{Argv: args, Env: env, Dir: store.metadata, Timeout: store.run.Timeout()})
	result.Stderr = cred.scrub(result.Stderr)
	if _, err := checkedResult(args, result, runErr); err != nil {
		return nil, fmt.Errorf("list the checkout's refs: %s", cred.scrub(err.Error()))
	}
	listing, err := parseRemoteListing(result.Stdout)
	if err != nil {
		return nil, err
	}
	for _, ref := range listed {
		tip := listing.Refs[ref]
		if ref == "HEAD" {
			tip = listing.HeadID
		}
		if !store.format.valid(tip) {
			return nil, fmt.Errorf("checkout ref %s is not on the remote", ref)
		}
		tips[ref] = tip
	}
	return tips, nil
}
