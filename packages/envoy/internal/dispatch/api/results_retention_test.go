package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubcaptures"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const retentionChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\nThe server records a result against a check.\n:::\n\n" +
	":::check{#k2 when=\"after_merge\"}\nProduction answers at the merged commit.\n:::\n\n" +
	":::check{#k5 when=\"default_branch\"}\nThe trunk answers at the merged commit.\n:::\n"
const retentionChecksReworded = ":::check{#k1 when=\"after_merge\"}\nThe server records a result after the merge.\n:::\n"
const productionCheck = ":::check{#live when=\"after_merge\" subject=\"production\"}\nProduction answers.\n:::\n"
const retentionRepo = "acme/widgets"
const retentionTip = "7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e"

func retentionCommit(n int) string { return fmt.Sprintf("%040x", 0xc0000000+n) }

// GitHub's answers change between the read-only attribution read, archival and the later reveal.
// Archival must not ask this server to prove that a result's commit heads no merged pull request.
type retentionGitHub struct {
	t         *testing.T
	mu        sync.Mutex
	tips      []string
	onMain    map[string]bool
	pulls     map[string]func(string, int) githubcaptures.Answer
	pullReads map[string]int
}

func newRetentionGitHub(t *testing.T) *retentionGitHub {
	return &retentionGitHub{t: t, tips: []string{retentionTip}, onMain: map[string]bool{},
		pulls: map[string]func(string, int) githubcaptures.Answer{}, pullReads: map[string]int{}}
}

func (g *retentionGitHub) compare(base, head string) (int, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if base == head {
		return http.StatusOK, "identical"
	}
	if g.onMain[head] {
		return http.StatusOK, "behind"
	}
	return http.StatusOK, "diverged"
}

func (g *retentionGitHub) routes() []gitHubRoute {
	none := githubcaptures.Capture(g.t, "none.http")
	ref := githubcaptures.Capture(g.t, "ref-main.http")
	return []gitHubRoute{
		{"GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			sha := r.PathValue("sha")
			g.pullReads[sha]++
			answer := g.pulls[sha]
			g.mu.Unlock()
			if answer == nil {
				none.Serve(w)
				return
			}
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			answer(r.PathValue("owner")+"/"+r.PathValue("repo"), max(page, 1)).Serve(w)
		}},
		{"GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
			if _, err := fmt.Fprint(w, `[]`); err != nil {
				g.t.Errorf("answer commits: %v", err)
			}
		}},
		{"GET /repos/{owner}/{repo}/git/ref/heads/{branch}", func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			tip := g.tips[0]
			if len(g.tips) > 1 {
				g.tips = g.tips[1:]
			}
			g.mu.Unlock()
			body := ref.Object(g.t)
			body["ref"] = "refs/heads/" + r.PathValue("branch")
			body["object"].(map[string]any)["sha"] = tip
			ref.WithBody(g.t, body).Serve(w)
		}},
	}
}

func (g *retentionGitHub) pullRequest(repo string, number int, head, state, title, mergeCommit string) map[string]any {
	object := githubcaptures.Capture(g.t, "merged.http").Objects(g.t)[0]
	headOf := object["head"].(map[string]any)
	headOf["sha"], headOf["ref"], headOf["repo"] = head, "legion/work", map[string]any{"full_name": repo}
	object["base"].(map[string]any)["ref"] = "main"
	object["number"], object["head"], object["title"], object["body"] = number, headOf, title, ""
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

type retentionRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	served   *server
	github   *retentionGitHub
	project  string
	issues   int
}

func retentionRepos() map[string]bool {
	return map[string]bool{retentionRepo: true, "Acme/Widgets": true, "acme/gadgets": true}
}

func newRetentionRig(t *testing.T, project string) *retentionRig {
	t.Helper()
	github := newRetentionGitHub(t)
	handler, database, served := resultsGitHubServed(t, retentionRepos(), nil, "main", github.compare, nil, github.routes()...)
	served.retentionTestBounds.passTimeout = testwait.PastTheRun
	issueInRepository(t, handler, project, retentionRepo, "The project's first issue")
	return &retentionRig{t: t, handler: handler, database: database, served: served, github: github, project: project, issues: 1}
}

func (r *retentionRig) issue(title, parent string) string {
	r.t.Helper()
	body := map[string]any{"project": r.project, "title": title, "spec": "A spec\n", "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	response := dispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		r.t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	key := decodeBody[model.Issue](r.t, response).Key
	if parent == "" {
		uploadDocument(r.t, r.handler, "/api/v1/issues/"+key, "verification.md", retentionChecks)
	}
	return key
}

// Only aggregate production evidence sizes were captured; this varied synthetic distribution
// avoids treating empty strings or highly compressible repeated text as production-shaped evidence.
func (r *retentionRig) record(issue, check, role, commit string) string {
	r.t.Helper()
	n, err := strconv.ParseUint(commit[len(commit)-4:], 16, 16)
	if err != nil {
		r.t.Fatal(err)
	}
	target := []int{384, 768, 1536, 2560, 6144}[int(n)%5]
	var evidence strings.Builder
	for i := 0; evidence.Len() < target; i++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s run %d", commit, i)))
		fmt.Fprintf(&evidence, "case %04d: %x passed\n", i, sum)
	}
	response := recordResult(r.t, r.handler, issue, resultBody(check, "pass", commit, map[string]any{
		"role": role, "surface": "cli", "run": "go test ./internal/dispatch/api -run ResultArchive -count=1",
		"observed":         evidence.String()[:target],
		"negative_control": "Removed the protected result and the full-evidence comparison failed.",
	}))
	if response.Code != http.StatusCreated {
		r.t.Fatalf("record %s on %s: status=%d body=%s", check, issue, response.Code, response.Body.String())
	}
	return decodeBody[recordedResult](r.t, response).Result.ID
}

func (r *retentionRig) close(issue, age string) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `update issues set status = 'done', closed_at = now() - $2::interval where key = $1`, issue, age); err != nil {
		r.t.Fatal(err)
	}
}

func (r *retentionRig) pass(logs io.Writer) error {
	r.t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	return r.served.retainCheckResults(context.Background(), slog.New(slog.NewTextHandler(logs, nil)))
}

func (r *retentionRig) mustPass() {
	r.t.Helper()
	if err := r.pass(nil); err != nil {
		r.t.Fatal(err)
	}
}

func (r *retentionRig) runToItsEnd(passes int) {
	r.t.Helper()
	for range passes {
		r.mustPass()
		var ended bool
		if err := r.database.Pool.QueryRow(context.Background(), `select run_ended_at is not null from check_results_archive`).Scan(&ended); err != nil {
			r.t.Fatal(err)
		}
		if ended {
			return
		}
	}
	r.t.Fatalf("the archive run did not end in %d passes", passes)
}

