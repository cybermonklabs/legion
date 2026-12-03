package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubcaptures"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// retentionChecks is a Verification document with a check of each `when`: k1 before_merge, the
// one kind whose superseded results the retention deletes, k2 after_merge and k5 default_branch.
const retentionChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#k5 when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

// retentionChecksReworded is retentionChecks with k1 reworded into an after_merge check: a result
// recorded before it keeps the before_merge `when` its event recorded.
const retentionChecksReworded = ":::check{#k1 when=\"after_merge\"}\n" +
	"The server records a result against a check, after the merge.\n" +
	":::\n\n" +
	":::check{#k2 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#k5 when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

// retentionRepo is the repository the retention tests' issues resolve to.
const retentionRepo = "acme/widgets"

// retentionTip is the default branch's tip the retention's stand-in GitHub answers.
const retentionTip = "7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e"

// retentionCommit is a commit of the retention tests' fixtures, one for each n.
func retentionCommit(n int) string { return fmt.Sprintf("%040x", 0xc0000000+n) }

// retentionGitHub is the GitHub the check-result retention reads, built on resultsGitHubServed
// (which answers the installation, the repository, a commit's presence and the comparisons) and
// serving the answers captured from GitHub (githubcaptures) for a commit's pull requests and the
// default branch's ref: a commit's pull requests are the captured empty list unless a test names
// an answer for it, the default branch's tip is retentionTip unless a test moves it, and the tip
// carries the commits onMain holds. What it answers is the test's to change between passes.
type retentionGitHub struct {
	t  *testing.T
	mu sync.Mutex
	// tips are the tips the ref reads answer in turn, the last one every read after it.
	tips []string
	// onMain is the commits the tip carries; every other commit is diverged from it.
	onMain map[string]bool
	// carries answers whether tip carries commit, where it is set, in place of onMain.
	carries func(tip, commit string) bool
	// pulls is a commit's pull requests as the test names them, page by page; nil names none.
	pulls map[string]func(repo string, page int) githubcaptures.Answer
	// branches are the default branch's names the reads of retentionRepo answer in turn, the
	// last one every read after it.
	branches []string
	// refsAsked is each branch whose ref was read, in order.
	refsAsked []string
	// compareFails is the status a comparison of a tip and the commit answers instead.
	compareFails map[string]int
	// pullReads counts the reads of each commit's pull requests.
	pullReads map[string]int
	// pullDelay makes a commit's pull-request read wait unless the caller cancels it first.
	pullDelay map[string]time.Duration
}

func newRetentionGitHub(t *testing.T) *retentionGitHub {
	return &retentionGitHub{
		t: t, tips: []string{retentionTip}, branches: []string{"main"}, onMain: map[string]bool{},
		pulls: map[string]func(string, int) githubcaptures.Answer{}, compareFails: map[string]int{}, pullReads: map[string]int{},
	}
}

func (g *retentionGitHub) next(list *[]string) string {
	value := (*list)[0]
	if len(*list) > 1 {
		*list = (*list)[1:]
	}
	return value
}

// compare answers a comparison of base and head: the results read compares a branch by its name,
// and the retention a tip by its commit.
func (g *retentionGitHub) compare(base, head string) (int, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	tip := len(base) == 40
	if status, fails := g.compareFails[head]; fails && tip {
		return status, ""
	}
	carried := g.onMain[head]
	if g.carries != nil && tip {
		carried = g.carries(base, head)
	}
	switch {
	case base == head:
		return http.StatusOK, "identical"
	case carried:
		return http.StatusOK, "behind"
	default:
		return http.StatusOK, "diverged"
	}
}

func (g *retentionGitHub) routes() []gitHubRoute {
	none := githubcaptures.Capture(g.t, "none.http")
	ref := githubcaptures.Capture(g.t, "ref-main.http")
	repository := githubcaptures.Capture(g.t, "repository.http")
	return []gitHubRoute{
		// More specific than resultsGitHubOptions' own read of a repository, so it answers
		// retentionRepo's: its default branch is the test's to move.
		{"GET /repos/" + retentionRepo, func(w http.ResponseWriter, _ *http.Request) {
			g.mu.Lock()
			branch := g.next(&g.branches)
			g.mu.Unlock()
			body := repository.Object(g.t)
			body["full_name"], body["default_branch"] = retentionRepo, branch
			repository.WithBody(g.t, body).Serve(w)
		}},
		{"GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			sha := r.PathValue("sha")
			delay := g.pullDelay[sha]
			g.pullReads[sha]++
			answer := g.pulls[sha]
			g.mu.Unlock()
			if delay > 0 && !waitFor(r.Context(), delay) {
				return
			}
			if answer == nil {
				none.Serve(w)
				return
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			answer(r.PathValue("owner")+"/"+r.PathValue("repo"), max(page, 1)).Serve(w)
		}},
		{"GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}},
		{"GET /repos/{owner}/{repo}/git/ref/heads/{branch}", func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			tip := g.next(&g.tips)
			g.refsAsked = append(g.refsAsked, r.PathValue("branch"))
			g.mu.Unlock()
			body := ref.Object(g.t)
			body["ref"] = "refs/heads/" + r.PathValue("branch")
			body["object"].(map[string]any)["sha"] = tip
			ref.WithBody(g.t, body).Serve(w)
		}},
	}
}

// pullRequest is GitHub's pull request object, the captured merged pull request (githubcaptures
// merged.http) with its number, head, state and title set: merged into main where merged, at
// mergeCommit.
func (g *retentionGitHub) pullRequest(repo string, number int, head, state, title, mergeCommit string) map[string]any {
	object := githubcaptures.Capture(g.t, "merged.http").Objects(g.t)[0]
	headOf := object["head"].(map[string]any)
	headOf["sha"], headOf["ref"] = head, "legion/work"
	headOf["repo"] = map[string]any{"full_name": repo}
	baseOf := object["base"].(map[string]any)
	baseOf["ref"] = "main"
	object["number"], object["head"], object["base"], object["title"], object["body"] = number, headOf, baseOf, title, ""
	object["html_url"] = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	object["state"], object["merged_at"], object["merge_commit_sha"] = "open", nil, nil
	if state == "merged" {
		object["state"], object["merged_at"], object["merge_commit_sha"] = "closed", "2026-11-20T12:00:00Z", mergeCommit
	}
	if state == "closed" {
		object["state"] = "closed"
	}
	return object
}

// names makes GitHub name these pull requests, in order, for commit.
func (g *retentionGitHub) names(commit string, pulls ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[commit] = func(string, int) githubcaptures.Answer {
		listed := make([]any, len(pulls))
		for i, pull := range pulls {
			listed[i] = pull
		}
		return githubcaptures.Capture(g.t, "none.http").WithBody(g.t, listed)
	}
}

// answers makes GitHub answer commit's pull requests, page by page, with answer.
func (g *retentionGitHub) answers(commit string, answer func(repo string, page int) githubcaptures.Answer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[commit] = answer
}

// retentionRig is a Dispatch whose results the retention judges, and its GitHub.
type retentionRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	served   *server
	github   *retentionGitHub
	project  string
	issues   int
}

// newRetentionRig builds a Dispatch on the retention's GitHub, with project, whose default
// repository is retentionRepo, and its read budgets set past any fixture's pairs unless a test
// sets its own.
func newRetentionRig(t *testing.T, project string) *retentionRig {
	t.Helper()
	github := newRetentionGitHub(t)
	handler, database, served := resultsGitHubServed(t, retentionRepos(), nil, "main",
		github.compare, nil, github.routes()...)
	served.retentionTestBounds.pairs, served.retentionTestBounds.repositories = 1000, 100
	rig := &retentionRig{t: t, handler: handler, database: database, served: served, github: github, project: project}
	issueInRepository(t, handler, project, retentionRepo, "The project's first issue")
	rig.issues = 1
	return rig
}

// issue creates an issue of the rig's project, a child of parent where parent is not "", with the
// retention's checks as its Verification document.
func (r *retentionRig) issue(title, parent string) string {
	r.t.Helper()
	body := map[string]any{"project": r.project, "title": title, "spec": "A spec\n", "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	response := dispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		r.t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	key := decodeBody[model.Issue](r.t, response).Key
	if parent == "" {
		uploadDocument(r.t, r.handler, "/api/v1/issues/"+key, "verification.md", retentionChecks)
	}
	return key
}

// record records one result of check at commit on issue, as role ("" for a person, who holds no
// role), and answers its id.
func (r *retentionRig) record(issue, check, role, commit string) string {
	r.t.Helper()
	response := recordResult(r.t, r.handler, issue, resultBody(check, "pass", commit, map[string]any{"role": role}))
	if response.Code != http.StatusCreated {
		r.t.Fatalf("record %s at %s on %s as %q: status=%d body=%s", check, commit, issue, role, response.Code, response.Body.String())
	}
	return decodeBody[recordedResult](r.t, response).Result.ID
}

// close sets issue done, closed age ago by the database's clock (an interval, as `8 days`).
func (r *retentionRig) close(issue, age string) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(),
		`update issues set status = 'done', closed_at = now() - $2::interval where key = $1`, issue, age); err != nil {
		r.t.Fatalf("close %s %s ago: %v", issue, age, err)
	}
}

// pass runs one pass of the retention, logging to logs where it is not nil.
func (r *retentionRig) pass(logs io.Writer) error {
	r.t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	return r.served.retainCheckResults(context.Background(), slog.New(slog.NewTextHandler(logs, nil)))
}

// runToItsEnd runs passes until the run in progress has ended, at most passes of them, and fails
// the test where it has not.
func (r *retentionRig) runToItsEnd(passes int) {
	r.t.Helper()
	for range passes {
		if err := r.pass(nil); err != nil {
			r.t.Fatalf("a retention pass: %v", err)
		}
		var ended bool
		if err := r.database.Pool.QueryRow(context.Background(),
			`select run_ended_at is not null from check_results_retention`).Scan(&ended); err != nil {
			r.t.Fatalf("read whether the run ended: %v", err)
		}
		if ended {
			return
		}
	}
	r.t.Fatalf("the retention's run did not end in %d passes", passes)
}

// stored is the ids of every stored result, sorted.
func (r *retentionRig) stored() []string {
	r.t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `select id::text from check_results order by id`)
	if err != nil {
		r.t.Fatalf("read the stored results: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read a stored result: %v", err)
	}
	return ids
}

// held is the held pairs, as `<issue> <repository> <commit> <reason>` lines, sorted.
func (r *retentionRig) held() []string {
	r.t.Helper()
	rows, err := r.database.Pool.Query(context.Background(),
		`select issue_key || ' ' || repository || ' ' || commit_sha || ' ' || reason from check_results_retention_held order by 1`)
	if err != nil {
		r.t.Fatalf("read the held pairs: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read a held pair: %v", err)
	}
	return held
}

// w0MergedHeadsRead is the read of the results at merged heads run against production's
// check_results, letter for letter, so the tests count a merged head as that read does. It counts
// each result once, and once each (repository, head) of its check issue's own merged heads,
// attributed or linked, that a result of that check issue and repository stands at; every name is
// read under its canonical name (repo_projects.renamed_to, as store.ReadRepoRenames chooses it) but
// a head row's, which keeps the name it is stored under. It answers the merged heads that hold a
// result, the results at merged heads, their text bytes and the results of no repository.
const w0MergedHeadsRead = `with recursive subjects as (select distinct check_issue_key as key from public.check_results),
     repo_chain as (
       select s.key as start, i.project_key, i.parent_key, i.repo, 0 as depth
         from subjects s join public.issues i on i.key = s.key
       union all
       select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1
         from repo_chain c join public.issues p on p.key = c.parent_key and p.project_key = c.project_key
        where c.repo is null and c.depth < 32),
     owned as (select start as key, max(repo) as repo from repo_chain group by start),
     renames as (select distinct on (lower(repo)) lower(repo) as old_name, lower(renamed_to) as new_name
                   from public.repo_projects
                  where renamed_to is not null and repo <> '' and renamed_to <> '' and lower(repo) <> lower(renamed_to)
                  order by lower(repo), lower(renamed_to) collate "C" desc),
     issue_repo as (select i.key, coalesce(o.repo, d.default_repo) as repo
                      from owned o join public.issues i on i.key = o.key
                      left join public.projects d on d.key = i.project_key),
     canon as (select ir.key, coalesce(n.new_name, lower(ir.repo)) as repo
                 from issue_repo ir left join renames n on n.old_name = lower(ir.repo)),
     links as (select l.issue_key as key, coalesce(n.new_name, lower(m[1] || '/' || m[2])) as repo, m[3]::int as number
                 from public.issue_external_links l
                 cross join lateral regexp_match(l.url,
                   '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$') m
                 left join renames n on n.old_name = lower(m[1] || '/' || m[2])
                where m is not null and m[2] not in ('.', '..')),
     stored_heads as (select h.issue_key, lower(h.repo) as repo, h.number, h.head_sha
                        from public.pull_request_heads h
                       where h.state = 'merged'),
     issue_heads as (select s.issue_key as key, s.repo, s.head_sha from stored_heads s where s.issue_key is not null
                     union
                     select l.key, s.repo, s.head_sha
                       from links l join canon c on c.key = l.key
                       join stored_heads s on s.repo = l.repo and s.number = l.number
                      where c.repo is distinct from l.repo),
     named as (select r.id, r.check_issue_key as key, r.commit_sha, lower(coalesce(r.commit_repo, ir.repo)) as repo,
                      pg_column_size(r.observed) + pg_column_size(r.run) + pg_column_size(r.negative_control)
                        + pg_column_size(r.surface) + pg_column_size(r.actor) + pg_column_size(r.screenshots) as text_bytes
                 from public.check_results r join issue_repo ir on ir.key = r.check_issue_key),
     results as (select x.id, x.key, x.commit_sha, coalesce(n.new_name, x.repo) as repo, x.text_bytes
                   from named x left join renames n on n.old_name = x.repo),
     matched as (select x.id, x.repo as result_repo, x.text_bytes, h.repo as head_repo, h.head_sha
                   from results x join issue_heads h on h.key = x.key and h.head_sha = x.commit_sha
                    and (x.repo is null or h.repo = x.repo)),
     at_heads as (select distinct id, result_repo, text_bytes from matched)
select (select count(distinct (head_repo, head_sha)) from matched) as merged_heads_with_results,
       count(*) as results_at_merged_heads, sum(text_bytes)::bigint as text_bytes,
       count(*) filter (where result_repo is null) as results_of_no_repository
  from at_heads;`

// The bounds of check_results' sizes after the retention's pass (sizesAfter). Each is the greatest
// figure the three tests that log their sizes measured after the pass, the same way, rounded up to
// the next multiple of 64 bytes, a margin of less than 64 bytes over it: 66 bytes a result in each
// of them, and 99 bytes a merged head in
// TestEveryKeptResultAnswersTheSameAfterTheRetentionAndARestore (3 results at 2 merged heads).
const (
	retentionBytesAResultBound     = 128
	retentionBytesAMergedHeadBound = 128
)

