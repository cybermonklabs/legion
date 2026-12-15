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
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/codesurvival"
)

// dueWait is how long after its mark a pull request waits before it is written: a commit with a
// committer time before the mark can still land on the branch after it.
const dueWait = 48 * time.Hour

// sinceSlack is how far before the kept tip's read a run looks again for commits at or before
// that tip that came due: one can come due while that run reads the branch.
const sinceSlack = 24 * time.Hour

// listSlack is how far before the oldest commit it looks for the GitHub list reaches: GitHub's
// updated_at is at or after its merged_at, which a merge commit's committer time can lead.
const listSlack = 24 * time.Hour

// codeSurvivalJob measures, for each repository a project lists, how many lines each merged pull
// request added and how many of them stand at its mark, and writes the counts to the store.
type codeSurvivalJob struct {
	store   codeStore
	github  githubClient
	gitBase string
	git     string
	gitEnv  []string
	tempDir string
	now     func() time.Time
}

// codeStore is what the job reads from and writes to the store.
type codeStore interface {
	// listedRepositories answers the rows of the list's highest version.
	listedRepositories(ctx context.Context) ([]listedRepository, error)
	// keptTip answers the repository's newest code_tips row, a zero keptTip where it has none.
	keptTip(ctx context.Context, repository string) (keptTip, error)
	// storedPulls answers each pull request's newest code_lines row of the repository.
	storedPulls(ctx context.Context, repository string) ([]storedPull, error)
	// mergedPulls answers, per pull request number, the newest stored merged pr message of a
	// repository named by one of names.
	mergedPulls(ctx context.Context, names []string) ([]busPull, error)
	// githubCoverage answers how far back the store holds the GitHub messages of a repository
	// named by one of names.
	githubCoverage(ctx context.Context, names []string) (githubCoverage, error)
	// commitPulls answers, per commit, the newest of GitHub's answers the store holds for the
	// repository.
	commitPulls(ctx context.Context, repository string) ([]commitPullRow, error)
	insert(ctx context.Context, table string, body []byte) error
}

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

// keptTip is the tip a run read and when. The run writes it last, so every commit at or before it
// that was due by then was examined.
type keptTip struct {
	Tip        string `json:"tip"`
	ReadMillis int64  `json:"read_ms"`
}

// githubCoverage is the count of a repository's stored GitHub messages, the publish time of the
// oldest, and the found_at of the newest gap row, before which the store may have lost some.
type githubCoverage struct {
	Messages     uint64 `json:"messages"`
	OldestMillis int64  `json:"oldest_ms"`
	GapMillis    int64  `json:"gap_ms"`
}

// trustedSince answers the time after which the store holds every GitHub message of the
// repository, and false where it holds none.
func (c githubCoverage) trustedSince() (time.Time, bool) {
	if c.Messages == 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(max(c.OldestMillis, c.GapMillis)).UTC(), true
}

// busPull holds the fields of a GitHub pr message's payload the job reads, each a string as the
// payload carries it.
type busPull struct {
	Number        string `json:"number"`
	MergeCommit   string `json:"merge_commit_sha"`
	HeadRef       string `json:"head_ref"`
	Author        string `json:"author"`
	Title         string `json:"title"`
	Body          string `json:"body"`
	BodyTruncated string `json:"body_truncated"`
}

// codeRepository is one repository to measure: its name, the names it had before, and the
// earliest start any project that lists it gives.
type codeRepository struct {
	name  string
	names []string
	start time.Time
}

// pull is one merged pull request. Its title and body are read only for its keys, and dropped once
// they are taken.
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
	replicas := splitList(os.Getenv("CLICKHOUSE_URLS"))
	if len(replicas) == 0 {
		return errors.New("CLICKHOUSE_URLS is required")
	}
	token := os.Getenv("GITHUB_TOKEN")
	job := codeSurvivalJob{
		store: &clickhouseCodeStore{clickhouse{urls: replicas, user: os.Getenv("CLICKHOUSE_USER"), password: os.Getenv("CLICKHOUSE_PASSWORD"),
			client: &http.Client{Timeout: 5 * time.Minute}}},
		github:  githubClient{base: envOr("GITHUB_API_URL", "https://api.github.com"), token: token, client: &http.Client{Timeout: time.Minute}},
		gitBase: envOr("CODE_SURVIVAL_GIT_BASE", "https://github.com"),
		git:     "git",
		gitEnv:  gitEnvironment(os.Environ(), token),
		tempDir: os.TempDir(),
		now:     time.Now,
	}
	return job.run(ctx)
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// gitEnvironment is base with the token, where there is one, as an HTTP header of git's own
// configuration: on a command line or in a URL it would show in the process list and in git's
// error messages. A pair the environment already holds keeps its index.
func gitEnvironment(base []string, token string) []string {
	env := append(slices.Clip(base), "GIT_TERMINAL_PROMPT=0")
	if token == "" {
		return env
	}
	count := 0
	for _, entry := range base {
		if value, ok := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); ok {
			count, _ = strconv.Atoi(value)
		}
	}
	credential := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
	index := strconv.Itoa(count)
	return append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(count+1),
		"GIT_CONFIG_KEY_"+index+"=http.extraHeader", "GIT_CONFIG_VALUE_"+index+"=Authorization: Basic "+credential)
}