func (r *retentionRig) ids(hot bool) []string {
	r.t.Helper()
	statement := `select id::text from check_results order by id`
	if hot {
		statement = `select id::text from only check_results order by id`
	}
	rows, err := r.database.Pool.Query(context.Background(), statement)
	if err != nil {
		r.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	return ids
}

func (r *retentionRig) stored() []string        { return r.ids(false) }
func (r *retentionRig) isStored(id string) bool { return slices.Contains(r.stored(), id) }
func (r *retentionRig) isHot(id string) bool    { return slices.Contains(r.ids(true), id) }
func (r *retentionRig) countStored(ids ...string) int {
	n := 0
	for _, id := range ids {
		if r.isStored(id) {
			n++
		}
	}
	return n
}
func (r *retentionRig) supersede(issue, older, newer string) (string, string) {
	return r.record(issue, "k1", "implementer", older), r.record(issue, "k1", "implementer", newer)
}
func (r *retentionRig) cursor() string {
	r.t.Helper()
	var key *string
	if err := r.database.Pool.QueryRow(context.Background(), `select cursor_issue_key from check_results_archive`).Scan(&key); err != nil {
		r.t.Fatal(err)
	}
	if key == nil {
		return ""
	}
	return *key
}
func (r *retentionRig) serverOn(database *store.Store) (http.Handler, *server) {
	r.t.Helper()
	options := resultsGitHubOptions(r.t, retentionRepos(), nil, "main", r.github.compare, nil, r.github.routes()...)
	options.store = database
	handler, _, _, served := newRegisteredTestServer(r.t, options)
	served.retentionTestBounds = r.served.retentionTestBounds
	return handler, served
}
func (r *retentionRig) restored() http.Handler {
	handler, _ := r.serverOn(storetest.Restore(r.t, r.database))
	return handler
}

const countMergedHeadsAndResultsSQL = `with recursive subjects as (select distinct check_issue_key as key from public.check_results),
repo_chain as (
 select s.key as start, i.project_key, i.parent_key, i.repo, 0 as depth from subjects s join public.issues i on i.key = s.key
 union all
 select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1 from repo_chain c
 join public.issues p on p.key = c.parent_key and p.project_key = c.project_key where c.repo is null and c.depth < 32),
owned as (select start as key, max(repo) as repo from repo_chain group by start),
issue_repo as (select i.key, lower(coalesce(o.repo, d.default_repo)) as repo from owned o join public.issues i on i.key = o.key
 left join public.projects d on d.key = i.project_key),
links as (select l.issue_key as key, lower(m[1] || '/' || m[2]) as repo, m[3]::int as number from public.issue_external_links l
 cross join lateral regexp_match(l.url, '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$') m
 where m is not null and m[2] not in ('.', '..')),
stored_heads as (select h.issue_key, lower(h.repo) as repo, h.number, h.head_sha from public.pull_request_heads h where h.state = 'merged'),
issue_heads as (select s.issue_key as key, s.repo, s.head_sha from stored_heads s where s.issue_key is not null
 union select l.key, s.repo, s.head_sha from links l join issue_repo c on c.key = l.key
 join stored_heads s on s.repo = l.repo and s.number = l.number where c.repo is distinct from l.repo),
results as (select r.id, r.check_issue_key as key, r.commit_sha, lower(coalesce(r.commit_repo, ir.repo)) as repo,
 pg_column_size(r.observed) + pg_column_size(r.run) + pg_column_size(r.negative_control) + pg_column_size(r.surface)
 + pg_column_size(r.actor) + pg_column_size(r.screenshots) as text_bytes
 from public.check_results r join issue_repo ir on ir.key = r.check_issue_key),
matched as (select x.id, x.repo as result_repo, x.text_bytes, h.repo as head_repo, h.head_sha from results x
 join issue_heads h on h.key = x.key and h.head_sha = x.commit_sha and (x.repo is null or h.repo = x.repo)),
at_heads as (select distinct id, result_repo, text_bytes from matched)
select (select count(distinct (head_repo, head_sha)) from matched), count(*), sum(text_bytes)::bigint,
 count(*) filter (where result_repo is null) from at_heads`

// The captured production aggregate was 92,489,268 bytes / 40,829 results and 5,851 heads.
// The evidence distribution is unknown; its means do not set public limits or allocation budgets.
type retentionSizes struct {
	totalBytes, rows, bytesARow, bytesAResult                                      int64
	hotBytes, coldBytes, hotRows, coldRows                                         int64
	hotRetractionBytes, coldRetractionBytes, hotRetractionRows, coldRetractionRows int64
	resultsAtMergedHeads, mergedHeads, bytesAMergedHead                            int64
	mergedEvidenceBytes, allocatedBytesAMergedHead                                 int64
	grandfatheredRows, grandfatheredRowBytes                                       int64
}

func (s retentionSizes) String() string {
	hotFamily := s.hotBytes + s.hotRetractionBytes
	coldFamily := s.coldBytes + s.coldRetractionBytes
	return fmt.Sprintf("result_table_allocated_bytes=%d logical_result_rows=%d hot_result_table_allocated_bytes=%d hot_result_rows=%d cold_result_table_allocated_bytes=%d cold_result_rows=%d hot_retraction_table_allocated_bytes=%d hot_retraction_rows=%d cold_retraction_table_allocated_bytes=%d cold_retraction_rows=%d result_family_allocated_bytes=%d hot_result_family_allocated_bytes=%d cold_result_family_allocated_bytes=%d hot_result_table_allocated_bytes_per_result=%d result_table_allocated_bytes_per_result=%d results_at_merged_heads=%d merged_heads=%d merged_head_evidence_bytes=%d evidence_bytes_per_merged_head=%d mean_apportioned_result_table_allocated_bytes_per_merged_head=%d grandfathered_hot_rows=%d grandfathered_row_bytes=%d",
		s.totalBytes, s.rows, s.hotBytes, s.hotRows, s.coldBytes, s.coldRows,
		s.hotRetractionBytes, s.hotRetractionRows, s.coldRetractionBytes, s.coldRetractionRows,
		hotFamily+coldFamily, hotFamily, coldFamily, s.bytesARow, s.bytesAResult,
		s.resultsAtMergedHeads, s.mergedHeads, s.mergedEvidenceBytes, s.bytesAMergedHead, s.allocatedBytesAMergedHead,
		s.grandfatheredRows, s.grandfatheredRowBytes)
}
func (r *retentionRig) mergedHeads() (heads, results int64) {
	r.t.Helper()
	var textBytes *int64
	var noRepository int64
	if err := r.database.Pool.QueryRow(context.Background(), countMergedHeadsAndResultsSQL).Scan(&heads, &results, &textBytes, &noRepository); err != nil {
		r.t.Fatal(err)
	}
	return heads, results
}
func (r *retentionRig) sizes() retentionSizes {
	r.t.Helper()
	var s retentionSizes
	if err := r.database.Pool.QueryRow(context.Background(), `select
	 pg_total_relation_size('check_results'), pg_total_relation_size('check_results_cold'),
	 pg_total_relation_size('check_result_retractions'), pg_total_relation_size('check_result_retractions_cold'),
	 (select count(*) from only check_results), (select count(*) from only check_results_cold),
	 (select count(*) from only check_result_retractions), (select count(*) from only check_result_retractions_cold),
	 (select count(*) from only check_results r where not check_result_archivable(r)),
	 (select coalesce(sum(pg_column_size(r)), 0) from only check_results r where not check_result_archivable(r))`).
		Scan(&s.hotBytes, &s.coldBytes, &s.hotRetractionBytes, &s.coldRetractionBytes,
			&s.hotRows, &s.coldRows, &s.hotRetractionRows, &s.coldRetractionRows,
			&s.grandfatheredRows, &s.grandfatheredRowBytes); err != nil {
		r.t.Fatal(err)
	}
	s.totalBytes, s.rows = s.hotBytes+s.coldBytes, s.hotRows+s.coldRows
	if s.hotRows > 0 {
		s.bytesARow = s.hotBytes / s.hotRows
	}
	if s.rows > 0 {
		s.bytesAResult = s.totalBytes / s.rows
	}
	var evidence *int64
	var noRepo int64
	if err := r.database.Pool.QueryRow(context.Background(), countMergedHeadsAndResultsSQL).Scan(&s.mergedHeads, &s.resultsAtMergedHeads, &evidence, &noRepo); err != nil {
		r.t.Fatal(err)
	}
	if evidence != nil {
		s.mergedEvidenceBytes = *evidence
	}
	if s.mergedHeads > 0 {
		s.bytesAMergedHead = s.mergedEvidenceBytes / s.mergedHeads
		if s.rows > 0 {
			s.allocatedBytesAMergedHead = s.totalBytes * s.resultsAtMergedHeads / s.rows / s.mergedHeads
		}
	}
	return s
}
func (r *retentionRig) logSizes(when string) retentionSizes {
	r.t.Helper()
	s := r.sizes()
	r.t.Logf("check_results sizes: %s %s: %s", r.t.Name(), when, s)
	return s
}
func (r *retentionRig) sizesAfter() retentionSizes {
	r.t.Helper()
	after := r.logSizes("after; archival reduces hot rows, not database-wide allocation")
	var rows, distinct int64
	if err := r.database.Pool.QueryRow(context.Background(), `select count(*), count(distinct id) from check_results`).Scan(&rows, &distinct); err != nil {
		r.t.Fatal(err)
	}
	if rows != distinct {
		r.t.Fatalf("logical IDs overlap: rows=%d distinct=%d", rows, distinct)
	}
	return after
}

const retentionHotRelationsSQL = `with parents as (
 select oid, reltoastrelid from pg_class
 where oid in ('check_results'::regclass, 'check_result_retractions'::regclass)),
heaps as (
 select oid from parents
 union select reltoastrelid from parents where reltoastrelid <> 0),
relations as (
 select oid from heaps
 union select indexrelid from pg_index where indrelid in (select oid from heaps))
`

// PostgreSQL's fsm_internals.h gives BLCKSZ/2-27 slots per FSM leaf, and freespace.c
// uses three levels at 1,626 slots or more, four otherwise. One leaf needs at most that
// many FSM pages. visibilitymap.c fits every heap page of this fixture in one VM page.
// Deletion may allocate those bookkeeping forks without inserting any hot evidence.
func (r *retentionRig) hotAllocationBudget() (mainBytes, auxiliaryAllowance int64) {
	r.t.Helper()
	ctx := context.Background()
	var blockSize int64
	if err := r.database.Pool.QueryRow(ctx, `select current_setting('block_size')::bigint`).Scan(&blockSize); err != nil {
		r.t.Fatal(err)
	}
	slots := blockSize/2 - 27
	depth := int64(3)
	if slots < 1626 {
		depth = 4
	}
	rows, err := r.database.Pool.Query(ctx, retentionHotRelationsSQL+`
	 select c.relname, c.relkind::text, pg_relation_size(c.oid)
	 from relations r join pg_class c on c.oid = r.oid`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, kind string
		var bytes int64
		if err := rows.Scan(&name, &kind, &bytes); err != nil {
			r.t.Fatal(err)
		}
		pages := (bytes + blockSize - 1) / blockSize
		if pages > slots {
			r.t.Fatalf("fixture relation %s has %d pages; one FSM leaf holds %d", name, pages, slots)
		}
		mainBytes += bytes
		if pages > 0 {
			auxiliaryAllowance += depth * blockSize
			if kind == "r" || kind == "t" {
				auxiliaryAllowance += blockSize
			}
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return mainBytes, auxiliaryAllowance
}

type retentionState struct {
	when                              string
	bothDone                          bool
	closedAge                         string
	atMergedHead, issueMerged, newest bool
	results                           int
}

// These are the 19 states with at least 200 results in the captured 68,203-row page sample.
var retentionProductionStates = []retentionState{
	{"after_merge", true, "14d+", false, true, true, 280},
	{"after_merge", true, "under 7d", false, true, true, 263},
	{"before_merge", false, "open", false, false, false, 10174},
	{"before_merge", false, "open", false, false, true, 5070},
	{"before_merge", false, "open", false, true, false, 4343},
	{"before_merge", false, "open", false, true, true, 1438},
	{"before_merge", false, "open", true, true, false, 224},
	{"before_merge", false, "open", true, true, true, 245},
	{"before_merge", true, "14d+", false, true, false, 7258},
	{"before_merge", true, "14d+", false, true, true, 3679},
	{"before_merge", true, "14d+", true, true, true, 2010},
	{"before_merge", true, "7-14d", false, true, false, 9269},
	{"before_merge", true, "7-14d", false, true, true, 2944},
	{"before_merge", true, "7-14d", true, true, true, 1090},
	{"before_merge", true, "under 7d", false, false, false, 1160},
	{"before_merge", true, "under 7d", false, false, true, 399},
	{"before_merge", true, "under 7d", false, true, false, 11313},
	{"before_merge", true, "under 7d", false, true, true, 4519},
	{"before_merge", true, "under 7d", true, true, true, 1660},
}

// A finer scale keeps issue-local head groups representative instead of mostly partial groups.
const retentionProductionDivisor = 50
const retentionShapeResultsPerHead = 7

var retentionClosedAges = map[string]string{"under 7d": "3 days", "7-14d": "10 days", "14d+": "20 days"}
var shapeChecks = map[string]struct{ prefix, attributes string }{
	"before_merge":   {"b", ` surface="cli" run="go test ./..." negative_control="Break it and watch it fail."`},
	"after_merge":    {"a", ` when="after_merge"`},
	"default_branch": {"d", ` when="default_branch"`},
}

type shapedResult struct {
	id, name string
	kept     bool
}

func (r *retentionRig) productionShape() []shapedResult {
	r.t.Helper()
	headsBefore, resultsBefore := r.mergedHeads()
	var mergedResults, mergedHeads int64
	var headGroupSizes []int
	type group struct {
		bothDone    bool
		closedAge   string
		issueMerged bool
	}
	var groups []group
	grouped := map[group][]retentionState{}
	for _, state := range retentionProductionStates {
		g := group{state.bothDone, state.closedAge, state.issueMerged}
		if _, seen := grouped[g]; !seen {
			groups = append(groups, g)
		}
		grouped[g] = append(grouped[g], state)
	}
	n := 1000
	next := func() int { n++; return n }
	var shaped []shapedResult
	for _, g := range groups {
		issue := r.issue(fmt.Sprintf("Production shape: done=%t age=%s merged=%t", g.bothDone, g.closedAge, g.issueMerged), "")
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
				r.t.Fatalf("%s has no newest %s result", issue, when)
			}
			for i := range newest[when] {
				document = append(document, fmt.Sprintf(":::check{#%s%s}\nThe production-shaped check holds.\n:::\n", check(when, i), shapeChecks[when].attributes))
			}
		}
		uploadDocument(r.t, r.handler, "/api/v1/issues/"+issue, "verification.md", strings.Join(document, "\n"))
		if g.issueMerged {
			number := next()
			writeHead(r.t, r.database, retentionRepo, number, retentionCommit(number), "merged", issue)
		}
		var mergedCommit string
		resultsAtHead := 0
		record := func(state retentionState, check string) {
			number := next()
			commit := retentionCommit(number)
			if state.atMergedHead {
				if resultsAtHead == 0 || resultsAtHead == retentionShapeResultsPerHead {
					mergedCommit = commit
					attributed := ""
					if g.issueMerged {
						attributed = issue
					}
					writeHead(r.t, r.database, retentionRepo, number, mergedCommit, "merged", attributed)
					resultsAtHead = 0
					mergedHeads++
					headGroupSizes = append(headGroupSizes, 0)
				}
				commit = mergedCommit
				resultsAtHead++
				mergedResults++
				headGroupSizes[len(headGroupSizes)-1]++
			}
			archive := state.when == "before_merge" && state.bothDone && (state.closedAge == "7-14d" || state.closedAge == "14d+") && !state.newest
			shaped = append(shaped, shapedResult{r.record(issue, check, "implementer", commit), fmt.Sprintf("state=%+v", state), !archive})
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
				if _, err := r.database.Pool.Exec(context.Background(), `update issues set status = 'todo', closed_at = null where key = $1`, issue); err != nil {
					r.t.Fatal(err)
				}
			}
		}
	}
	headsAfter, resultsAfter := r.mergedHeads()
	if headsAfter-headsBefore != mergedHeads || resultsAfter-resultsBefore != mergedResults {
		r.t.Fatalf("production-shaped merged-head grouping: stored=%d results/%d heads; constructed=%d/%d",
			resultsAfter-resultsBefore, headsAfter-headsBefore, mergedResults, mergedHeads)
	}
	r.t.Logf("production-shaped merged-head clustering (synthetic, issue-local, at most %d results/head): results=%d heads=%d ratio=%d/%d group_sizes=%v; production aggregate=40829/5851; evidence distribution unknown",
		retentionShapeResultsPerHead, mergedResults, mergedHeads, mergedResults, mergedHeads, headGroupSizes)
	return shaped
}