// retentionSizes is one reading of check_results' sizes (retentionRig.sizes), each figure as the
// line logSizes logs names it (String).
type retentionSizes struct {
	// totalBytes is the table's bytes with its indexes and TOAST (pg_total_relation_size), rows
	// its rows, and bytesARow the one over the other.
	totalBytes, rows, bytesARow int64
	// bytesAResult is the mean bytes the text of a result takes: the columns w0MergedHeadsRead sums
	// (observed, run, negative_control, surface, actor and screenshots).
	bytesAResult int64
	// resultsAtMergedHeads and mergedHeads are w0MergedHeadsRead's, and bytesAMergedHead the text
	// bytes of the results at a merged head: the results at merged heads times the mean bytes a
	// result over the merged heads, 0 where there is none.
	resultsAtMergedHeads, mergedHeads, bytesAMergedHead int64
}

func (s retentionSizes) String() string {
	return fmt.Sprintf("total_bytes=%d rows=%d bytes_a_row=%d bytes_a_result=%d results_at_merged_heads=%d merged_heads=%d bytes_a_merged_head=%d",
		s.totalBytes, s.rows, s.bytesARow, s.bytesAResult, s.resultsAtMergedHeads, s.mergedHeads, s.bytesAMergedHead)
}

// mergedHeads is w0MergedHeadsRead on the rig's database: the merged heads that hold a result, and
// the results at them.
func (r *retentionRig) mergedHeads() (heads, results int64) {
	r.t.Helper()
	var textBytes *int64
	var noRepository int64
	if err := r.database.Pool.QueryRow(context.Background(), w0MergedHeadsRead).Scan(&heads, &results, &textBytes, &noRepository); err != nil {
		r.t.Fatalf("read the results at merged heads as W0 reads them: %v", err)
	}
	return heads, results
}

// sizes reads check_results' sizes: bytes a row by whole division, and the means rounded to a
// whole byte.
func (r *retentionRig) sizes() retentionSizes {
	r.t.Helper()
	var sizes retentionSizes
	var mean float64
	if err := r.database.Pool.QueryRow(context.Background(), `
		select pg_total_relation_size('check_results'), count(*),
		       coalesce(avg(pg_column_size(observed) + pg_column_size(run) + pg_column_size(negative_control)
		                    + pg_column_size(surface) + pg_column_size(actor) + pg_column_size(screenshots)), 0)
		  from check_results`).Scan(&sizes.totalBytes, &sizes.rows, &mean); err != nil {
		r.t.Fatalf("measure check_results: %v", err)
	}
	if sizes.rows > 0 {
		sizes.bytesARow = sizes.totalBytes / sizes.rows
	}
	sizes.bytesAResult = int64(math.Round(mean))
	sizes.mergedHeads, sizes.resultsAtMergedHeads = r.mergedHeads()
	if sizes.mergedHeads > 0 {
		sizes.bytesAMergedHead = int64(math.Round(float64(sizes.resultsAtMergedHeads) * mean / float64(sizes.mergedHeads)))
	}
	return sizes
}

// logSizes logs the rig's check_results sizes in one line, `check_results sizes: <test> <when>:
// <figures>`, where when is before or after the pass, and answers them.
func (r *retentionRig) logSizes(when string) retentionSizes {
	r.t.Helper()
	sizes := r.sizes()
	r.t.Logf("check_results sizes: %s %s: %s", r.t.Name(), when, sizes)
	return sizes
}

// sizesAfter logs the rig's check_results sizes after the pass (logSizes), and fails where its
// bytes a result or its bytes a merged head is past its bound.
func (r *retentionRig) sizesAfter() {
	r.t.Helper()
	after := r.logSizes("after")
	for _, figure := range []struct {
		name         string
		value, bound int64
	}{
		{"bytes_a_result", after.bytesAResult, retentionBytesAResultBound},
		{"bytes_a_merged_head", after.bytesAMergedHead, retentionBytesAMergedHeadBound},
	} {
		if figure.value > figure.bound {
			r.t.Errorf("check_results sizes: %s after: %s=%d, past its bound of %d", r.t.Name(), figure.name, figure.value, figure.bound)
		}
	}
}

