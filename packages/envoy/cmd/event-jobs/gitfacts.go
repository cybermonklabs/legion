package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/codesurvival"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// gitBackfillSince is the creation time from which a repository's first run reads every pull
// request.
var gitBackfillSince = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// pairLimit is the most open pull requests of one tree root and repository whose heads a run
// pairs; a larger tree gets one row that says so, with pr_a = pr_b = 0.
const pairLimit = 60

// fetchBatch is how many refspecs one git fetch names.
const fetchBatch = 200

// errorLimit is the most bytes of a failed repository's error that its events.git_runs row keeps.
const errorLimit = 2000

// gitFactsJob records, for each listed repository, what only git answers about its default branch
// and its pull requests: the base's new first-parent commits, the merge commits on each pull
// request's head, whether each open pull request and each pair of them under one tree root would
// conflict, the lines each fix after a requested change touched, and each approval.
type gitFactsJob struct {
	store   gitStore
	github  githubClient
	gitBase string
	git     string
	// gitEnv is the environment of each git the job runs that does not reach GitHub; a fetch gets
	// gitEnvironment(home, the token now) instead (fetchOutput).
	gitEnv []string
	home   string
	// workDir holds a bare clone of each repository that the runs keep and fetch into.
	workDir string
	// backfillPRs are the pull requests of each repository, by listed or former name, that its
	// first run reads besides those it reads from GitHub's list.
	backfillPRs map[string][]uint64
	now         func() time.Time
}

// gitStore is what the git-facts job reads from and writes to the store.
type gitStore interface {
	// columns answers the columns of each table or view of tables that the store's login may use.
	columns(ctx context.Context, tables []string) (map[string][]string, error)
	// readMergeQuorum reads how many replicas Keeper registers for events.git_merges, live or not:
	// the insert_quorum of the run's merge rows.
	readMergeQuorum(ctx context.Context) error
	// listedRepositories answers the rows of the repository list's highest version.
	listedRepositories(ctx context.Context) ([]listedRepository, error)
	// reviewApps answers the logins events.review_app_list names legion-reviewer, by repository.
	reviewApps(ctx context.Context) ([]reviewApp, error)
	// lastRun answers the repository's newest ok events.git_runs row; a zero lastGitRun where it
	// has none.
	lastRun(ctx context.Context, repository string) (lastGitRun, error)
	// pullItems answers the newest stored pr item of each pull request of the repository.
	pullItems(ctx context.Context, repository string) ([]pullItem, error)
	// reviewItems answers the newest stored review item of each review and action.
	reviewItems(ctx context.Context, repository string) ([]reviewItem, error)
	// firstItem answers when the store received the repository's oldest pr or review item, in Unix
	// milliseconds; 0 where it holds none.
	firstItem(ctx context.Context, repository string) (int64, error)
	// prRuns answers each pull request's newest events.git_pr_runs row.
	prRuns(ctx context.Context, repository string) ([]prRun, error)
	// conflictStates answers whether each pull request's newest events.git_conflicts row says
	// conflicted.
	conflictStates(ctx context.Context, repository string) ([]conflictState, error)
	// storedMerges answers the conflict facts of each merge commit events.git_merges holds.
	storedMerges(ctx context.Context, repository string) ([]storedMerge, error)
	// returnFixReviews answers the review each events.git_return_fixes row measured from.
	returnFixReviews(ctx context.Context, repository string) ([]storedReturnFix, error)
	// approvals answers each events.git_approvals row.
	approvals(ctx context.Context, repository string) ([]storedApproval, error)
	// pullRoots answers the tree root of each credited pull request of project's issues at at;
	// available is false where the store has no tree yet.
	pullRoots(ctx context.Context, project, at string) (roots []pullRoot, available bool, err error)
	// insert sends one insert. An error is an insert the store did not confirm.
	insert(ctx context.Context, table string, body []byte) error
}

var (
	gitReadOnlyColumns = map[string][]string{
		"code_repository_list": {"project", "repository", "former_names", "start_at"},
		"review_app_list":      {"repo", "login", "kind"},
		"github_pull_items":    {"repository", "number", "kind", "action", "state", "merged", "review_id", "review_state", "commit_id", "author", "submitted_at", "received_at"},
	}
	gitReadTables = []string{
		"code_repository_list", "git_approvals", "git_conflicts", "git_merges", "git_pr_runs", "git_return_fixes", "git_runs",
		"github_pull_items", "review_app_list",
	}
	gitWrittenRows = map[string]any{
		"git_approvals": gitApprovalRow{}, "git_base_commits": gitBaseCommitRow{}, "git_conflicts": gitConflictRow{},
		"git_merges": gitMergeRow{}, "git_pair_conflicts": gitPairConflictRow{}, "git_pr_runs": gitPRRunRow{},
		"git_return_fixes": gitReturnFixRow{}, "git_runs": gitRunRow{},
	}
)

type reviewApp struct {
	Repo  string `json:"repo"`
	Login string `json:"login"`
}

type lastGitRun struct {
	Tip            string `json:"tip"`
	RunMillis      int64  `json:"run_ms"`
	BackfillMillis int64  `json:"backfill_ms"`
}