func requireRetained(t *testing.T, stored, all, want []string, names map[string]string) {
	t.Helper()
	for _, id := range all {
		if slices.Contains(stored, id) != slices.Contains(want, id) {
			t.Errorf("%s (%s): stored=%t want=%t", names[id], id, slices.Contains(stored, id), slices.Contains(want, id))
		}
	}
}

func resultPhysicalRows(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select 'result ' || to_jsonb(r)::text from check_results r
	 union all select 'retraction ' || to_jsonb(r)::text from check_result_retractions r order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func TestTheResultRetentionArchivesExactlyTheHotRowsItsRuleNames(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETR")
	names := map[string]string{}
	var all, hot []string
	add := func(id, name string, kept bool) {
		names[id] = name
		all = append(all, id)
		if kept {
			hot = append(hot, id)
		}
	}
	for i, row := range []struct {
		age, when, role, head string
		protected             bool
	}{
		{"8 days", "k1", "implementer", "", false},
		{"8 days", "k1", "tester", "merged", false},
		{"8 days", "k1", "", "open", false},
		{"7 days", "k1", "implementer", "", false},
		{"6 days 23 hours", "k1", "implementer", "", true},
		{"", "k1", "implementer", "", true},
		{"8 days", "k2", "implementer", "", true},
		{"8 days", "k5", "implementer", "", true},
	} {
		issue := rig.issue(fmt.Sprintf("Rule boundary %d", i), "")
		commit := retentionCommit(10 + i*2)
		if row.head != "" {
			writeHead(t, rig.database, retentionRepo, 100+i, commit, row.head, issue)
		}
		add(rig.record(issue, row.when, row.role, commit), fmt.Sprintf("boundary %+v", row), row.protected)
		add(rig.record(issue, row.when, row.role, retentionCommit(11+i*2)), "latest per check/role", true)
		if row.age != "" {
			rig.close(issue, row.age)
		}
	}
	roles := rig.issue("Each role keeps its own newest result", "")
	for i, role := range []string{"implementer", "tester", ""} {
		add(rig.record(roles, "k1", role, retentionCommit(200+i)), "superseded "+role, false)
	}
	for i, role := range []string{"implementer", "tester", ""} {
		add(rig.record(roles, "k1", role, retentionCommit(210+i)), "newest "+role, true)
	}
	rig.close(roles, "8 days")
	for i, ages := range [][2]string{{"8 days", ""}, {"", "8 days"}, {"8 days", "2 days"}, {"8 days", "8 days"}} {
		parent := rig.issue(fmt.Sprintf("Check owner %d", i), "")
		child := rig.issue("Recording child", parent)
		add(rig.record(child, "k1", "implementer", retentionCommit(40+i*2)), "two-owner age boundary", i != 3)
		add(rig.record(parent, "k1", "implementer", retentionCommit(41+i*2)), "latest of parent check", true)
		if ages[0] != "" {
			rig.close(parent, ages[0])
		}
		if ages[1] != "" {
			rig.close(child, ages[1])
		}
	}
	for i, kind := range []string{"missing event", "missing when", "reworded", "reopened", "retracted", "rerun"} {
		issue := rig.issue(kind, "")
		old := rig.record(issue, "k1", "implementer", retentionCommit(70+i*2))
		if kind == "reworded" {
			uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", retentionChecksReworded)
		}
		newCommit := retentionCommit(71 + i*2)
		if kind == "rerun" {
			newCommit = retentionCommit(70 + i*2)
		}
		latest := rig.record(issue, "k1", "implementer", newCommit)
		rig.close(issue, "8 days")
		ctx := context.Background()
		switch kind {
		case "missing event":
			if _, err := rig.database.Pool.Exec(ctx, `update check_results set event_seq = null where id = $1`, old); err != nil {
				t.Fatal(err)
			}
		case "missing when":
			if _, err := rig.database.Pool.Exec(ctx, `update events e set payload = e.payload - 'when' from check_results r where r.id = $1 and e.issue_key = r.check_issue_key and e.seq = r.event_seq`, old); err != nil {
				t.Fatal(err)
			}
		case "reopened":
			if _, err := rig.database.Pool.Exec(ctx, `update issues set status = 'todo', closed_at = null where key = $1`, issue); err != nil {
				t.Fatal(err)
			}
		case "retracted":
			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+old+"/retract", map[string]any{"reason": "The run read the wrong build."}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("retract: %s", response.Body.String())
			}
		}
		add(old, kind, kind == "missing event" || kind == "missing when" || kind == "reopened")
		add(latest, "latest after "+kind, true)
	}
	for _, result := range rig.productionShape() {
		add(result.id, result.name, result.kept)
	}
	before := resultPhysicalRows(t, rig.database)
	var coverageBefore int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(sum(items), 0) from search_coverage_deltas where kind = 'result'`).Scan(&coverageBefore); err != nil {
		t.Fatal(err)
	}
	beforeSizes := rig.logSizes("before")
	beforeMain, auxiliaryAllowance := rig.hotAllocationBudget()
	beforeFamily := beforeSizes.hotBytes + beforeSizes.hotRetractionBytes
	hotAllocationBound := beforeFamily + auxiliaryAllowance
	rig.runToItsEnd(20)
	afterSizes := rig.sizesAfter()
	afterFamily := afterSizes.hotBytes + afterSizes.hotRetractionBytes
	var afterMain int64
	if err := rig.database.Pool.QueryRow(context.Background(), retentionHotRelationsSQL+`
	 select coalesce(sum(pg_relation_size(oid)), 0) from relations`).Scan(&afterMain); err != nil {
		t.Fatal(err)
	}
	t.Logf("fixture-sized hot result-family allocation bound: before_hot_result_family_allocated_bytes=%d auxiliary_fork_allowance_bytes=%d hot_result_family_allocated_bytes_bound=%d after_hot_result_family_allocated_bytes=%d before_main_bytes=%d after_main_bytes=%d; no hot evidence insertion or immediate file-shrink claim",
		beforeFamily, auxiliaryAllowance, hotAllocationBound, afterFamily, beforeMain, afterMain)
	if afterMain > beforeMain || afterFamily > hotAllocationBound {
		t.Fatalf("archival grew the fixture's physical hot result-family allocation: main=%d > bound=%d or total=%d > bound=%d",
			afterMain, beforeMain, afterFamily, hotAllocationBound)
	}
	requireRetained(t, rig.ids(true), all, hot, names)
	requireRetained(t, rig.stored(), all, all, names)
	if got := resultPhysicalRows(t, rig.database); !reflect.DeepEqual(before, got) {
		t.Fatalf("archival changed physical evidence: before=%v after=%v", before, got)
	}
	var coverageAfter int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(sum(items), 0) from search_coverage_deltas where kind = 'result'`).Scan(&coverageAfter); err != nil {
		t.Fatal(err)
	}
	if coverageAfter != coverageBefore {
		t.Fatalf("archival changed logical coverage: before=%d after=%d", coverageBefore, coverageAfter)
	}
}