// requireRetained fails naming each result of want that is not stored, and each stored result of
// all that want does not hold.
func requireRetained(t *testing.T, stored, all, want []string, names map[string]string) {
	t.Helper()
	var missing, extra []string
	for _, id := range want {
		if !slices.Contains(stored, id) {
			missing = append(missing, names[id])
		}
	}
	for _, id := range all {
		if slices.Contains(stored, id) && !slices.Contains(want, id) {
			extra = append(extra, names[id])
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("after the retention, these results the rule keeps are gone:\n\t%s\nand these results the rule deletes are stored:\n\t%s",
			strings.Join(missing, "\n\t"), strings.Join(extra, "\n\t"))
	}
}

// retentionState is one state of a result in production's check_results read
// (retentionProductionStates), and how many results of the read stood in it.
type retentionState struct {
	// when is the `when` the result's event recorded.
	when string
	// bothDone is whether its check's issue and its recording issue are both done, and closedAge
	// how long ago the later of the two closed: open where neither did, under 7d, 7-14d or 14d+.
	bothDone  bool
	closedAge string
	// atMergedHead is whether its commit is a merged pull request's head, in any repository and of
	// any issue; issueMerged whether either issue merged a pull request; newest whether it is the
	// newest result of its check and role.
	atMergedHead, issueMerged, newest bool
	results                           int
}

// retentionProductionStates is a read of a 20% page sample of production's check_results: each
// state the read grouped results by, and how many results stood in it, row by row as the read
// answered them.
var retentionProductionStates = []retentionState{
	{"after_merge", false, "14d+", false, true, true, 1},
	{"after_merge", false, "open", false, false, false, 6},
	{"after_merge", false, "open", false, false, true, 16},
	{"after_merge", false, "open", false, true, false, 49},
	{"after_merge", false, "open", false, true, true, 56},
	{"after_merge", false, "under 7d", false, true, true, 1},
	{"after_merge", true, "14d+", false, false, true, 1},
	{"after_merge", true, "14d+", false, true, false, 13},
	{"after_merge", true, "14d+", false, true, true, 280},
	{"after_merge", true, "14d+", true, true, true, 3},
	{"after_merge", true, "7-14d", false, false, true, 5},
	{"after_merge", true, "7-14d", false, true, false, 6},
	{"after_merge", true, "7-14d", false, true, true, 153},
	{"after_merge", true, "7-14d", true, true, true, 1},
	{"after_merge", true, "under 7d", false, false, true, 4},
	{"after_merge", true, "under 7d", false, true, false, 13},
	{"after_merge", true, "under 7d", false, true, true, 263},
	{"after_merge", true, "under 7d", true, true, false, 1},
	{"after_merge", true, "under 7d", true, true, true, 1},
	{"before_merge", false, "14d+", false, true, true, 1},
	{"before_merge", false, "open", false, false, false, 10174},
	{"before_merge", false, "open", false, false, true, 5070},
	{"before_merge", false, "open", false, true, false, 4343},
	{"before_merge", false, "open", false, true, true, 1438},
	{"before_merge", false, "open", true, false, true, 8},
	{"before_merge", false, "open", true, true, false, 224},
	{"before_merge", false, "open", true, true, true, 245},
	{"before_merge", false, "under 7d", false, true, false, 23},
	{"before_merge", false, "under 7d", false, true, true, 8},
	{"before_merge", true, "14d+", false, false, false, 75},
	{"before_merge", true, "14d+", false, false, true, 94},
	{"before_merge", true, "14d+", false, true, false, 7258},
	{"before_merge", true, "14d+", false, true, true, 3679},
	{"before_merge", true, "14d+", true, false, true, 2},
	{"before_merge", true, "14d+", true, true, false, 97},
	{"before_merge", true, "14d+", true, true, true, 2010},
	{"before_merge", true, "7-14d", false, false, false, 5},
	{"before_merge", true, "7-14d", false, false, true, 14},
	{"before_merge", true, "7-14d", false, true, false, 9269},
	{"before_merge", true, "7-14d", false, true, true, 2944},
	{"before_merge", true, "7-14d", true, false, true, 3},
	{"before_merge", true, "7-14d", true, true, false, 27},
	{"before_merge", true, "7-14d", true, true, true, 1090},
	{"before_merge", true, "under 7d", false, false, false, 1160},
	{"before_merge", true, "under 7d", false, false, true, 399},
	{"before_merge", true, "under 7d", false, true, false, 11313},
	{"before_merge", true, "under 7d", false, true, true, 4519},
	{"before_merge", true, "under 7d", true, false, true, 2},
	{"before_merge", true, "under 7d", true, true, false, 144},
	{"before_merge", true, "under 7d", true, true, true, 1660},
	{"default_branch", false, "open", false, false, false, 2},
	{"default_branch", false, "open", false, false, true, 3},
	{"default_branch", false, "open", false, true, true, 1},
	{"default_branch", true, "14d+", false, false, true, 1},
	{"default_branch", true, "14d+", false, true, false, 1},
	{"default_branch", true, "14d+", false, true, true, 9},
	{"default_branch", true, "14d+", true, true, true, 1},
	{"default_branch", true, "7-14d", false, true, true, 3},
	{"default_branch", true, "under 7d", false, false, true, 3},
	{"default_branch", true, "under 7d", false, true, true, 7},
	{"default_branch", true, "under 7d", true, false, true, 1},
}

// retentionProductionDivisor divides the count of each state of retentionProductionStates into
// the results of the production-shaped block (productionShape): 328 results of the read's
// 68,203, in the 19 states that held 200 results or more, each with one result at least.
const retentionProductionDivisor = 200

// retentionClosedAges is how long ago an issue of each closed age of the 23:52 read closed.
var retentionClosedAges = map[string]string{"under 7d": "3 days", "7-14d": "10 days", "14d+": "20 days"}

// shapeChecks is, for each `when`, the id prefix and the attributes of the production-shaped
// block's checks of that `when`, as retentionChecks writes k1, k2 and k5.
var shapeChecks = map[string]struct{ prefix, attributes string }{
	docs.CheckWhenBeforeMerge: {"b", ` surface="cli" run="go test ./..." negative_control="Break it and watch it fail."`},
	"after_merge":             {"a", ` when="after_merge"`},
	"default_branch":          {"d", ` when="default_branch"`},
}

// shapedResult is a result of the production-shaped block: its id, its name, which says its
// state, and whether the rule keeps it.
type shapedResult struct {
	id, name string
	kept     bool
}

// productionShape records the production-shaped block: of each state of
// retentionProductionStates, its count over retentionProductionDivisor of results, each at a
// commit of its own (retentionCommit, from 1001 up). The states of one (both done, closed age,
// merged a pull request) are one issue's, the check's issue and the recording issue of each of
// its results, whose Verification document holds a check of each `when` for each newest result
// of that `when`; each superseded result is recorded, as the implementer, before the newest of
// one of those checks, in turn. A result at a merged head stands at a merged pull request's
// head, of the issue where it merged a pull request and of no issue otherwise, and an issue that
// merged a pull request has a merged head at a commit of no result besides. No route writes a
// pull request's head, a close of days ago or a reopen, so each is written as the rig's other
// cases write it: writeHead, close, and the status set back to todo where the read's issues are
// not both done, as a reopened issue is. It answers each result with its fate under the rule: a
// superseded before_merge result of two issues done a week ago or more, at no merged or open
// head, at a commit the stand-in GitHub names no pull request for and its default branch does
// not carry, is deleted, and every other result is kept.
func (r *retentionRig) productionShape() []shapedResult {
	r.t.Helper()
	type group struct {
		bothDone    bool
		closedAge   string
		issueMerged bool
	}
	var groups []group
	grouped := map[group][]retentionState{}
	for _, state := range retentionProductionStates {
		if state.results < retentionProductionDivisor {
			continue
		}
		g := group{state.bothDone, state.closedAge, state.issueMerged}
		if _, seen := grouped[g]; !seen {
			groups = append(groups, g)
		}
		grouped[g] = append(grouped[g], state)
	}
	n := 1000
	next := func() int {
		n++
		return n
	}
	var shaped []shapedResult
	for _, g := range groups {
		issue := r.issue(fmt.Sprintf("Production's shape: both done %t, closed %s, merged a pull request %t", g.bothDone, g.closedAge, g.issueMerged), "")
		var whens []string
		newest, superseded := map[string][]retentionState{}, map[string][]retentionState{}
		for _, state := range grouped[g] {
			if !slices.Contains(whens, state.when) {
				whens = append(whens, state.when)
			}
			for range state.results / retentionProductionDivisor {
				if state.newest {
					newest[state.when] = append(newest[state.when], state)
				} else {
					superseded[state.when] = append(superseded[state.when], state)
				}
			}
		}
		check := func(when string, i int) string { return shapeChecks[when].prefix + strconv.Itoa(i+1) }
		var document []string
		for _, when := range whens {
			if len(newest[when]) == 0 {
				r.t.Fatalf("the %s results of %s supersede no newer result of their check: the block holds no newest %s result there", when, issue, when)
			}
			for i := range newest[when] {
				document = append(document, fmt.Sprintf(":::check{#%s%s}\nCheck %s of production's shape holds.\n:::\n", check(when, i), shapeChecks[when].attributes, check(when, i)))
			}
		}
		uploadDocument(r.t, r.handler, "/api/v1/issues/"+issue, "verification.md", strings.Join(document, "\n"))
		if g.issueMerged {
			number := next()
			writeHead(r.t, r.database, retentionRepo, number, retentionCommit(number), "merged", issue)
		}
		record := func(state retentionState, check string) {
			number := next()
			if state.atMergedHead {
				attributed := ""
				if g.issueMerged {
					attributed = issue
				}
				writeHead(r.t, r.database, retentionRepo, number, retentionCommit(number), "merged", attributed)
			}
			deleted := state.when == docs.CheckWhenBeforeMerge && state.bothDone && (state.closedAge == "7-14d" || state.closedAge == "14d+") &&
				!state.atMergedHead && !state.newest
			shaped = append(shaped, shapedResult{
				id: r.record(issue, check, "implementer", retentionCommit(number)),
				name: fmt.Sprintf("production's shape, result %d: %s, both done %t, closed %s, at a merged head %t, its issue merged a pull request %t, the newest of its check %t",
					len(shaped)+1, state.when, state.bothDone, state.closedAge, state.atMergedHead, state.issueMerged, state.newest),
				kept: !deleted,
			})
		}
		for _, when := range whens {
			for i, state := range superseded[when] {
				record(state, check(when, i%len(newest[when])))
			}
			for i, state := range newest[when] {
				record(state, check(when, i))
			}
		}
		if age := retentionClosedAges[g.closedAge]; age != "" {
			r.close(issue, age)
			if !g.bothDone {
				if _, err := r.database.Pool.Exec(context.Background(), `update issues set status = 'todo' where key = $1`, issue); err != nil {
					r.t.Fatalf("reopen %s: %v", issue, err)
				}
			}
		}
	}
	return shaped
}

// The rule, row by row: each fixture result is named by its case, and the test holds the store to
// exactly the results the rule keeps after the run. Every superseded before_merge result of two
// issues done a week ago, at a commit off the default branch that GitHub names no open or merged
// pull request for, goes; each check's newest result for each role (the empty role a role), a
// result at a stored merged head or open pull request's head, a squash merge's head and its
// after_merge result at the merge commit, every after_merge and default_branch result, a result
// whose event is missing or names no `when`, and every result of an issue that is open, reopened
// or closed less than a week ago, or recorded by such an issue against an old one's check, stays.
// A check reworded after a result is judged by the `when` the result's event recorded, a result
// closed exactly a week ago goes, re-runs at one commit leave the newest, and a retracted result
// goes with its retraction. Every result at a merged head w0MergedHeadsRead counts stays, and that
// read counts one result at one merged head for two merged pull requests at one head, one merged
// head for two repositories with a merged head at one commit and a result in one of them, one
// result at one merged head for an issue stored under a rename pair's old name and for the rename
// pairs of store/repo_renames_test.go, and none for a child's result against its parent's check. A
// block of production's shape (productionShape) keeps and deletes as the rule says, and the test
// logs check_results' sizes before and after the run and holds them to their bounds (sizesAfter).
func TestTheResultRetentionDeletesExactlyTheRowsItsRuleNames(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETR")
	names := map[string]string{}
	var all, keep []string
	add := func(id, name string, kept bool) {
		names[id] = name
		all = append(all, id)
		if kept {
			keep = append(keep, id)
		}
	}
	c := retentionCommit

	superseded := rig.issue("Superseded results", "")
	add(rig.record(superseded, "k1", "implementer", c(1)), "a superseded result at a commit GitHub names no pull request for", false)
	add(rig.record(superseded, "k1", "implementer", c(2)), "the newest result of its check and role", true)

	mergedHead := rig.issue("A merged head", "")
	writeHead(t, rig.database, retentionRepo, 31, c(3), "merged", mergedHead)
	add(rig.record(mergedHead, "k1", "implementer", c(3)), "a superseded result at a stored merged head", true)
	add(rig.record(mergedHead, "k1", "implementer", c(4)), "the newest result after a merged head", true)

	openHead := rig.issue("An open head", "")
	writeHead(t, rig.database, retentionRepo, 41, c(5), "open", openHead)
	add(rig.record(openHead, "k1", "implementer", c(5)), "a superseded result at a stored open pull request's head", true)
	add(rig.record(openHead, "k1", "implementer", c(6)), "the newest result after an open head", true)

	squash := rig.issue("A squash merge", "")
	writeKnownMergeOnBase(t, rig.database, retentionRepo, 51, c(7), squash, "main", c(9))
	rig.github.onMain[c(9)] = true
	add(rig.record(squash, "k1", "implementer", c(7)), "a superseded result at a squash merge's head", true)
	add(rig.record(squash, "k1", "implementer", c(8)), "the newest result after a squash merge", true)
	add(rig.record(squash, "k2", "implementer", c(9)), "a superseded after_merge result at a squash merge's commit", true)
	add(rig.record(squash, "k2", "implementer", c(9)), "the newest after_merge result at the merge commit", true)

	later := rig.issue("After-merge and default-branch results", "")
	add(rig.record(later, "k2", "implementer", c(10)), "a superseded after_merge result", true)
	add(rig.record(later, "k2", "implementer", c(11)), "the newest after_merge result", true)
	add(rig.record(later, "k5", "implementer", c(10)), "a superseded default_branch result", true)
	add(rig.record(later, "k5", "implementer", c(12)), "the newest default_branch result", true)

	events := rig.issue("Results whose events say nothing", "")
	noSeq := rig.record(events, "k1", "implementer", c(13))
	add(noSeq, "a superseded result with no event_seq", true)
	noWhen := rig.record(events, "k1", "implementer", c(14))
	add(noWhen, "a superseded result whose event names no when", true)
	add(rig.record(events, "k1", "implementer", c(15)), "the newest result after those", true)
	if _, err := rig.database.Pool.Exec(context.Background(), `update check_results set event_seq = null where id = $1`, noSeq); err != nil {
		t.Fatalf("forget the event of a result: %v", err)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update events e set payload = e.payload - 'when'
		  from check_results r where r.id = $1 and e.issue_key = r.check_issue_key and e.seq = r.event_seq`, noWhen); err != nil {
		t.Fatalf("take the when out of a result's event: %v", err)
	}

	reworded := rig.issue("A check reworded after its result", "")
	add(rig.record(reworded, "k1", "implementer", c(16)), "a superseded result recorded while its check was before_merge", false)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+reworded, "verification.md", retentionChecksReworded)
	add(rig.record(reworded, "k1", "implementer", c(17)), "the newest result of the reworded check", true)

	week := rig.issue("Closed exactly a week ago", "")
	add(rig.record(week, "k1", "implementer", c(18)), "a superseded result of an issue closed exactly a week ago", false)
	add(rig.record(week, "k1", "implementer", c(19)), "the newest result of an issue closed exactly a week ago", true)
	almost := rig.issue("Closed a week ago less an hour", "")
	add(rig.record(almost, "k1", "implementer", c(20)), "a superseded result of an issue closed six days and 23 hours ago", true)
	add(rig.record(almost, "k1", "implementer", c(21)), "the newest result of an issue closed six days and 23 hours ago", true)

	open := rig.issue("An open issue", "")
	add(rig.record(open, "k1", "implementer", c(22)), "a superseded result of an open issue", true)
	add(rig.record(open, "k1", "implementer", c(23)), "the newest result of an open issue", true)
	reopened := rig.issue("A reopened issue", "")
	add(rig.record(reopened, "k1", "implementer", c(24)), "a superseded result of a reopened issue", true)
	add(rig.record(reopened, "k1", "implementer", c(25)), "the newest result of a reopened issue", true)

	type family struct {
		name, parentAge, childAge string
		kept                      bool
	}
	parents := map[string]string{}
	for i, f := range []family{
		{"the child open and the parent old", "8 days", "", true},
		{"the child old and the parent open", "", "8 days", true},
		{"the child closed two days ago", "8 days", "2 days", true},
		{"both old", "8 days", "8 days", false},
	} {
		parent := rig.issue("A parent: "+f.name, "")
		child := rig.issue("A child: "+f.name, parent)
		add(rig.record(child, "k1", "implementer", c(30+2*i)), "a child's superseded result against its parent's check, "+f.name, f.kept)
		add(rig.record(parent, "k1", "implementer", c(31+2*i)), "the parent's newest result, "+f.name, true)
		parents[parent], parents[child] = f.parentAge, f.childAge
	}

	reruns := rig.issue("Re-runs at one commit", "")
	add(rig.record(reruns, "k1", "implementer", c(40)), "the first re-run at one commit", false)
	add(rig.record(reruns, "k1", "implementer", c(40)), "the second re-run at one commit", false)
	add(rig.record(reruns, "k1", "implementer", c(40)), "the last re-run at one commit", true)

	roles := rig.issue("Three roles", "")
	add(rig.record(roles, "k1", "implementer", c(41)), "the implementer's superseded result", false)
	add(rig.record(roles, "k1", "tester", c(41)), "the tester's superseded result", false)
	add(rig.record(roles, "k1", "", c(41)), "a person's superseded result, of the empty role", false)
	add(rig.record(roles, "k1", "implementer", c(42)), "the implementer's newest result", true)
	add(rig.record(roles, "k1", "tester", c(43)), "the tester's newest result", true)
	add(rig.record(roles, "k1", "", c(44)), "a person's newest result, of the empty role", true)

	retracted := rig.issue("A retracted result", "")
	retractedID := rig.record(retracted, "k1", "implementer", c(45))
	add(retractedID, "a superseded result that was retracted", false)
	add(rig.record(retracted, "k1", "implementer", c(46)), "the newest result after a retracted one", true)
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+retractedID+"/retract",
		map[string]any{"reason": "The run read the wrong build."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("retract a result: status=%d body=%s", response.Code, response.Body.String())
	}

	// The merged heads w0MergedHeadsRead counts, each case at commits of its own, so what a case
	// adds to the read is what it counts. Each result here stands at a merged head or is its
	// check's newest, so the rule keeps it.
	ctx := context.Background()
	exec := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	mergedCase := func(what string, heads, results int64, build func()) {
		t.Helper()
		headsBefore, resultsBefore := rig.mergedHeads()
		build()
		headsAfter, resultsAfter := rig.mergedHeads()
		if headsAfter-headsBefore != heads || resultsAfter-resultsBefore != results {
			t.Errorf("W0's read counts %s as %d results at %d merged heads; want %d at %d",
				what, resultsAfter-resultsBefore, headsAfter-headsBefore, results, heads)
		}
	}
	var mergedCases []string
	mergedCase("two merged pull requests of one repository at one head", 1, 1, func() {
		issue := rig.issue("Two merged pull requests at one head", "")
		writeHead(t, rig.database, retentionRepo, 61, c(61), "merged", issue)
		writeHead(t, rig.database, retentionRepo, 62, c(61), "merged", issue)
		add(rig.record(issue, "k1", "implementer", c(61)), "a superseded result at the one head of two merged pull requests", true)
		add(rig.record(issue, "k1", "implementer", c(62)), "the newest result after two merged pull requests at one head", true)
		mergedCases = append(mergedCases, issue)
	})
	mergedCase("merged heads of two repositories at one commit and a result in one of them", 1, 1, func() {
		issue := rig.issue("Merged heads of two repositories at one commit", "")
		writeHead(t, rig.database, retentionRepo, 63, c(63), "merged", issue)
		writeHead(t, rig.database, "acme/gadgets", 63, c(63), "merged", issue)
		add(rig.record(issue, "k1", "implementer", c(63)), "a superseded result at its repository's merged head, whose commit another repository's merged pull request heads too", true)
		add(rig.record(issue, "k1", "implementer", c(64)), "the newest result after merged heads of two repositories at one commit", true)
		mergedCases = append(mergedCases, issue)
	})
	// No route writes a rename pair, and this build stores an issue's repository under its new
	// name, so the pairs and the old names are written by SQL, as a build before this one leaves
	// them during a roll, after the results were recorded under the project's default.
	mergedCase("an issue stored under a rename pair's old name, its result at a merged head under the new name", 1, 1, func() {
		issue := rig.issue("Stored under its repository's old name", "")
		writeHead(t, rig.database, retentionRepo, 65, c(65), "merged", issue)
		add(rig.record(issue, "k1", "implementer", c(65)), "a superseded result of an issue stored under an old name, at a merged head under the new name", true)
		add(rig.record(issue, "k1", "implementer", c(66)), "the newest result of an issue stored under an old name", true)
		exec("seed the pair oldco/widgets -> acme/widgets", `
			insert into repo_projects (repo, project, created_by, renamed_to)
			values ('oldco/widgets', $1, '{"kind":"user","id":"alice"}', $2)`, rig.project, retentionRepo)
		exec("store "+issue+" under oldco/widgets", `update issues set repo = 'oldco/widgets' where key = $1`, issue)
		mergedCases = append(mergedCases, issue)
	})
	// The rename pairs of store/repo_renames_test.go: two spellings of one old name renamed to two
	// new names, of which w0MergedHeadsRead keeps acme/gizmos, the greater, as
	// store.ReadRepoRenames does; a self rename and an empty name, which rename nothing; another
	// pair; and a row of no pair. The issue is stored under the old name's second spelling, and its
	// result and its pull request's merged head under the old name. w0MergedHeadsRead counts no
	// merged head for a head row that keeps an old name, as the server's read does not, and the
	// boot's rename pass leaves no such row (store.RewriteRenamedRepositories): it counts the result
	// at one merged head once the pull request's row stands under the new name the pairs keep, as
	// that pass leaves it.
	mergedCase("a result and its merged head stored under an old name of the rename pairs of store/repo_renames_test.go", 1, 1, func() {
		exec("seed the rename pairs of store/repo_renames_test.go", `
			insert into repo_projects (repo, project, created_by, renamed_to) values
				('SJawhar/Legion', $1, '{"kind":"user","id":"alice"}', 'CybermonkLabs/Legion'),
				('oldco/gadgets', $1, '{"kind":"user","id":"alice"}', 'acme/gadgets'),
				('OldCo/Gadgets', $1, '{"kind":"user","id":"alice"}', 'Acme/Gizmos'),
				('Acme/Widgets', $1, '{"kind":"user","id":"alice"}', 'acme/widgets'),
				('acme/empty', $1, '{"kind":"user","id":"alice"}', ''),
				('acme/plain', $1, '{"kind":"user","id":"alice"}', null)`, rig.project)
		issue := rig.issue("Stored under an old name of two spellings", "")
		add(rig.record(issue, "k1", "implementer", c(67)), "a superseded result of an issue stored under an old name of two spellings, at its merged head", true)
		add(rig.record(issue, "k1", "implementer", c(68)), "the newest result of an issue stored under an old name of two spellings", true)
		exec("store "+issue+" under OldCo/Gadgets", `update issues set repo = 'OldCo/Gadgets' where key = $1`, issue)
		mergedCase("the merged head of that result stored under the old name", 0, 0, func() {
			writeHead(t, rig.database, "oldco/gadgets", 67, c(67), "merged", issue)
		})
		exec("store the merged head of "+issue+" under the new name the pairs keep",
			`update pull_request_heads set repo = 'acme/gizmos' where repo = 'oldco/gadgets' and number = 67`)
		mergedCases = append(mergedCases, issue)
	})
	mergedCase("a child's result against its parent's check at the child's merged head", 0, 0, func() {
		parent := rig.issue("A parent whose child merged", "")
		child := rig.issue("A child that merged, recording its parent's check", parent)
		writeHead(t, rig.database, retentionRepo, 69, c(69), "merged", child)
		add(rig.record(child, "k1", "implementer", c(69)), "a child's superseded result against its parent's check at the child's merged head", true)
		add(rig.record(parent, "k1", "implementer", c(70)), "the parent's newest result after its child merged", true)
		mergedCases = append(mergedCases, parent, child)
	})

	// The production-shaped block: results in the states of production's table, in the shares the
	// 23:52 read of it found (retentionProductionStates, over retentionProductionDivisor).
	for _, result := range rig.productionShape() {
		add(result.id, result.name, result.kept)
	}

	for _, issue := range append([]string{superseded, mergedHead, openHead, squash, later, events, reworded, roles, reruns, retracted, reopened}, mergedCases...) {
		rig.close(issue, "8 days")
	}
	rig.close(week, "7 days")
	rig.close(almost, "6 days 23 hours")
	for issue, age := range parents {
		if age != "" {
			rig.close(issue, age)
		}
	}
	if _, err := rig.database.Pool.Exec(ctx, `update issues set status = 'todo' where key = $1`, reopened); err != nil {
		t.Fatalf("reopen %s: %v", reopened, err)
	}

	rig.logSizes("before")
	rig.runToItsEnd(5)
	rig.sizesAfter()

	requireRetained(t, rig.stored(), all, keep, names)
	var retractions int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from check_result_retractions where result_id = $1`, retractedID).Scan(&retractions); err != nil || retractions != 0 {
		t.Fatalf("the deleted result's retractions = %d, %v; want none, gone with the result", retractions, err)
	}
	if held := rig.held(); !slices.Contains(held, openHead+" "+retentionRepo+" "+c(5)+" "+heldOpenPullRequest) {
		t.Fatalf("the held pairs are %q; want %s's pair at its open pull request's head held for it", held, openHead)
	}
}

// retentionRepos is the repositories the retention's stand-in GitHub's App is installed on.
func retentionRepos() map[string]bool {
	return map[string]bool{retentionRepo: true, "Acme/Widgets": true, "acme/gadgets": true}
}

// serverOn is a second Dispatch on database with the rig's GitHub: a restored database's, or the
// same database's after a restart.
func (r *retentionRig) serverOn(database *store.Store) (http.Handler, *server) {
	r.t.Helper()
	options := resultsGitHubOptions(r.t, retentionRepos(), nil, "main", r.github.compare, nil, r.github.routes()...)
	options.store = database
	handler, _, _, served := newRegisteredTestServer(r.t, options)
	served.retentionTestBounds = r.served.retentionTestBounds
	return handler, served
}

// restored is a Dispatch on a restore of the rig's database (storetest.Restore).
func (r *retentionRig) restored() http.Handler {
	r.t.Helper()
	handler, _ := r.serverOn(storetest.Restore(r.t, r.database))
	return handler
}

// supersede records two results of check k1 on issue as the implementer, at older and then at
// newer, and answers their ids: the first superseded by the second.
func (r *retentionRig) supersede(issue, older, newer string) (string, string) {
	r.t.Helper()
	return r.record(issue, "k1", "implementer", older), r.record(issue, "k1", "implementer", newer)
}

// isStored is whether the result id is stored.
func (r *retentionRig) isStored(id string) bool {
	r.t.Helper()
	return slices.Contains(r.stored(), id)
}

// heldReason is the reason the pair of issue at commit in retentionRepo is held for, "" where it
// is not held.
func (r *retentionRig) heldReason(issue, repo, commit string) string {
	r.t.Helper()
	var reason string
	err := r.database.Pool.QueryRow(context.Background(), `
		select reason from check_results_retention_held where issue_key = $1 and repository = $2 and commit_sha = $3`,
		issue, repo, commit).Scan(&reason)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read the held pair of %s at %s: %v", issue, commit, err)
	}
	return reason
}

