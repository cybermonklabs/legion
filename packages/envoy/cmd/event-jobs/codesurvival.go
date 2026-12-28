package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/codesurvival"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

const dueWait = 48 * time.Hour

const listSlack = 24 * time.Hour

const millisLayout = "2006-01-02 15:04:05.000"

type codeSurvivalJob struct {
	store   codeStore
	github  githubClient
	gitBase string
	git     string
	gitEnv  []string
	home    string
	tempDir string
	now     func() time.Time
}

type codeStore interface {
	columns(ctx context.Context, tables []string) (map[string][]string, error)
	settle(ctx context.Context) error
	newestStamp(ctx context.Context, repository string) (int64, error)
	listedRepositories(ctx context.Context) ([]listedRepository, error)
	keptTip(ctx context.Context, repository string) (keptTip, error)
	storedPulls(ctx context.Context, repository string) ([]storedPull, error)
	mergedPulls(ctx context.Context, names []string) ([]pullMessage, error)
	githubCoverage(ctx context.Context, names []string) (githubCoverage, error)
	commitPulls(ctx context.Context, repository string) ([]commitPullRow, error)
	insert(ctx context.Context, table string, body []byte) error
}

var (
	readOnlyColumns = map[string][]string{
		"code_repository_list": {"project", "repository", "former_names", "start_at"},
		"code_run_stamps":      {"repository", "lines_at", "removals_at", "tips_at"},
		"github_pull_messages": {"repository", "number", "merged", "merge_commit_sha", "head_ref", "author", "title", "body", "body_truncated", "received_at"},
	}
	readTables  = []string{"code_commit_pulls", "code_line_versions", "code_repository_list", "code_run_stamps", "code_tips", "github_pull_messages"}
	writtenRows = map[string]any{"code_commit_pulls": commitPullRow{}, "code_line_versions": codeLinesRow{}, "code_removals": removalRow{}, "code_tips": codeTipRow{}}
)

type listedRepository struct {
	Project     string   `json:"project"`
	Repository  string   `json:"repository"`
	FormerNames []string `json:"former_names"`
	StartMillis int64    `json:"start_ms"`
}

type storedPull struct {
	PullRequest  uint64   `json:"pull_request"`
	MergeCommit  string   `json:"merge_commit"`
	MergedMillis int64    `json:"merged_ms"`
	HeadBranch   string   `json:"head_branch"`
	Login        string   `json:"login"`
	IssueKeys    []string `json:"issue_keys"`
	TrailerKeys  []string `json:"trailer_keys"`
	Gone         uint8    `json:"gone"`
}

type keptTip struct {
	Tip         string `json:"tip"`
	StartMillis int64  `json:"start_ms"`
}

type githubCoverage struct {
	Messages     uint64 `json:"messages"`
	OldestMillis int64  `json:"oldest_ms"`
}

func (c githubCoverage) trustedSince() (time.Time, bool) {
	if c.Messages == 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(c.OldestMillis).UTC(), true
}