type resultAnswers map[string]struct {
	results      map[string]displaymodel.CheckResult
	passStands   displaymodel.CheckPassStands
	comparedWith []model.CheckBasis
}

// A non-persisting read learns the head again on its next request. Its read receipt is not
// recorded result evidence; original result/retraction times and every evidence field stay exact.
func answersOf(read issueResults) resultAnswers {
	answers := resultAnswers{}
	for _, check := range read.Checks {
		entry := answers[check.BlockID]
		entry.results, entry.passStands = map[string]displaymodel.CheckResult{}, check.PassStands
		entry.comparedWith = slices.Clone(check.ComparedWith)
		for i := range entry.comparedWith {
			entry.comparedWith[i].LearnedAt = nil
		}
		entry.passStands.Subjects = slices.Clone(check.PassStands.Subjects)
		for i := range entry.passStands.Subjects {
			entry.passStands.Subjects[i].Basis.LearnedAt = nil
		}
		for _, result := range check.Results {
			if result.CommitStands != nil {
				stands := *result.CommitStands
				if stands.Basis != nil {
					basis := *stands.Basis
					basis.LearnedAt = nil
					stands.Basis = &basis
				}
				result.CommitStands = &stands
			}
			entry.results[result.ID] = result
		}
		answers[check.BlockID] = entry
	}
	return answers
}
func requireSurvivors(t *testing.T, what, issue string, before, after resultAnswers, survivors []string, names map[string]string, samePassStands bool) {
	t.Helper()
	for check, was := range before {
		now, present := after[check]
		if !present {
			t.Errorf("%s issue %s: check %s disappeared", what, issue, check)
			continue
		}
		for id, evidence := range was.results {
			got, listed := now.results[id]
			if slices.Contains(survivors, id) {
				if !listed || !reflect.DeepEqual(got, evidence) {
					t.Errorf("%s issue %s check %s result %s (%s): full evidence changed\nbefore=%+v\nafter=%+v", what, issue, check, id, names[id], evidence, got)
				}
			} else if listed {
				t.Errorf("%s: unexpected result %s", what, id)
			}
		}
		if len(now.results) != len(was.results) {
			t.Errorf("%s issue %s check %s: result count changed %d -> %d", what, issue, check, len(was.results), len(now.results))
		}
		if samePassStands && (!reflect.DeepEqual(now.passStands, was.passStands) || !reflect.DeepEqual(now.comparedWith, was.comparedWith)) {
			t.Errorf("%s issue %s check %s: verdict/basis changed\nbefore=%+v\nafter=%+v", what, issue, check, was, now)
		}
	}
}
func readRetentionCut(t *testing.T, handler http.Handler, issue string, cut asof.Cut) issueResults {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results?as_of="+url.QueryEscape(cut.Time().Format(time.RFC3339Nano)), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("results at %s: status=%d body=%s", cut.Time(), response.Code, response.Body.String())
	}
	return decodeBody[issueResults](t, response)
}