// pullItem is a pull request's newest stored pr item.
type pullItem struct {
	Number         uint64 `json:"number"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	ReceivedMillis int64  `json:"received_ms"`
}

// found is the state the item says the pull request is in.
func (p pullItem) found() string {
	if p.Merged {
		return "merged"
	}
	return strings.ToLower(p.State)
}

// reviewItem is a stored review item: one review, as one action of GitHub's left it.
type reviewItem struct {
	Number          uint64 `json:"number"`
	ReviewID        uint64 `json:"review_id"`
	Action          string `json:"action"`
	ReviewState     string `json:"review_state"`
	CommitID        string `json:"commit_id"`
	Author          string `json:"author"`
	SubmittedMillis int64  `json:"submitted_ms"`
}

// prRun is a pull request's newest events.git_pr_runs row. StateMillis is its state_at: the time of
// the source of the state it records.
type prRun struct {
	PR          uint64 `json:"pr"`
	StateMillis int64  `json:"state_ms"`
	HeadSHA     string `json:"head_sha"`
	State       string `json:"state"`
}

type conflictState struct {
	PR         uint64 `json:"pr"`
	Conflicted uint8  `json:"conflicted"`
}

type storedMerge struct {
	SHA           string   `json:"sha"`
	Conflicted    uint8    `json:"conflicted"`
	ConflictFiles []string `json:"conflict_files"`
}

type storedReturnFix struct {
	PR             uint64 `json:"pr"`
	ReviewID       uint64 `json:"review_id"`
	Reviewer       string `json:"reviewer"`
	ReviewedMillis int64  `json:"reviewed_ms"`
	ReviewSHA      string `json:"review_sha"`
}

type storedApproval struct {
	PR             uint64 `json:"pr"`
	ReviewID       uint64 `json:"review_id"`
	Reviewer       string `json:"reviewer"`
	ApprovedMillis int64  `json:"approved_ms"`
	ApprovedHead   string `json:"approved_head"`
	Dismissed      uint8  `json:"dismissed"`
}

type pullRoot struct {
	Repository string `json:"repository"`
	Number     uint64 `json:"number"`
	Root       string `json:"root"`
}

func runGitFacts(ctx context.Context) error {
	keys := [...]string{
		"EVENT_JOBS_CLICKHOUSE_URL", "EVENT_JOBS_CLICKHOUSE_USER", "EVENT_JOBS_CLICKHOUSE_PASSWORD", "EVENT_JOBS_WORK_DIR",
	}
	var values [len(keys)]string
	for i, key := range keys {
		values[i] = os.Getenv(key)
		if values[i] == "" {
			return fmt.Errorf("%s is required", key)
		}
	}
	endpoint, user, password, workDir := values[0], values[1], values[2], values[3]
	token, _, err := githubTokenSetting()
	if err != nil {
		return err
	}
	reserve, err := githubReserveSetting()
	if err != nil {
		return err
	}
	backfill, err := parseBackfillPRs(os.Getenv("EVENT_JOBS_GIT_BACKFILL_PRS"))
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp(workDir, "git-facts-home-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	store, err := newClickhouseGitStore(ctx, endpoint, telemetry.Login{User: user, Password: password})
	if err != nil {
		return err
	}
	job := gitFactsJob{
		store:       store,
		github:      newTokenGitHubClient(envOr("GITHUB_API_URL", "https://api.github.com"), token, reserve, nil),
		gitBase:     envOr("GIT_FACTS_GIT_BASE", "https://github.com"),
		git:         "git",
		gitEnv:      gitEnvironment(home, ""),
		home:        home,
		workDir:     workDir,
		backfillPRs: backfill,
		now:         time.Now,
	}
	return job.run(ctx)
}

// parseBackfillPRs reads EVENT_JOBS_GIT_BACKFILL_PRS: entries owner/name#number, separated by
// commas or white space.
func parseBackfillPRs(value string) (map[string][]uint64, error) {
	prs := map[string][]uint64{}
	for entry := range strings.FieldsFuncSeq(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		repository, number, ok := strings.Cut(entry, "#")
		n, err := strconv.ParseUint(number, 10, 64)
		if _, pathErr := repositoryPath(repository); !ok || err != nil || n == 0 || pathErr != nil {
			return nil, fmt.Errorf("EVENT_JOBS_GIT_BACKFILL_PRS: %q is not owner/name#number", entry)
		}
		repository = strings.ToLower(repository)
		if !slices.Contains(prs[repository], n) {
			prs[repository] = append(prs[repository], n)
		}
	}
	return prs, nil
}

// gitRun is what one run shares across its repositories.
type gitRun struct {
	at       time.Time
	stamp    string
	projects []string
	// reviewers are the logins events.review_app_list names legion-reviewer, by repository.
	reviewers map[string][]string
	// roots are the tree roots of the credited pull requests, by repository and number, read once
	// per run; rootsAvailable is false where the store has no tree yet.
	roots          map[string]map[uint64]string
	rootsRead      bool
	rootsAvailable bool
}

// run reads each listed repository in turn. A repository that fails on its own, at its fetch, a
// git command or a read from GitHub or the store, gets an events.git_runs row with ok = 0 and its
// error, and the next one runs; run then fails naming it. An insert the store did not confirm
// stops run at once, as code survival's does: the run sends no insert after it.
func (j *gitFactsJob) run(ctx context.Context) error {
	if err := j.checkStore(ctx); err != nil {
		return err
	}
	if err := j.store.readMergeQuorum(ctx); err != nil {
		return fmt.Errorf("read the replicas of events.git_merges: %w", err)
	}
	listed, err := j.store.listedRepositories(ctx)
	if err != nil {
		return fmt.Errorf("read the listed repositories: %w", err)
	}
	apps, err := j.store.reviewApps(ctx)
	if err != nil {
		return fmt.Errorf("read the review apps: %w", err)
	}
	at := j.now().UTC().Truncate(time.Millisecond)
	r := &gitRun{at: at, stamp: at.Format(millisLayout), reviewers: map[string][]string{}}
	for _, row := range listed {
		if !slices.Contains(r.projects, row.Project) {
			r.projects = append(r.projects, row.Project)
		}
	}
	slices.Sort(r.projects)
	for _, app := range apps {
		r.reviewers[app.Repo] = append(r.reviewers[app.Repo], app.Login)
	}
	var failed []string
	for _, repo := range codeRepositories(listed) {
		err := j.readRepository(ctx, r, repo)
		var unconfirmed *unconfirmedInsert
		if errors.As(err, &unconfirmed) {
			return errors.Join(fmt.Errorf("git facts stopped at %s, before the repositories after it: %w", repo.name, err), gitFailures(failed))
		}
		if err == nil {
			continue
		}
		slog.Error("git facts: a repository failed", "repository", repo.name, "error", err)
		failed = append(failed, repo.name)
		text := err.Error()
		if len(text) > errorLimit {
			text = text[:errorLimit]
		}
		row := gitRunRow{Repo: repo.name, RunAt: r.stamp, Error: text, BackfillFrom: gitBackfillSince.Format(millisLayout)}
		if err := j.insert(ctx, "git_runs", rowsBody([]gitRunRow{row})); err != nil {
			return errors.Join(fmt.Errorf("git facts stopped at %s: %w", repo.name, err), gitFailures(failed))
		}
	}
	return gitFailures(failed)
}

func gitFailures(failed []string) error {
	if len(failed) == 0 {
		return nil
	}
	return fmt.Errorf("git facts failed for %s", strings.Join(failed, ", "))
}

func (j *gitFactsJob) insert(ctx context.Context, table string, body []byte) error {
	if err := j.store.insert(ctx, table, body); err != nil {
		return &unconfirmedInsert{table: table, err: err}
	}
	return nil
}

// checkStore refuses a store that lacks an object or column the job uses, as code survival's
// does. events.git_pull_roots is left out: the job writes no pair rows until the store has it.
func (j *gitFactsJob) checkStore(ctx context.Context) error {
	tables := slices.Concat(gitReadTables, slices.Collect(maps.Keys(gitWrittenRows)))
	slices.Sort(tables)
	tables = slices.Compact(tables)
	found, err := j.store.columns(ctx, tables)
	if err != nil {
		return fmt.Errorf("read the store's columns: %w", err)
	}
	return missingColumns(found, tables, gitWrittenRows, gitReadOnlyColumns)
}

// pullState is a pull request a run reads, the state it found it in, and stateAt, the time of that
// state's source, which the pull request's events.git_pr_runs row records as state_at.
type pullState struct {
	number  uint64
	state   string
	stateAt time.Time
	created time.Time
}

// repoRead is what a run read of one repository and the rows it writes.
type repoRead struct {
	repo  codeRepository
	dir   string
	tip   string
	chain []codesurvival.Commit
	index map[string]int
	heads map[uint64]string
}

func (j *gitFactsJob) readRepository(ctx context.Context, r *gitRun, repo codeRepository) error {
	last, err := j.store.lastRun(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the last run: %w", err)
	}
	items, err := j.store.pullItems(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the stored pr items: %w", err)
	}
	reviews, err := j.store.reviewItems(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the stored review items: %w", err)
	}
	first, err := j.store.firstItem(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the oldest stored item: %w", err)
	}
	backfill := last.RunMillis == 0
	var list []pullState
	var backfillFrom time.Time
	githubReviews := map[uint64][]githubReview{}
	if backfill {
		if list, backfillFrom, err = j.backfillList(ctx, repo, r.at); err != nil {
			return err
		}
		// Reviews from before the store's first item come from GitHub; a pull request created
		// after it has every review stored.
		for _, p := range list {
			if first != 0 && !p.created.Before(time.UnixMilli(first)) {
				continue
			}
			got, err := j.github.pullReviews(ctx, repo.name, p.number)
			if err != nil {
				return err
			}
			for _, review := range got {
				if review.SubmittedAt != nil && (first == 0 || review.SubmittedAt.Before(time.UnixMilli(first))) {
					githubReviews[p.number] = append(githubReviews[p.number], review)
				}
			}
		}
	} else {
		runs, err := j.store.prRuns(ctx, repo.name)
		if err != nil {
			return fmt.Errorf("read the pull requests' last runs: %w", err)
		}
		list = runList(items, runs)
		backfillFrom = time.UnixMilli(last.BackfillMillis).UTC()
	}

	read, err := j.fetch(ctx, repo, list)
	if err != nil {
		return err
	}
	baseRows, err := j.baseCommits(ctx, r, read, last, backfillFrom)
	if err != nil {
		return err
	}
	stored, err := j.store.storedMerges(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the stored merges: %w", err)
	}
	known := make(map[string]storedMerge, len(stored))
	for _, m := range stored {
		known[m.SHA] = m
	}
	var mergeRows []gitMergeRow
	var runRows []gitPRRunRow
	for _, p := range list {
		head := read.heads[p.number]
		rows, err := j.merges(ctx, r, read, p.number, head, known)
		if err != nil {
			return fmt.Errorf("read the merges of #%d: %w", p.number, err)
		}
		mergeRows = append(mergeRows, rows...)
		runRows = append(runRows, gitPRRunRow{Repo: repo.name, PR: p.number, RunAt: r.stamp, HeadSHA: head, State: p.state,
			StateAt: p.stateAt.Format(millisLayout)})
	}
	conflictRows, err := j.conflicts(ctx, r, read, list, last)
	if err != nil {
		return err
	}
	pairRows, err := j.pairConflicts(ctx, r, read, list)
	if err != nil {
		return err
	}
	approvals, err := j.store.approvals(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the stored approvals: %w", err)
	}
	fixRows, err := j.returnFixes(ctx, r, read, list, reviews, githubReviews, approvals)
	if err != nil {
		return err
	}
	approvalRows := j.approvalRows(repo, reviews, githubReviews, approvals)

	// A pull request's git_pr_runs row marks its read complete, so it goes after every fact of the
	// read: a run that stops before it leaves the pull request on the next run's list, which reads
	// it again. The merge rows go first, with insert_quorum of every replica, so a pull request's
	// newest git_pr_runs row is a run whose merge rows every replica holds. The git_runs row goes
	// last; an insert the store did not confirm stops the run.
	for _, insert := range []struct {
		table string
		body  []byte
	}{
		{"git_base_commits", rowsBody(baseRows)},
		{"git_merges", rowsBody(mergeRows)},
		{"git_conflicts", rowsBody(conflictRows)},
		{"git_pair_conflicts", rowsBody(pairRows)},
		{"git_return_fixes", rowsBody(fixRows)},
		{"git_approvals", rowsBody(approvalRows)},
		{"git_pr_runs", rowsBody(runRows)},
		{"git_runs", rowsBody([]gitRunRow{{Repo: repo.name, RunAt: r.stamp, Tip: read.tip, OK: 1, BackfillFrom: backfillFrom.Format(millisLayout)}})},
	} {
		if len(insert.body) == 0 {
			continue
		}
		if err := j.insert(ctx, insert.table, insert.body); err != nil {
			return err
		}
	}
	slog.Info("git facts: repository read", "repository", repo.name, "tip", read.tip, "backfill", backfill,
		"pull_requests", len(list), "base_commits", len(baseRows), "merges", len(mergeRows), "conflicts", len(conflictRows),
		"pairs", len(pairRows), "return_fixes", len(fixRows), "approvals", len(approvalRows))
	return nil
}

// rowsBody answers rows as JSONEachRow lines; nothing for no rows. The row types hold strings,
// integers and string slices alone, which always encode.
func rowsBody[T any](rows []T) []byte {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	for _, row := range rows {
		_ = encoder.Encode(row)
	}
	return body.Bytes()
}

// runList answers the pull requests a run after the backfill reads, with the state it finds each
// in: those whose newest record, their newest stored pr item or their newest events.git_pr_runs
// row, says open, and those a stored pr item closed after the state of their newest git_pr_runs
// row. A run that stopped before a pull request's git_pr_runs row does not count: only a completed
// read writes one.
//
// An item replaces the state of the pull request's newest git_pr_runs row only when the listener
// sent it after that state's source, the row's state_at: the received_at of the item the state
// came from, or, for a state a backfill read from GitHub, the backfill's stamp, since GitHub
// answered after it. A row carries its state_at to the next row that keeps its state. Each run
// takes each pull request's newest item by received_at, whenever the store came to hold it, so an
// item that was not yet readable at one run's read is applied by the first run that reads it: a
// close sent before a run's stamp and stored after its read is read by the next run, whatever the
// insert's timing or the replica the run reads. An item sent before the state's source changes
// nothing, as an open item sent before the stamp of a backfill that read the pull request closed.
// An item counts once: its received_at is then the row's state_at. So a distinct item the listener
// sent in the same millisecond as the state's source is taken as already read, and changes nothing
// until a newer item comes. received_at is the listener's clock and a backfill's stamp the job's:
// where the listener's runs ahead, an item sent just before the stamp can count after it and put
// its state over GitHub's; where it runs behind, an item sent after GitHub answered can be taken as
// older than the stamp and change nothing until a newer item comes. A row written before
// git_pr_runs had state_at reads its run_at there, the column's default, so a close that such a
// run missed is read only when a newer item of the pull request comes.
func runList(items []pullItem, runs []prRun) []pullState {
	newest := make(map[uint64]prRun, len(runs))
	for _, run := range runs {
		newest[run.PR] = run
	}
	states := map[uint64]pullState{}
	for _, item := range items {
		if run, ran := newest[item.Number]; !ran || item.ReceivedMillis > run.StateMillis {
			states[item.Number] = pullState{number: item.Number, state: item.found(), stateAt: time.UnixMilli(item.ReceivedMillis).UTC()}
		}
	}
	for number, run := range newest {
		if _, applied := states[number]; !applied && run.State == "open" {
			states[number] = pullState{number: number, state: "open", stateAt: time.UnixMilli(run.StateMillis).UTC()}
		}
	}
	list := make([]pullState, 0, len(states))
	for _, number := range slices.Sorted(maps.Keys(states)) {
		list = append(list, states[number])
	}
	return list
}

// backfillList reads, from GitHub, the pull requests a repository's first run reads: each created
// on or after gitBackfillSince, each open now, and each EVENT_JOBS_GIT_BACKFILL_PRS names. It
// answers them with the state GitHub gives, as of at, the run's stamp: GitHub answers after the
// stamp, so its state is as new as any item the listener sent before it. It also answers
// backfill_from: gitBackfillSince, or the creation of the oldest named pull request where that is
// earlier.
func (j *gitFactsJob) backfillList(ctx context.Context, repo codeRepository, at time.Time) ([]pullState, time.Time, error) {
	recent, err := j.github.pullsCreatedSince(ctx, repo.name, gitBackfillSince)
	if err != nil {
		return nil, time.Time{}, err
	}
	open, err := j.github.openPulls(ctx, repo.name)
	if err != nil {
		return nil, time.Time{}, err
	}
	byNumber := map[uint64]githubPull{}
	for _, p := range slices.Concat(recent, open) {
		byNumber[p.Number] = p
	}
	from := gitBackfillSince
	for _, name := range repo.names {
		for _, number := range j.backfillPRs[name] {
			p, err := j.github.pullRequest(ctx, repo.name, number)
			if err != nil {
				return nil, time.Time{}, err
			}
			byNumber[p.Number] = p
			if p.CreatedAt.Before(from) {
				from = p.CreatedAt.UTC().Truncate(time.Millisecond)
			}
		}
	}
	list := make([]pullState, 0, len(byNumber))
	for _, number := range slices.Sorted(maps.Keys(byNumber)) {
		p := byNumber[number]
		list = append(list, pullState{number: number, state: p.found(), stateAt: at, created: p.CreatedAt})
	}
	return list, from, nil
}

// fetch brings the repository's kept bare clone up to the default branch and the head of each
// pull request of list, and reads the base's first-parent chain.
func (j *gitFactsJob) fetch(ctx context.Context, repo codeRepository, list []pullState) (*repoRead, error) {
	dir := filepath.Join(j.workDir, "git-facts", filepath.FromSlash(repo.name)+".git")
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if _, err := j.gitOutput(ctx, dir, "init", "--quiet", "--bare"); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	refspecs := []string{"+HEAD:refs/facts/base"}
	for _, p := range list {
		refspecs = append(refspecs, fmt.Sprintf("+refs/pull/%d/head:refs/facts/pull/%d", p.number, p.number))
	}
	url := j.gitBase + "/" + repo.name + ".git"
	for batch := range slices.Chunk(refspecs, fetchBatch) {
		args := append([]string{"--quiet", "--no-tags", "--no-write-fetch-head", "--", url}, batch...)
		if _, err := j.fetchOutput(ctx, dir, args...); err != nil {
			return nil, err
		}
	}
	read := &repoRead{repo: repo, dir: dir, heads: make(map[uint64]string, len(list))}
	refs, err := j.gitOutput(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)", "refs/facts/")
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(refs)) {
		sha, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		if ref == "refs/facts/base" {
			read.tip = sha
		} else if number, ok := strings.CutPrefix(ref, "refs/facts/pull/"); ok {
			if n, err := strconv.ParseUint(number, 10, 64); err == nil {
				read.heads[n] = sha
			}
		}
	}
	if read.tip == "" {
		return nil, fmt.Errorf("the fetch of %s left no default branch", repo.name)
	}
	if read.chain, err = j.firstParentChain(ctx, dir, read.tip); err != nil {
		return nil, err
	}
	read.index = make(map[string]int, len(read.chain))
	for i, commit := range read.chain {
		read.index[commit.SHA] = i
	}
	return read, nil
}

func (j *gitFactsJob) gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, j.git, args...)
	cmd.Dir = dir
	cmd.Env = j.gitEnv
	return cmd
}

func (j *gitFactsJob) gitOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return commandOutput(j.gitCommand(ctx, dir, args...), args[0])
}

// fetchOutput runs git fetch with args, with the GitHub token as it is right before the fetch:
// the token file's minter replaces an installation token before it expires, and a run, a
// backfill's above all, can outlast one.
func (j *gitFactsJob) fetchOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	token, err := j.github.token.get()
	if err != nil {
		return nil, err
	}
	cmd := j.gitCommand(ctx, dir, append([]string{"fetch"}, args...)...)
	if token != "" {
		cmd.Env = gitEnvironment(j.home, token)
	}
	return commandOutput(cmd, "fetch")
}

func commandOutput(cmd *exec.Cmd, name string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", name, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

func (j *gitFactsJob) firstParentChain(ctx context.Context, dir, tip string) ([]codesurvival.Commit, error) {
	out, err := j.gitOutput(ctx, dir, "log", "--first-parent", "--reverse", "--format=%H %ct", tip)
	if err != nil {
		return nil, err
	}
	return parseFirstParentChain(out)
}

// isAncestor reports whether a is an ancestor of b, or b itself.
func (j *gitFactsJob) isAncestor(ctx context.Context, dir, a, b string) (bool, error) {
	var stderr bytes.Buffer
	cmd := j.gitCommand(ctx, dir, "merge-base", "--is-ancestor", a, b)
	cmd.Stderr = &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %w: %s", a, b, err, bytes.TrimSpace(stderr.Bytes()))
}

// mergeTree answers whether a merge of a and b conflicts, and the files that conflict, from git
// merge-tree --write-tree --name-only.
func (j *gitFactsJob) mergeTree(ctx context.Context, dir, a, b string) (bool, []string, error) {
	var stdout, stderr bytes.Buffer
	cmd := j.gitCommand(ctx, dir, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", a, b)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	conflicted := errors.As(err, &exit) && exit.ExitCode() == 1
	if err != nil && !conflicted {
		return false, nil, fmt.Errorf("git merge-tree %s %s: %w: %s", a, b, err, bytes.TrimSpace(stderr.Bytes()))
	}
	files := []string{}
	for i, field := range strings.Split(stdout.String(), "\x00") {
		if i > 0 && field != "" {
			files = append(files, field)
		}
	}
	return conflicted, files, nil
}

// pullRequestInSubject reads the pull request a base commit's subject names, as a squash merge's
// "Title (#N)" or a merge commit's "Merge pull request #N from …"; 0 where it names none.
var (
	mergeSubject  = regexp.MustCompile(`^Merge pull request #(\d+)\b`)
	squashSubject = regexp.MustCompile(`\(#(\d+)\)`)
)