func (r *retentionRig) requireUnreadHold(issue, repo, commit string) {
	r.t.Helper()
	r.requireUnansweredHold(issue, repo, commit, false)
}

// requireUnansweredHold fails the test unless issue holds (repo, commit) as github_unanswered,
// with a read_at where read is true and none where it is false.
func (r *retentionRig) requireUnansweredHold(issue, repo, commit string, read bool) {
	r.t.Helper()
	var reason string
	var wasRead bool
	if err := r.database.Pool.QueryRow(context.Background(), `
		select reason, read_at is not null from check_results_retention_held
		 where issue_key = $1 and repository = $2 and commit_sha = $3`, issue, repo, commit).Scan(&reason, &wasRead); err != nil {
		r.t.Errorf("read the held pair of %s at %s: %v", issue, commit, err)
	} else if reason != heldGitHubUnanswered || wasRead != read {
		r.t.Errorf("%s at %s is held for %q, read=%t; want github_unanswered, read=%t", issue, commit, reason, wasRead, read)
	}
}

// mustPass runs one pass and fails the test where it fails.
func (r *retentionRig) mustPass() {
	r.t.Helper()
	if err := r.pass(nil); err != nil {
		r.t.Fatalf("a retention pass: %v", err)
	}
}

// fullPage is a page of 100 pull requests whose heads are none of the commits the test records
// at, numbered from first.
func (g *retentionGitHub) fullPage(first int) []any {
	page := make([]any, 100)
	for i := range page {
		number := first + i
		page[i] = g.pullRequest(retentionRepo, number, fmt.Sprintf("%040x", 0xf0000000+number), "closed", "An unrelated change", "")
	}
	return page
}

// atBasis fails unless the results read of issue answers result id of check k1 at its basis.
func atBasis(t *testing.T, handler http.Handler, issue, id, what string) {
	t.Helper()
	standsAt(t, readResults(t, handler, issue), "k1", id, what, "at_basis", false)
}

// A merged pull request Dispatch had not stored keeps the results at its head once GitHub names
// it: the pass reads GitHub, stores the pull request, and keeps the result, which the results
// read answers at that basis, on the database and on a restore of it, the pull request on
// GitHub's second page included. A read of more than one page proves no absence, so it keeps its
// result unheld, whether a pull request that closed between the page reads moved the merged one
// off the pages read, or the pages name no pull request at the commit at all. GitHub's 422, a
// failed read, a read past the page bound and a repository the App cannot read keep the result
// and hold the pair for GitHub, and a later pass whose read answers the captured empty list on
// one page deletes it. A pass reads GitHub for at most its bound of pairs, and for none a
// commit_pull_reads row holds off.
func TestTheResultRetentionKeepsAResultAtAMergedHeadOnlyGitHubNames(t *testing.T) {
	t.Parallel()
	t.Run("what GitHub names", func(t *testing.T) {
		t.Parallel()
		rig := newRetentionRig(t, "RETM")
		g, c := rig.github, func(n int) string { return retentionCommit(100 + n) }
		learned := rig.issue("A merged head only GitHub names", "")
		learnedOld, _ := rig.supersede(learned, c(1), c(2))
		second := rig.issue("A merged head on GitHub's second page", "")
		secondOld, _ := rig.supersede(second, c(3), c(4))
		shifted := rig.issue("A merged head shifted off the pages read", "")
		shiftedOld, _ := rig.supersede(shifted, c(5), c(6))
		twoPages := rig.issue("Two pages naming no pull request at the commit", "")
		twoPagesOld, _ := rig.supersede(twoPages, c(7), c(8))
		unknown := rig.issue("A commit GitHub answers 422 for", "")
		unknownOld, _ := rig.supersede(unknown, c(9), c(10))
		failing := rig.issue("A commit whose read fails", "")
		failingOld, _ := rig.supersede(failing, c(11), c(12))
		bounded := rig.issue("A commit past the page bound", "")
		boundedOld, _ := rig.supersede(bounded, c(13), c(14))
		hidden := issueInRepository(t, rig.handler, "RETH", "acme/hidden", "A repository the App cannot read")
		uploadDocument(t, rig.handler, "/api/v1/issues/"+hidden.Key, "verification.md", retentionChecks)
		hiddenOld, _ := rig.supersede(hidden.Key, c(15), c(16))
		for _, issue := range []string{learned, second, shifted, twoPages, unknown, failing, bounded, hidden.Key} {
			rig.close(issue, "8 days")
		}

		// What GitHub answers is set only now: the record's own read-through stores what GitHub
		// names, and these pull requests are ones Dispatch has not stored.
		g.names(c(1), g.pullRequest(retentionRepo, 201, c(1), "merged", learned+" the work", c(91)))
		g.answers(c(3), func(_ string, page int) githubcaptures.Answer {
			if page == 1 {
				return githubcaptures.Capture(t, "none.http").WithBody(t, g.fullPage(1000))
			}
			return githubcaptures.Capture(t, "none.http").WithBody(t, []any{g.pullRequest(retentionRepo, 203, c(3), "merged", second+" the work", c(93))})
		})
		g.answers(c(5), func(_ string, page int) githubcaptures.Answer {
			if page == 1 {
				first := g.fullPage(1100)
				first[0] = g.pullRequest(retentionRepo, 1100, fmt.Sprintf("%040x", 0xf1), "open", "An open change", "")
				return githubcaptures.Capture(t, "none.http").WithBody(t, first)
			}
			return githubcaptures.Capture(t, "none.http").WithBody(t, []any{})
		})
		g.answers(c(7), func(_ string, page int) githubcaptures.Answer {
			if page == 1 {
				return githubcaptures.Capture(t, "none.http").WithBody(t, g.fullPage(1200))
			}
			return githubcaptures.Capture(t, "none.http").WithBody(t, g.fullPage(1300)[:1])
		})
		g.answers(c(9), func(string, int) githubcaptures.Answer { return githubcaptures.Capture(t, "unknown-422.http") })
		g.answers(c(11), func(string, int) githubcaptures.Answer {
			return githubcaptures.Answer{Status: http.StatusBadGateway, Header: http.Header{}, Body: []byte(`{"message":"Server Error"}`)}
		})
		g.answers(c(13), func(_ string, page int) githubcaptures.Answer {
			return githubcaptures.Capture(t, "none.http").WithBody(t, g.fullPage(2000+100*page))
		})

		rig.mustPass()
		for id, what := range map[string]string{
			learnedOld: "a result at a merged head only GitHub named", secondOld: "a result at a merged head on GitHub's second page",
			shiftedOld:  "a result whose merged head a closing pull request shifted off the pages read",
			twoPagesOld: "a result at a commit two pages named no pull request at", unknownOld: "a result at a commit GitHub answered 422 for",
			failingOld: "a result at a commit whose read failed", boundedOld: "a result at a commit past the page bound",
			hiddenOld: "a result of a repository the App cannot read",
		} {
			if !rig.isStored(id) {
				t.Errorf("%s is gone after the pass; want it kept", what)
			}
		}
		for _, held := range []struct{ issue, repo, commit, reason string }{
			{learned, retentionRepo, c(1), ""}, {shifted, retentionRepo, c(5), ""}, {twoPages, retentionRepo, c(7), ""},
			{unknown, retentionRepo, c(9), heldGitHubUnanswered}, {failing, retentionRepo, c(11), heldGitHubUnanswered},
			{bounded, retentionRepo, c(13), heldGitHubUnanswered}, {hidden.Key, "acme/hidden", c(15), heldGitHubUnanswered},
		} {
			if reason := rig.heldReason(held.issue, held.repo, held.commit); reason != held.reason {
				t.Errorf("the pair of %s at %s is held for %q; want %q", held.issue, held.commit, reason, held.reason)
			}
		}
		atBasis(t, rig.handler, learned, learnedOld, "the result at the merged head GitHub named, after the pass")
		atBasis(t, rig.handler, second, secondOld, "the result at the merged head on GitHub's second page, after the pass")

		for _, commit := range []string{c(9), c(11), c(13)} {
			g.answers(commit, func(string, int) githubcaptures.Answer { return githubcaptures.Capture(t, "none.http") })
		}
		rig.mustPass()
		for id, what := range map[string]string{unknownOld: "422", failingOld: "a failed read", boundedOld: "a read past the page bound"} {
			if rig.isStored(id) {
				t.Errorf("the result held after %s is stored after a pass whose read answered an empty list on one page; want it deleted", what)
			}
		}
		if !rig.isStored(hiddenOld) || rig.heldReason(hidden.Key, "acme/hidden", c(15)) != heldGitHubUnanswered {
			t.Errorf("the result of a repository the App cannot read: stored %t, held for %q; want it stored and held for GitHub",
				rig.isStored(hiddenOld), rig.heldReason(hidden.Key, "acme/hidden", c(15)))
		}
		restored := rig.restored()
		atBasis(t, restored, learned, learnedOld, "the result at the merged head GitHub named, on a restore")
		atBasis(t, restored, second, secondOld, "the result at the merged head on GitHub's second page, on a restore")
	})

	t.Run("the bound of a pass and a read held off", func(t *testing.T) {
		t.Parallel()
		rig := newRetentionRig(t, "RETB")
		rig.served.retentionTestBounds.pairs = 2
		c := func(n int) string { return retentionCommit(200 + n) }
		var olds []string
		for i := range 4 {
			issue := rig.issue(fmt.Sprintf("Superseded results %d", i), "")
			old, _ := rig.supersede(issue, c(2*i), c(2*i+1))
			olds = append(olds, old)
			rig.close(issue, "8 days")
		}
		heldOff := rig.issue("A commit a read holds off", "")
		heldOffOld, _ := rig.supersede(heldOff, c(20), c(21))
		rig.close(heldOff, "8 days")
		if _, err := rig.database.Pool.Exec(context.Background(),
			`insert into commit_pull_reads (repo, sha, not_before) values ($1, $2, now() + interval '1 hour')`, retentionRepo, c(20)); err != nil {
			t.Fatalf("hold a commit's read off: %v", err)
		}
		heldOffBefore := func() int {
			rig.github.mu.Lock()
			defer rig.github.mu.Unlock()
			return rig.github.pullReads[c(20)]
		}()
		readsBefore := func() int {
			rig.github.mu.Lock()
			defer rig.github.mu.Unlock()
			total := 0
			for _, reads := range rig.github.pullReads {
				total += reads
			}
			return total
		}
		before := readsBefore()
		rig.mustPass()
		if reads := readsBefore() - before; reads != 2 {
			t.Fatalf("a pass of a bound of 2 pairs read %d commits' pull requests; want 2", reads)
		}
		for range 5 {
			rig.mustPass()
		}
		for _, old := range olds {
			if rig.isStored(old) {
				t.Errorf("a superseded result is stored after the passes read every pair; want it deleted")
			}
		}
		rig.github.mu.Lock()
		heldOffReads := rig.github.pullReads[c(20)] - heldOffBefore
		rig.github.mu.Unlock()
		if heldOffReads != 0 || !rig.isStored(heldOffOld) {
			t.Fatalf("the commit a commit_pull_reads row holds off was read %d times, and its result stored %t; want no read and the result kept",
				heldOffReads, rig.isStored(heldOffOld))
		}
	})
}

