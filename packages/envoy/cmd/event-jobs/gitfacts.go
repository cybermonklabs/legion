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

var gitBackfillSince = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

const pairLimit = 60

const fetchBatch = 200

const errorLimit = 2000

type gitFactsJob struct {
	store       gitStore
	github      githubClient
	gitBase     string
	git         string
	gitEnv      []string
	home        string
	workDir     string
	backfillPRs map[string][]uint64
	now         func() time.Time
	pairLimit   int
}

type gitStore interface {
	columns(ctx context.Context, tables []string) (map[string][]string, error)
	readMergeQuorum(ctx context.Context) error
	listedRepositories(ctx context.Context) ([]listedRepository, error)
	reviewApps(ctx context.Context) ([]reviewApp, error)
	lastRun(ctx context.Context, repository string) (lastGitRun, error)
	pullItems(ctx context.Context, repository string) ([]pullItem, error)
	reviewItems(ctx context.Context, repository string) ([]reviewItem, error)
	firstItem(ctx context.Context, repository string) (int64, error)
	prRuns(ctx context.Context, repository string) ([]prRun, error)
	conflictStates(ctx context.Context, repository string) ([]conflictState, error)
	storedMerges(ctx context.Context, repository string) ([]storedMerge, error)
	returnFixReviews(ctx context.Context, repository string) ([]storedReturnFix, error)
	approvals(ctx context.Context, repository string) ([]storedApproval, error)
	pullRoots(ctx context.Context, project, at string) (roots []pullRoot, available bool, err error)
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

type pullItem struct {
	Number         uint64 `json:"number"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	ReceivedMillis int64  `json:"received_ms"`
}

func (p pullItem) found() string {
	if p.Merged {
		return "merged"
	}
	return strings.ToLower(p.State)
}

type reviewItem struct {
	Number          uint64 `json:"number"`
	ReviewID        uint64 `json:"review_id"`
	Action          string `json:"action"`
	ReviewState     string `json:"review_state"`
	CommitID        string `json:"commit_id"`
	Author          string `json:"author"`
	SubmittedMillis int64  `json:"submitted_ms"`
}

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

type gitRun struct {
	at             time.Time
	stamp          string
	projects       []string
	reviewers      map[string][]string
	roots          map[string]map[uint64]string
	rootsRead      bool
	rootsAvailable bool
}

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

type pullState struct {
	number  uint64
	state   string
	stateAt time.Time
	created time.Time
}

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
	fixes, err := j.store.returnFixReviews(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the stored return fixes: %w", err)
	}
	approvals, err := j.store.approvals(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the stored approvals: %w", err)
	}
	backfill := last.RunMillis == 0
	var list []pullState
	var backfillFrom time.Time
	githubReviews := map[uint64][]githubReview{}
	if backfill {
		if list, backfillFrom, err = j.backfillList(ctx, repo, r.at); err != nil {
			return err
		}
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
		list = runList(items, runs, unwrittenReviews(r.reviewers[repo.name], reviews, fixes, approvals))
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
	fixRows, err := j.returnFixes(ctx, r, read, list, reviews, githubReviews, fixes, approvals)
	if err != nil {
		return err
	}
	approvalRows := j.approvalRows(repo, reviews, githubReviews, approvals)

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

func rowsBody[T any](rows []T) []byte {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	for _, row := range rows {
		_ = encoder.Encode(row)
	}
	return body.Bytes()
}

func runList(items []pullItem, runs []prRun, reviewed map[uint64]bool) []pullState {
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
		if _, applied := states[number]; !applied && (run.State == "open" || reviewed[number]) {
			states[number] = pullState{number: number, state: run.State, stateAt: time.UnixMilli(run.StateMillis).UTC()}
		}
	}
	list := make([]pullState, 0, len(states))
	for _, number := range slices.Sorted(maps.Keys(states)) {
		list = append(list, states[number])
	}
	return list
}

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

func (j *gitFactsJob) mergeTree(ctx context.Context, dir, a, b string) (string, bool, []string, error) {
	var stdout, stderr bytes.Buffer
	cmd := j.gitCommand(ctx, dir, "merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", a, b)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	conflicted := errors.As(err, &exit) && exit.ExitCode() == 1
	if err != nil && !conflicted {
		return "", false, nil, fmt.Errorf("git merge-tree %s %s: %w: %s", a, b, err, bytes.TrimSpace(stderr.Bytes()))
	}
	tree, rest, _ := strings.Cut(stdout.String(), "\x00")
	files := []string{}
	for field := range strings.SplitSeq(rest, "\x00") {
		if field != "" {
			files = append(files, field)
		}
	}
	return tree, conflicted, files, nil
}

func (j *gitFactsJob) mergeBase(ctx context.Context, dir, a, b string) (string, error) {
	out, err := j.gitOutput(ctx, dir, "merge-base", a, b)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return strings.TrimSpace(string(out)), err
}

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
	out, err := j.gitOutput(ctx, read.dir, "log", "-z", "--first-parent", "--diff-merges=first-parent",
		"--name-only", "--no-renames", "--format=%x00%H%x00%s", revisions)
	if err != nil {
		return nil, err
	}
	var rows []gitBaseCommitRow
	fields := strings.Split(string(out), "\x00")
	for i := 0; i+2 < len(fields) && fields[i] == ""; {
		sha, subject := fields[i+1], fields[i+2]
		files := []string{}
		for i += 3; i < len(fields) && fields[i] != ""; i++ {
			files = append(files, fields[i])
		}
		if len(files) > 0 {
			files[0] = strings.TrimPrefix(files[0], "\n")
		}
		if want[sha] {
			rows = append(rows, gitBaseCommitRow{Repo: read.repo.name, SHA: sha, CommittedAt: read.chain[read.index[sha]].CommittedAt.Format(millisLayout),
				PR: pullRequestInSubject(subject), Files: files, RunAt: r.stamp})
		}
	}
	if len(rows) != len(want) {
		return nil, fmt.Errorf("git log %s wrote %d of the %d new base commits", revisions, len(rows), len(want))
	}
	return rows, nil
}

func (j *gitFactsJob) landedBase(ctx context.Context, read *repoRead, head string) (string, error) {
	onBase, err := j.isAncestor(ctx, read.dir, head, read.tip)
	if err != nil || !onBase {
		return read.tip, err
	}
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
		base, err := j.mergeBase(ctx, read.dir, head, target)
		if err != nil {
			return nil, err
		}
		if base != "" {
			args = append(args, "^"+base)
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
		} else if _, conflicted, files, err = j.mergeTree(ctx, read.dir, first, second); err != nil {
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
		_, conflicted, files, err := j.mergeTree(ctx, read.dir, read.tip, head)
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

func (j *gitFactsJob) onset(ctx context.Context, read *repoRead, head, lastTip string) (string, error) {
	lo, ok := read.index[lastTip]
	if !ok || lastTip == "" {
		return "", nil
	}
	if _, conflicted, _, err := j.mergeTree(ctx, read.dir, lastTip, head); err != nil || conflicted {
		return "", err
	}
	for _, commit := range read.chain[lo+1:] {
		_, conflicted, _, err := j.mergeTree(ctx, read.dir, commit.SHA, head)
		if err != nil || conflicted {
			return commit.SHA, err
		}
	}
	return "", nil
}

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
		limit := j.pairLimit
		if limit == 0 {
			limit = pairLimit
		}
		if len(open) > limit {
			rows = append(rows, gitPairConflictRow{Repo: read.repo.name, Root: root, RunAt: r.stamp, Files: []string{}, OpenPRs: uint32(len(open))})
			continue
		}
		for a := range open {
			for b := a + 1; b < len(open); b++ {
				_, conflicted, files, err := j.mergeTree(ctx, read.dir, read.heads[open[a]], read.heads[open[b]])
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

type review struct {
	id        uint64
	login     string
	state     string
	commit    string
	submitted int64
}

func (item reviewItem) review() review {
	return review{id: item.ReviewID, login: item.Author, state: item.ReviewState, commit: item.CommitID, submitted: item.SubmittedMillis}
}

func (rv review) counted(logins []string) bool {
	return slices.Contains(logins, rv.login) && (rv.state == "approved" || rv.state == "changes_requested") && rv.commit != ""
}

func unwrittenReviews(logins []string, items []reviewItem, fixes []storedReturnFix, approvals []storedApproval) map[uint64]bool {
	written := make(map[uint64]bool, len(fixes)+len(approvals))
	for _, fix := range fixes {
		written[fix.ReviewID] = true
	}
	for _, a := range approvals {
		written[a.ReviewID] = true
	}
	prs := map[uint64]bool{}
	for _, item := range items {
		if item.Action != "dismissed" && !written[item.ReviewID] && item.review().counted(logins) {
			prs[item.Number] = true
		}
	}
	return prs
}

func (j *gitFactsJob) returnFixes(ctx context.Context, r *gitRun, read *repoRead, list []pullState, items []reviewItem,
	githubReviews map[uint64][]githubReview, fixes []storedReturnFix, approvals []storedApproval) ([]gitReturnFixRow, error) {
	logins := r.reviewers[read.repo.name]
	if len(logins) == 0 {
		return nil, nil
	}
	reviewed := map[uint64]map[uint64]review{}
	add := func(number uint64, rv review) {
		if !rv.counted(logins) {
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
			add(item.Number, item.review())
		}
	}
	for number, got := range githubReviews {
		for _, g := range got {
			add(number, review{id: g.ID, login: g.User.Login, state: strings.ToLower(g.State), commit: g.CommitID, submitted: g.SubmittedAt.UnixMilli()})
		}
	}
	for _, fix := range fixes {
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

var commentOpeners = []string{"//", "/*", "*", "#", "--", "(*", `"""`}

const commentOpenerMax = 3

type lineOpening struct {
	opening []byte
	carry   []byte
}

func (o *lineOpening) reset() { o.opening, o.carry = o.opening[:0], o.carry[:0] }

func (o *lineOpening) known() bool { return len(o.opening) >= commentOpenerMax }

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

func (o *lineOpening) text() string { return string(o.opening) + string(o.carry) }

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

func remoteLacks(err error) bool {
	return strings.Contains(err.Error(), "not our ref") || strings.Contains(err.Error(), "unadvertised object")
}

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
	if from == to {
		return lineCounts{}, true, nil
	}
	before, after, err := j.fixEnds(ctx, read, from, to)
	if err != nil {
		return lineCounts{}, false, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stderr bytes.Buffer
	cmd := j.gitCommand(ctx, read.dir, "diff", "--raw", "-p", "-z", "--no-abbrev", "--full-index", "-U0", "-w", before, after)
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return lineCounts{}, false, err
	}
	if err := cmd.Start(); err != nil {
		return lineCounts{}, false, err
	}
	counts, err := countFixLines(bufio.NewReaderSize(stdout, 64<<10))
	if err != nil {
		cancel()
		_ = cmd.Wait()
		return counts, false, err
	}
	if err := cmd.Wait(); err != nil {
		return counts, false, fmt.Errorf("git diff %s %s: %w: %s", before, after, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return counts, true, nil
}

// fixEnds returns the two revisions whose diff is the fix from the reviewed commit to the later one. Each commit's
// base is its merge base with the default branch as it was before the later commit landed. When the two bases differ,
// after a rebase, a force-push onto another base or a forward merge, the job merges the two bases into one commit and
// replays each commit onto it with git merge-tree, so both bases' changes are on both sides and cancel out, whether
// one base holds the other or neither does.
// The two commits are compared as they are when the later one is on the default branch's first-parent line, landed
// by a fast-forward, where git cannot tell the pull request's own commits from the default branch's; and when the
// read has no default-branch tip or a commit has no merge base with it.
func (j *gitFactsJob) fixEnds(ctx context.Context, read *repoRead, reviewed, later string) (string, string, error) {
	if _, fastForward := read.index[later]; read.tip == "" || fastForward {
		return reviewed, later, nil
	}
	target, err := j.landedBase(ctx, read, later)
	if err != nil || target == "" {
		return reviewed, later, err
	}
	reviewedBase, err := j.mergeBase(ctx, read.dir, reviewed, target)
	if err != nil {
		return "", "", err
	}
	laterBase, err := j.mergeBase(ctx, read.dir, later, target)
	if err != nil || reviewedBase == "" || laterBase == "" || reviewedBase == laterBase {
		return reviewed, later, err
	}
	union, err := j.unionCommit(ctx, read.dir, reviewedBase, laterBase)
	if err != nil {
		return "", "", err
	}
	before, _, _, err := j.mergeTree(ctx, read.dir, union, reviewed)
	if err != nil {
		return "", "", err
	}
	after, _, _, err := j.mergeTree(ctx, read.dir, union, later)
	return before, after, err
}

// unionCommit writes a merge commit of the two bases, with both as parents, so that git merge-tree replays a commit
// onto it from that commit's own base. Its fixed author, committer and dates give the same commit each time.
func (j *gitFactsJob) unionCommit(ctx context.Context, dir, a, b string) (string, error) {
	tree, _, _, err := j.mergeTree(ctx, dir, a, b)
	if err != nil {
		return "", err
	}
	cmd := j.gitCommand(ctx, dir, "commit-tree", tree, "-p", a, "-p", b, "-m", "git facts: the union of two bases")
	cmd.Env = append(slices.Clip(cmd.Env), "GIT_AUTHOR_NAME=git facts", "GIT_AUTHOR_EMAIL=git-facts@invalid",
		"GIT_AUTHOR_DATE=@0 +0000", "GIT_COMMITTER_NAME=git facts", "GIT_COMMITTER_EMAIL=git-facts@invalid", "GIT_COMMITTER_DATE=@0 +0000")
	out, err := commandOutput(cmd, "commit-tree")
	return strings.TrimSpace(string(out)), err
}

func countFixLines(reader *bufio.Reader) (lineCounts, error) {
	var counts lineCounts
	names, err := diffNames(reader)
	if err != nil {
		return counts, err
	}
	var path string
	inHunk, lineStart, changed := false, true, false
	var opening lineOpening
	for {
		chunk, err := reader.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !full && !errors.Is(err, io.EOF) {
			return counts, err
		}
		body := bytes.TrimSuffix(chunk, []byte("\n"))
		if lineStart && len(body) > 0 {
			switch {
			case bytes.HasPrefix(body, []byte("diff --git ")):
				path, inHunk = "", false
			case !inHunk && bytes.HasPrefix(body, []byte("index ")):
				blobs, _, _ := strings.Cut(string(body[len("index "):]), " ")
				queue := names[blobs]
				if len(queue) == 0 {
					return counts, fmt.Errorf("git diff wrote a patch of %s, which its raw output does not name", blobs)
				}
				path, names[blobs] = queue[0], queue[1:]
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
	return counts, nil
}

// diffNames reads the raw records git diff --raw -z writes before its patch: each changed file's exact name, keyed by
// the blobs its patch's index line names. Git writes the patch of a file that turns into a symlink or a submodule, or
// back, as a deletion and a creation.
func diffNames(reader *bufio.Reader) (map[string][]string, error) {
	names := map[string][]string{}
	for {
		record, err := reader.ReadString(0)
		if (record == "" && errors.Is(err, io.EOF)) || record == "\x00" {
			return names, nil
		}
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(strings.TrimSuffix(record, "\x00"))
		if len(fields) != 5 || !strings.HasPrefix(fields[0], ":") {
			return nil, fmt.Errorf("git diff wrote %q, not a raw diff record", record)
		}
		name, err := reader.ReadString(0)
		if status := fields[4][0]; err == nil && (status == 'R' || status == 'C') {
			name, err = reader.ReadString(0)
		}
		if err != nil {
			return nil, err
		}
		old, current := fields[2], fields[3]
		keys := []string{old + ".." + current}
		if fields[4] == "T" {
			none := strings.Repeat("0", len(old))
			keys = []string{old + ".." + none, none + ".." + current}
		}
		for _, key := range keys {
			names[key] = append(names[key], strings.TrimSuffix(name, "\x00"))
		}
	}
}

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