func pullRequestInSubject(subject string) uint64 {
	if found := mergeSubject.FindStringSubmatch(subject); found != nil {
		n, _ := strconv.ParseUint(found[1], 10, 64)
		return n
	}
	if found := squashSubject.FindAllStringSubmatch(subject, -1); found != nil {
		n, _ := strconv.ParseUint(found[len(found)-1][1], 10, 64)
		return n
	}
	return 0
}

// baseCommits answers a row for each new first-parent commit of the base: each after the last ok
// run's tip where the chain still holds it, else each the chain holds with a committer time at or
// after backfillFrom.
func (j *gitFactsJob) baseCommits(ctx context.Context, r *gitRun, read *repoRead, last lastGitRun, backfillFrom time.Time) ([]gitBaseCommitRow, error) {
	from := len(read.chain)
	want := map[string]bool{}
	if i, ok := read.index[last.Tip]; ok && last.Tip != "" {
		for _, commit := range read.chain[i+1:] {
			want[commit.SHA] = true
		}
		from = i + 1
	} else {
		for i, commit := range read.chain {
			if !commit.CommittedAt.Before(backfillFrom) {
				want[commit.SHA] = true
				from = min(from, i)
			}
		}
	}
	if len(want) == 0 {
		return nil, nil
	}
	revisions := read.tip
	if from > 0 {
		revisions = read.chain[from-1].SHA + ".." + read.tip
	}
	out, err := j.gitOutput(ctx, read.dir, "-c", "core.quotePath=false", "log", "--first-parent", "--diff-merges=first-parent",
		"--name-only", "--no-renames", "--format=%x01%H%x02%s", revisions)
	if err != nil {
		return nil, err
	}
	var rows []gitBaseCommitRow
	for record := range strings.SplitSeq(string(out), "\x01") {
		header, files, _ := strings.Cut(record, "\n")
		sha, subject, ok := strings.Cut(header, "\x02")
		if !ok || !want[sha] {
			continue
		}
		row := gitBaseCommitRow{Repo: read.repo.name, SHA: sha, CommittedAt: read.chain[read.index[sha]].CommittedAt.Format(millisLayout),
			PR: pullRequestInSubject(subject), Files: []string{}, RunAt: r.stamp}
		for name := range strings.Lines(files) {
			if name = strings.TrimRight(name, "\n"); name != "" {
				row.Files = append(row.Files, name)
			}
		}
		rows = append(rows, row)
	}
	if len(rows) != len(want) {
		return nil, fmt.Errorf("git log %s wrote %d of the %d new base commits", revisions, len(rows), len(want))
	}
	return rows, nil
}