func TestTheResultRetentionKeepsTheResolvedRepositoryName(t *testing.T) {
	t.Parallel()
	const repo = "Acme/Widgets"
	const number = 301
	rig := newRetentionRig(t, "RETC")
	issue := rig.issue("A pull request in a mixed-case repository", "")
	head := retentionCommit(301)
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `update issues set repo = $1 where key = $2`, repo, issue); err != nil {
		t.Fatalf("set the issue's repository: %v", err)
	}
	old, _ := rig.supersede(issue, head, retentionCommit(302))
	rig.close(issue, "8 days")

	// The stored closed head does not exempt the commit from a GitHub read. The pull request
	// GitHub names is merged and still belongs to the same issue.
	writeHead(t, rig.database, repo, number, head, "closed", issue)
	pull := rig.github.pullRequest(repo, number, head, "merged", issue+" the work", retentionCommit(303))
	pull["updated_at"] = time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	rig.github.names(head, pull)

	rig.mustPass()
	if !rig.isStored(old) {
		t.Errorf("%s check k1: the result at the merged head was deleted", issue)
	}
	var names, states []string
	if err := rig.database.Pool.QueryRow(ctx, `
		select array_agg(repo order by repo), array_agg(state order by repo)
		  from pull_request_heads where lower(repo) = lower($1) and number = $2`, repo, number).Scan(&names, &states); err != nil {
		t.Fatalf("read the rows of %s#%d: %v", repo, number, err)
	}
	if !slices.Equal(names, []string{repo}) || !slices.Equal(states, []string{"merged"}) {
		t.Errorf("%s#%d has repository keys %q and states %q; want one merged row under %q", repo, number, names, states, repo)
	}
	var changed int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from events where issue_key = $1 and type = $2`, issue, delivery.AttributionEventType).Scan(&changed); err != nil {
		t.Fatalf("count attribution changes on %s: %v", issue, err)
	}
	if changed != 0 {
		t.Errorf("%s has %d attribution change events; the pull request still belongs to that issue", issue, changed)
	}
}

// The name a merged pull request's head row is stored under does not change what the pass
// deletes: clause 3 of the rule matches a head by its commit alone, in any repository
// (retentionReadOrder's and storedRetentionHeads' reads of pull_request_heads), so a superseded
// result at a merged head is kept whether the head's row stands under the old name of the rename
// pair oldco/widgets -> acme/widgets or under its new name, and the same result at a commit no head
// row holds is deleted, the control that makes the other two mean something.
func TestTheResultRetentionKeepsAResultAtAMergedHeadWhateverNameItIsStoredUnder(t *testing.T) {
	t.Parallel()
	c := func(n int) string { return retentionCommit(1500 + n) }
	for _, row := range []struct {
		name, project string
		// headRepo is the name the merged head row at the older result's commit is stored
		// under, "" for no row.
		headRepo string
		kept     bool
	}{
		// The stand-in GitHub answers what deletes the older result with no setting of this
		// test's: the captured empty list for the commit's pull requests, whole on one page, and
		// a default branch whose tip does not carry the commit (retentionGitHub).
		{"no head row", "RETG", "", false},
		{"the merged head row under the pair's old name", "RETP", "oldco/widgets", true},
		{"the merged head row under the pair's new name", "RETV", retentionRepo, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRetentionRig(t, row.project)
			ctx := context.Background()
			issue := rig.issue("A superseded result: "+row.name, "")
			// The results are recorded before the head row is written, so neither links its commit
			// to the head row's repository: each is of the issue's own repository, which the
			// stand-in GitHub answers for, and only the stored head row can keep the older one.
			older, newer := rig.supersede(issue, c(1), c(2))
			if row.headRepo != "" {
				writeHead(t, rig.database, row.headRepo, 1501, c(1), "merged", issue)
			}
			// No route writes a rename pair, so the pair is written by SQL, as the rule test's case
			// of an issue stored under a rename pair's old name writes it.
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into repo_projects (repo, project, created_by, renamed_to)
				values ('oldco/widgets', $1, '{"kind":"user","id":"alice"}', $2)`, rig.project, retentionRepo); err != nil {
				t.Fatalf("%s: seed the pair oldco/widgets -> %s: %v", row.name, retentionRepo, err)
			}
			rig.close(issue, "8 days")

			rig.runToItsEnd(5)
			var heads string
			if err := rig.database.Pool.QueryRow(ctx,
				`select coalesce(string_agg(repo, ' ' order by repo), '') from pull_request_heads where head_sha = $1`, c(1)).Scan(&heads); err != nil {
				t.Fatalf("%s: read the head rows at the older result's commit: %v", row.name, err)
			}
			if heads != row.headRepo {
				t.Fatalf("%s: the head rows at the older result's commit stand under %q after the run; want %q", row.name, heads, row.headRepo)
			}
			if stored := rig.isStored(older); stored != row.kept {
				t.Errorf("%s: the superseded result at the merged head's commit is stored %t after the run; want %t", row.name, stored, row.kept)
			}
			if !rig.isStored(newer) {
				t.Errorf("%s: the newest result of the check and role is gone after the run; want it kept", row.name)
			}
		})
	}
}

// The default branch: GitHub's list of a commit's pull requests names, for a commit on it, the
// pull request that brought it there and not every pull request whose head it is, so a result at
// a commit the default branch carries is kept and not held, whatever a stored or cached answer
// says; off it, a complete answer naming B keeps the result by B's stored row, and one naming none
// deletes it; a comparison that fails keeps and holds it. A default branch switched or
// force-pushed between the reads keeps and holds a result GitHub named only A for, and a later
// pass whose reads find the branch moving forward, with an answer naming B, keeps it by B's row.
func TestTheResultRetentionKeepsAResultAtACommitOnTheDefaultBranch(t *testing.T) {
	t.Parallel()
	c := func(n int) string { return retentionCommit(300 + n) }
	t.Run("on and off the default branch", func(t *testing.T) {
		t.Parallel()
		rig := newRetentionRig(t, "RETD")
		g := rig.github
		onMain := rig.issue("A commit on the default branch", "")
		onMainOld, _ := rig.supersede(onMain, c(1), c(2))
		offB := rig.issue("A commit off the default branch that B heads", "")
		offBOld, _ := rig.supersede(offB, c(3), c(4))
		offNone := rig.issue("A commit off the default branch nothing heads", "")
		offNoneOld, _ := rig.supersede(offNone, c(5), c(6))
		failing := rig.issue("A commit whose comparison fails", "")
		failingOld, _ := rig.supersede(failing, c(7), c(8))
		storedNo := rig.issue("A commit a stored no puts off the default branch", "")
		storedNoOld, _ := rig.supersede(storedNo, c(9), c(10))
		for _, issue := range []string{onMain, offB, offNone, failing, storedNo} {
			rig.close(issue, "8 days")
		}
		g.mu.Lock()
		g.onMain[c(1)], g.onMain[c(9)] = true, true
		g.compareFails[c(7)] = http.StatusBadGateway
		g.mu.Unlock()
		g.names(c(1), g.pullRequest(retentionRepo, 301, c(91), "merged", "A brought it to main", c(1)))
		g.names(c(3), g.pullRequest(retentionRepo, 303, c(3), "merged", "B, merged into another branch", c(93)))
		g.names(c(9), g.pullRequest(retentionRepo, 309, c(99), "merged", "A brought it to main", c(9)))
		if _, err := rig.database.Pool.Exec(context.Background(),
			`insert into branch_commits (repo, branch, sha, on_branch, checked_at) values ($1, 'main', $2, false, now() - interval '1 minute')`,
			retentionRepo, c(9)); err != nil {
			t.Fatalf("store a branch_commits no: %v", err)
		}

		rig.mustPass()
		for _, row := range []struct {
			issue, id, commit, reason, what string
			stored                          bool
		}{
			{onMain, onMainOld, c(1), "", "a result at a commit the default branch carries", true},
			{offB, offBOld, c(3), "", "a result off the default branch at B's head", true},
			{offNone, offNoneOld, c(5), "", "a result off the default branch that nothing heads", false},
			{failing, failingOld, c(7), heldGitHubUnanswered, "a result whose comparison failed", true},
			{storedNo, storedNoOld, c(9), "", "a result at a commit a stored no puts off the default branch, which GitHub's tip carries", true},
		} {
			if rig.isStored(row.id) != row.stored {
				t.Errorf("%s: stored %t after the pass; want %t", row.what, rig.isStored(row.id), row.stored)
			}
			if reason := rig.heldReason(row.issue, retentionRepo, row.commit); reason != row.reason {
				t.Errorf("%s: held for %q; want %q", row.what, reason, row.reason)
			}
		}
		restored := rig.restored()
		for issue, id := range map[string]string{onMain: onMainOld, offB: offBOld, storedNo: storedNoOld} {
			resultRead(t, readResults(t, restored, issue), "k1", id)
		}
	})

	t.Run("a cached default branch of another name", func(t *testing.T) {
		t.Parallel()
		rig := newRetentionRig(t, "RETC")
		g := rig.github
		g.mu.Lock()
		g.branches = []string{"trunk"}
		g.mu.Unlock()
		issue := rig.issue("A repository whose default branch the cache names trunk", "")
		old, _ := rig.supersede(issue, c(11), c(12))
		readResults(t, rig.handler, issue)
		rig.close(issue, "8 days")
		g.mu.Lock()
		g.branches, g.refsAsked = []string{"main"}, nil
		g.mu.Unlock()
		rig.mustPass()
		g.mu.Lock()
		asked := slices.Clone(g.refsAsked)
		g.mu.Unlock()
		if len(asked) != 2 || asked[0] != "main" || asked[1] != "main" {
			t.Fatalf("the pass read the refs %q; want main twice, the branch GitHub names now", asked)
		}
		if rig.isStored(old) {
			t.Fatalf("a superseded result off main is stored; want it deleted")
		}
	})

	for _, moved := range []struct {
		name    string
		prepare func(g *retentionGitHub)
	}{
		{"the default branch switched between the reads", func(g *retentionGitHub) {
			g.branches = []string{"main", "trunk"}
		}},
		{"the default branch force-pushed between the reads", func(g *retentionGitHub) {
			pushed := "8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f"
			g.tips = []string{retentionTip, pushed}
			g.carries = func(tip, commit string) bool { return tip == retentionTip && commit != pushed }
		}},
	} {
		t.Run(moved.name, func(t *testing.T) {
			t.Parallel()
			rig := newRetentionRig(t, "RETF")
			g := rig.github
			issue := rig.issue("A commit on the branch before it moved", "")
			old, _ := rig.supersede(issue, c(21), c(22))
			rig.close(issue, "8 days")
			g.names(c(21), g.pullRequest(retentionRepo, 321, c(97), "merged", "A brought it to main", c(21)))
			g.mu.Lock()
			moved.prepare(g)
			g.mu.Unlock()
			rig.mustPass()
			if !rig.isStored(old) || rig.heldReason(issue, retentionRepo, c(21)) != heldGitHubUnanswered {
				t.Fatalf("%s: the result is stored %t and held for %q; want it kept and held for GitHub",
					moved.name, rig.isStored(old), rig.heldReason(issue, retentionRepo, c(21)))
			}
			g.mu.Lock()
			g.branches, g.tips, g.carries = []string{"main"}, []string{retentionTip}, nil
			g.mu.Unlock()
			g.names(c(21), g.pullRequest(retentionRepo, 322, c(21), "merged", "B, merged into another branch", c(98)))
			rig.mustPass()
			if !rig.isStored(old) || rig.heldReason(issue, retentionRepo, c(21)) != "" {
				t.Fatalf("%s, then a pass whose reads find the branch moving forward and an answer naming B: stored %t, held for %q; want it kept by B's row and not held",
					moved.name, rig.isStored(old), rig.heldReason(issue, retentionRepo, c(21)))
			}
		})
	}
}

// productionCheck is a Verification document of one after_merge check whose subject is
// production: the live subject of an open issue a deploy reads (delivery/deploys.go).
const productionCheck = ":::check{#live when=\"after_merge\" subject=\"production\"}\nProduction answers.\n:::\n"

// resultAnswers is, for each check of a read, each result's id and where its commit stands, and
// the check's pass_stands.
type resultAnswers map[string]struct {
	results    map[string]string
	passStands string
}

func answersOf(read issueResults) resultAnswers {
	answers := resultAnswers{}
	for _, check := range read.Checks {
		entry := answers[check.BlockID]
		entry.results, entry.passStands = map[string]string{}, check.PassStands.Answer
		for _, result := range check.Results {
			stands := ""
			if result.CommitStands != nil {
				stands = result.CommitStands.Answer
			}
			entry.results[result.ID] = stands
		}
		answers[check.BlockID] = entry
	}
	return answers
}

// requireSurvivors fails unless after lists, of the results before listed, exactly the survivors,
// each answered as before listed it, and every check's pass_stands as before; each failure names
// the issue, the check and the result.
func requireSurvivors(t *testing.T, what, issue string, before, after resultAnswers, survivors []string, names map[string]string, samePassStands bool) {
	t.Helper()
	for check, was := range before {
		now := after[check]
		for id, stands := range was.results {
			got, listed := now.results[id]
			switch {
			case slices.Contains(survivors, id) && !listed:
				t.Errorf("%s: issue %s, check %s: %s answers no result, and it did before the retention", what, issue, check, names[id])
			case slices.Contains(survivors, id) && got != stands:
				t.Errorf("%s: issue %s, check %s: %s stands %q, and stood %q before the retention", what, issue, check, names[id], got, stands)
			case !slices.Contains(survivors, id) && listed:
				t.Errorf("%s: issue %s, check %s: %s is still listed; want it gone", what, issue, check, names[id])
			}
		}
		for id := range now.results {
			if _, was := was.results[id]; !was {
				t.Errorf("%s: issue %s, check %s: result %s is listed, and was not before the retention", what, issue, check, id)
			}
		}
		if samePassStands && now.passStands != was.passStands {
			t.Errorf("%s: issue %s, check %s: pass_stands %q, and %q before the retention", what, issue, check, now.passStands, was.passStands)
		}
	}
}

