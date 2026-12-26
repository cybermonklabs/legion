package workspace

import (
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
	format, ok := reviewFormatOf(base, head)
	if !ok {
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
	format, ok := reviewFormatOf(base, head)
	if !ok {
		return fmt.Errorf("review needs full base and head commit IDs of one object format, got %q and %q", base, head)
	}
	store, err := openReviewObjectStore(ctx, run, dir, format)
	if err != nil {
		return err
	}
	defer store.close()
	return store.prepare(ctx, base, head, OriginWithHelper(origin.URL(store.repo)).Trusting(origin))
}

func (store *reviewObjectStore) prepare(ctx context.Context, base, head string, origin ReviewOrigin) error {
	if !store.format.valid(base) || !store.format.valid(head) {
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
	ctx, cancel := context.WithTimeout(ctx, CloneTimeout)
	defer cancel()
	if n != 0 {
		tip, err := store.reviewFetchTip(ctx, have)
		if err != nil {
			return err
		}
		if err := store.fetchAbsentCommits(ctx, origin, missing[:n], tip, 1); err != nil {
			return fmt.Errorf("prepare review from %s to %s: %w", base, head, err)
		}
	}

	var repaired map[string]bool
	var repairTip string
	checkedRepairTip := false
	repairDepth := 16
	for {
		err := store.verifyReviewSnapshots(ctx, base, head, n == 0 && repaired == nil)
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

type reviewIncompleteObjects struct {
	ids   []string
	cause error
}

func (e *reviewIncompleteObjects) Error() string {
	return fmt.Sprintf("%v at %s", e.cause, strings.Join(e.ids, ", "))
}

func (e *reviewIncompleteObjects) Unwrap() error { return e.cause }

func (store *reviewObjectStore) verifyReviewSnapshots(ctx context.Context, base, head string, tryPathHint bool) error {
	started := time.Now()
	mergeBase, mergeBases, err := store.prepareReviewMergeBase(ctx, base, head, tryPathHint)
	fmt.Fprintf(os.Stderr, "review preparation: merge-base took %s\n", time.Since(started))
	if err != nil {
		return err
	}
	if err := store.verifyReviewRange(ctx, head, mergeBases); err != nil {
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

func (store *reviewObjectStore) prepareReviewMergeBase(ctx context.Context, base, head string, tryPathHint bool) (string, []string, error) {
	if err := store.readReviewTips(ctx, base, head); err != nil {
		return "", nil, err
	}
	baseParents, headParents := store.commits[base].parents, store.commits[head].parents
	adjacent := base == head || slices.Contains(headParents, base) || slices.Contains(baseParents, head)
	if tryPathHint && !adjacent {
		path, err := store.listReviewRange(ctx, head, []string{base}, "--ancestry-path")
		if err == nil && store.readPackedReviewCommits(ctx, store.unreadReviewCommits(path.commits)) == nil {
			if _, found := store.firstReached(head, base, func(id string) bool { return id == base }); found {
				return base, []string{base}, nil
			}
		}
	}
	best, err := store.bestCommonAncestors(ctx, base, head)
	if err != nil {
		return "", nil, err
	}
	selected, err := store.selectReviewMergeBase(base, head, best)
	return selected, best, err
}

type reviewCommitRange struct {
	commits, missing []string
	listed           map[string]bool
}

func (store *reviewObjectStore) listReviewRange(ctx context.Context, head string, mergeBases []string, options ...string) (reviewCommitRange, error) {
	limit := int64(store.limits.readObjects) * int64(len(head)+2)
	args := slices.Concat([]string{"rev-list", "--boundary", "--missing=print"}, options, []string{head})
	for _, base := range mergeBases {
		args = append(args, "^"+base)
	}
	args = append(args, "--")
	result, err := store.gitOKBounded(ctx, store.objects, "", limit, args...)
	if errors.Is(err, errCommandStdoutTooLarge) {
		return reviewCommitRange{}, reviewTooLarge("the review commit listing bytes", limit, "bytes")
	}
	if err != nil {
		return reviewCommitRange{}, fmt.Errorf("list the review commit range: %w", err)
	}
	span := reviewCommitRange{listed: make(map[string]bool)}
	for line := range strings.Lines(string(result.stdoutBytes)) {
		line = strings.TrimSuffix(line, "\n")
		id := strings.TrimLeft(line, "-?")
		if !store.format.valid(id) || len(line) > len(id)+1 {
			return reviewCommitRange{}, fmt.Errorf("unexpected review commit listing entry %q", line)
		}
		switch line[0] {
		case '?':
			span.missing = append(span.missing, id)
		case '-':
			span.listed[id] = false
		default:
			span.listed[id] = true
			span.commits = append(span.commits, id)
		}
	}
	return span, nil
}

func (store *reviewObjectStore) unreadReviewCommits(ids []string) []string {
	var unread []string
	for _, id := range ids {
		if _, verified := store.commits[id]; !verified {
			unread = append(unread, id)
		}
	}
	return unread
}

func (store *reviewObjectStore) verifyReviewRange(ctx context.Context, head string, mergeBases []string) error {
	parents := store.commits[head].parents
	if slices.Contains(mergeBases, head) || len(parents) == 1 && slices.Contains(mergeBases, parents[0]) {
		return nil
	}
	span, err := store.listReviewRange(ctx, head, mergeBases)
	if err != nil {
		return err
	}
	if !span.listed[head] {
		return fmt.Errorf("the review commit range did not list its head %s", head)
	}
	missing := slices.DeleteFunc(span.missing, func(id string) bool { return !span.listed[id] })
	if len(missing) != 0 {
		return &reviewIncompleteObjects{missing, errIncompleteReviewWalk}
	}
	if err := store.readPackedReviewCommits(ctx, store.unreadReviewCommits(span.commits)); err != nil {
		var absent *reviewObjectError
		if errors.Is(err, errReviewObjectMissing) && errors.As(err, &absent) {
			return &reviewIncompleteObjects{[]string{absent.oid}, errIncompleteReviewWalk}
		}
		return err
	}
	for _, id := range span.commits {
		for _, parent := range store.commits[id].parents {
			if _, found := span.listed[parent]; !found {
				span.listed[parent] = false
				missing = append(missing, parent)
			}
		}
	}
	if len(missing) != 0 {
		return &reviewIncompleteObjects{missing, errIncompleteReviewWalk}
	}
	return nil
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
	args = append(args, "--depth="+strconv.Itoa(fetch.depth))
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