// landedBase answers the commit a pull request head's merge base is taken against: the base's tip,
// or, for a head the base already holds, the first parent of the oldest first-parent commit of
// the base that holds it, the commit that landed it, so a pull request that landed by its own
// merge commit or by another's keeps its forward merges. "" where the base's root holds the head.
func (j *gitFactsJob) landedBase(ctx context.Context, read *repoRead, head string) (string, error) {
	onBase, err := j.isAncestor(ctx, read.dir, head, read.tip)
	if err != nil || !onBase {
		return read.tip, err
	}
	// The first-parent chain holds the head from one commit on: each holds the one before it.
	lo, hi := -1, len(read.chain)-1
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		holds, err := j.isAncestor(ctx, read.dir, head, read.chain[mid].SHA)
		if err != nil {
			return "", err
		}
		if holds {
			hi = mid
		} else {
			lo = mid
		}
	}
	if hi == 0 {
		return "", nil
	}
	return read.chain[hi-1].SHA, nil
}

// merges answers a row for each merge commit on the head's first-parent chain down to its merge
// base with landedBase. A merge already stored keeps its conflict facts: they depend on its
// parents alone.
func (j *gitFactsJob) merges(ctx context.Context, r *gitRun, read *repoRead, number uint64, head string, known map[string]storedMerge) ([]gitMergeRow, error) {
	if head == "" {
		return nil, fmt.Errorf("the fetch left no head")
	}
	target, err := j.landedBase(ctx, read, head)
	if err != nil {
		return nil, err
	}
	args := []string{"log", "--first-parent", "--merges", "--format=%H %ct %P", head}
	if target != "" {
		base, err := j.gitOutput(ctx, read.dir, "merge-base", head, target)
		var exit *exec.ExitError
		switch {
		case err == nil:
			args = append(args, "^"+strings.TrimSpace(string(base)))
		case !errors.As(err, &exit) || exit.ExitCode() != 1:
			return nil, err
		}
	}
	out, err := j.gitOutput(ctx, read.dir, args...)
	if err != nil {
		return nil, err
	}
	var rows []gitMergeRow
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			return nil, fmt.Errorf("git log wrote %q, not a merge commit, its committer time and parents", line)
		}
		seconds, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("git log wrote %q, not a merge commit, its committer time and parents", line)
		}
		sha, first, second := fields[0], fields[2], fields[3]
		onBase, err := j.isAncestor(ctx, read.dir, second, read.tip)
		if err != nil {
			return nil, err
		}
		conflicted, files := false, []string(nil)
		if stored, ok := known[sha]; ok {
			conflicted, files = stored.Conflicted == 1, stored.ConflictFiles
		} else if conflicted, files, err = j.mergeTree(ctx, read.dir, first, second); err != nil {
			return nil, err
		}
		rows = append(rows, gitMergeRow{Repo: read.repo.name, PR: number, SHA: sha, RunAt: r.stamp, HeadSHA: head,
			CommittedAt: time.Unix(seconds, 0).UTC().Format(millisLayout), SecondParent: second,
			SecondParentOnBase: boolByte(onBase), Conflicted: boolByte(conflicted), ConflictFiles: nonNil(files)})
	}
	return rows, nil
}