// Every read of a kept result answers as before the retention, on the database and on a restore
// of it: the results route lists exactly the survivors, each standing where it stood, with each
// check's pass_stands as before, among them an old merged head's result superseded by a newer
// merged head's; the read at a past cut lists exactly the survivors among what it listed; each
// check that had a result still has one (docs.CICheckRuleIn, ciCheckRecorded); a deploy finds
// the open issue holding a production result (delivery.RecordDeploy, liveCheckIssues); a kept
// result's retraction reads with its reason, a new retraction of a kept result is taken, and a
// retraction of a deleted result answers 404. The test's switch deleteMergedHeads makes the rule
// delete merged heads' results too, and the test then fails, naming the issue and the check of
// #69's result. The test logs check_results' sizes before and after the run and holds them to
// their bounds (sizesAfter).
func TestEveryKeptResultAnswersTheSameAfterTheRetentionAndARestore(t *testing.T) {
	t.Parallel()
	const deleteMergedHeads = false
	rig := newRetentionRig(t, "RETK")
	rig.served.retentionDeletesMergedHeads = deleteMergedHeads
	c := func(n int) string { return retentionCommit(400 + n) }
	ctx := context.Background()
	names := map[string]string{}

	merged := rig.issue("Two merged pull requests", "")
	writeHead(t, rig.database, retentionRepo, 69, c(69), "merged", merged)
	writeHead(t, rig.database, retentionRepo, 70, c(70), "merged", merged)
	stray := rig.record(merged, "k1", "implementer", c(1))
	names[stray] = "the result at a commit no pull request heads"
	at69 := rig.record(merged, "k1", "implementer", c(69))
	names[at69] = "the result at #69, the older merged head"
	at70 := rig.record(merged, "k1", "implementer", c(70))
	names[at70] = "the result at #70, the newer merged head"
	after := rig.record(merged, "k2", "implementer", c(70))
	names[after] = "the after_merge result"
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+at69+"/retract",
		map[string]any{"reason": "The run read an older build."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("retract the result at #69: status=%d body=%s", response.Code, response.Body.String())
	}
	live := rig.issue("An open issue whose production check has a result", "")
	uploadDocument(t, rig.handler, "/api/v1/issues/"+live, "verification.md", productionCheck)
	liveResult := rig.record(live, "live", "implementer", c(2))
	names[liveResult] = "the open issue's production result"
	rig.close(merged, "8 days")

	beforeMerged, beforeLive := readResults(t, rig.handler, merged), readResults(t, rig.handler, live)
	cut := settledResultsCut(t, rig.database, rig.served)
	cutRead := func(handler http.Handler) resultAnswers {
		checks, _ := readChecksAtTheCut(t, handler, "/api/v1/issues/"+merged+"/results", cut)
		answers := resultAnswers{}
		for block, check := range checks {
			entry := answers[block]
			entry.results = map[string]string{}
			for _, result := range check.results {
				id, _ := result["id"].(string)
				entry.results[id] = ""
			}
			answers[block] = entry
		}
		return answers
	}
	beforeCut := cutRead(rig.handler)
	rig.logSizes("before")
	rig.runToItsEnd(5)
	rig.sizesAfter()

	survivors := []string{at69, at70, after, liveResult}
	for _, read := range []struct {
		what    string
		handler http.Handler
	}{{"the database after the retention", rig.handler}, {"a restore of it", rig.restored()}} {
		requireSurvivors(t, read.what, merged, answersOf(beforeMerged), answersOf(readResults(t, read.handler, merged)), survivors, names, true)
		requireSurvivors(t, read.what, live, answersOf(beforeLive), answersOf(readResults(t, read.handler, live)), survivors, names, true)
		requireSurvivors(t, read.what+", read at a past cut", merged, beforeCut, cutRead(read.handler), survivors, names, false)
	}
	if retraction := resultRead(t, readResults(t, rig.handler, merged), "k1", at69).Retracted; retraction == nil || retraction.Reason != "The run read an older build." {
		t.Fatalf("the kept result at #69 reads its retraction as %+v; want it with its reason", retraction)
	}

	restoredStore := storetest.Restore(t, rig.database)
	for _, check := range []struct{ artifact, block string }{
		{beforeMerged.VerificationArtifactID, "k1"}, {beforeMerged.VerificationArtifactID, "k2"}, {beforeLive.VerificationArtifactID, "live"},
	} {
		for _, database := range []*store.Store{rig.database, restoredStore} {
			rule, err := docs.CICheckRuleIn(ctx, database.Pool, check.artifact, check.block,
				docs.CheckAttributes{When: docs.CheckWhenBeforeMerge, NegativeControl: "Break it."})
			if err != nil || rule == "" {
				t.Errorf("check %s of %s reads as holding no result (%q, %v); want the result it had", check.block, check.artifact, rule, err)
			}
		}
	}
	for _, database := range []*store.Store{rig.database, restoredStore} {
		if _, _, err := delivery.RecordDeploy(ctx, database.Pool, events.NewBroker(), model.Deploy{
			Repo: retentionRepo, Program: "worker", Commit: c(3), DeployedAt: time.Now(), RecordedBy: model.Actor{Kind: "user", ID: "alice"},
		}); err != nil {
			t.Fatalf("record a deploy: %v", err)
		}
		var deployed int
		if err := database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = 'deploy.recorded'`, live).Scan(&deployed); err != nil || deployed != 1 {
			t.Errorf("the open issue holding a production result took %d deploy events (%v); want one: the deploy finds its live check", deployed, err)
		}
	}

	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+at70+"/retract",
		map[string]any{"reason": "A second look."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("retract a kept result: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+stray+"/retract",
		map[string]any{"reason": "Too late."}, "alice"); response.Code != http.StatusNotFound {
		t.Fatalf("retract a deleted result: status=%d body=%s; want 404", response.Code, response.Body.String())
	}
}

// heldAt is the held_at of each held pair of issue, by commit.
func (r *retentionRig) heldAt(issue string) map[string]time.Time {
	r.t.Helper()
	rows, err := r.database.Pool.Query(context.Background(),
		`select commit_sha, held_at from check_results_retention_held where issue_key = $1`, issue)
	if err != nil {
		r.t.Fatalf("read the held pairs of %s: %v", issue, err)
	}
	defer rows.Close()
	held := map[string]time.Time{}
	for rows.Next() {
		var commit string
		var at time.Time
		if err := rows.Scan(&commit, &at); err != nil {
			r.t.Fatalf("read a held pair: %v", err)
		}
		held[commit] = at
	}
	return held
}

// cursor is the retention's cursor issue, "" at the start of the order.
func (r *retentionRig) cursor() string {
	r.t.Helper()
	var key *string
	if err := r.database.Pool.QueryRow(context.Background(), `select cursor_issue_key from check_results_retention`).Scan(&key); err != nil {
		r.t.Fatalf("read the cursor: %v", err)
	}
	if key == nil {
		return ""
	}
	return *key
}

// countStored is how many of ids are stored.
func (r *retentionRig) countStored(ids ...string) int {
	r.t.Helper()
	stored := r.stored()
	count := 0
	for _, id := range ids {
		if slices.Contains(stored, id) {
			count++
		}
	}
	return count
}

// The pass deletes one batch at a time and resumes from its cursor: an issue with more deletable
// results than one batch keeps the cursor before it until they are all gone; two issues closed at
// one moment are both judged; a pass that deletes nothing moves the cursor; a pass whose
// transaction fails deletes and moves nothing; a pass after a restart starts at the cursor; an
// issue that ages in later is judged. A result at an open pull request's head holds its issue
// while the cursor moves on, and is deleted once the pull request closes unmerged, or kept for
// good once it merges, the issue leaving the held table either way, once its last deletable
// result is gone. With more held issues than one pass's held budget, a fresh issue's result is
// still deleted, and every held issue is judged in turn. Each part logs check_results' sizes
// before its first pass and after its last and holds them to their bounds (sizesAfter).
func TestTheResultRetentionPassDeletesOneBatchAndResumesFromItsCursor(t *testing.T) {
	t.Parallel()
	c := func(n int) string { return retentionCommit(500 + n) }
	ctx := context.Background()
	t.Run("batches and the cursor", func(t *testing.T) {
		t.Parallel()
		rig := newRetentionRig(t, "RETQ")
		rig.served.retentionTestBounds.batch, rig.served.retentionTestBounds.freshIssues = 2, 1
		big := rig.issue("More deletable results than a batch", "")
		var bigOld []string
		for i := range 5 {
			bigOld = append(bigOld, rig.record(big, "k1", "implementer", c(i)))
		}
		rig.record(big, "k1", "implementer", c(5))
		twinA := rig.issue("Closed at one moment, the first", "")
		twinAOld, _ := rig.supersede(twinA, c(10), c(11))
		twinB := rig.issue("Closed at one moment, the second", "")
		twinBOld, _ := rig.supersede(twinB, c(12), c(13))
		nothing := rig.issue("Nothing to delete", "")
		rig.record(nothing, "k1", "implementer", c(14))
		failed := rig.issue("A pass whose transaction fails", "")
		failedOld, _ := rig.supersede(failed, c(15), c(16))
		agesIn := rig.issue("An issue that ages in later", "")
		agesInOld, _ := rig.supersede(agesIn, c(17), c(18))
		for i, issue := range []string{big, twinA, twinB, nothing, failed} {
			closed := []string{"10 days", "9 days", "9 days", "8 days 12 hours", "8 days"}[i]
			rig.close(issue, closed)
		}
		if _, err := rig.database.Pool.Exec(ctx, `update issues set closed_at = (select closed_at from issues where key = $1) where key = $2`, twinA, twinB); err != nil {
			t.Fatalf("close the twins at one moment: %v", err)
		}
		rig.close(agesIn, "6 days")
		rig.logSizes("before")

		for pass, want := range []int{3, 1, 0} {
			rig.mustPass()
			if stored := rig.countStored(bigOld...); stored != want {
				t.Fatalf("after pass %d, %d of the issue's 5 deletable results are stored; want %d, two a pass", pass+1, stored, want)
			}
			if pass < 2 && rig.cursor() == big {
				t.Fatalf("after pass %d the cursor moved past %s, whose deletable results the batch left", pass+1, big)
			}
		}
		// One fresh issue a pass: the cursor stands at the first twin after its pass, and the
		// second, closed at the same moment, comes after it by its key.
		rig.mustPass()
		if rig.cursor() != twinA || rig.isStored(twinAOld) {
			t.Fatalf("after the first twin's pass the cursor is %q and its result stored %t; want the cursor at %s and the result deleted",
				rig.cursor(), rig.isStored(twinAOld), twinA)
		}
		rig.mustPass()
		if rig.cursor() != twinB || rig.isStored(twinBOld) {
			t.Fatalf("after the second twin's pass the cursor is %q and its result stored %t; want both issues closed at one moment judged",
				rig.cursor(), rig.isStored(twinBOld))
		}
		rig.mustPass()
		if cursor := rig.cursor(); cursor != nothing {
			t.Fatalf("the cursor is %q after a pass over an issue with nothing to delete; want it moved to %s", cursor, nothing)
		}
		rig.served.retentionBeforeCommit = func(context.Context, pgx.Tx) error { return fmt.Errorf("the cursor write failed") }
		if err := rig.pass(nil); err == nil {
			t.Fatal("a pass whose transaction fails answered no error")
		}
		rig.served.retentionBeforeCommit = nil
		if !rig.isStored(failedOld) || rig.cursor() != nothing {
			t.Fatalf("a pass whose transaction failed left the result stored %t and the cursor at %q; want it stored and the cursor at %s",
				rig.isStored(failedOld), rig.cursor(), nothing)
		}
		_, restarted := rig.serverOn(rig.database)
		if err := restarted.retainCheckResults(ctx, slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
			t.Fatalf("a pass after a restart: %v", err)
		}
		if rig.isStored(failedOld) || rig.cursor() != failed {
			t.Fatalf("a pass after a restart left the result stored %t and the cursor at %q; want it deleted and the cursor at %s",
				rig.isStored(failedOld), rig.cursor(), failed)
		}
		if !rig.isStored(agesInOld) {
			t.Fatal("the result of an issue closed six days ago is gone; want it kept until its week is out")
		}
		rig.close(agesIn, "7 days 1 minute")
		rig.mustPass()
		if rig.isStored(agesInOld) {
			t.Fatal("the result of an issue that aged in is stored after its pass; want it deleted")
		}
		rig.sizesAfter()
	})

	t.Run("held issues", func(t *testing.T) {
		t.Parallel()
		rig := newRetentionRig(t, "RETO")
		rig.served.retentionTestBounds.batch = 2
		closes := rig.issue("An open pull request that closes unmerged", "")
		closesOld, _ := rig.supersede(closes, c(20), c(21))
		merges := rig.issue("An open pull request that merges", "")
		mergesOld, _ := rig.supersede(merges, c(22), c(23))
		many := rig.issue("An open pull request over three re-runs", "")
		manyOld := []string{rig.record(many, "k1", "implementer", c(24)), rig.record(many, "k1", "implementer", c(24)), rig.record(many, "k1", "implementer", c(24))}
		rig.record(many, "k1", "implementer", c(25))
		writeHead(t, rig.database, retentionRepo, 520, c(20), "open", closes)
		writeHead(t, rig.database, retentionRepo, 522, c(22), "open", merges)
		writeHead(t, rig.database, retentionRepo, 524, c(24), "open", many)
		for _, issue := range []string{closes, merges, many} {
			rig.close(issue, "8 days")
		}
		rig.logSizes("before")
		rig.mustPass()
		for issue, commit := range map[string]string{closes: c(20), merges: c(22), many: c(24)} {
			if reason := rig.heldReason(issue, retentionRepo, commit); reason != heldOpenPullRequest {
				t.Fatalf("%s's pair at its open pull request's head is held for %q; want %s", issue, reason, heldOpenPullRequest)
			}
		}
		if rig.cursor() != many {
			t.Fatalf("the cursor is %q; want it past every held issue, at %s", rig.cursor(), many)
		}
		writeHead(t, rig.database, retentionRepo, 520, c(20), "closed", closes)
		writeHead(t, rig.database, retentionRepo, 522, c(22), "merged", merges)
		writeHead(t, rig.database, retentionRepo, 524, c(24), "closed", many)
		rig.mustPass()
		if rig.isStored(closesOld) || rig.heldReason(closes, retentionRepo, c(20)) != "" {
			t.Fatalf("after its pull request closed unmerged, the result is stored %t and held for %q; want it deleted and not held",
				rig.isStored(closesOld), rig.heldReason(closes, retentionRepo, c(20)))
		}
		if !rig.isStored(mergesOld) || rig.heldReason(merges, retentionRepo, c(22)) != "" {
			t.Fatalf("after its pull request merged, the result is stored %t and held for %q; want it kept and not held",
				rig.isStored(mergesOld), rig.heldReason(merges, retentionRepo, c(22)))
		}
		if stored := rig.countStored(manyOld...); stored == 0 || rig.heldReason(many, retentionRepo, c(24)) == "" {
			t.Fatalf("after the pull request over three re-runs closed, a batch of 2 left %d of them and the pair held for %q; want one left and the pair held",
				stored, rig.heldReason(many, retentionRepo, c(24)))
		}
		for range 2 {
			rig.mustPass()
		}
		if stored := rig.countStored(manyOld...); stored != 0 || rig.heldReason(many, retentionRepo, c(24)) != "" {
			t.Fatalf("after later passes, %d of the re-runs are stored and the pair held for %q; want none and not held",
				stored, rig.heldReason(many, retentionRepo, c(24)))
		}
		rig.sizesAfter()
	})

	t.Run("held issues past the held budget", func(t *testing.T) {
		t.Parallel()
		rig := newRetentionRig(t, "RETS")
		rig.served.retentionTestBounds.heldIssues = 2
		var held []string
		for i := range 3 {
			issue := rig.issue(fmt.Sprintf("Held behind an open pull request %d", i), "")
			rig.supersede(issue, c(30+2*i), c(31+2*i))
			writeHead(t, rig.database, retentionRepo, 530+i, c(30+2*i), "open", issue)
			rig.close(issue, "9 days")
			held = append(held, issue)
		}
		rig.logSizes("before")
		rig.mustPass()
		fresh := rig.issue("A fresh issue past the cursor", "")
		freshOld, _ := rig.supersede(fresh, c(40), c(41))
		rig.close(fresh, "8 days")
		rig.mustPass()
		if rig.isStored(freshOld) {
			t.Fatal("with more held issues than the held budget, a fresh issue's deletable result is stored after its pass; want it deleted")
		}
		first := map[string]time.Time{}
		for _, issue := range held {
			first[issue] = rig.heldAt(issue)[retentionCommit(500+30+2*slices.Index(held, issue))]
		}
		for range 3 {
			rig.mustPass()
		}
		for _, issue := range held {
			if moved := rig.heldAt(issue)[retentionCommit(500+30+2*slices.Index(held, issue))]; !moved.After(first[issue]) {
				t.Errorf("%s's held_at stayed at %v over three passes of a budget of 2; want every held issue judged in turn", issue, moved)
			}
		}
		rig.sizesAfter()
	})
}

func TestTheResultRetentionDefersACandidateOutsideItsOwnerLocks(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETO")
	rig.served.retentionTestBounds.freshIssues = 2
	commit := retentionCommit(901)
	first := rig.issue("An earlier check at the same commit", "")
	firstOld, _ := rig.supersede(first, commit, retentionCommit(902))
	check := rig.issue("A check with a result not yet superseded", "")
	olderRecorder := rig.issue("The older result's recording issue", check)
	newerRecorder := rig.issue("The newer result's recording issue", check)
	older := rig.record(olderRecorder, "k1", "implementer", commit)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+check, "verification.md", retentionChecksReworded)
	rig.close(first, "11 days")
	rig.close(check, "10 days")
	rig.close(olderRecorder, "9 days")
	rig.close(newerRecorder, "8 days")

	// The first issue makes the pass read the shared commit. The second issue's result becomes
	// a candidate only after that read, and its recording issue is outside the fresh budget.
	var newer string
	rig.served.retentionBeforeJudge = func() {
		newer = rig.record(newerRecorder, "k1", "implementer", retentionCommit(903))
	}
	rig.mustPass()
	rig.served.retentionBeforeJudge = nil
	if rig.isStored(firstOld) {
		t.Errorf("%s check k1: the result with both owners locked was not deleted", first)
	}
	if !rig.isStored(older) || !rig.isStored(newer) {
		t.Errorf("%s check k1: a result was deleted before the pass had its recording issue's lock", check)
	}
	if reason := rig.heldReason(check, retentionRepo, commit); reason != "" {
		t.Errorf("%s check k1: a result outside the locks was held for %q", check, reason)
	}
	if cursor := rig.cursor(); cursor != first {
		t.Errorf("cursor is %s; want %s, before the unfinished check issue %s", cursor, first, check)
	}
	rig.mustPass()
	if rig.isStored(older) || !rig.isStored(newer) {
		t.Errorf("%s check k1: after the next pass, stored older=%t newer=%t; want only the newer result",
			check, rig.isStored(older), rig.isStored(newer))
	}
}

func TestTheResultRetentionJudgesAnUnreadGitHubHoldBeforeOpenPullRequestHolds(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETP")
	rig.served.retentionTestBounds.heldIssues = 2
	rig.served.retentionTestBounds.pairs = 1
	for i := range rig.served.retentionTestBounds.heldIssues + 1 {
		issue := rig.issue(fmt.Sprintf("Held behind open pull request %d", i), "")
		head := retentionCommit(910 + 2*i)
		rig.supersede(issue, head, retentionCommit(911+2*i))
		writeHead(t, rig.database, retentionRepo, 910+i, head, "open", issue)
		rig.close(issue, "9 days")
	}
	issue := rig.issue("Held because the GitHub budget ran out", "")
	unread := retentionCommit(931)
	rig.record(issue, "k1", "implementer", retentionCommit(930))
	old := rig.record(issue, "k1", "implementer", unread)
	rig.record(issue, "k1", "implementer", retentionCommit(932))
	rig.close(issue, "8 days")
	rig.mustPass()
	rig.requireUnreadHold(issue, retentionRepo, unread)
	if cursor := rig.cursor(); cursor != issue {
		t.Fatalf("cursor is %s; want it past the candidates at %s so the next pass can reach it only as a held issue", cursor, issue)
	}

	rig.mustPass()
	if rig.isStored(old) || rig.heldReason(issue, retentionRepo, unread) != "" {
		t.Errorf("%s check k1: the next pass did not delete the result held for unread GitHub work ahead of the open pull requests", issue)
	}
}

// A pass stops its pull-request reads at two thirds of its read deadline. The read the deadline
// cut counts as read without a whole answer, and a pair the pass did not reach stays unread, so
// the next pass reads the unread pair first: a commit whose read never fits in the time holds no
// other commit back, and the next pass still closes the bracket and places the commit it read
// before the cut.
func TestTheResultRetentionStopsReadingGitHubAtItsDeadline(t *testing.T) {
	// Not parallel: The test measures how long a pass waits for GitHub.
	rig := newRetentionRig(t, "RETG")
	const readTimeout = 3 * time.Second
	const passTimeout = 6 * time.Second
	const slack = 3 * time.Second
	const delay = time.Minute
	rig.served.retentionTestBounds.readTimeout = readTimeout
	rig.served.retentionTestBounds.passTimeout = passTimeout
	issue := rig.issue("Two commits GitHub has not answered for", "")
	slow, unreached := retentionCommit(941), retentionCommit(942)
	slowOld := rig.record(issue, "k1", "implementer", slow)
	unreachedOld := rig.record(issue, "k1", "implementer", unreached)
	newest := rig.record(issue, "k1", "implementer", retentionCommit(943))
	rig.close(issue, "8 days")
	g := rig.github
	reads := func() (slowReads, unreachedReads int) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.pullReads[slow], g.pullReads[unreached]
	}
	g.mu.Lock()
	g.pullDelay = map[string]time.Duration{slow: delay}
	g.mu.Unlock()
	slowBefore, unreachedBefore := reads()
	timedPass := func(which string) {
		t.Helper()
		start := time.Now()
		rig.mustPass()
		if elapsed := time.Since(start); elapsed > passTimeout+slack {
			t.Errorf("the %s pass took %s; want at most %s plus %s of slack", which, elapsed, passTimeout, slack)
		}
	}
	runRead := func() (pairsRead int, ended bool) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select pairs_read, run_ended_at is not null from check_results_retention`).Scan(&pairsRead, &ended); err != nil {
			t.Fatalf("read the run's progress: %v", err)
		}
		return pairsRead, ended
	}

	timedPass("first")
	if slowReads, unreachedReads := reads(); slowReads-slowBefore != 1 || unreachedReads-unreachedBefore != 0 {
		t.Errorf("the first pass tried the slow commit %d times and the next commit %d times; want 1 and 0",
			slowReads-slowBefore, unreachedReads-unreachedBefore)
	}
	rig.requireUnansweredHold(issue, retentionRepo, slow, true)
	rig.requireUnreadHold(issue, retentionRepo, unreached)
	if count := rig.countStored(slowOld, unreachedOld, newest); count != 3 {
		t.Errorf("%s check k1: the first pass kept %d of 3 results; want all three until GitHub answers", issue, count)
	}
	if pairsRead, ended := runRead(); pairsRead != 1 || ended {
		t.Errorf("after the first pass the run counted %d pairs read and ended=%t; want the cut read alone and the run open", pairsRead, ended)
	}

	// The slow commit stays slow: the second pass reads the unread commit first, closes the
	// bracket in the time left after the slow read's cut, and deletes the result the rule names.
	timedPass("second")
	if slowReads, unreachedReads := reads(); slowReads-slowBefore != 2 || unreachedReads-unreachedBefore != 1 {
		t.Errorf("after two passes the slow commit was tried %d times and the other %d times; want 2 and 1",
			slowReads-slowBefore, unreachedReads-unreachedBefore)
	}
	if rig.isStored(unreachedOld) || !rig.isStored(slowOld) {
		t.Errorf("%s check k1: after the second pass the result at the answered commit is stored=%t and the one at the slow commit stored=%t; want the first deleted and the second kept",
			issue, rig.isStored(unreachedOld), rig.isStored(slowOld))
	}
	rig.requireUnansweredHold(issue, retentionRepo, slow, true)

	g.mu.Lock()
	g.pullDelay = nil
	g.mu.Unlock()
	rig.runToItsEnd(1)
	if stored := rig.stored(); !slices.Equal(stored, []string{newest}) {
		t.Errorf("%s check k1: once GitHub answers, the passes left results %v; want only the newest result %s", issue, stored, newest)
	}
}