func TestEveryKeptResultAnswersTheSameAfterTheRetentionAndARestore(t *testing.T) {
	t.Parallel()
	const deleteMergedHeads = false
	rig := newRetentionRig(t, "RETK")
	rig.served.retentionDeletesMergedHeads = deleteMergedHeads
	ctx := context.Background()
	merged := rig.issue("Two merged pull requests", "")
	writeHead(t, rig.database, retentionRepo, 69, retentionCommit(469), "merged", merged)
	writeHead(t, rig.database, retentionRepo, 70, retentionCommit(470), "merged", merged)
	beforeResult := settledResultsCut(t, rig.database, rig.served)
	stray := rig.record(merged, "k1", "implementer", retentionCommit(401))
	at69 := rig.record(merged, "k1", "implementer", retentionCommit(469))
	between := settledResultsCut(t, rig.database, rig.served)
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+at69+"/retract", map[string]any{"reason": "The run read an older build."}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("retract: status=%d body=%s", response.Code, response.Body.String())
	}
	writtenRetraction := decodeBody[model.CheckResultRetraction](t, response)
	afterRetraction := settledResultsCut(t, rig.database, rig.served)
	at70 := rig.record(merged, "k1", "implementer", retentionCommit(470))
	after := rig.record(merged, "k2", "implementer", retentionCommit(470))
	if _, err := rig.database.Pool.Exec(ctx, `update check_results set check_subject = 'production', check_program = 'worker' where id = $1`, stray); err != nil {
		t.Fatal(err)
	}
	live := rig.issue("An open production check", "")
	uploadDocument(t, rig.handler, "/api/v1/issues/"+live, "verification.md", productionCheck)
	liveResult := rig.record(live, "live", "implementer", retentionCommit(402))
	rig.close(merged, "8 days")
	beforeMerged, beforeLive := answersOf(readResults(t, rig.handler, merged)), answersOf(readResults(t, rig.handler, live))
	cuts := []asof.Cut{beforeResult, between, afterRetraction}
	beforeCuts := make([]resultAnswers, len(cuts))
	for i, cut := range cuts {
		beforeCuts[i] = answersOf(readRetentionCut(t, rig.handler, merged, cut))
	}
	if len(beforeCuts[0]["k1"].results) != 0 {
		t.Fatal("the cut before the results already lists evidence")
	}
	betweenResult, present := beforeCuts[1]["k1"].results[at69]
	if !present || betweenResult.Retracted != nil {
		t.Fatal("the cut between the result and retraction does not show unretracted evidence")
	}
	retractedAtCut := beforeCuts[2]["k1"].results[at69].Retracted
	if retractedAtCut == nil || retractedAtCut.Reason != writtenRetraction.Reason ||
		!reflect.DeepEqual(retractedAtCut.Actor, writtenRetraction.Actor) || !retractedAtCut.CreatedAt.Equal(writtenRetraction.CreatedAt) {
		t.Fatalf("the cut after the retraction lost its original reason, actor or time: %+v", retractedAtCut)
	}
	physical := resultPhysicalRows(t, rig.database)
	rig.runToItsEnd(10)
	if rig.isHot(at69) || rig.isHot(stray) || !rig.isHot(at70) {
		t.Fatal("the superseded results did not leave hot storage, or the latest did")
	}
	restored := storetest.Restore(t, rig.database)
	for _, database := range []*store.Store{rig.database, restored} {
		handler, _ := rig.serverOn(database)
		if got := resultPhysicalRows(t, database); !reflect.DeepEqual(got, physical) {
			t.Fatalf("physical evidence changed across archive/restore: before=%v after=%v", physical, got)
		}
		requireSurvivors(t, "archive/restore", merged, beforeMerged, answersOf(readResults(t, handler, merged)), []string{stray, at69, at70, after}, nil, true)
		requireSurvivors(t, "archive/restore", live, beforeLive, answersOf(readResults(t, handler, live)), []string{liveResult}, nil, true)
		for i, cut := range cuts {
			requireSurvivors(t, "archive/restore at cut", merged, beforeCuts[i], answersOf(readRetentionCut(t, handler, merged, cut)), []string{stray, at69, at70, after}, nil, true)
		}
		gotRetraction := resultRead(t, readResults(t, handler, merged), "k1", at69).Retracted
		wantRetraction := beforeMerged["k1"].results[at69].Retracted
		if wantRetraction == nil || !reflect.DeepEqual(wantRetraction, gotRetraction) {
			t.Fatalf("existing retraction reason/actor/time changed: want=%+v got=%+v", wantRetraction, gotRetraction)
		}
		if _, err := database.Pool.Exec(ctx, `update issues set status = 'todo', closed_at = null where key = $1`, merged); err != nil {
			t.Fatal(err)
		}
		for _, check := range []struct{ artifact, block string }{{readResults(t, handler, merged).VerificationArtifactID, "k1"}, {readResults(t, handler, merged).VerificationArtifactID, "k2"}} {
			rule, err := docs.CICheckRuleIn(ctx, database.Pool, check.artifact, check.block, docs.CheckAttributes{When: docs.CheckWhenBeforeMerge, NegativeControl: "Break it."})
			if err != nil || rule == "" {
				t.Fatalf("check lost its recorded-result rule: %q %v", rule, err)
			}
		}
		if _, _, err := delivery.RecordDeploy(ctx, database.Pool, displaymodel.Deploy{Repo: retentionRepo, Program: "worker", Commit: retentionCommit(403), DeployedAt: time.Now(), RecordedBy: model.Actor{Kind: "user", ID: "alice"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := delivery.FanOutDeploys(ctx, database.Pool, events.NewBroker()); err != nil {
			t.Fatal(err)
		}
		var deployed int
		if err := database.Pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = 'deploy.recorded'`, merged).Scan(&deployed); err != nil || deployed != 1 {
			t.Fatalf("reopened cold subject received %d deploys: %v", deployed, err)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/results/"+stray+"/retract", map[string]any{"reason": "A new retraction on restored cold evidence."}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("retract cold result through restored/current handler: status=%d body=%s", response.Code, response.Body.String())
		}
		if got := resultRead(t, readResults(t, handler, merged), "k1", stray).Retracted; got == nil || got.Reason != "A new retraction on restored cold evidence." {
			t.Fatalf("new retraction is unreadable: %+v", got)
		}
		for i, cut := range cuts {
			requireSurvivors(t, "past cut after a new cold-result retraction", merged, beforeCuts[i],
				answersOf(readRetentionCut(t, handler, merged, cut)), []string{stray, at69, at70, after}, nil, true)
		}
	}
	rig.sizesAfter()
}

// This is simulated upstream-contract history, not a claim of a live GitHub race.
// The personal read-only read attributes B to this issue without storing a head. A simulated
// default T -> C -> T excursion reveals only introducing A during archival, then B again.
func TestADefaultBranchRoundTripDoesNotDeleteAnUndiscoveredMergedHeadsResult(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "ABA")
	issue := rig.issue("A merged head missing from a default-branch commit-pulls answer", "")
	candidate, latest := retentionCommit(9001), retentionCommit(9002)
	hiddenMerged := rig.github.pullRequest(retentionRepo, 9001, candidate, "merged", issue+": merged into release", retentionCommit(9003))
	hiddenMerged["base"].(map[string]any)["ref"] = "release"
	hiddenMerged["head"].(map[string]any)["ref"] = "legion/" + issue
	hiddenMerged["body"] = "Dispatch: " + issue
	old, _ := rig.supersede(issue, candidate, latest)
	rig.close(issue, "8 days")
	rig.github.names(candidate, hiddenMerged)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "ro-attribution-proof", "scopes": []string{model.ScopeRead}}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint read-only token: %s", minted.Body.String())
	}
	token := decodeBody[agentTokenResponse](t, minted).Token
	preResp := agentRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, token)
	if preResp.Code != http.StatusOK {
		t.Fatalf("read-only results: status=%d body=%s", preResp.Code, preResp.Body.String())
	}
	preRead := decodeBody[issueResults](t, preResp)
	preStands := standsAt(t, preRead, "k1", old, "the result at merged PR #9001 before archival", model.CommitAtBasis, false)
	if preStands.Basis == nil || preStands.Basis.PullRequest == nil || *preStands.Basis.PullRequest != 9001 || !preStands.Basis.Merged || checkOf(t, preRead, "k1").PassStands.Answer != "yes" {
		t.Fatalf("B was not attributed with a standing pass: %+v", preStands)
	}
	var storedHeads int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from pull_request_heads`).Scan(&storedHeads); err != nil || storedHeads != 0 {
		t.Fatalf("read-only attribution stored %d heads: %v", storedHeads, err)
	}
	introduction := rig.github.pullRequest(retentionRepo, 9002, retentionCommit(9004), "merged", "Introduced C onto main", candidate)
	rig.github.names(candidate, introduction)
	rig.github.tips = []string{retentionTip, retentionTip}
	rig.github.mu.Lock()
	readsBefore := rig.github.pullReads[candidate]
	rig.github.mu.Unlock()
	rig.runToItsEnd(5)
	rig.github.mu.Lock()
	readsAfter := rig.github.pullReads[candidate]
	rig.github.mu.Unlock()
	if readsAfter != readsBefore {
		t.Fatal("archival tried to infer merged-head absence from GitHub")
	}
	if rig.isHot(old) {
		t.Fatal("the preserved undiscovered merged-head result did not leave hot storage")
	}
	rig.github.names(candidate, hiddenMerged)
	for _, handler := range []http.Handler{rig.handler, rig.restored()} {
		afterRead := readResults(t, handler, issue)
		comparedB := slices.ContainsFunc(checkOf(t, afterRead, "k1").ComparedWith, func(b model.CheckBasis) bool {
			return b.PullRequest != nil && *b.PullRequest == 9001 && b.Merged && b.Commit == candidate
		})
		if !comparedB {
			t.Fatalf("after reveal, B is not a comparison basis: %+v", checkOf(t, afterRead, "k1").ComparedWith)
		}
		requireSurvivors(t, "ABA reveal and restore", issue, answersOf(preRead), answersOf(afterRead), rig.stored(), nil, true)
	}
}

func TestTheResultRetentionPassArchivesOneBatchAndResumesFromItsCursor(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETQ")
	rig.served.retentionTestBounds.batch, rig.served.retentionTestBounds.freshIssues = 2, 1
	issue := rig.issue("Five superseded unmerged results", "")
	var old []string
	for i := range 5 {
		old = append(old, rig.record(issue, "k1", "implementer", retentionCommit(500+i)))
	}
	latest := rig.record(issue, "k1", "implementer", retentionCommit(505))
	rig.close(issue, "10 days")
	twinA, twinB := rig.issue("Same closed time A", ""), rig.issue("Same closed time B", "")
	a, _ := rig.supersede(twinA, retentionCommit(510), retentionCommit(511))
	b, _ := rig.supersede(twinB, retentionCommit(512), retentionCommit(513))
	rig.close(twinA, "9 days")
	rig.close(twinB, "9 days")
	if _, err := rig.database.Pool.Exec(context.Background(), `update issues set closed_at = (select closed_at from issues where key = $1) where key = $2`, twinA, twinB); err != nil {
		t.Fatal(err)
	}
	physical := resultPhysicalRows(t, rig.database)
	var logs logtest.Buffer
	for pass, wantHot := range []int{3, 1, 0} {
		if pass == 1 {
			rig.served.retentionBeforeCommit = func(context.Context, pgx.Tx) error { return errors.New("forced rollback") }
			if err := rig.pass(&logs); err == nil {
				t.Fatal("failed transaction returned no error")
			}
			rig.served.retentionBeforeCommit = nil
			if rig.cursor() != "" {
				t.Fatal("rollback advanced the partial issue cursor")
			}
			_, rig.served = rig.serverOn(rig.database)
		}
		if err := rig.pass(&logs); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, id := range old {
			if rig.isHot(id) {
				n++
			}
		}
		if n != wantHot || !rig.isHot(latest) || rig.countStored(old...) != 5 {
			t.Fatalf("pass %d: old hot=%d want=%d; logical history/latest changed", pass+1, n, wantHot)
		}
		if pass < 2 && rig.cursor() != "" {
			t.Fatal("partial batch advanced the cursor")
		}
		if len(logLinesHolding(&logs, retentionFirstRunEndedLine)) != 0 {
			t.Fatal("partial run logged first completion")
		}
	}
	rig.mustPass()
	if rig.cursor() != twinA || rig.isHot(a) {
		t.Fatal("first tied issue did not complete alone")
	}
	rig.served.retentionBeforeCommit = func(context.Context, pgx.Tx) error { return errors.New("completion rollback") }
	if err := rig.pass(&logs); err == nil {
		t.Fatal("completion failure returned no error")
	}
	if len(logLinesHolding(&logs, retentionFirstRunEndedLine)) != 0 || !rig.isHot(b) {
		t.Fatal("failed completion was published or moved evidence")
	}
	rig.served.retentionBeforeCommit = nil
	if err := rig.pass(&logs); err != nil {
		t.Fatal(err)
	}
	if rig.cursor() != twinB || rig.isHot(b) || len(logLinesHolding(&logs, retentionFirstRunEndedLine)) != 1 {
		t.Fatalf("completion/cursor incorrect: %s %s", rig.cursor(), logs.String())
	}
	var judged, archived int
	if err := rig.database.Pool.QueryRow(context.Background(), `select issues_judged, results_archived from check_results_archive`).Scan(&judged, &archived); err != nil {
		t.Fatal(err)
	}
	endLine := logLinesHolding(&logs, retentionFirstRunEndedLine)[0]
	if judged != 5 || archived != 7 || !strings.Contains(endLine, "issues_judged=5") ||
		!strings.Contains(endLine, "results_archived=7") || !strings.Contains(endLine, "started_at=") {
		t.Fatalf("completion totals disagree with committed batches: judged=%d archived=%d log=%s", judged, archived, endLine)
	}
	for range 2 {
		if err := rig.pass(&logs); err != nil {
			t.Fatal(err)
		}
	}
	if len(logLinesHolding(&logs, retentionFirstRunEndedLine)) != 1 {
		t.Fatal("idle pass logged another first completion")
	}
	if got := resultPhysicalRows(t, rig.database); !reflect.DeepEqual(got, physical) {
		t.Fatal("batching/rollback/restart changed logical evidence")
	}
}

func TestTheResultRetentionDefersACandidateOutsideItsOwnerLocks(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETO")
	rig.served.retentionTestBounds.freshIssues = 2
	first := rig.issue("An earlier eligible issue", "")
	firstOld, _ := rig.supersede(first, retentionCommit(901), retentionCommit(902))
	check := rig.issue("A newly superseded check", "")
	olderRecorder, newerRecorder := rig.issue("Older recorder", check), rig.issue("Newer recorder", check)
	older := rig.record(olderRecorder, "k1", "implementer", retentionCommit(901))
	uploadDocument(t, rig.handler, "/api/v1/issues/"+check, "verification.md", retentionChecksReworded)
	for i, issue := range []string{first, check, olderRecorder, newerRecorder} {
		rig.close(issue, []string{"11 days", "10 days", "9 days", "8 days"}[i])
	}
	var newer string
	rig.served.retentionBeforeJudge = func() { newer = rig.record(newerRecorder, "k1", "implementer", retentionCommit(903)) }
	rig.mustPass()
	rig.served.retentionBeforeJudge = nil
	if rig.isHot(firstOld) || !rig.isHot(older) || !rig.isHot(newer) || rig.cursor() != first {
		t.Fatal("archive moved evidence without its recording-owner lock or advanced beyond it")
	}
	rig.mustPass()
	if rig.isHot(older) || !rig.isHot(newer) {
		t.Fatal("the next locked pass did not archive the deferred result")
	}
}

func TestTheResultRetentionRechecksIssueStateUnderOwnerLocks(t *testing.T) {
	t.Parallel()
	for _, reopenCheckOwner := range []bool{true, false} {
		t.Run(fmt.Sprintf("check_owner=%t", reopenCheckOwner), func(t *testing.T) {
			t.Parallel()
			rig := newRetentionRig(t, "REOPEN")
			check := rig.issue("A check whose owner state changes", "")
			recorder := rig.issue("Its recording owner", check)
			old := rig.record(recorder, "k1", "implementer", retentionCommit(920))
			rig.record(check, "k1", "implementer", retentionCommit(921))
			rig.close(check, "8 days")
			rig.close(recorder, "8 days")
			reopen := recorder
			if reopenCheckOwner {
				reopen = check
			}
			rig.served.retentionBeforeJudge = func() {
				if _, err := rig.database.Pool.Exec(context.Background(), `update issues set status = 'todo', closed_at = null where key = $1`, reopen); err != nil {
					t.Fatal(err)
				}
			}
			rig.mustPass()
			if !rig.isHot(old) {
				t.Fatal("the locked judgment ignored a reopened recording/check owner")
			}
		})
	}
}

func TestTheResultRetentionNextRunArchivesAResultMadeEligibleLate(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETL")
	issue := rig.issue("A later superseding old-writer insert", "")
	older := rig.record(issue, "k1", "implementer", retentionCommit(801))
	rig.close(issue, "8 days")
	rig.runToItsEnd(5)
	var newer string
	if err := rig.database.Pool.QueryRow(context.Background(), `with event as (
	 insert into events (issue_key, seq, type, actor, payload, notify)
	 select r.check_issue_key, (select max(seq)+1 from events where issue_key = r.check_issue_key), 'result.recorded', r.actor,
	 jsonb_build_object('when', 'before_merge'), false from check_results r where r.id = $1 returning seq)
	 insert into check_results select (jsonb_populate_record(null::check_results,
	 to_jsonb(r) || jsonb_build_object('id', gen_random_uuid(), 'created_at', now(), 'event_seq', (select seq from event)))).*
	 from check_results r where r.id = $1 returning id::text`, older).Scan(&newer); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		age string
		hot bool
	}{{"23 hours", true}, {"24 hours 1 minute", false}} {
		if _, err := rig.database.Pool.Exec(context.Background(), `update check_results_archive set run_started_at = now() - $1::interval`, row.age); err != nil {
			t.Fatal(err)
		}
		rig.mustPass()
		if rig.isHot(older) != row.hot || !rig.isHot(newer) || !rig.isStored(older) {
			t.Fatalf("late eligibility at %s violated the daily-run boundary", row.age)
		}
	}
}

func TestARetractionRacingTheRetentionRemainsCorrectable(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETX")
	issue := rig.issue("A retraction paused before its owner lock", "")
	old, _ := rig.supersede(issue, retentionCommit(951), retentionCommit(952))
	rig.close(issue, "8 days")
	reached, release := make(chan struct{}), make(chan struct{})
	rig.served.retractionBeforeLock = func() { close(reached); <-release }
	answered := make(chan int, 1)
	go func() {
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+old+"/retract", map[string]any{"reason": "Read before archival."}, "alice")
		answered <- response.Code
	}()
	testwait.Receive(t, "retraction before its owner lock", reached)
	rig.mustPass()
	close(release)
	if code := testwait.Receive(t, "retraction after archival", answered); code != http.StatusCreated {
		t.Fatalf("racing retraction status=%d, want 201", code)
	}
	if !rig.isStored(old) || resultRead(t, readResults(t, rig.handler, issue), "k1", old).Retracted == nil {
		t.Fatal("racing retraction lost result or reason")
	}
}