type pullMessage struct {
	Number        uint64 `json:"number"`
	MergeCommit   string `json:"merge_commit_sha"`
	HeadRef       string `json:"head_ref"`
	Author        string `json:"author"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	BodyTruncated bool   `json:"body_truncated"`
}

type codeRepository struct {
	name  string
	names []string
	start time.Time
}

type pull struct {
	number         uint64
	headBranch     string
	login          string
	title, body    string
	truncated      bool
	resolved       bool
	keys, trailers []string
}

func runCodeSurvival(ctx context.Context) error {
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
	token, current, err := githubTokenSetting()
	if err != nil {
		return err
	}
	reserve, err := githubReserveSetting()
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp(workDir, "code-survival-home-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	store, err := newClickhouseCodeStore(ctx, endpoint, telemetry.Login{User: user, Password: password})
	if err != nil {
		return err
	}
	job := codeSurvivalJob{
		store:   store,
		github:  newTokenGitHubClient(envOr("GITHUB_API_URL", "https://api.github.com"), token, reserve, nil),
		gitBase: envOr("CODE_SURVIVAL_GIT_BASE", "https://github.com"),
		git:     "git",
		gitEnv:  gitEnvironment(home, current),
		home:    home,
		tempDir: workDir,
		now:     time.Now,
	}
	return job.run(ctx)
}

func githubTokenSetting() (githubToken, string, error) {
	if file := os.Getenv("GITHUB_TOKEN_FILE"); file != "" {
		token := githubToken{file: file}
		current, err := token.get()
		return token, current, err
	}
	value := os.Getenv("GITHUB_TOKEN")
	if value == "" {
		return githubToken{}, "", errors.New("GITHUB_TOKEN_FILE or GITHUB_TOKEN is required")
	}
	return githubToken{value: value}, value, nil
}

func readTokenFile(name string) (string, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return "", fmt.Errorf("read the GitHub token file: %w", err)
	}
	token := string(bytes.TrimSpace(data))
	if strings.HasPrefix(token, "{") {
		var envelope struct {
			Token string `json:"token"`
		}
		if json.Unmarshal([]byte(token), &envelope) != nil {
			return "", fmt.Errorf("the GitHub token file %s starts with { but holds no JSON object with a token string", name)
		}
		token = strings.TrimSpace(envelope.Token)
	}
	if token == "" {
		return "", fmt.Errorf("the GitHub token file %s holds no token", name)
	}
	if strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return "", fmt.Errorf("the GitHub token file %s holds a token with a space or a control character", name)
	}
	return token, nil
}

func (j *codeSurvivalJob) readToken() error {
	if j.github.token.file == "" {
		return nil
	}
	token, err := j.github.token.get()
	if err != nil {
		return err
	}
	j.gitEnv = gitEnvironment(j.home, token)
	return nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func gitEnvironment(home, token string) []string {
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0"}
	if token == "" {
		return env
	}
	credential := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	return append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+credential)
}

func (j *codeSurvivalJob) run(ctx context.Context) error {
	if err := j.checkStore(ctx); err != nil {
		return err
	}
	if err := j.store.settle(ctx); err != nil {
		return fmt.Errorf("settle the store before the run stamps: %w", err)
	}
	listed, err := j.store.listedRepositories(ctx)
	if err != nil {
		return fmt.Errorf("read the listed repositories: %w", err)
	}
	now := j.now().UTC()
	var failed []string
	for _, repo := range codeRepositories(listed) {
		err := j.measureRepository(ctx, repo, now)
		if err == nil {
			continue
		}
		var unconfirmed *unconfirmedInsert
		if errors.As(err, &unconfirmed) {
			return errors.Join(fmt.Errorf("code survival stopped at %s, before the repositories after it: %w", repo.name, err), failedRepositories(failed))
		}
		slog.Error("code survival: a repository failed", "repository", repo.name, "error", err)
		failed = append(failed, repo.name)
	}
	return failedRepositories(failed)
}

func failedRepositories(failed []string) error {
	if len(failed) == 0 {
		return nil
	}
	return fmt.Errorf("code survival failed for %s", strings.Join(failed, ", "))
}

type unconfirmedInsert struct {
	table string
	err   error
}

func (e *unconfirmedInsert) Error() string {
	return fmt.Sprintf("an insert into events.%s the store did not confirm: %v", e.table, e.err)
}

func (e *unconfirmedInsert) Unwrap() error { return e.err }

func (j *codeSurvivalJob) insert(ctx context.Context, table string, body []byte) error {
	if err := j.store.insert(ctx, table, body); err != nil {
		return &unconfirmedInsert{table: table, err: err}
	}
	return nil
}

func (j *codeSurvivalJob) checkStore(ctx context.Context) error {
	tables := slices.Concat(readTables, slices.Collect(maps.Keys(writtenRows)))
	slices.Sort(tables)
	tables = slices.Compact(tables)
	found, err := j.store.columns(ctx, tables)
	if err != nil {
		return fmt.Errorf("read the store's columns: %w", err)
	}
	return missingColumns(found, tables, writtenRows, readOnlyColumns)
}

func missingColumns(found map[string][]string, tables []string, written map[string]any, readOnly map[string][]string) error {
	var missing []error
	for _, table := range tables {
		columns, ok := found[table]
		if !ok {
			missing = append(missing, fmt.Errorf("the store has no events.%s that the job's login may use", table))
			continue
		}
		if row, isWritten := written[table]; isWritten {
			for _, column := range jsonColumns(row) {
				if !slices.Contains(columns, column) {
					missing = append(missing, fmt.Errorf("events.%s has no column %s, which the job writes", table, column))
				}
			}
		}
		for _, column := range readOnly[table] {
			if !slices.Contains(columns, column) {
				missing = append(missing, fmt.Errorf("events.%s has no column %s, which the job reads", table, column))
			}
		}
	}
	return errors.Join(missing...)
}

func jsonColumns(row any) []string {
	rowType := reflect.TypeOf(row)
	columns := make([]string, 0, rowType.NumField())
	for i := range rowType.NumField() {
		name, _, _ := strings.Cut(rowType.Field(i).Tag.Get("json"), ",")
		columns = append(columns, name)
	}
	return columns
}

func codeRepositories(listed []listedRepository) []codeRepository {
	byName := map[string]*codeRepository{}
	for _, row := range listed {
		start := time.UnixMilli(row.StartMillis).UTC()
		repo := byName[row.Repository]
		if repo == nil {
			repo = &codeRepository{name: row.Repository, names: []string{row.Repository}, start: start}
			byName[row.Repository] = repo
		}
		if start.Before(repo.start) {
			repo.start = start
		}
		for _, former := range row.FormerNames {
			if !slices.Contains(repo.names, former) {
				repo.names = append(repo.names, former)
			}
		}
	}
	repos := make([]codeRepository, 0, len(byName))
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		repos = append(repos, *byName[name])
	}
	return repos
}

func (j *codeSurvivalJob) measureRepository(ctx context.Context, repo codeRepository, now time.Time) error {
	if err := j.readToken(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(j.tempDir, "code-survival-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if _, err := j.gitOutput(ctx, j.tempDir, "clone", "--quiet", "--no-checkout", "--single-branch", "--", j.gitBase+"/"+repo.name+".git", dir); err != nil {
		return err
	}
	tipOut, err := j.gitOutput(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	tip := strings.TrimSpace(string(tipOut))
	chain, err := j.firstParentChain(ctx, dir, tip)
	if err != nil {
		return err
	}
	kept, err := j.store.keptTip(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the kept tip: %w", err)
	}
	stored, err := j.store.storedPulls(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the stored pull requests: %w", err)
	}
	answers, err := j.store.commitPulls(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read GitHub's stored answers for commits: %w", err)
	}
	messages, err := j.store.mergedPulls(ctx, repo.names)
	if err != nil {
		return fmt.Errorf("read the stored pull requests' messages: %w", err)
	}
	index := make(map[string]int, len(chain))
	for i, commit := range chain {
		index[commit.SHA] = i
	}
	changed := historyChanged(chain, index, kept, repo.start, stored)
	candidates, needed := commitsToRead(chain, index, stored, answers, messages, repo.start, now, changed)
	newest, err := j.store.newestStamp(ctx, repo.name)
	if err != nil {
		return fmt.Errorf("read the newest stamp of the repository's rows: %w", err)
	}
	countedAt := runStamp(now, newest).Format(millisLayout)
	facts, asked, err := j.pullFacts(ctx, repo, chain, needed, stored, answers, messages, countedAt)
	if err != nil {
		return err
	}
	m := measurement{repository: repo.name, countedAt: countedAt, chain: chain, index: index, facts: facts, stored: stored}
	var track []int
	track, m.measured = pullsToMeasure(chain, facts, candidates)
	if len(track) > 0 {
		if m.results, m.lo, err = j.replay(ctx, dir, chain, track); err != nil {
			return err
		}
	}
	lines, removals, gone, err := j.rows(ctx, m)
	if err != nil {
		return err
	}
	if len(removals) > 0 {
		if err := j.insert(ctx, "code_removals", removals); err != nil {
			return err
		}
	}
	if len(lines) > 0 {
		if err := j.insert(ctx, "code_line_versions", lines); err != nil {
			return err
		}
	}
	if tip != kept.Tip || repo.start.UnixMilli() != kept.StartMillis || len(lines) > 0 {
		body, err := json.Marshal(codeTipRow{Repository: repo.name, ReadAt: countedAt, Tip: tip, StartAt: repo.start.Format(millisLayout)})
		if err != nil {
			return err
		}
		if err := j.insert(ctx, "code_tips", append(body, '\n')); err != nil {
			return err
		}
	}
	slog.Info("code survival: repository measured", "repository", repo.name, "tip", tip, "measured", len(track), "gone", gone, "commits_asked", asked)
	return nil
}

type measurement struct {
	repository, countedAt string
	chain                 []codesurvival.Commit
	index                 map[string]int
	lo                    int
	results               []codesurvival.Result
	measured              map[int]*pull
	facts                 map[string]*pull
	stored                []storedPull
}

func (j *codeSurvivalJob) rows(ctx context.Context, m measurement) (lines, removals []byte, gone int, err error) {
	var linesBody, removalsBody bytes.Buffer
	linesOut, removalsOut := json.NewEncoder(&linesBody), json.NewEncoder(&removalsBody)
	for _, result := range m.results {
		i := m.lo + result.Index
		p := m.measured[i]
		if err := j.resolveKeys(ctx, m.repository, p); err != nil {
			return nil, nil, 0, err
		}
		for _, removal := range result.Removals {
			remover := m.chain[m.lo+removal.By]
			by := m.facts[remover.SHA]
			if by == nil {
				continue
			}
			if err := j.resolveKeys(ctx, m.repository, by); err != nil {
				return nil, nil, 0, err
			}
			if err := removalsOut.Encode(removalRow{Repository: m.repository, PullRequest: p.number, CountedAt: m.countedAt, Remover: by.number,
				RemoverMergeCommit: remover.SHA, RemoverMergedAt: remover.CommittedAt.Format(millisLayout), RemoverHeadBranch: by.headBranch,
				RemoverLogin: by.login, RemoverIssueKeys: by.keys, RemoverTrailerKeys: by.trailers, LinesRemoved: uint64(removal.Lines)}); err != nil {
				return nil, nil, 0, err
			}
		}
		if err := linesOut.Encode(codeLinesRow{Repository: m.repository, PullRequest: p.number, MergedAt: m.chain[i].CommittedAt.Format(millisLayout),
			CountedAt: m.countedAt, LinesAdded: uint64(result.Added), LinesSurvived: uint64(result.Standing), MergeCommit: m.chain[i].SHA,
			HeadBranch: p.headBranch, Login: p.login, IssueKeys: p.keys, TrailerKeys: p.trailers}); err != nil {
			return nil, nil, 0, err
		}
	}
	for _, row := range m.stored {
		if _, onChain := m.index[row.MergeCommit]; onChain || row.Gone != 0 {
			continue
		}
		gone++
		if err := linesOut.Encode(codeLinesRow{Repository: m.repository, PullRequest: row.PullRequest, MergedAt: time.UnixMilli(row.MergedMillis).UTC().Format(millisLayout),
			CountedAt: m.countedAt, MergeCommit: row.MergeCommit, HeadBranch: row.HeadBranch, Login: row.Login,
			IssueKeys: row.IssueKeys, TrailerKeys: row.TrailerKeys, Gone: 1}); err != nil {
			return nil, nil, 0, err
		}
	}
	return linesBody.Bytes(), removalsBody.Bytes(), gone, nil
}

func commitsToRead(chain []codesurvival.Commit, index map[string]int, stored []storedPull, answers []commitPullRow, messages []pullMessage,
	start, now time.Time, changed bool) (candidates, needed []int) {
	settled := make(map[string]bool, len(stored)+len(answers))
	if !changed {
		for _, row := range stored {
			settled[row.MergeCommit] = true
		}
	}
	merged := make(map[string]bool, len(messages))
	for _, message := range messages {
		merged[message.MergeCommit] = true
	}
	recovered := map[string]bool{}
	for _, answer := range answers {
		switch {
		case answer.PullRequest != 0:
		case merged[answer.Commit]:
			recovered[answer.Commit] = true
		default:
			settled[answer.Commit] = true
		}
	}
	var removers []int
	for i, commit := range chain {
		if commit.CommittedAt.After(start) && !now.Before(codesurvival.Mark(commit.CommittedAt).Add(dueWait)) && !settled[commit.SHA] {
			candidates = append(candidates, i)
			if recovered[commit.SHA] {
				removers = append(removers, i)
			}
		}
	}
	if changed || len(removers) > 0 {
		for _, row := range stored {
			if i, onChain := index[row.MergeCommit]; onChain && (changed || withinMark(chain, i, removers)) {
				candidates = append(candidates, i)
			}
		}
		slices.Sort(candidates)
		candidates = slices.Compact(candidates)
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	mark := latestMark(chain, candidates)
	for i := candidates[0]; i <= replayEnd(chain, mark); i++ {
		if !chain[i].CommittedAt.After(mark) {
			needed = append(needed, i)
		}
	}
	return candidates, needed
}

func withinMark(chain []codesurvival.Commit, cohort int, removers []int) bool {
	mark := codesurvival.Mark(chain[cohort].CommittedAt)
	return slices.ContainsFunc(removers, func(i int) bool { return i > cohort && !chain[i].CommittedAt.After(mark) })
}

func latestMark(chain []codesurvival.Commit, indexes []int) time.Time {
	var latest time.Time
	for _, i := range indexes {
		if mark := codesurvival.Mark(chain[i].CommittedAt); mark.After(latest) {
			latest = mark
		}
	}
	return latest
}

func replayEnd(chain []codesurvival.Commit, mark time.Time) int {
	last := len(chain) - 1
	for chain[last].CommittedAt.After(mark) {
		last--
	}
	return last
}

func pullsToMeasure(chain []codesurvival.Commit, facts map[string]*pull, candidates []int) ([]int, map[int]*pull) {
	var track []int
	measured := map[int]*pull{}
	for _, i := range candidates {
		if p := facts[chain[i].SHA]; p != nil {
			track = append(track, i)
			measured[i] = p
		}
	}
	return track, measured
}

func runStamp(now time.Time, newest int64) time.Time {
	if now.UnixMilli() > newest {
		return now.Truncate(time.Millisecond)
	}
	return time.UnixMilli(newest + 1).UTC()
}

func historyChanged(chain []codesurvival.Commit, index map[string]int, kept keptTip, start time.Time, stored []storedPull) bool {
	if kept.Tip == "" {
		return false
	}
	if kept.StartMillis != start.UnixMilli() {
		return true
	}
	k, ok := index[kept.Tip]
	if !ok {
		return true
	}
	var latestMark time.Time
	for _, row := range stored {
		if row.Gone != 0 {
			if _, back := index[row.MergeCommit]; back {
				return true
			}
			continue
		}
		if mark := codesurvival.Mark(time.UnixMilli(row.MergedMillis)); mark.After(latestMark) {
			latestMark = mark
		}
	}
	for _, commit := range chain[k+1:] {
		if !commit.CommittedAt.After(latestMark) {
			return true
		}
	}
	return false
}

func (j *codeSurvivalJob) pullFacts(ctx context.Context, repo codeRepository, chain []codesurvival.Commit, needed []int, stored []storedPull,
	answers []commitPullRow, messages []pullMessage, readAt string) (map[string]*pull, int, error) {
	facts := map[string]*pull{}
	if len(needed) == 0 {
		return facts, 0, nil
	}
	need := make(map[string]bool, len(needed))
	for _, i := range needed {
		need[chain[i].SHA] = true
	}
	for _, message := range messages {
		if need[message.MergeCommit] {
			facts[message.MergeCommit] = &pull{number: message.Number, headBranch: message.HeadRef, login: message.Author,
				title: message.Title, body: message.Body, truncated: message.BodyTruncated}
		}
	}
	for _, row := range stored {
		if need[row.MergeCommit] && facts[row.MergeCommit] == nil {
			facts[row.MergeCommit] = &pull{number: row.PullRequest, headBranch: row.HeadBranch, login: row.Login, resolved: true,
				keys: row.IssueKeys, trailers: row.TrailerKeys}
		}
	}
	answered := make(map[string]bool, len(answers))
	for _, row := range answers {
		answered[row.Commit] = true
		if row.PullRequest != 0 && need[row.Commit] && facts[row.Commit] == nil {
			facts[row.Commit] = &pull{number: row.PullRequest, headBranch: row.HeadBranch, login: row.Login, resolved: true,
				keys: row.IssueKeys, trailers: row.TrailerKeys}
		}
	}
	var unknown []codesurvival.Commit
	for _, i := range needed {
		if commit := chain[i]; facts[commit.SHA] == nil && !answered[commit.SHA] {
			unknown = append(unknown, commit)
		}
	}
	if len(unknown) == 0 {
		return facts, 0, nil
	}
	asked, err := j.askGitHub(ctx, repo, unknown, facts, readAt)
	return facts, asked, err
}

const answerBatch, rowBatch = 500, 50_000

func (j *codeSurvivalJob) askGitHub(ctx context.Context, repo codeRepository, commits []codesurvival.Commit, facts map[string]*pull, readAt string) (int, error) {
	coverage, err := j.store.githubCoverage(ctx, repo.names)
	if err != nil {
		return 0, fmt.Errorf("read how far back the store holds GitHub's messages: %w", err)
	}
	trusted, trust := coverage.trustedSince()
	var listed, alone []codesurvival.Commit
	for _, commit := range commits {
		if !trust || !commit.CommittedAt.After(trusted) {
			listed = append(listed, commit)
		} else {
			alone = append(alone, commit)
		}
	}
	named := map[string]*pull{}
	if len(listed) > 0 {
		oldest := listed[0].CommittedAt
		for _, commit := range listed[1:] {
			if commit.CommittedAt.Before(oldest) {
				oldest = commit.CommittedAt
			}
		}
		for range 2 {
			read, err := j.github.mergedPulls(ctx, repo.name, oldest.Add(-listSlack))
			if err != nil {
				return 0, err
			}
			for sha, p := range read {
				if named[sha] == nil {
					named[sha] = p
				}
			}
		}
	}

	var body bytes.Buffer
	out := json.NewEncoder(&body)
	rows, batchAsked := 0, 0
	flush := func() error {
		if rows == 0 {
			return nil
		}
		err := j.insert(ctx, "code_commit_pulls", body.Bytes())
		body.Reset()
		rows, batchAsked = 0, 0
		return err
	}
	answer := func(commit codesurvival.Commit, p *pull) error {
		row := commitPullRow{Repository: repo.name, Commit: commit.SHA, IssueKeys: []string{}, TrailerKeys: []string{}, ReadAt: readAt}
		if p != nil {
			if err := j.resolveKeys(ctx, repo.name, p); err != nil {
				return err
			}
			facts[commit.SHA] = p
			row.PullRequest, row.HeadBranch, row.Login, row.IssueKeys, row.TrailerKeys = p.number, p.headBranch, p.login, p.keys, p.trailers
		}
		if err := out.Encode(row); err != nil {
			return err
		}
		rows++
		return nil
	}
	asked := 0
	var failed error
	for _, commit := range listed {
		if failed = answer(commit, named[commit.SHA]); failed != nil {
			break
		}
		if rows == rowBatch {
			if err := flush(); err != nil {
				return asked, err
			}
		}
	}
	for _, commit := range alone {
		if failed != nil {
			break
		}
		var p *pull
		if p, failed = j.github.commitPull(ctx, repo.name, commit.SHA); failed != nil {
			break
		}
		asked++
		batchAsked++
		if failed = answer(commit, p); failed != nil {
			break
		}
		if batchAsked == answerBatch || rows == rowBatch {
			if err := flush(); err != nil {
				return asked, err
			}
		}
	}
	if err := flush(); err != nil {
		return asked, errors.Join(failed, err)
	}
	return asked, failed
}

func (j *codeSurvivalJob) resolveKeys(ctx context.Context, repository string, p *pull) error {
	if p.resolved {
		return nil
	}
	if p.truncated {
		body, err := j.github.pullBody(ctx, repository, p.number)
		if err != nil {
			return err
		}
		p.body = body
	}
	p.keys, p.trailers = codesurvival.IssueKeys(p.title, p.body), codesurvival.TrailerKeys(p.body)
	p.title, p.body, p.resolved = "", "", true
	return nil
}

func (j *codeSurvivalJob) gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, j.git, args...)
	cmd.Dir = dir
	cmd.Env = j.gitEnv
	return cmd
}

func (j *codeSurvivalJob) gitOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := j.gitCommand(ctx, dir, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

func (j *codeSurvivalJob) firstParentChain(ctx context.Context, dir, tip string) ([]codesurvival.Commit, error) {
	out, err := j.gitOutput(ctx, dir, "log", "--first-parent", "--reverse", "--format=%H %ct", tip)
	if err != nil {
		return nil, err
	}
	return parseFirstParentChain(out)
}

func parseFirstParentChain(out []byte) ([]codesurvival.Commit, error) {
	var chain []codesurvival.Commit
	for line := range strings.Lines(string(out)) {
		sha, seconds, ok := strings.Cut(strings.TrimSpace(line), " ")
		at, err := strconv.ParseInt(seconds, 10, 64)
		if !ok || err != nil {
			return nil, fmt.Errorf("git log wrote %q, not a commit and its committer time", line)
		}
		chain = append(chain, codesurvival.Commit{SHA: sha, CommittedAt: time.Unix(at, 0).UTC()})
	}
	return chain, nil
}

func (j *codeSurvivalJob) replay(ctx context.Context, dir string, chain []codesurvival.Commit, track []int) ([]codesurvival.Result, int, error) {
	lo, hi := track[0], replayEnd(chain, latestMark(chain, track))
	revisions := chain[hi].SHA
	if lo > 0 {
		revisions = chain[lo-1].SHA + ".." + revisions
	}
	relative := make([]int, len(track))
	for n, i := range track {
		relative[n] = i - lo
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stderr bytes.Buffer
	cmd := j.gitCommand(ctx, dir, append(slices.Clip(codesurvival.LogArgs), revisions)...)
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	stream := newPatchStream(stdout)
	results, err := codesurvival.Measure(codesurvival.Input{
		Chain: chain[lo : hi+1],
		Track: relative,
		Patch: func(i int) ([]codesurvival.FileDiff, error) {
			return stream.read(chain[lo+i].SHA)
		},
	})
	if err == nil && stream.next != "" {
		err = fmt.Errorf("git log wrote commit %s past the range's end %s", stream.next, chain[hi].SHA)
	}
	if err != nil {
		cancel()
		_ = cmd.Wait()
		return nil, 0, fmt.Errorf("measure %s: %w", revisions, err)
	}
	if err := cmd.Wait(); err != nil {
		return nil, 0, fmt.Errorf("git log %s: %w: %s", revisions, err, bytes.TrimSpace(stderr.Bytes()))
	}
	return results, lo, nil
}

const patchBuffer = 1 << 16

type patchStream struct {
	r       *bufio.Reader
	started bool
	next    string
}

func newPatchStream(r io.Reader) *patchStream {
	return &patchStream{r: bufio.NewReaderSize(r, patchBuffer)}
}

func (s *patchStream) read(want string) ([]codesurvival.FileDiff, error) {
	if !s.started {
		s.started = true
		if n, err := s.scan(nil); err != nil {
			return nil, err
		} else if n > 0 {
			return nil, fmt.Errorf("git log wrote %d bytes before its first commit", n)
		}
	}
	if s.next != want {
		if s.next == "" {
			return nil, fmt.Errorf("git log ended before commit %s", want)
		}
		return nil, fmt.Errorf("git log wrote commit %s where the chain holds %s", s.next, want)
	}
	var diff codesurvival.DiffStream
	if _, err := s.scan(&diff); err != nil {
		return nil, err
	}
	return diff.Files()
}

func (s *patchStream) scan(diff *codesurvival.DiffStream) (int64, error) {
	s.next = ""
	var n int64
	lineStart := true
	for {
		chunk, err := s.r.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !full && !errors.Is(err, io.EOF) {
			return n, err
		}
		if lineStart && !full && len(chunk) > 0 && chunk[0] == '\x01' {
			s.next = string(bytes.TrimSpace(chunk[1:]))
			return n, nil
		}
		n += int64(len(chunk))
		if diff != nil && lineStart && len(chunk) > 0 {
			if err := diff.Line(bytes.TrimSuffix(chunk, []byte{'\n'})); err != nil {
				return n, err
			}
		}
		if err == io.EOF {
			return n, nil
		}
		lineStart = !full
	}
}

type codeLinesRow struct {
	Project       string   `json:"project"`
	Repository    string   `json:"repository"`
	PullRequest   uint64   `json:"pull_request"`
	MergedAt      string   `json:"merged_at"`
	CountedAt     string   `json:"counted_at"`
	LinesAdded    uint64   `json:"lines_added"`
	LinesSurvived uint64   `json:"lines_survived"`
	MergeCommit   string   `json:"merge_commit"`
	HeadBranch    string   `json:"head_branch"`
	Login         string   `json:"login"`
	IssueKeys     []string `json:"issue_keys"`
	TrailerKeys   []string `json:"trailer_keys"`
	Gone          uint8    `json:"gone"`
}

type removalRow struct {
	Repository         string   `json:"repository"`
	PullRequest        uint64   `json:"pull_request"`
	CountedAt          string   `json:"counted_at"`
	Remover            uint64   `json:"remover"`
	RemoverMergeCommit string   `json:"remover_merge_commit"`
	RemoverMergedAt    string   `json:"remover_merged_at"`
	RemoverHeadBranch  string   `json:"remover_head_branch"`
	RemoverLogin       string   `json:"remover_login"`
	RemoverIssueKeys   []string `json:"remover_issue_keys"`
	RemoverTrailerKeys []string `json:"remover_trailer_keys"`
	LinesRemoved       uint64   `json:"lines_removed"`
}

type codeTipRow struct {
	Repository string `json:"repository"`
	ReadAt     string `json:"read_at"`
	Tip        string `json:"tip"`
	StartAt    string `json:"start_at"`
}

type commitPullRow struct {
	Repository  string   `json:"repository"`
	Commit      string   `json:"commit"`
	PullRequest uint64   `json:"pull_request"`
	HeadBranch  string   `json:"head_branch"`
	Login       string   `json:"login"`
	IssueKeys   []string `json:"issue_keys"`
	TrailerKeys []string `json:"trailer_keys"`
	ReadAt      string   `json:"read_at"`
}