func TestTheResultRetentionDeadlineIncludesItsTransaction(t *testing.T) {
	// Not parallel: The test measures how long a pass waits for Postgres.
	rig := newRetentionRig(t, "RETD")
	const passTimeout = 1500 * time.Millisecond
	const slack = 3 * time.Second
	rig.served.retentionTestBounds.passTimeout = passTimeout
	issue := rig.issue("A deletion whose transaction runs out of time", "")
	old, _ := rig.supersede(issue, retentionCommit(951), retentionCommit(952))
	rig.close(issue, "8 days")
	var reached, deletedInTransaction bool
	rig.served.retentionBeforeCommit = func(ctx context.Context, tx pgx.Tx) error {
		reached = true
		var left int
		if err := tx.QueryRow(ctx, `select count(*) from check_results where id::text = $1`, old).Scan(&left); err != nil {
			return err
		}
		deletedInTransaction = left == 0
		_, err := tx.Exec(ctx, `select pg_sleep(10)`)
		return err
	}

	start := time.Now()
	err := rig.pass(nil)
	if elapsed := time.Since(start); elapsed > passTimeout+slack {
		t.Errorf("the retention pass took %s; want at most %s plus %s of slack", elapsed, passTimeout, slack)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("pass error is %v; want the pass deadline to cancel its transaction", err)
	}
	if !reached || !deletedInTransaction {
		t.Fatalf("the pass reached its commit=%t with the result deleted in its transaction=%t; want both, so the deadline cut that transaction", reached, deletedInTransaction)
	}
	if !rig.isStored(old) || rig.cursor() != "" {
		t.Errorf("%s check k1: the timed-out transaction left older result stored=%t, cursor=%q; want it kept and no cursor advance",
			issue, rig.isStored(old), rig.cursor())
	}
	rig.served.retentionBeforeCommit = nil
	rig.mustPass()
	if rig.isStored(old) {
		t.Errorf("%s check k1: the next pass did not delete the superseded result", issue)
	}
}

// retentionStatistics states relation's statistics as production's: rows of it, over the pages
// the test's few rows take on disk, since the planner reads a relation's rows as its reltuples
// over its relpages times the pages it holds (table_block_relation_estimate_size), as
// textversions' rereadLogStatistics states the log's.
func retentionStatistics(relation string, rows int) string {
	return fmt.Sprintf(`select pg_restore_relation_stats('schemaname', 'public', 'relname', '%[1]s',
	       'relpages', greatest(pg_relation_size('public.%[1]s') / current_setting('block_size')::bigint, 1)::integer,
	       'reltuples', %[2]d::real, 'relallvisible', 0::integer)`, relation, rows)
}

// The pass's statements read check_results through check_results_check, events through their
// (issue_key, seq) key, and the done issues through issues_done_closed, and scan neither table
// whole, on statistics of production's size (a statement of no parameters is prepared with one
// it does not read, as a generic plan needs one): production's 335,317 results and 1,752,802
// events, and this test's own 13,000 issues and 45,000 documents, of the same order as
// production's.
func TestTheResultRetentionReadsByItsIndexes(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETI")
	issue := rig.issue("An issue", "")
	rig.supersede(issue, retentionCommit(601), retentionCommit(602))
	rig.close(issue, "8 days")
	ctx := context.Background()
	for _, statement := range []string{
		retentionStatistics("check_results", 335317), retentionStatistics("events", 1752802),
		retentionStatistics("issues", 13000), retentionStatistics("artifacts", 45000),
	} {
		if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("state production's statistics: %v", err)
		}
	}
	connection, err := rig.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	for _, statement := range []struct {
		name, sql           string
		parameters, literal []string
		indexes             []string
	}{
		{"candidates", retentionCandidates, []string{"text[]"}, []string{"array['RETI-2']"},
			[]string{"check_results_check", "events_issue_key_seq_key"}},
		{"fresh_issues", retentionFreshIssuesSQL, []string{"timestamptz", "text", "integer"}, []string{"now() - interval '30 days'", "'RETI-1'", "50"},
			[]string{"issues_done_closed"}},
		{"results_held", retentionResultsHeld, []string{"integer"}, []string{"0"}, []string{"check_results_check"}},
		{"run_ends", retentionRunEndsSQL, []string{"integer"}, []string{"0"}, []string{"issues_done_closed"}},
	} {
		plan := explaintest.GenericPlan(t, ctx, connection, "retention_"+statement.name, statement.sql, statement.parameters, statement.literal)
		for _, relation := range []string{"check_results", "events"} {
			if explaintest.SeqScansRelation(t, plan, relation) {
				t.Errorf("the retention's %s statement scans %s whole:\n%s", statement.name, relation, explaintest.Outline(t, plan))
			}
		}
		used := map[string]bool{}
		for _, scan := range explaintest.Scans(t, plan) {
			used[scan.Index] = true
		}
		for _, scan := range explaintest.IndexScans(t, plan) {
			used[scan.Index] = true
		}
		for _, index := range statement.indexes {
			if !used[index] {
				t.Errorf("the retention's %s statement reads no %s:\n%s", statement.name, index, explaintest.Outline(t, plan))
			}
		}
	}
}

// A retention pass made to fail leaves the maintenance pass's other sweeps standing: the
// Idempotency-Key sweep, the DPoP proof sweep and the answer-run sweep run before it, and the owed
// deliveries' resume too, in the same pass.
func TestTheMaintenancePassRunsItsOtherSweepsWhenTheRetentionFails(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETW")
	issue := rig.issue("A deletable result", "")
	old, _ := rig.supersede(issue, retentionCommit(701), retentionCommit(702))
	rig.close(issue, "8 days")
	ctx := context.Background()
	var goingRun string
	for _, seed := range []struct {
		what, sql string
		into      *string
	}{
		{"an expired key", `insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ('alice', 'expired', 'digest', 'POST', '/api/v1/issues', now() - interval '25 hours')`, nil},
		{"a spent proof", `insert into dpop_proofs (jti, htu, expires_at) values ('spent', 'https://example.com', now() - interval '1 minute')`, nil},
		{"an abandoned run", `insert into going_requests (author, project, words, created_at, ends_at)
			values ('{"kind":"user","id":"alice"}'::jsonb, '', 'nobody answers', now() - interval '2 minutes', now() - interval '90 seconds')
			returning id::text`, &goingRun},
	} {
		var err error
		if seed.into != nil {
			err = rig.database.Pool.QueryRow(ctx, seed.sql).Scan(seed.into)
		} else {
			_, err = rig.database.Pool.Exec(ctx, seed.sql)
		}
		if err != nil {
			t.Fatalf("seed %s: %v", seed.what, err)
		}
	}
	rig.served.retentionBeforeCommit = func(context.Context, pgx.Tx) error { return fmt.Errorf("the statement timed out") }
	var resumed bool
	maintenancePass(ctx, rig.database.Pool, func(context.Context) error { resumed = true; return nil }, rig.served.retainCheckResults)
	var keys, proofs, frames int
	for _, read := range []struct {
		sql  string
		into *int
	}{
		{`select count(*) from request_keys where idempotency_key = 'expired'`, &keys},
		{`select count(*) from dpop_proofs where jti = 'spent'`, &proofs},
		{`select count(*) from going_events where request_id = '` + goingRun + `'`, &frames},
	} {
		if err := rig.database.Pool.QueryRow(ctx, read.sql).Scan(read.into); err != nil {
			t.Fatalf("read what the pass left: %v", err)
		}
	}
	if keys != 0 || proofs != 0 || frames == 0 || !resumed {
		t.Fatalf("a pass whose retention failed left %d expired keys, %d spent proofs and %d frames of the abandoned run, and resumed deliveries %t; want every other sweep run",
			keys, proofs, frames, resumed)
	}
	if !rig.isStored(old) {
		t.Fatal("the failed retention deleted its result; want its transaction to have written nothing")
	}
}