func TestTheResultRetentionDeadlineIncludesItsTransaction(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETD")
	issue := rig.issue("A transaction whose deadline expires", "")
	old, _ := rig.supersede(issue, retentionCommit(971), retentionCommit(972))
	rig.close(issue, "8 days")
	physical := resultPhysicalRows(t, rig.database)
	rig.served.retentionTestBounds.passTimeout = 1500 * time.Millisecond
	var reached bool
	rig.served.retentionBeforeCommit = func(ctx context.Context, tx pgx.Tx) error {
		reached = true
		var hot int
		if err := tx.QueryRow(ctx, `select count(*) from only check_results where id = $1`, old).Scan(&hot); err != nil {
			return err
		}
		if hot != 0 {
			t.Error("the deadline did not reach a transferred result")
		}
		_, err := tx.Exec(ctx, `select pg_sleep(10)`)
		return err
	}
	if err := rig.pass(nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error=%v", err)
	}
	if !reached || !rig.isHot(old) || rig.cursor() != "" || !reflect.DeepEqual(resultPhysicalRows(t, rig.database), physical) {
		t.Fatal("deadline failed to roll back evidence and cursor")
	}
	rig.served.retentionBeforeCommit = nil
	rig.served.retentionTestBounds.passTimeout = testwait.PastTheRun
	rig.mustPass()
	if rig.isHot(old) {
		t.Fatal("restart after deadline did not archive the result")
	}
}