func boolByte(b bool) uint8 {
	if b {
		return 1
	}
	return 0
}

func nonNil(files []string) []string {
	if files == nil {
		return []string{}
	}
	return files
}

// conflicts answers a row for each open pull request of list: its head against the base's tip.
// Where its newest stored row said it did not conflict and it now does, onset_sha is the first
// base commit since the last run's tip that conflicts with the head, found by bisecting the
// first-parent commits between the two tips; "" where the head conflicts with the last run's tip
// too, or the chain no longer holds that tip.
func (j *gitFactsJob) conflicts(ctx context.Context, r *gitRun, read *repoRead, list []pullState, last lastGitRun) ([]gitConflictRow, error) {
	states, err := j.store.conflictStates(ctx, read.repo.name)
	if err != nil {
		return nil, fmt.Errorf("read the last conflict states: %w", err)
	}
	before := map[uint64]uint8{}
	for _, state := range states {
		before[state.PR] = state.Conflicted
	}
	var rows []gitConflictRow
	for _, p := range list {
		if p.state != "open" {
			continue
		}
		head := read.heads[p.number]
		conflicted, files, err := j.mergeTree(ctx, read.dir, read.tip, head)
		if err != nil {
			return nil, err
		}
		row := gitConflictRow{RunAt: r.stamp, Repo: read.repo.name, PR: p.number, HeadSHA: head, BaseTip: read.tip,
			Conflicted: boolByte(conflicted), Files: files}
		if was, ok := before[p.number]; ok && was == 0 && conflicted {
			if row.OnsetSHA, err = j.onset(ctx, read, head, last.Tip); err != nil {
				return nil, err
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// onset answers the first of the first-parent commits after lastTip up to the tip that conflicts
// with head. It reads them in order rather than bisecting: whether a commit conflicts with head
// can change back and forth along the chain, as when a later commit reverts the one that brought
// the conflict.
func (j *gitFactsJob) onset(ctx context.Context, read *repoRead, head, lastTip string) (string, error) {
	lo, ok := read.index[lastTip]
	if !ok || lastTip == "" {
		return "", nil
	}
	if conflicted, _, err := j.mergeTree(ctx, read.dir, lastTip, head); err != nil || conflicted {
		return "", err
	}
	for _, commit := range read.chain[lo+1:] {
		conflicted, _, err := j.mergeTree(ctx, read.dir, commit.SHA, head)
		if err != nil || conflicted {
			return commit.SHA, err
		}
	}
	return "", nil
}

// pairConflicts answers, for each tree root with at most pairLimit open pull requests of list,
// a row for each pair of their heads; a larger tree gets one row with pr_a = pr_b = 0. A store
// with no tree yet gets no row.
func (j *gitFactsJob) pairConflicts(ctx context.Context, r *gitRun, read *repoRead, list []pullState) ([]gitPairConflictRow, error) {
	if err := j.readRoots(ctx, r); err != nil {
		return nil, err
	}
	if !r.rootsAvailable {
		return nil, nil
	}
	roots := r.roots[read.repo.name]
	byRoot := map[string][]uint64{}
	for _, p := range list {
		if root, ok := roots[p.number]; ok && p.state == "open" {
			byRoot[root] = append(byRoot[root], p.number)
		}
	}
	var rows []gitPairConflictRow
	for _, root := range slices.Sorted(maps.Keys(byRoot)) {
		open := byRoot[root]
		if len(open) > pairLimit {
			rows = append(rows, gitPairConflictRow{Repo: read.repo.name, Root: root, RunAt: r.stamp, Files: []string{}, OpenPRs: uint32(len(open))})
			continue
		}
		for a := range open {
			for b := a + 1; b < len(open); b++ {
				conflicted, files, err := j.mergeTree(ctx, read.dir, read.heads[open[a]], read.heads[open[b]])
				if err != nil {
					return nil, err
				}
				rows = append(rows, gitPairConflictRow{Repo: read.repo.name, Root: root, RunAt: r.stamp, PRA: open[a], PRB: open[b],
					Conflicted: boolByte(conflicted), Files: files, OpenPRs: uint32(len(open))})
			}
		}
	}
	return rows, nil
}

// readRoots reads, once per run, the tree root of each credited pull request of each listed
// project's issues.
func (j *gitFactsJob) readRoots(ctx context.Context, r *gitRun) error {
	if r.rootsRead {
		return nil
	}
	roots := map[string]map[uint64]string{}
	for _, project := range r.projects {
		got, available, err := j.store.pullRoots(ctx, project, r.stamp)
		if err != nil {
			return fmt.Errorf("read the tree roots of %s's pull requests: %w", project, err)
		}
		if !available {
			slog.Warn("git facts: the store has no events.git_pull_roots tree yet; the run writes no pair conflicts")
			r.rootsRead = true
			return nil
		}
		for _, root := range got {
			if roots[root.Repository] == nil {
				roots[root.Repository] = map[uint64]string{}
			}
			roots[root.Repository][root.Number] = root.Root
		}
	}
	r.roots, r.rootsRead, r.rootsAvailable = roots, true, true
	return nil
}

// review is one review by a reviewer login, from a stored review item, GitHub's reviews in the
// backfill, or an earlier run's events.git_return_fixes row.
type review struct {
	id        uint64
	login     string
	state     string // "approved" or "changes_requested"
	commit    string
	submitted int64
}

// returnFixes answers, for each changes-requested review of a reviewer login on a pull request of
// list, the lines changed from the review's commit H to N, the commit of that login's next
// approving or changes-requested review of the pull request, else its head. A login's reviews come
// from the stored review items, from GitHub's reviews in the backfill, and, for the reviews GitHub
// alone gave, from what the backfill stored of them: its events.git_return_fixes rows (changes
// requested) and its events.git_approvals rows (approved, with their login). So a later run reads
// the same sequence of reviews as the backfill, and keeps each endpoint a later review gave.
func (j *gitFactsJob) returnFixes(ctx context.Context, r *gitRun, read *repoRead, list []pullState, items []reviewItem,
	githubReviews map[uint64][]githubReview, approvals []storedApproval) ([]gitReturnFixRow, error) {
	logins := r.reviewers[read.repo.name]
	if len(logins) == 0 {
		return nil, nil
	}
	reviewed := map[uint64]map[uint64]review{}
	add := func(number uint64, rv review) {
		if !slices.Contains(logins, rv.login) || (rv.state != "approved" && rv.state != "changes_requested") || rv.commit == "" {
			return
		}
		if reviewed[number] == nil {
			reviewed[number] = map[uint64]review{}
		}
		if _, seen := reviewed[number][rv.id]; !seen {
			reviewed[number][rv.id] = rv
		}
	}
	for _, item := range items {
		if item.Action != "dismissed" {
			add(item.Number, review{id: item.ReviewID, login: item.Author, state: item.ReviewState, commit: item.CommitID, submitted: item.SubmittedMillis})
		}
	}
	for number, got := range githubReviews {
		for _, g := range got {
			add(number, review{id: g.ID, login: g.User.Login, state: strings.ToLower(g.State), commit: g.CommitID, submitted: g.SubmittedAt.UnixMilli()})
		}
	}
	stored, err := j.store.returnFixReviews(ctx, read.repo.name)
	if err != nil {
		return nil, fmt.Errorf("read the stored return fixes: %w", err)
	}
	for _, fix := range stored {
		add(fix.PR, review{id: fix.ReviewID, login: fix.Reviewer, state: "changes_requested", commit: fix.ReviewSHA, submitted: fix.ReviewedMillis})
	}
	for _, a := range approvals {
		add(a.PR, review{id: a.ReviewID, login: a.Reviewer, state: "approved", commit: a.ApprovedHead, submitted: a.ApprovedMillis})
	}
	var rows []gitReturnFixRow
	for _, p := range list {
		reviews := slices.SortedFunc(maps.Values(reviewed[p.number]), func(a, b review) int {
			return cmp.Or(cmp.Compare(a.submitted, b.submitted), cmp.Compare(a.id, b.id))
		})
		for i, rv := range reviews {
			if rv.state != "changes_requested" {
				continue
			}
			next := read.heads[p.number]
			for _, later := range reviews[i+1:] {
				if later.login == rv.login {
					next = later.commit
					break
				}
			}
			counts, ok, err := j.fixLines(ctx, read, rv.commit, next)
			if err != nil {
				return nil, fmt.Errorf("measure the fix after review %d of #%d: %w", rv.id, p.number, err)
			}
			if !ok {
				slog.Warn("git facts: a reviewed commit is not in the clone; its return fix is not written",
					"repository", read.repo.name, "pull_request", p.number, "review_id", rv.id, "commit", rv.commit, "next", next)
				continue
			}
			rows = append(rows, gitReturnFixRow{Repo: read.repo.name, PR: p.number, ReviewID: rv.id, Reviewer: rv.login,
				ReviewedAt: time.UnixMilli(rv.submitted).UTC().Format(millisLayout), ReviewSHA: rv.commit, NextSHA: next,
				Documents: counts.documents, Comments: counts.comments, Tests: counts.tests, Production: counts.production, RunAt: r.stamp})
		}
	}
	return rows, nil
}

type lineCounts struct{ documents, comments, tests, production uint32 }

var (
	documentPath = regexp.MustCompile(`(?i)\.(md|txt|rst)$`)
	testPath     = regexp.MustCompile(`(^|/)tests?/|testdata/|_test\.|(^|/)test_|\.test\.|\.e2e\.`)
)

// commentOpeners open a line the classes count as a comment, after its indentation.
var commentOpeners = []string{"//", "/*", "*", "#", "--", "(*", `"""`}

// commentOpenerMax is the length of the longest of commentOpeners: how many of a changed line's
// first non-blank bytes decide its class.
const commentOpenerMax = 3

// lineOpening collects a changed line's first non-blank bytes, as strings.TrimSpace leaves them,
// from the chunks git's patch is read in. It holds commentOpenerMax bytes of the opening, or one
// multi-byte rune if the opening starts with one, and, while still in the indentation, the start
// of one rune a chunk's end split: a few bytes, whatever the line's length.
type lineOpening struct {
	opening []byte
	carry   []byte
}

func (o *lineOpening) reset() { o.opening, o.carry = o.opening[:0], o.carry[:0] }

// known reports whether the opening holds as many bytes as decide the line's class.
func (o *lineOpening) known() bool { return len(o.opening) >= commentOpenerMax }

// add reads the line's next chunk: it skips each leading rune unicode.IsSpace names, a rune split
// across chunks included, then keeps bytes up to commentOpenerMax.
func (o *lineOpening) add(chunk []byte) {
	i := 0
	for len(o.opening) == 0 && i < len(chunk) {
		if len(o.carry) > 0 {
			for !utf8.FullRune(o.carry) && i < len(chunk) {
				o.carry = append(o.carry, chunk[i])
				i++
			}
			if !utf8.FullRune(o.carry) {
				return
			}
			if r, _ := utf8.DecodeRune(o.carry); !unicode.IsSpace(r) {
				o.opening = append(o.opening, o.carry...)
			}
			o.carry = o.carry[:0]
			continue
		}
		if !utf8.FullRune(chunk[i:]) {
			o.carry = append(o.carry, chunk[i:]...)
			return
		}
		r, size := utf8.DecodeRune(chunk[i:])
		if !unicode.IsSpace(r) {
			break
		}
		i += size
	}
	for ; i < len(chunk) && len(o.opening) < commentOpenerMax; i++ {
		o.opening = append(o.opening, chunk[i])
	}
}

// text answers the opening once the line has ended or the opening is known; a rune the line's
// end left split counts as its bytes.
func (o *lineOpening) text() string { return string(o.opening) + string(o.carry) }

// classify adds one changed line of path to counts: documents by path, then comments by the
// line's opening, then tests by path, then production.
func (c *lineCounts) classify(path, text string) {
	trimmed := strings.TrimSpace(text)
	switch {
	case documentPath.MatchString(path):
		c.documents++
	case slices.ContainsFunc(commentOpeners, func(opener string) bool { return strings.HasPrefix(trimmed, opener) }):
		c.comments++
	case testPath.MatchString(path):
		c.tests++
	default:
		c.production++
	}
}

// remoteLacks reports whether a fetch of one commit failed because the remote does not have it:
// git's upload-pack refuses the want as "not our ref", or as an unadvertised object. Any other
// failure, of the network, of the credential or of git, is not an answer about the commit.
func remoteLacks(err error) bool {
	return strings.Contains(err.Error(), "not our ref") || strings.Contains(err.Error(), "unadvertised object")
}

// fixLines counts each line added or removed by `git show -U0 -w` of each commit of
// `git rev-list --first-parent --no-merges from..to`, by class. It fetches either commit the clone
// lacks; ok is false where the remote answers that it does not have it, and any other failed fetch
// is an error.
func (j *gitFactsJob) fixLines(ctx context.Context, read *repoRead, from, to string) (lineCounts, bool, error) {
	for _, sha := range []string{from, to} {
		if _, err := j.gitOutput(ctx, read.dir, "cat-file", "-e", sha+"^{commit}"); err == nil {
			continue
		}
		if _, err := j.fetchOutput(ctx, read.dir, "--quiet", "--no-tags", "--no-write-fetch-head", "--", j.gitBase+"/"+read.repo.name+".git", sha); err != nil {
			if remoteLacks(err) {
				return lineCounts{}, false, nil
			}
			return lineCounts{}, false, err
		}
	}
	var counts lineCounts
	if from == to {
		return counts, true, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stderr bytes.Buffer
	cmd := j.gitCommand(ctx, read.dir, "-c", "core.quotePath=false", "log", "--first-parent", "--no-merges", "-p", "-U0", "-w",
		"--format=%x01%H", from+".."+to)
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return counts, false, err
	}
	if err := cmd.Start(); err != nil {
		return counts, false, err
	}
	// A changed line's class needs only its path and its first non-blank bytes, as many as the
	// longest comment opener, so git's patch is read in chunks and no line is held whole: a
	// generated one-line file, or a comment behind more indentation than a chunk, can be longer
	// than any buffer the job would hold. The opening of the line being read carries from one chunk
	// to the next, and the line is counted once, when its opening is known or the line ends.
	reader := bufio.NewReaderSize(stdout, 64<<10)
	var path, oldPath string
	inHunk, lineStart, changed := false, true, false
	var opening lineOpening
	for {
		chunk, err := reader.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !full && !errors.Is(err, io.EOF) {
			cancel()
			_ = cmd.Wait()
			return counts, false, err
		}
		body := bytes.TrimSuffix(chunk, []byte("\n"))
		if lineStart && len(body) > 0 {
			switch {
			case body[0] == '\x01', bytes.HasPrefix(body, []byte("diff --git ")):
				path, oldPath, inHunk = "", "", false
			case !inHunk && bytes.HasPrefix(body, []byte("--- ")):
				oldPath = diffPath(string(body[4:]), "a/")
			case !inHunk && bytes.HasPrefix(body, []byte("+++ ")):
				if path = diffPath(string(body[4:]), "b/"); path == "" {
					path = oldPath
				}
			case bytes.HasPrefix(body, []byte("@@")):
				inHunk = true
			case inHunk && (body[0] == '+' || body[0] == '-'):
				changed, body = true, body[1:]
				opening.reset()
			}
		}
		if changed {
			opening.add(body)
			if opening.known() || !full {
				counts.classify(path, opening.text())
				changed = false
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		lineStart = !full
	}
	if err := cmd.Wait(); err != nil {
		return counts, false, fmt.Errorf("git log %s..%s: %w: %s", from, to, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return counts, true, nil
}

// diffPath reads a ---/+++ header's path without its a/ or b/ prefix; "" for /dev/null.
func diffPath(name, prefix string) string {
	if strings.HasPrefix(name, `"`) {
		if unquoted, err := strconv.Unquote(name); err == nil {
			name = unquoted
		}
	}
	if name == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(name, prefix)
}

// approvalRows answers the events.git_approvals rows the store lacks: one for each approving
// review, with its login, from GitHub's reviews in the backfill (GitHub reports a dismissed
// approval as DISMISSED, so it is not written) and from the stored review items in state approved,
// and a row with dismissed = 1 for each approval a stored item with action dismissed names. It
// never asks GitHub. stored is what events.git_approvals holds.
func (j *gitFactsJob) approvalRows(repo codeRepository, items []reviewItem, githubReviews map[uint64][]githubReview, stored []storedApproval) []gitApprovalRow {
	have := make(map[uint64]storedApproval, len(stored))
	for _, a := range stored {
		have[a.ReviewID] = a
	}
	approved := map[uint64]gitApprovalRow{}
	for _, number := range slices.Sorted(maps.Keys(githubReviews)) {
		for _, g := range githubReviews[number] {
			if g.State == "APPROVED" {
				approved[g.ID] = gitApprovalRow{Repo: repo.name, PR: number, ReviewID: g.ID, Reviewer: g.User.Login,
					ApprovedAt: g.SubmittedAt.UTC().Format(millisLayout), ApprovedHead: g.CommitID}
			}
		}
	}
	dismissed := map[uint64]bool{}
	for _, item := range items {
		switch {
		case item.Action == "dismissed":
			dismissed[item.ReviewID] = true
		case item.ReviewState == "approved":
			approved[item.ReviewID] = gitApprovalRow{Repo: repo.name, PR: item.Number, ReviewID: item.ReviewID, Reviewer: item.Author,
				ApprovedAt: time.UnixMilli(item.SubmittedMillis).UTC().Format(millisLayout), ApprovedHead: item.CommitID}
		}
	}
	for id, a := range have {
		if _, ok := approved[id]; !ok {
			approved[id] = gitApprovalRow{Repo: repo.name, PR: a.PR, ReviewID: id, Reviewer: a.Reviewer,
				ApprovedAt: time.UnixMilli(a.ApprovedMillis).UTC().Format(millisLayout), ApprovedHead: a.ApprovedHead}
		}
	}
	var rows []gitApprovalRow
	for _, id := range slices.Sorted(maps.Keys(approved)) {
		row := approved[id]
		row.Dismissed = boolByte(dismissed[id])
		if kept, ok := have[id]; ok && kept.Dismissed >= row.Dismissed {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

type gitBaseCommitRow struct {
	Repo        string   `json:"repo"`
	SHA         string   `json:"sha"`
	CommittedAt string   `json:"committed_at"`
	PR          uint64   `json:"pr"`
	Files       []string `json:"files"`
	RunAt       string   `json:"run_at"`
}

type gitMergeRow struct {
	Repo               string   `json:"repo"`
	PR                 uint64   `json:"pr"`
	SHA                string   `json:"sha"`
	RunAt              string   `json:"run_at"`
	HeadSHA            string   `json:"head_sha"`
	CommittedAt        string   `json:"committed_at"`
	SecondParent       string   `json:"second_parent"`
	SecondParentOnBase uint8    `json:"second_parent_on_base"`
	Conflicted         uint8    `json:"conflicted"`
	ConflictFiles      []string `json:"conflict_files"`
}

type gitConflictRow struct {
	RunAt      string   `json:"run_at"`
	Repo       string   `json:"repo"`
	PR         uint64   `json:"pr"`
	HeadSHA    string   `json:"head_sha"`
	BaseTip    string   `json:"base_tip"`
	Conflicted uint8    `json:"conflicted"`
	Files      []string `json:"files"`
	OnsetSHA   string   `json:"onset_sha"`
}

type gitPairConflictRow struct {
	Repo       string   `json:"repo"`
	Root       string   `json:"root"`
	RunAt      string   `json:"run_at"`
	PRA        uint64   `json:"pr_a"`
	PRB        uint64   `json:"pr_b"`
	Conflicted uint8    `json:"conflicted"`
	Files      []string `json:"files"`
	OpenPRs    uint32   `json:"open_prs"`
}

type gitReturnFixRow struct {
	Repo       string `json:"repo"`
	PR         uint64 `json:"pr"`
	ReviewID   uint64 `json:"review_id"`
	Reviewer   string `json:"reviewer"`
	ReviewedAt string `json:"reviewed_at"`
	ReviewSHA  string `json:"review_sha"`
	NextSHA    string `json:"next_sha"`
	Documents  uint32 `json:"documents"`
	Comments   uint32 `json:"comments"`
	Tests      uint32 `json:"tests"`
	Production uint32 `json:"production"`
	RunAt      string `json:"run_at"`
}

type gitApprovalRow struct {
	Repo         string `json:"repo"`
	PR           uint64 `json:"pr"`
	ReviewID     uint64 `json:"review_id"`
	Reviewer     string `json:"reviewer"`
	ApprovedAt   string `json:"approved_at"`
	ApprovedHead string `json:"approved_head"`
	Dismissed    uint8  `json:"dismissed"`
}

// gitPRRunRow is an events.git_pr_runs row. StateAt is the time of the source of State, which
// runList compares a stored item's received_at with.
type gitPRRunRow struct {
	Repo    string `json:"repo"`
	PR      uint64 `json:"pr"`
	RunAt   string `json:"run_at"`
	HeadSHA string `json:"head_sha"`
	State   string `json:"state"`
	StateAt string `json:"state_at"`
}

type gitRunRow struct {
	Repo         string `json:"repo"`
	RunAt        string `json:"run_at"`
	Tip          string `json:"tip"`
	OK           uint8  `json:"ok"`
	Error        string `json:"error"`
	BackfillFrom string `json:"backfill_from"`
}