// The pass logs each pass that deletes, holds or reads GitHub, and the end of the first run once:
// the first pass at which the cursor has no done issue left a week old and every pair a candidate
// needs has been read in the run, whatever GitHub answered, across restarts of the pass. Ten of an
// issue's eleven commits answering 422 leave the run open until the eleventh is read, and the ten
// stay stored and held; one commit in two repositories, one answering 422 and the other a merged
// pull request at it, is two pairs, and the result the merged head keeps answers after the end;
// two linked repositories the App cannot read are two held pairs, each under its own name, and the
// read of one leaves the other unread; an issue of no repository is read by resolving it again,
// so it ends no run open, and its result stays stored and held. The end's line carries the run's
// start, its totals and the results the pairs held for GitHub keep, and no idle pass, re-read or
// issue that ages in later logs it again. A pass whose transaction fails logs no end and sets
// nothing.
func TestTheResultRetentionLogsTheEndOfItsFirstRunOnce(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETE")
	rig.served.retentionTestBounds.pairs, rig.served.retentionTestBounds.repositories = retentionPairs, retentionRepositories
	g, c := rig.github, func(n int) string { return retentionCommit(800 + n) }
	ctx := context.Background()

	eleven := rig.issue("Eleven commits, ten of them answering 422", "")
	var elevenOld []string
	for i := 1; i <= 11; i++ {
		elevenOld = append(elevenOld, rig.record(eleven, "k1", "implementer", c(i)))
	}
	rig.record(eleven, "k1", "implementer", c(12))
	two := rig.issue("One commit in two repositories", "")
	ownOld, linkedOld := rig.record(two, "k1", "implementer", c(20)), rig.record(two, "k1", "implementer", c(20))
	rig.record(two, "k1", "implementer", c(21))
	hidden := rig.issue("One commit in two linked repositories the App cannot read", "")
	hiddenOne, hiddenTwo := rig.record(hidden, "k1", "implementer", c(30)), rig.record(hidden, "k1", "implementer", c(30))
	rig.record(hidden, "k1", "implementer", c(31))
	for id, repo := range map[string]string{linkedOld: "acme/gadgets", hiddenOne: "acme/hidden-one", hiddenTwo: "acme/hidden-two"} {
		if _, err := rig.database.Pool.Exec(ctx, `update check_results set commit_repo = $2 where id = $1`, id, repo); err != nil {
			t.Fatalf("link a result's commit to %s: %v", repo, err)
		}
	}
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": "RETN", "name": "No repository"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create a project of no repository: status=%d body=%s", response.Code, response.Body.String())
	}
	saved := rig.project
	rig.project = "RETN"
	nowhere := rig.issue("An issue of no repository", "")
	rig.project = saved
	nowhereOld, _ := rig.supersede(nowhere, c(40), c(41))
	for _, issue := range []string{eleven, two, hidden, nowhere} {
		rig.close(issue, "8 days")
	}
	for i := 1; i <= 10; i++ {
		g.answers(c(i), func(string, int) githubcaptures.Answer { return githubcaptures.Capture(t, "unknown-422.http") })
	}
	g.answers(c(20), func(repo string, _ int) githubcaptures.Answer {
		if repo == "acme/gadgets" {
			return githubcaptures.Capture(t, "none.http").WithBody(t, []any{g.pullRequest("acme/gadgets", 820, c(20), "merged", two+" the work", c(90))})
		}
		return githubcaptures.Capture(t, "unknown-422.http")
	})

	var logs logtest.Buffer
	ended := func() []string { return logLinesHolding(&logs, retentionFirstRunEndedLine) }
	if err := rig.pass(&logs); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	if lines := logLinesHolding(&logs, `msg="`+retentionPassLine+`"`); len(lines) != 1 || !strings.Contains(lines[0], "pairs_read=11") {
		t.Fatalf("the first pass logged %q; want one pass line naming its reads, ten of GitHub and the issue of no repository's", lines)
	}
	if len(ended()) != 0 {
		t.Fatalf("the run ended with the eleventh commit unread: %q", ended())
	}
	_, restarted := rig.serverOn(rig.database)
	pass := func(served *server) error {
		return served.retainCheckResults(ctx, slog.New(slog.NewTextHandler(&logs, nil)))
	}
	if err := pass(restarted); err != nil {
		t.Fatalf("a pass after a restart: %v", err)
	}
	if len(ended()) != 0 {
		t.Fatalf("the run ended with a linked repository's pair unread: %q", ended())
	}
	readAt := map[string]bool{}
	rows, err := rig.database.Pool.Query(ctx, `select repository, read_at is not null from check_results_retention_held where issue_key = $1`, hidden)
	if err != nil {
		t.Fatalf("read the held pairs of %s: %v", hidden, err)
	}
	for rows.Next() {
		var repo string
		var read bool
		if err := rows.Scan(&repo, &read); err != nil {
			t.Fatalf("read a held pair: %v", err)
		}
		readAt[repo] = read
	}
	rows.Close()
	if len(readAt) != 2 || readAt["acme/hidden-one"] == readAt["acme/hidden-two"] {
		t.Fatalf("the two unreadable linked repositories' pairs read as %v; want two held pairs, one read and one not", readAt)
	}

	rig.served.retentionBeforeCommit = func(context.Context, pgx.Tx) error { return fmt.Errorf("the commit failed") }
	if err := rig.pass(&logs); err == nil {
		t.Fatal("a pass whose transaction fails answered no error")
	}
	rig.served.retentionBeforeCommit = nil
	var firstEnded *time.Time
	if err := rig.database.Pool.QueryRow(ctx, `select first_run_ended_at from check_results_retention`).Scan(&firstEnded); err != nil || firstEnded != nil || len(ended()) != 0 {
		t.Fatalf("a failed pass left first_run_ended_at %v (%v) and logged %q; want nothing set and nothing logged", firstEnded, err, ended())
	}
	if err := rig.pass(&logs); err != nil {
		t.Fatalf("the pass that ends the run: %v", err)
	}
	if lines := ended(); len(lines) != 1 || !strings.Contains(lines[0], "results_held=13") || !strings.Contains(lines[0], "started_at=") {
		t.Fatalf("the end of the first run logged %q; want one line with its start and 13 results held for GitHub: ten 422 commits, two unreadable repositories and the issue of no repository", lines)
	}
	if err := rig.database.Pool.QueryRow(ctx, `select first_run_ended_at from check_results_retention`).Scan(&firstEnded); err != nil || firstEnded == nil {
		t.Fatalf("the run ended and first_run_ended_at reads %v (%v); want it set", firstEnded, err)
	}
	if rig.countStored(elevenOld[:10]...) != 10 || rig.isStored(elevenOld[10]) {
		t.Fatalf("after the end, %d of the ten 422 commits' results are stored and the eleventh's %t; want the ten kept and the eleventh deleted",
			rig.countStored(elevenOld[:10]...), rig.isStored(elevenOld[10]))
	}
	if !rig.isStored(ownOld) || !rig.isStored(linkedOld) {
		t.Fatal("a result at the commit the merged pull request heads is gone; want both of its repositories' results kept")
	}
	resultRead(t, readResults(t, rig.handler, two), "k1", linkedOld)
	if !rig.isStored(nowhereOld) || rig.heldReason(nowhere, "", c(40)) != heldGitHubUnanswered {
		t.Fatalf("the issue of no repository's result: stored %t, held for %q; want it kept and held", rig.isStored(nowhereOld), rig.heldReason(nowhere, "", c(40)))
	}

	agesIn := rig.issue("An issue that ages in after the end", "")
	agesInOld, _ := rig.supersede(agesIn, c(50), c(51))
	rig.close(agesIn, "6 days")
	for range 2 {
		if err := rig.pass(&logs); err != nil {
			t.Fatalf("a pass after the end: %v", err)
		}
	}
	rig.close(agesIn, "7 days 1 minute")
	if err := rig.pass(&logs); err != nil {
		t.Fatalf("the pass of the issue that aged in: %v", err)
	}
	if rig.isStored(agesInOld) {
		t.Fatal("the issue that aged in after the end kept its deletable result; want it deleted")
	}
	if lines := ended(); len(lines) != 1 {
		t.Fatalf("the end of the first run was logged %d times: %q; want once", len(lines), lines)
	}
}

// logLinesHolding is the lines of logs holding substring.
func logLinesHolding(logs *logtest.Buffer, substring string) []string {
	var lines []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, substring) {
			lines = append(lines, line)
		}
	}
	return lines
}

// A result made deletable after its issue was judged is the next run's: a done issue's only
// before_merge result of a check and role is kept as the newest, the run passes the issue, and a
// newer result of that check and role is then inserted on the closed issue as an earlier build's
// writer inserts it, with its result.recorded event and no other row. The run ends without it; a
// pass 23 hours after the run's start starts no run and deletes nothing; the first pass 24 hours
// after it starts the next run from the start of the order and deletes the older result, logging
// no second end of a first run; and the newer result answers, on the database and on a restore.
func TestTheResultRetentionNextRunDeletesAResultMadeEligibleLate(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETL")
	ctx := context.Background()
	issue := rig.issue("A result made deletable late", "")
	older := rig.record(issue, "k1", "implementer", retentionCommit(901))
	rig.close(issue, "8 days")
	var logs logtest.Buffer
	for range 3 {
		if err := rig.pass(&logs); err != nil {
			t.Fatalf("a pass: %v", err)
		}
	}
	if !rig.isStored(older) || len(logLinesHolding(&logs, retentionFirstRunEndedLine)) != 1 {
		t.Fatalf("the newest result is stored %t and the first run's end logged %d times; want it kept and the end logged once",
			rig.isStored(older), len(logLinesHolding(&logs, retentionFirstRunEndedLine)))
	}
	var newer string
	if err := rig.database.Pool.QueryRow(ctx, `
		with event as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select r.check_issue_key, (select max(seq) + 1 from events where issue_key = r.check_issue_key), 'result.recorded', r.actor,
			       jsonb_build_object('result_id', gen_random_uuid(), 'check_block_id', r.check_block_id, 'when', 'after_merge',
			                          'role', r.role, 'commit_sha', $2::text), false
			  from check_results r where r.id = $1
			returning seq)
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role,
		                           commit_sha, verdict, actor, created_at, event_seq)
		select r.issue_key, r.check_issue_key, r.check_artifact_id, r.check_block_id, r.check_version, r.check_sha256, r.role,
		       $2, 'pass', r.actor, now(), (select seq from event)
		  from check_results r where r.id = $1
		returning id::text`, older, retentionCommit(902)).Scan(&newer); err != nil {
		t.Fatalf("insert a newer result as an earlier build writes it: %v", err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `update check_results_retention set run_started_at = now() - interval '23 hours'`); err != nil {
		t.Fatalf("age the run: %v", err)
	}
	if err := rig.pass(&logs); err != nil {
		t.Fatalf("a pass 23 hours after the run's start: %v", err)
	}
	if !rig.isStored(older) {
		t.Fatal("a pass 23 hours after the run's start deleted the result made deletable late; want it left to the next run")
	}
	if _, err := rig.database.Pool.Exec(ctx, `update check_results_retention set run_started_at = now() - interval '24 hours 1 minute'`); err != nil {
		t.Fatalf("age the run: %v", err)
	}
	if err := rig.pass(&logs); err != nil {
		t.Fatalf("a pass 24 hours after the run's start: %v", err)
	}
	if rig.isStored(older) {
		t.Fatal("the next run left the result made deletable late stored; want it deleted")
	}
	if lines := logLinesHolding(&logs, retentionFirstRunEndedLine); len(lines) != 1 {
		t.Fatalf("the first run's end was logged %d times; want once, the next run logs no such line", len(lines))
	}
	for _, handler := range []http.Handler{rig.handler, rig.restored()} {
		resultRead(t, readResults(t, handler, issue), "k1", newer)
	}
}

// A retraction and the pass that deletes its result never meet as a failure: a retraction that
// read the result before the pass took the owner lock answers 404, as for a result that does not
// exist, and one that took the lock first is retracted, and the pass then deletes the result and
// its retraction together.
func TestARetractionRacingTheRetentionAnswersEitherRetractedOrNotFound(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETX")
	first := rig.issue("A retraction that read before the pass", "")
	firstOld, _ := rig.supersede(first, retentionCommit(951), retentionCommit(952))
	second := rig.issue("A retraction that took the lock first", "")
	secondOld, _ := rig.supersede(second, retentionCommit(953), retentionCommit(954))
	rig.close(first, "8 days")
	rig.close(second, "8 days")

	reached, release := make(chan struct{}), make(chan struct{})
	rig.served.retractionBeforeLock = func() {
		close(reached)
		<-release
	}
	answered := make(chan int, 1)
	go func() {
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+firstOld+"/retract",
			map[string]any{"reason": "Read before the pass."}, "alice")
		answered <- response.Code
	}()
	testwait.Receive(t, "the retraction to read the result before its lock", reached)
	rig.served.retractionBeforeLock = nil
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+secondOld+"/retract",
		map[string]any{"reason": "Took the lock first."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("the retraction that took the lock first: status=%d body=%s", response.Code, response.Body.String())
	}
	rig.mustPass()
	close(release)
	if code := testwait.Receive(t, "the retraction held before its lock to answer", answered); code != http.StatusNotFound {
		t.Fatalf("a retraction that read its result before the pass deleted it answered %d; want 404", code)
	}
	var retractions int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from check_result_retractions where result_id in ($1, $2)`, firstOld, secondOld).Scan(&retractions); err != nil || retractions != 0 {
		t.Fatalf("%d retractions of the deleted results are left (%v); want none", retractions, err)
	}
	if rig.isStored(firstOld) || rig.isStored(secondOld) {
		t.Fatal("a deletable result raced by a retraction is stored after the pass; want it deleted")
	}
}