func retentionStatistics(relation string, rows int) string {
	return fmt.Sprintf(`select pg_restore_relation_stats('schemaname', 'public', 'relname', '%[1]s', 'relpages', greatest(pg_relation_size('public.%[1]s') / current_setting('block_size')::bigint, 1)::integer, 'reltuples', %[2]d::real, 'relallvisible', 0::integer)`, relation, rows)
}
func TestTheResultRetentionReadsByItsIndexes(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETI")
	issue := rig.issue("An indexed candidate", "")
	rig.supersede(issue, retentionCommit(601), retentionCommit(602))
	rig.close(issue, "8 days")
	ctx := context.Background()
	for _, sql := range []string{retentionStatistics("check_results", 335317), retentionStatistics("events", 1752802), retentionStatistics("issues", 13000), retentionStatistics("artifacts", 45000)} {
		if _, err := rig.database.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	connection, err := rig.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	for _, row := range []struct {
		name, sql                    string
		parameters, literal, indexes []string
	}{
		{"candidates", retentionCandidates, []string{"text[]", "integer"}, []string{"array['RETI-2']", "1000"}, []string{"check_results_check", "events_issue_key_seq_key"}},
		{"fresh", retentionFreshIssuesSQL, []string{"timestamptz", "text", "integer"}, []string{"now() - interval '30 days'", "'RETI-1'", "50"}, []string{"issues_done_closed"}},
		{"ends", retentionRunEndsSQL, []string{"integer"}, []string{"0"}, []string{"issues_done_closed"}},
	} {
		plan := explaintest.GenericPlan(t, ctx, connection, "archive_"+row.name, row.sql, row.parameters, row.literal)
		used := map[string]bool{}
		for _, scan := range explaintest.Scans(t, plan) {
			used[scan.Index] = true
		}
		for _, scan := range explaintest.IndexScans(t, plan) {
			used[scan.Index] = true
		}
		for _, relation := range []string{"check_results", "events"} {
			if explaintest.SeqScansRelation(t, plan, relation) {
				t.Errorf("%s scans %s whole:\n%s", row.name, relation, explaintest.Outline(t, plan))
			}
		}
		for _, index := range row.indexes {
			if !used[index] {
				t.Errorf("%s does not use %s:\n%s", row.name, index, explaintest.Outline(t, plan))
			}
		}
	}
}

func TestTheMaintenancePassRunsItsOtherSweepsWhenTheRetentionFails(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETW")
	issue := rig.issue("A transaction rolled back after other sweeps", "")
	old, _ := rig.supersede(issue, retentionCommit(701), retentionCommit(702))
	rig.close(issue, "8 days")
	ctx := context.Background()
	var run string
	if _, err := rig.database.Pool.Exec(ctx, `insert into request_keys (login, idempotency_key, request_digest, method, path, created_at) values ('alice', 'expired', 'digest', 'POST', '/api/v1/issues', now()-interval '25 hours'); insert into dpop_proofs (jti, htu, expires_at) values ('spent', 'https://example.com', now()-interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	if err := rig.database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, created_at, ends_at) values ('{"kind":"user","id":"alice"}', '', 'nobody answers', now()-interval '2 minutes', now()-interval '90 seconds') returning id::text`).Scan(&run); err != nil {
		t.Fatal(err)
	}
	rig.served.retentionBeforeCommit = func(context.Context, pgx.Tx) error { return errors.New("forced retention failure") }
	var resumed bool
	maintenancePass(ctx, rig.database.Pool, func(context.Context) error { resumed = true; return nil }, rig.served.retainCheckResults)
	var keys, proofs, frames int
	if err := rig.database.Pool.QueryRow(ctx, `select (select count(*) from request_keys where idempotency_key='expired'), (select count(*) from dpop_proofs where jti='spent'), (select count(*) from going_events where request_id=$1)`, run).Scan(&keys, &proofs, &frames); err != nil {
		t.Fatal(err)
	}
	if keys != 0 || proofs != 0 || frames == 0 || !resumed || !rig.isHot(old) {
		t.Fatalf("maintenance left keys=%d proofs=%d frames=%d resumed=%t", keys, proofs, frames, resumed)
	}
}

func logLinesHolding(logs *logtest.Buffer, substring string) []string {
	var lines []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, substring) {
			lines = append(lines, line)
		}
	}
	return lines
}
