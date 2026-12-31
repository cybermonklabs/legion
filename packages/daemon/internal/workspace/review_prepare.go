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

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

const (
	ReviewHeadEnv         = "LEGION_REVIEW_HEAD"
	ReviewBaseEnv         = "LEGION_REVIEW_BASE"
	ReviewBaseRefEnv      = "LEGION_REVIEW_BASE_REF"
	ReviewCheckoutOnlyEnv = "LEGION_REVIEW_CHECKOUT_ONLY"
	TaskWorktreeEnv       = "LEGION_TASK_WORKTREE"
	ReviewGitExecEnv      = "LEGION_REVIEW_GIT"
	ReviewFetchRepoEnv    = "LEGION_REVIEW_FETCH_REPOSITORY"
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
	runner     Runner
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

func originWithHelper(url, helper string) ReviewOrigin {
	return ReviewOrigin{URL: url, credential: func() (remote, error) {
		return remote{env: appendGitConfig([]string{
			"GIT_ASKPASS=",
			"GIT_TERMINAL_PROMPT=0",
		}, 0, [][2]string{
			{"credential.helper", ""},
			{"credential.https://github.com.helper", ""},
			{"credential.https://github.com.helper", helper},
			{"credential.useHttpPath", "true"},
			{"credential.interactive", "false"},
		})}, nil
	}}
}

func openReviewPreparation(ctx context.Context, run Runner, dir, base, head string) (*reviewObjectStore, error) {
	format, ok := reviewFormatOf(head)
	if !ok || base != "" && !format.valid(base) {
		return nil, fmt.Errorf("review needs full base and head commit IDs of one object format, got %q and %q", base, head)
	}
	return openReviewObjectStore(ctx, run, dir, format)
}

func PrepareReviewSnapshots(ctx context.Context, run Runner, dir, base, head string, origin ReviewOrigin) error {
	store, err := openReviewPreparation(ctx, run, dir, base, head)
	if err != nil {
		return err
	}
	defer store.close()
	_, err = store.prepare(ctx, base, head, origin, false)
	return err
}

// PreparePodCheckout verifies the recorded commits and opens the assigned working copy.
func PreparePodCheckout(ctx context.Context, run Runner, dir, base, head, gitBase, worktree string) (string, error) {
	store, err := openReviewPreparation(ctx, run, dir, base, head)
	if err != nil {
		return "", err
	}
	defer store.close()
	origin, err := store.originFromWorker(gitBase, "", "", GitHubCredentialHelper)
	if err != nil {
		return "", err
	}
	if _, err := store.prepare(ctx, base, head, origin, false); err != nil {
		return "", err
	}
	if worktree == "" {
		return dir, nil
	}
	issue, err := layoutWorkspace(dir)
	if err != nil {
		return "", err
	}
	task, err := ProvisionTaskAt(ctx, run, issue, worktree, head, store.log, nil, origin)
	if err != nil {
		return "", fmt.Errorf("open the task working copy at %s: %w", head, err)
	}
	result, err := RunChecked(ctx, run, []string{"git", "rev-parse", "--verify", "HEAD"}, isolatedGitConfig, task.Dir)
	if err != nil {
		return "", fmt.Errorf("read the task working copy's HEAD: %w", err)
	}
	if actual := strings.TrimSpace(result.Stdout); actual != head {
		return "", &TaskCheckoutUnavailable{Revision: head, Err: fmt.Errorf("task working copy %s is at %s, expected %s", task.Dir, actual, head)}
	}
	return task.Dir, nil
}

func (store *reviewObjectStore) originFromWorker(gitBase, caFile, servedRepo, helper string) (ReviewOrigin, error) {
	var origin GitOrigin
	repository := store.repo
	if gitBase != "" {
		var err error
		if origin.Base, err = ParseGitBaseURL(gitBase); err != nil {
			return ReviewOrigin{}, fmt.Errorf("%s %w", GitBaseURLVariable, err)
		}
		origin.CAFile = caFile
		if origin.CAFile == "" {
			origin.CAFile, _ = keptOriginCA(filepath.Dir(filepath.Dir(store.objects)))
		}
	} else if servedRepo != "" {
		var err error
		repository, err = ghrepo.Parse(ReviewFetchRepoEnv, servedRepo)
		if err != nil {
			return ReviewOrigin{}, err
		}
	}
	return originWithHelper(origin.URL(repository), helper).Trusting(origin), nil
}

func (store *reviewObjectStore) prepare(ctx context.Context, base, head string, origin ReviewOrigin, walkHistory bool) (string, error) {
	if !store.format.valid(head) || base != "" && !store.format.valid(base) {
		return "", fmt.Errorf("review needs full base and head commit IDs of one object format, got %q and %q", base, head)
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
			return "", err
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
	deadline := store.clock.Now().Add(CloneTimeout)
	if n != 0 {
		var tip string
		if walkHistory && base != "" {
			var err error
			if tip, err = store.reviewFetchTip(ctx, have); err != nil {
				return "", err
			}
		}
		if err := store.fetchAbsentCommits(ctx, origin, reviewFetch{ids: missing[:n], have: tip, depth: 1, deadline: deadline}); err != nil {
			err = fmt.Errorf("prepare review from %s to %s: %w", base, head, err)
			if slices.Contains(missing[:n], head) && (origin.IsZero() ||
				strings.Contains(err.Error(), "not our ref "+head) || strings.Contains(err.Error(), "couldn't find remote ref "+head)) {
				return "", &MissingReviewHead{Head: head, Err: err}
			}
			return "", err
		}
	}
	if base == "" {
		args := []string{"cat-file", "-e", head + "^{commit}"}
		result, err := store.gitRun(ctx, store.objects, "", args...)
		switch {
		case err != nil:
			return "", err
		case result.ExitCode != 0:
			_, err = checkedResult(args, result, nil)
			if result.ExitCode == 1 || strings.Contains(result.Stderr, "Not a valid object name "+head) {
				return "", &MissingReviewHead{Head: head, Err: err}
			}
			return "", err
		}
	}

	var repaired map[string]bool
	var repairTip string
	checkedRepairTip := false
	repairDepth := 16
	for {
		mergeBase, err := store.verifyReviewPreparation(ctx, base, head, walkHistory)
		var incomplete *reviewIncompleteObjects
		if !errors.As(err, &incomplete) || ctx.Err() != nil {
			return mergeBase, err
		}
		if repaired == nil {
			repaired = make(map[string]bool)
		}
		for _, id := range incomplete.ids {
			if repaired[id] {
				return "", fmt.Errorf("fetch did not repair review commit %s: %w", id, err)
			}
			repaired[id] = true
		}
		if errors.Is(err, errIncompleteReviewWalk) {
			if !checkedRepairTip {
				tip, err := store.reviewFetchTip(ctx, "")
				if err != nil {
					return "", err
				}
				repairTip, checkedRepairTip = tip, true
			}
			if fetchErr := store.fetchAbsentCommits(ctx, origin, reviewFetch{ids: incomplete.ids, have: repairTip, depth: repairDepth, deadline: deadline}); fetchErr != nil {
				return "", errors.Join(err, fetchErr)
			}
			repairDepth = min(repairDepth*2, store.limits.readObjects)
		} else if fetchErr := store.fetchCommits(ctx, origin, reviewFetch{ids: incomplete.ids, depth: 1, refetch: true, deadline: deadline}); fetchErr != nil {
			return "", errors.Join(err, fetchErr)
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

func (store *reviewObjectStore) verifyReviewPreparation(ctx context.Context, base, head string, walkHistory bool) (string, error) {
	if base == "" {
		return "", store.verifyReviewSnapshots(ctx, []string{head}, true)
	}
	if !walkHistory {
		tips := slices.Compact([]string{base, head})
		return "", store.verifyReviewSnapshots(ctx, tips, true)
	}
	started := time.Now()
	mergeBase, mergeBases, err := store.prepareReviewMergeBase(ctx, base, head)
	fmt.Fprintf(os.Stderr, "review read: merge-base took %s\n", time.Since(started))
	if err != nil {
		return "", err
	}
	if err := store.verifyReviewRange(ctx, head, mergeBases); err != nil {
		return "", err
	}
	return mergeBase, store.verifyReviewSnapshots(ctx, slices.Compact([]string{base, mergeBase, head}), false)
}

func (store *reviewObjectStore) verifyReviewSnapshots(ctx context.Context, tips []string, verifyObjects bool) error {
	result, err := store.checkReviewSnapshots(ctx, tips, CloneTimeout, verifyObjects)
	if err != nil {
		return err
	}
	if reviewSnapshotsReadable(result, verifyObjects) {
		return store.verifySnapshotTrees(ctx, tips, verifyObjects)
	}
	var missing []string
	for _, id := range tips {
		result, err := store.checkReviewSnapshots(ctx, []string{id}, CloneTimeout, verifyObjects)
		if err != nil {
			return err
		}
		if !reviewSnapshotsReadable(result, verifyObjects) {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return store.verifySnapshotTrees(ctx, tips, verifyObjects)
	}
	return &reviewIncompleteObjects{missing, fmt.Errorf("%w: %s", errIncompleteReviewSnapshot, strings.TrimSpace(result.Stderr))}
}

func reviewSnapshotsReadable(result Result, verifyObjects bool) bool {
	if result.ExitCode != 0 {
		return false
	}
	if verifyObjects {
		for line := range strings.Lines(result.Stderr) {
			if strings.HasPrefix(line, "error:") || strings.HasPrefix(line, "fatal:") {
				return false
			}
		}
	}
	return true
}

func (store *reviewObjectStore) verifySnapshotTrees(ctx context.Context, tips []string, verifyObjects bool) error {
	if !verifyObjects {
		return nil
	}
	roots := make([]string, 0, len(tips))
	for _, tip := range tips {
		root, err := store.rootTree(ctx, tip)
		if err != nil {
			return err
		}
		if !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	return store.readReviewTrees(ctx, roots, false)
}

func (store *reviewObjectStore) prepareReviewMergeBase(ctx context.Context, base, head string) (string, []string, error) {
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

func (store *reviewObjectStore) listReviewRange(ctx context.Context, head string, mergeBases []string) (reviewCommitRange, error) {
	limit := int64(store.limits.readObjects) * int64(len(head)+2)
	args := []string{"rev-list", "--boundary", "--missing=print", head}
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

func (store *reviewObjectStore) checkReviewSnapshots(ctx context.Context, tips []string, timeout time.Duration, verifyObjects bool) (Result, error) {
	flags := []string{"rev-list", "--quiet", "--objects", "--no-walk"}
	if verifyObjects {
		flags = append(flags, "--verify-objects")
	}
	args := slices.Concat(reviewGit, flags, tips, []string{"--"})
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
		result, err := store.checkReviewSnapshots(ctx, []string{id}, store.run.Timeout(), false)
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

func prepareTaskRevision(ctx context.Context, run Runner, task Workspace, revision string, origin ReviewOrigin) error {
	store, err := openReviewPreparation(ctx, run, task.Dir, "", revision)
	if err != nil {
		return err
	}
	defer store.close()
	args := []string{"rev-list", "--count", revision}
	result, err := store.gitRun(ctx, store.objects, "", args...)
	if err != nil || result.ExitCode == 0 {
		return err
	}
	if origin.IsZero() {
		return &MissingReviewHead{Head: revision, Err: commandFailure(args, result)}
	}
	var fetched string
	if task.DefaultBranch != "" {
		rows, err := readBookmark(ctx, run, task, task.DefaultBranch)
		if err == nil && rows.origin.present && !rows.origin.conflict && store.format.valid(rows.origin.added[0]) {
			fetched = rows.origin.added[0]
		}
	}
	tip, err := store.reviewFetchTip(ctx, fetched)
	if err != nil {
		return err
	}
	fetch := reviewFetch{ids: []string{revision}, have: tip, deadline: store.clock.Now().Add(CloneTimeout)}
	if err := store.fetchAbsentCommits(ctx, origin, fetch); err != nil {
		if strings.Contains(err.Error(), "not our ref "+revision) || strings.Contains(err.Error(), "couldn't find remote ref "+revision) {
			return &MissingReviewHead{Head: revision, Err: err}
		}
		return err
	}
	_, err = store.gitOK(ctx, store.objects, "", args...)
	return err
}

func (store *reviewObjectStore) fetchAbsentCommits(ctx context.Context, origin ReviewOrigin, fetch reviewFetch) error {
	err := store.fetchCommits(ctx, origin, fetch)
	var rejected *reviewNegotiatedFetchError
	if !errors.As(err, &rejected) || ctx.Err() != nil {
		return err
	}
	for _, id := range fetch.ids {
		result, checkErr := store.gitRun(ctx, store.objects, "", "cat-file", "-e", id)
		if checkErr != nil || result.ExitCode != 0 {
			if fetch.have == "" || rejected.transport {
				return err
			}
			fetch.have = ""
			return store.fetchAbsentCommits(ctx, origin, fetch)
		}
	}
	return nil
}

type reviewFetch struct {
	ids      []string
	have     string
	depth    int
	refetch  bool
	deadline time.Time
}

type reviewNegotiatedFetchError struct {
	err       error
	transport bool
}

func reviewTransportFailure(result Result) bool {
	return transientCloneFailure(result) || statusFailure.MatchString(result.Stderr) || containsAny(result.Stderr, gitHubRefusals)
}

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
	retries := transientRetries{verb: "review fetch", clock: store.clock, log: store.log, deadline: fetch.deadline}
	return retries.run(ctx, func() (Result, error) { return store.fetchCommitsOnce(ctx, origin, protocol, fetch) })
}

func (store *reviewObjectStore) fetchCommitsOnce(ctx context.Context, origin ReviewOrigin, protocol string, fetch reviewFetch) (Result, error) {
	cred, err := origin.credential()
	if err != nil {
		return Result{}, fmt.Errorf("prepare the read credential for the pinned review commits: %w", err)
	}
	store.endStreams()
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
	run := origin.runner
	if run == nil {
		run = store.run
	}
	result, runErr := runCommandTimeout(ctx, run, args, env, store.metadata, CloneTimeout)
	if err := os.Remove(store.shallow); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, fmt.Errorf("clear the review fetch boundary: %w", err)
	}
	result.Stderr = cred.scrub(result.Stderr)
	if _, err := checkedResult(args, result, runErr); err != nil {
		fetchErr := fmt.Errorf("fetch pinned review commits: %s", cred.scrub(err.Error()))
		if runErr != nil {
			return Result{}, fetchErr
		}
		if fetch.have != "" && !result.TimedOut && result.ExitCode != 0 {
			return result, &reviewNegotiatedFetchError{err: fetchErr, transport: reviewTransportFailure(result)}
		}
		return result, fetchErr
	}
	return result, nil
}