func (j *codeSurvivalJob) run(ctx context.Context) error {
	listed, err := j.store.listedRepositories(ctx)
	if err != nil {
		return fmt.Errorf("read the listed repositories: %w", err)
	}
	now := j.now().UTC()
	var failed []string
	for _, repo := range codeRepositories(listed) {
		if err := j.measureRepository(ctx, repo, now); err != nil {
			slog.Error("code survival: a repository failed", "repository", repo.name, "error", err)
			failed = append(failed, repo.name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("code survival failed for %s", strings.Join(failed, ", "))
	}
	return nil
}

func codeRepositories(listed []listedRepository) []codeRepository {
	byName := map[string]*codeRepository{}
	for _, row := range listed {
		name := strings.ToLower(row.Repository)
		start := time.UnixMilli(row.StartMillis).UTC()
		repo := byName[name]
		if repo == nil {
			repo = &codeRepository{name: name, names: []string{name}, start: start}
			byName[name] = repo
		}
		if start.Before(repo.start) {
			repo.start = start
		}
		for _, former := range row.FormerNames {
			if former = strings.ToLower(former); !slices.Contains(repo.names, former) {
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
	index := make(map[string]int, len(chain))
	for i, commit := range chain {
		index[commit.SHA] = i
	}
	changed := historyChanged(chain, index, kept.Tip, stored)
	due, needed := commitsToRead(chain, index, stored, kept, repo.start, now, changed)
	facts, asked := map[string]*pull{}, 0
	if len(needed) > 0 {
		if facts, asked, err = j.pullFacts(ctx, repo, chain, needed, now); err != nil {
			return err
		}
	}
	track, measured := pullsToMeasure(chain, index, facts, stored, due, changed)

	countedAt := now.Format(millisLayout)
	var lines, removals bytes.Buffer
	linesOut, removalsOut := json.NewEncoder(&lines), json.NewEncoder(&removals)
	if len(track) > 0 {
		results, lo, err := j.replay(ctx, dir, chain, track)
		if err != nil {
			return err
		}
		for _, result := range results {
			i := lo + result.Index
			p := measured[i]
			if err := j.resolveKeys(ctx, repo.name, p); err != nil {
				return err
			}
			for _, removal := range result.Removals {
				remover := chain[lo+removal.By]
				by := facts[remover.SHA]
				if by == nil {
					continue
				}
				if err := j.resolveKeys(ctx, repo.name, by); err != nil {
					return err
				}
				if err := removalsOut.Encode(removalRow{Repository: repo.name, PullRequest: p.number, CountedAt: countedAt, Remover: by.number,
					RemoverMergeCommit: remover.SHA, RemoverMergedAt: remover.CommittedAt.Format(millisLayout), RemoverHeadBranch: by.headBranch,
					RemoverLogin: by.login, RemoverIssueKeys: by.keys, RemoverTrailerKeys: by.trailers, LinesRemoved: uint64(removal.Lines)}); err != nil {
					return err
				}
			}
			if err := linesOut.Encode(codeLinesRow{Repository: repo.name, PullRequest: p.number, MergedAt: chain[i].CommittedAt.Format(millisLayout),
				CountedAt: countedAt, LinesAdded: uint64(result.Added), LinesSurvived: uint64(result.Standing), MergeCommit: chain[i].SHA,
				HeadBranch: p.headBranch, Login: p.login, IssueKeys: p.keys, TrailerKeys: p.trailers}); err != nil {
				return err
			}
		}
	}
	gone := 0
	for _, row := range stored {
		if _, onChain := index[row.MergeCommit]; onChain || row.Gone != 0 {
			continue
		}
		gone++
		if err := linesOut.Encode(codeLinesRow{Repository: repo.name, PullRequest: row.PullRequest, MergedAt: time.UnixMilli(row.MergedMillis).UTC().Format(millisLayout),
			CountedAt: countedAt, MergeCommit: row.MergeCommit, HeadBranch: row.HeadBranch, Login: row.Login,
			IssueKeys: nonNil(row.IssueKeys), TrailerKeys: nonNil(row.TrailerKeys), Gone: 1}); err != nil {
			return err
		}
	}

	if removals.Len() > 0 {
		if err := j.store.insert(ctx, "code_removals", removals.Bytes()); err != nil {
			return err
		}
	}
	if lines.Len() > 0 {
		if err := j.store.insert(ctx, "code_lines", lines.Bytes()); err != nil {
			return err
		}
	}
	if tip != kept.Tip {
		body, err := json.Marshal(codeTipRow{Repository: repo.name, ReadAt: countedAt, Tip: tip})
		if err != nil {
			return err
		}
		if err := j.store.insert(ctx, "code_tips", append(body, '\n')); err != nil {
			return err
		}
	}
	slog.Info("code survival: repository measured", "repository", repo.name, "tip", tip, "measured", len(track), "gone", gone, "commits_asked", asked)
	return nil
}

// commitsToRead answers the commits that may be measured this run, and every commit whose pull
// request the run needs to know. When the history changed, they are every due commit after the
// start, and every commit after it. Else they are the due commits after the start that are no
// stored row's merge and that no run examined since they came due, those after the kept tip and
// those that came due after its read, and the commits that could have removed their lines by the
// latest of their marks: every other row stands as stored.
func commitsToRead(chain []codesurvival.Commit, index map[string]int, stored []storedPull, kept keptTip, start, now time.Time, changed bool) (due, needed []int) {
	storedCommits := make(map[string]bool, len(stored))
	for _, row := range stored {
		storedCommits[row.MergeCommit] = true
	}
	keptAt, onChain := index[kept.Tip]
	examined := time.UnixMilli(kept.ReadMillis).Add(-sinceSlack)
	for i, commit := range chain {
		dueAt := codesurvival.Mark(commit.CommittedAt).Add(dueWait)
		if !commit.CommittedAt.After(start) || now.Before(dueAt) {
			continue
		}
		if changed || (!storedCommits[commit.SHA] && (!onChain || i > keptAt || dueAt.After(examined))) {
			due = append(due, i)
		}
	}
	if changed {
		for i, commit := range chain {
			if commit.CommittedAt.After(start) {
				needed = append(needed, i)
			}
		}
		return due, needed
	}
	if len(due) == 0 {
		return nil, nil
	}
	for i, last := due[0], replayEnd(chain, due); i <= last; i++ {
		needed = append(needed, i)
	}
	return due, needed
}

// replayEnd answers the last chain index whose committer time is at or before the latest mark of
// the commits at indexes: no later commit can remove a line of theirs in time to count.
func replayEnd(chain []codesurvival.Commit, indexes []int) int {
	var latestMark time.Time
	for _, i := range indexes {
		if mark := codesurvival.Mark(chain[i].CommittedAt); mark.After(latestMark) {
			latestMark = mark
		}
	}
	last := len(chain) - 1
	for chain[last].CommittedAt.After(latestMark) {
		last--
	}
	return last
}

// pullsToMeasure answers the chain indexes of the pull requests to measure, in chain order, with
// each one's facts: the due commits that merged a pull request and, when the history changed,
// every stored pull request still on the chain.
func pullsToMeasure(chain []codesurvival.Commit, index map[string]int, facts map[string]*pull, stored []storedPull, due []int, changed bool) ([]int, map[int]*pull) {
	measured := map[int]*pull{}
	for _, row := range stored {
		if i, onChain := index[row.MergeCommit]; changed && onChain {
			measured[i] = facts[row.MergeCommit]
			if measured[i] == nil {
				measured[i] = storedFacts(row)
			}
		}
	}
	for _, i := range due {
		if p := facts[chain[i].SHA]; p != nil {
			measured[i] = p
		}
	}
	return slices.Sorted(maps.Keys(measured)), measured
}

// historyChanged reports whether the stored rows may no longer hold for chain: the kept tip left
// the first-parent chain, a commit the chain gained since the kept tip could still count against a
// stored pull request, or a pull request stored as gone is back on the chain.
func historyChanged(chain []codesurvival.Commit, index map[string]int, kept string, stored []storedPull) bool {
	if kept == "" {
		return len(stored) > 0
	}
	k, ok := index[kept]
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

func storedFacts(row storedPull) *pull {
	return &pull{number: row.PullRequest, headBranch: row.HeadBranch, login: row.Login, resolved: true,
		keys: nonNil(row.IssueKeys), trailers: nonNil(row.TrailerKeys)}
}

// pullFacts answers the merged pull requests of the needed chain indexes, by merge commit, and how
// many commits it asked GitHub about. Each comes from the stored message that names the commit.
// Else, for a commit at or before the time from which the store holds every GitHub message of the
// repository, it comes from GitHub's list; for a later commit, from GitHub's answer for that one
// commit. It asks nothing about a commit younger than dueWait: no measurement reads one yet, and
// its message can still arrive, where GitHub's answer would stand for good.
func (j *codeSurvivalJob) pullFacts(ctx context.Context, repo codeRepository, chain []codesurvival.Commit, needed []int, now time.Time) (map[string]*pull, int, error) {
	coverage, err := j.store.githubCoverage(ctx, repo.names)
	if err != nil {
		return nil, 0, fmt.Errorf("read how far back the store holds GitHub's messages: %w", err)
	}
	messages, err := j.store.mergedPulls(ctx, repo.names)
	if err != nil {
		return nil, 0, fmt.Errorf("read the stored pull requests' messages: %w", err)
	}
	need := make(map[string]bool, len(needed))
	for _, i := range needed {
		need[chain[i].SHA] = true
	}
	facts := map[string]*pull{}
	for _, message := range messages {
		number, err := strconv.ParseUint(message.Number, 10, 64)
		if err != nil || !need[message.MergeCommit] {
			continue
		}
		facts[message.MergeCommit] = &pull{number: number, headBranch: message.HeadRef, login: message.Author,
			title: message.Title, body: message.Body, truncated: message.BodyTruncated == "true"}
	}
	trusted, trust := coverage.trustedSince()
	settled := now.Add(-dueWait)
	untrusted := map[string]bool{}
	var unnamed []string
	var oldest time.Time
	for _, i := range needed {
		commit := chain[i]
		switch {
		case facts[commit.SHA] != nil:
		case trust && commit.CommittedAt.After(trusted):
			if !commit.CommittedAt.After(settled) {
				unnamed = append(unnamed, commit.SHA)
			}
		default:
			if len(untrusted) == 0 || commit.CommittedAt.Before(oldest) {
				oldest = commit.CommittedAt
			}
			untrusted[commit.SHA] = true
		}
	}
	asked, err := j.commitFacts(ctx, repo.name, unnamed, facts, now.Format(millisLayout))
	if err != nil {
		return nil, 0, err
	}
	if len(untrusted) == 0 {
		return facts, asked, nil
	}
	stop := oldest.Add(-listSlack)
	if stop.Before(repo.start) {
		stop = repo.start
	}
	listed, err := j.github.mergedPulls(ctx, repo.name, stop)
	if err != nil {
		return nil, 0, err
	}
	for sha, p := range listed {
		if untrusted[sha] {
			facts[sha] = p
		}
	}
	return facts, asked, nil
}

// commitFacts adds to facts the merged pull request of each commit of shas that merged one: from
// the answers the store holds, and from GitHub for a commit it holds none for. It stores GitHub's
// answers, "merged none" among them, before the run measures anything and before it returns an
// error GitHub gave: a run that fails keeps them, and no later run asks GitHub about those commits
// again. It answers how many commits it asked GitHub about.
func (j *codeSurvivalJob) commitFacts(ctx context.Context, repository string, shas []string, facts map[string]*pull, readAt string) (int, error) {
	if len(shas) == 0 {
		return 0, nil
	}
	stored, err := j.store.commitPulls(ctx, repository)
	if err != nil {
		return 0, fmt.Errorf("read GitHub's stored answers for commits: %w", err)
	}
	answers := make(map[string]commitPullRow, len(stored))
	for _, row := range stored {
		answers[row.Commit] = row
	}
	var body bytes.Buffer
	out := json.NewEncoder(&body)
	asked := 0
	var failed error
	for _, sha := range shas {
		row, ok := answers[sha]
		if !ok {
			p, err := j.github.commitPull(ctx, repository, sha)
			if err == nil && p != nil {
				err = j.resolveKeys(ctx, repository, p)
			}
			if err != nil {
				failed = err
				break
			}
			row = commitPullRow{Repository: repository, Commit: sha, IssueKeys: []string{}, TrailerKeys: []string{}, ReadAt: readAt}
			if p != nil {
				row.PullRequest, row.HeadBranch, row.Login, row.IssueKeys, row.TrailerKeys = p.number, p.headBranch, p.login, p.keys, p.trailers
			}
			if err := out.Encode(row); err != nil {
				return 0, err
			}
			asked++
		}
		if row.PullRequest != 0 {
			facts[sha] = &pull{number: row.PullRequest, headBranch: row.HeadBranch, login: row.Login, resolved: true,
				keys: nonNil(row.IssueKeys), trailers: nonNil(row.TrailerKeys)}
		}
	}
	if body.Len() > 0 {
		if err := j.store.insert(ctx, "code_commit_pulls", body.Bytes()); err != nil {
			return 0, errors.Join(failed, err)
		}
	}
	return asked, failed
}

// resolveKeys takes p's issue keys and trailer keys, reading the whole body from GitHub where
// the stored message carried only its first part, and drops the title and the body.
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
	p.keys, p.trailers = nonNil(codesurvival.IssueKeys(p.title, p.body)), nonNil(codesurvival.TrailerKeys(p.body))
	p.title, p.body, p.resolved = "", "", true
	return nil
}

// nonNil keeps an empty list a JSON array, never null.
func nonNil(keys []string) []string {
	if keys == nil {
		return []string{}
	}
	return keys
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

// replay measures the tracked chain indexes over the range from the first of them to the last
// commit whose committer time is at or before the latest mark among them, reading the range's
// patches from one git log as Measure asks for them. It answers the results and the chain index of
// the range's first commit.
func (j *codeSurvivalJob) replay(ctx context.Context, dir string, chain []codesurvival.Commit, track []int) ([]codesurvival.Result, int, error) {
	lo, hi := track[0], replayEnd(chain, track)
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
	cmd := j.gitCommand(ctx, dir, "-c", "core.quotePath=false", "log", "--reverse", "--first-parent", "-p", "-U0", "-M", "--no-color", "--format=%x01%H", revisions)
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	stream := patchStream{r: bufio.NewReaderSize(stdout, 1<<16)}
	results, err := codesurvival.Measure(codesurvival.Input{
		Chain: chain[lo : hi+1],
		Track: relative,
		Patch: func(i int) ([]codesurvival.FileDiff, error) {
			text, err := stream.read(chain[lo+i].SHA)
			if err != nil {
				return nil, err
			}
			return codesurvival.ParseDiff(text)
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

// patchStream splits git log's output into commits at the lines that start \x01, which no line of
// a patch does: each of those starts with a prefix git writes.
type patchStream struct {
	r       *bufio.Reader
	started bool
	// next is the commit whose patch comes next, "" once the output has ended.
	next string
	text []byte
}

// read answers the patch of the next commit, which must be want. The answer holds until the next
// read.
func (s *patchStream) read(want string) ([]byte, error) {
	if !s.started {
		s.started = true
		if head, err := s.scan(); err != nil {
			return nil, err
		} else if len(head) > 0 {
			return nil, fmt.Errorf("git log wrote %q before its first commit", head)
		}
	}
	if s.next != want {
		if s.next == "" {
			return nil, fmt.Errorf("git log ended before commit %s", want)
		}
		return nil, fmt.Errorf("git log wrote commit %s where the chain holds %s", s.next, want)
	}
	return s.scan()
}

// scan reads up to the next commit's line, or the end, and answers what it read before it.
func (s *patchStream) scan() ([]byte, error) {
	s.text, s.next = s.text[:0], ""
	lineStart := true
	for {
		chunk, err := s.r.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		if err != nil && !full && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if lineStart && !full && len(chunk) > 0 && chunk[0] == '\x01' {
			s.next = string(bytes.TrimSpace(chunk[1:]))
			return s.text, nil
		}
		s.text = append(s.text, chunk...)
		if err == io.EOF {
			return s.text, nil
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
}

// commitPullRow is GitHub's answer for one commit of a repository: the merged pull request whose
// merge commit it is, or pull request 0, with empty facts, where it merged none.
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
