// results_ci_map_test.go holds the results read to the resolution of a check through the CI checks
// map, and to its cost: at a head of repository R, a check CI proves whose ci_check is N is decided
// by the run named N by its App where the head holds one (rule 1), else by the runs of the names
// the CI checks map in force for R gives N in its place, each by its own App, which pass only where
// each of them passed (rule 2), else it reads absent (rule 3). The maps are read in one statement
// for each results read that reads a head, and no GitHub request is added. Each version of a map
// is a row of ci_check_maps, and the version in force for R is the one R's row of
// ci_check_map_heads names; these tests write both by SQL: the importer that writes them is not
// under test here.
package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The CI jobs of these tests: c1 names ciMapOldJob, a job CI renamed or split, and the map of its
// repository gives that name, in the file's order, the jobs that prove it now.
const (
	ciMapOldJob = "test / test"
	ciMapUnit   = "go / unit"
	ciMapRace   = "go / race"
)

// ciMapCommit is the commit whose .dispatch/ci-checks.yaml these tests store as a map's version.
const ciMapCommit = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"

// ciMapCheck is c1, a check CI proves whose ci_check names ciMapOldJob.
var ciMapCheck = ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="`+ciMapOldJob+`"`)

// storeCIChecksMap stores the version of repo's .dispatch/ci-checks.yaml the architecture
// importer read at commit as the importer writes it, with no workflows (storeCIChecksMapWith).
func storeCIChecksMap(t *testing.T, database *store.Store, repo, commit string, appID *int64, apps map[string]int64, checks map[string][]string) {
	t.Helper()
	storeCIChecksMapWith(t, database, repo, commit, appID, apps, checks, nil)
}

// storeCIChecksMapWith stores the version of repo's .dispatch/ci-checks.yaml the architecture
// importer read at commit as the importer writes it, and makes it the version in force: a row of
// ci_check_maps with its app_id, nil where the file names none, its apps, its checks and its
// workflows, an empty object where any is nil, under a blob id of its own for each distinct text,
// unless the table holds that text already, and repo's row of ci_check_map_heads pointed at it, at
// commit, under the next read of the sequence the importer orders its reads by. So each later call
// is the version in force.
func storeCIChecksMapWith(t *testing.T, database *store.Store, repo, commit string, appID *int64, apps map[string]int64, checks map[string][]string, workflows map[string]string) {
	t.Helper()
	if apps == nil {
		apps = map[string]int64{}
	}
	if checks == nil {
		checks = map[string][]string{}
	}
	if workflows == nil {
		workflows = map[string]string{}
	}
	appIDJSON, err := json.Marshal(appID)
	if err != nil {
		t.Fatalf("encode the app_id of %s's CI checks map: %v", repo, err)
	}
	appsJSON, err := json.Marshal(apps)
	if err != nil {
		t.Fatalf("encode the apps of %s's CI checks map: %v", repo, err)
	}
	entriesJSON, err := json.Marshal(checks)
	if err != nil {
		t.Fatalf("encode the checks of %s's CI checks map: %v", repo, err)
	}
	workflowsJSON, err := json.Marshal(workflows)
	if err != nil {
		t.Fatalf("encode the workflows of %s's CI checks map: %v", repo, err)
	}
	blob := fmt.Sprintf("blob-%x", sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s\x00%s", appIDJSON, appsJSON, entriesJSON, workflowsJSON)))
	if _, err := database.Pool.Exec(t.Context(), `
		insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, entries, workflows)
		values ($1, $2, $3, $4, $5, $6, $7)
		on conflict (repo, blob_sha) do nothing
	`, repo, commit, blob, appID, appsJSON, entriesJSON, workflowsJSON); err != nil {
		t.Fatalf("store the CI checks map of %s at %s: %v", repo, commit, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
		select repo, id, $3::text, nextval('ci_check_map_read_seq') from ci_check_maps where repo = $1 and blob_sha = $2
		on conflict (repo) do update
		set map_id = excluded.map_id, commit_sha = excluded.commit_sha, read_seq = excluded.read_seq, updated_at = now()
	`, repo, blob, commit); err != nil {
		t.Fatalf("point the CI checks map head of %s at its version at %s: %v", repo, commit, err)
	}
}

// storeCIJobMap stores the CI checks map of acme/widgets that gives ciMapOldJob names in its
// place, in that order.
func storeCIJobMap(t *testing.T, database *store.Store, names ...string) {
	t.Helper()
	storeCIChecksMap(t, database, "acme/widgets", ciMapCommit, nil, nil, map[string][]string{ciMapOldJob: names})
}

// ciMappedRun is one run a result derived through the map is made of.
type ciMappedRun struct {
	id         int64
	name       string
	conclusion string
}

// assertMappedDerived asserts that check, c1, reads verdict for the case ciCase at sha through the
// map: its ci still names ciMapOldJob, and names the one result derived from runs, the mapped runs
// that concluded, in the file's order. That result's id joins their ids with `+`, its run names
// each, its observed text holds each one's conclusion and URL, and its actor is GitHub Actions.
func assertMappedDerived(t *testing.T, check displaymodel.CheckBlock, verdict, ciCase, sha string, runs ...ciMappedRun) {
	t.Helper()
	ids, names, observed := make([]string, len(runs)), make([]string, len(runs)), make([]string, len(runs))
	for index, run := range runs {
		ids[index] = strconv.FormatInt(run.id, 10)
		names[index] = run.name
		observed[index] = "CI run " + run.name + "\nconclusion: " + run.conclusion + "\n" + ciRunURL(run.id)
	}
	id := "ci-run:" + strings.Join(ids, "+")
	assertCI(t, check, ciMapOldJob, verdict, ciCase, ciVerdictLineOf("c1", ciMapOldJob, verdict, sha))
	if check.CI.Result != id || check.CI.Commit != sha {
		t.Fatalf("c1's ci = %+v, want it to name the result %s at %s", *check.CI, id, sha)
	}
	if len(check.Results) != 1 {
		t.Fatalf("c1 holds %+v, want the one result %s", check.Results, id)
	}
	result := check.Results[0]
	completedAt, _ := time.Parse(time.RFC3339, ciRunCompletedAt)
	if result.ID != id || result.Run != strings.Join(names, " + ") || result.Verdict != verdict || result.CommitSHA != sha ||
		result.Role != ciResultRole || result.Actor.Kind != ciResultActorKind || result.Actor.ID != "github-actions" ||
		!result.CreatedAt.Equal(completedAt) || result.NegativeControl != check.NegativeControl || result.CheckBlockID != "c1" {
		t.Fatalf("c1's derived result = %+v, want %s, the %s of %v at %s by github-actions", result, id, verdict, names, sha)
	}
	if want := strings.Join(observed, "\n\n"); result.Observed != want {
		t.Fatalf("c1's derived result observed %q, want %q", result.Observed, want)
	}
}

// assertNoMappedResult asserts that c1 reads no result for the case ciCase, and that its detail
// names each of words: the mapped runs with their states.
func assertNoMappedResult(t *testing.T, check displaymodel.CheckBlock, ciCase string, words ...string) {
	t.Helper()
	assertCI(t, check, ciMapOldJob, model.CIStateNoResult, ciCase, ciUnconcludedLineOf("c1", ciMapOldJob, ciCase))
	for _, word := range words {
		if !strings.Contains(check.CI.Detail, word) {
			t.Errorf("c1's detail %q does not name %q", check.CI.Detail, word)
		}
	}
	if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
		t.Errorf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
	}
}

// TestACICheckResolvesToItsExactRunWhenTheHeadHasIt: rule 1. A head holding a run named as the
// check's ci_check, by its CI App, is decided by that run alone, though the CI checks map of its
// repository gives that name two others in its place and both passed there: the old job's
// failure is the check's fail, and its one derived result is that run's.
func TestACICheckResolvesToItsExactRunWhenTheHeadHasIt(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issue := issueInRepository(t, handler, "RESME", "acme/widgets", "The exact run")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciMapCheck)
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	fake.set(headCommit, completedRun(41, ciMapOldJob, "failure"), completedRun(42, ciMapUnit, "success"), completedRun(43, ciMapRace, "success"))
	fake.deliver(t, 7, headCommit)
	storeCIJobMap(t, database, ciMapUnit, ciMapRace)

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	assertCI(t, check, ciMapOldJob, model.CIStateFail, "failure", ciVerdictLineOf("c1", ciMapOldJob, model.CIStateFail, headCommit))
	assertDerived(t, check, 41, ciMapOldJob, "failure", model.CIStateFail, headCommit)
}

// TestARenamedJobResolvesThroughTheMapAtANewHead: rule 2. CI renamed the check's job, so a
// new head holds no run of the old name. While the repository's CI checks map names no new name
// for it, the check reads absent there; once the map in force gives the old name the new one, the
// new job's run decides the check, through the one result made of that run, and the check's ci
// still names the old name. So it does at a head whose pull request row spells the repository
// Acme/Widgets: the map is keyed as the importer keys its row (refs.RepoKey).
func TestARenamedJobResolvesThroughTheMapAtANewHead(t *testing.T) {
	t.Parallel()
	handler, database, fake, _ := resultsGitHubCheckRunsOf(t, map[string]bool{"acme/widgets": true, "Acme/Widgets": true})
	issue := issueInRepository(t, handler, "RESMR", "acme/widgets", "A renamed job")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciMapCheck)
	writeHead(t, database, "acme/widgets", 8, newHeadCommit, "open", issue.Key)
	fake.set(newHeadCommit, completedRun(51, ciMapUnit, "success"), completedRun(52, "lint", "success"))
	fake.deliver(t, 8, newHeadCommit)
	spelled := issueOfProject(t, handler, "RESMR", "A renamed job at a row spelled in capitals", ciMapCheck)
	spelledHead := fmt.Sprintf("%040x", 9)
	writeHead(t, database, "Acme/Widgets", 9, spelledHead, "open", spelled)
	fake.set(spelledHead, completedRun(53, ciMapUnit, "success"))
	deliverCIRuns(t, fake.record, "Acme/Widgets", 9, spelledHead, []map[string]any{completedRun(53, ciMapUnit, "success")})

	assertNoMappedResult(t, checkOf(t, readResults(t, handler, issue.Key), "c1"), ciCaseAbsent,
		fmt.Sprintf("No CI run named %s is on %s", ciMapOldJob, newHeadCommit))

	storeCIJobMap(t, database, ciMapUnit)
	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
	assertMappedDerived(t, check, model.CIStatePass, "success", newHeadCommit, ciMappedRun{51, ciMapUnit, "success"})
	if check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("c1 pass_stands = %+v, want yes through the renamed job's pass", check.PassStands)
	}
	assertMappedDerived(t, checkOf(t, readResults(t, handler, spelled), "c1"), model.CIStatePass, "success", spelledHead,
		ciMappedRun{53, ciMapUnit, "success"})
}

// TestAnInFlightCheckResolvesTheSameAtAnOldHeadBeforeAndAfterTheMap: a head made before CI split
// the check's job holds the old job's run, and reads the same answer before and after the CI
// checks map that gives the old name its new ones is stored: its ci and its one derived result are
// the old run's, for a pass and for a fail alike.
func TestAnInFlightCheckResolvesTheSameAtAnOldHeadBeforeAndAfterTheMap(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issueInRepository(t, handler, "RESMI", "acme/widgets", "In flight")
	type oldHead struct {
		key, head, conclusion, verdict string
		run                            int64
		before                         displaymodel.CheckBlock
	}
	heads := []*oldHead{
		{conclusion: "success", verdict: model.CIStatePass, run: 61},
		{conclusion: "failure", verdict: model.CIStateFail, run: 62},
	}
	for index, old := range heads {
		old.key = issueOfProject(t, handler, "RESMI", "In flight "+old.conclusion, ciMapCheck)
		old.head = fmt.Sprintf("%040x", index+1)
		writeHead(t, database, "acme/widgets", 100+index, old.head, "open", old.key)
		fake.set(old.head, completedRun(old.run, ciMapOldJob, old.conclusion))
		fake.deliver(t, 100+index, old.head)
		old.before = checkOf(t, readResults(t, handler, old.key), "c1")
		assertCI(t, old.before, ciMapOldJob, old.verdict, old.conclusion, ciVerdictLineOf("c1", ciMapOldJob, old.verdict, old.head))
		assertDerived(t, old.before, old.run, ciMapOldJob, old.conclusion, old.verdict, old.head)
	}

	storeCIJobMap(t, database, ciMapUnit, ciMapRace)
	for _, old := range heads {
		after := checkOf(t, readResults(t, handler, old.key), "c1")
		if *after.CI != *old.before.CI {
			t.Errorf("the old head %s reads %+v after the map, want %+v, its read before the map", old.head, *after.CI, *old.before.CI)
		}
		assertDerived(t, after, old.run, ciMapOldJob, old.conclusion, old.verdict, old.head)
		if after.PassStands.Answer != old.before.PassStands.Answer {
			t.Errorf("the old head %s's pass_stands is %q after the map, want %q, as before it", old.head, after.PassStands.Answer, old.before.PassStands.Answer)
		}
	}
}

// ciMapRow is one head of the split-job tests: the runs GitHub lists there, and what c1 reads.
type ciMapRow struct {
	name    string
	runs    []map[string]any
	verdict string
	ciCase  string
	derived []ciMappedRun
	detail  []string
}

// readMapRows reads each row at a head of its own, of an issue of its own whose c1 names
// ciMapOldJob, after the CI checks map of acme/widgets gives that name ciMapUnit and ciMapRace in
// that order: a row whose derived is empty reads no result for its case, naming each of its
// detail's words, and every other one reads its verdict through the result made of derived.
func readMapRows(t *testing.T, project string, rows []ciMapRow) {
	t.Helper()
	handler, database, fake := resultsGitHubCheckRuns(t)
	issueInRepository(t, handler, project, "acme/widgets", "A split job")
	storeCIJobMap(t, database, ciMapUnit, ciMapRace)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := issueOfProject(t, handler, project, row.name, ciMapCheck)
			head := fmt.Sprintf("%040x", index+1)
			writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
			fake.set(head, row.runs...)
			fake.deliver(t, 100+index, head)

			check := checkOf(t, readResults(t, handler, key), "c1")
			if len(row.derived) == 0 {
				assertNoMappedResult(t, check, row.ciCase, row.detail...)
				return
			}
			assertMappedDerived(t, check, row.verdict, row.ciCase, head, row.derived...)
			want := model.PassStandsNo
			if row.verdict == model.CIStatePass {
				want = model.PassStandsYes
			}
			if check.PassStands.Answer != want {
				t.Errorf("c1 pass_stands = %+v, want %s", check.PassStands, want)
			}
			for _, word := range row.detail {
				if !strings.Contains(check.CI.Detail, word) {
					t.Errorf("c1's detail %q does not name %q", check.CI.Detail, word)
				}
			}
		})
	}
}

// TestACheckMappedToSeveralNamesPassesOnlyWhenEachHasPassed: rule 2 for a split job. A head
// where each mapped name's run passed passes the check, through one result made of both runs in
// the file's order, whatever their ids; where one of them has not concluded, the check reads
// not_completed, and where one concluded neutral, skipped or cancelled, it reads no result for the
// first such conclusion in the file's order. The detail names each mapped run with its state.
func TestACheckMappedToSeveralNamesPassesOnlyWhenEachHasPassed(t *testing.T) {
	t.Parallel()
	readMapRows(t, "RESMP", []ciMapRow{
		{name: "each passed", runs: []map[string]any{completedRun(62, ciMapUnit, "success"), completedRun(61, ciMapRace, "success")},
			verdict: model.CIStatePass, ciCase: "success",
			derived: []ciMappedRun{{62, ciMapUnit, "success"}, {61, ciMapRace, "success"}},
			detail:  []string{ciMapUnit + " (concluded success)", ciMapRace + " (concluded success)"}},
		{name: "one not completed", runs: []map[string]any{completedRun(63, ciMapUnit, "success"), pendingRun(64, ciMapRace, "in_progress")},
			ciCase: ciCaseNotCompleted, detail: []string{ciMapUnit + " (concluded success)", ciMapRace + " (in_progress, not concluded)"}},
		{name: "one skipped", runs: []map[string]any{completedRun(65, ciMapUnit, "success"), completedRun(66, ciMapRace, "skipped")},
			ciCase: "skipped", detail: []string{ciMapUnit + " (concluded success)", ciMapRace + " (concluded skipped)"}},
		{name: "neutral before skipped", runs: []map[string]any{completedRun(68, ciMapRace, "skipped"), completedRun(67, ciMapUnit, "neutral")},
			ciCase: "neutral", detail: []string{ciMapUnit + " (concluded neutral)", ciMapRace + " (concluded skipped)"}},
	})
}

// TestACheckMappedToSeveralNamesFailsWhenOneHasFailed: rule 2 for a split job. A head where
// one mapped name's run concluded a fail fails the check, beside a pass, beside a run that has not
// concluded, and beside a name with no run, through one result made of the mapped runs that
// concluded, in the file's order.
func TestACheckMappedToSeveralNamesFailsWhenOneHasFailed(t *testing.T) {
	t.Parallel()
	readMapRows(t, "RESMF", []ciMapRow{
		{name: "beside a pass", runs: []map[string]any{completedRun(71, ciMapUnit, "success"), completedRun(72, ciMapRace, "failure")},
			verdict: model.CIStateFail, ciCase: "failure",
			derived: []ciMappedRun{{71, ciMapUnit, "success"}, {72, ciMapRace, "failure"}},
			detail:  []string{ciMapUnit + " (concluded success)", ciMapRace + " (concluded failure)"}},
		{name: "beside one not completed", runs: []map[string]any{pendingRun(73, ciMapUnit, "queued"), completedRun(74, ciMapRace, "timed_out")},
			verdict: model.CIStateFail, ciCase: "timed_out",
			derived: []ciMappedRun{{74, ciMapRace, "timed_out"}},
			detail:  []string{ciMapUnit + " (queued, not concluded)", ciMapRace + " (concluded timed_out)"}},
		{name: "beside a name with no run", runs: []map[string]any{completedRun(75, ciMapUnit, "failure")},
			verdict: model.CIStateFail, ciCase: "failure",
			derived: []ciMappedRun{{75, ciMapUnit, "failure"}},
			detail:  []string{ciMapUnit + " (concluded failure)", ciMapRace + " (no run)"}},
	})
}

// TestACheckMappedToSeveralNamesWithOneMissingIsAbsent: rule 2 for a split job. A head where
// one mapped name has no run reads absent, though the other passed, and the detail names the
// missing name; a run of that name by another App than its own is no run of it, and the detail
// names that App.
func TestACheckMappedToSeveralNamesWithOneMissingIsAbsent(t *testing.T) {
	t.Parallel()
	readMapRows(t, "RESMA", []ciMapRow{
		{name: "one with no run", runs: []map[string]any{completedRun(81, ciMapUnit, "success")},
			ciCase: ciCaseAbsent, detail: []string{ciMapUnit + " (concluded success)", ciMapRace + " (no run)"}},
		{name: "one whose run is another App's", runs: []map[string]any{completedRun(82, ciMapUnit, "success"),
			runOfApp(83, ciMapRace, "success", ciOtherAppID, ciOtherAppSlug)},
			ciCase: ciCaseAbsent, detail: []string{ciMapUnit + " (concluded success)", ciMapRace + " (no run by App 15368",
				fmt.Sprintf("App %d (%s)", ciOtherAppID, ciOtherAppSlug)}},
	})
}

// gitHubRequests counts each request a server sends the stand-in GitHub that
// countGitHubRequests puts it in front of.
type gitHubRequests struct {
	mu   sync.Mutex
	sent int
}

func (g *gitHubRequests) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sent
}

// countGitHubRequests puts a proxy in front of the stand-in GitHub options names, which counts
// each request the server sends and passes it on as it came, on a transport of its own (docs/
// testing.md, "A request on http.DefaultTransport beside other tests' servers"), so a test counts
// every GitHub request of a read, whichever route of the stand-in answers it.
func countGitHubRequests(t *testing.T, options *testServerOptions) *gitHubRequests {
	t.Helper()
	upstream, err := url.Parse(options.githubAPIBase)
	if err != nil {
		t.Fatalf("parse the stand-in GitHub's address %q: %v", options.githubAPIBase, err)
	}
	transport := &http.Transport{}
	testcleanup.Add(t, transport.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.Transport = transport
	counted := &gitHubRequests{}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		counted.mu.Lock()
		counted.sent++
		counted.mu.Unlock()
		proxy.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, front.Close)
	options.githubAPIBase = front.URL
	return counted
}

// ciMapReads is how many statements counter recorded since mark that read the CI checks maps:
// each statement that names ci_check_map_heads or ci_check_maps.
func ciMapReads(counter *statementCounter, since int) int {
	return statementsHolding(counter, since, "ci_check_map")
}

func statementsHolding(counter *statementCounter, since int, text string) int {
	counter.mu.Lock()
	defer counter.mu.Unlock()
	held := 0
	for _, statement := range counter.sent[since:] {
		if strings.Contains(statement.sql, text) {
			held++
		}
	}
	return held
}

// requestStatements is a statementCounter that records only the statements sent on a request's
// context, those the request's access-log line counts (accesslog.TimingOf): the server's own work,
// a settle or a document's upkeep among it, sends statements beside a request's, which a count of
// every statement a read sent would take for the read's.
type requestStatements struct{ statementCounter }

func (c *requestStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if accesslog.TimingOf(ctx) == nil {
		return ctx
	}
	return c.statementCounter.TraceQueryStart(ctx, conn, data)
}

func (c *requestStatements) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if accesslog.TimingOf(ctx) == nil {
		return ctx
	}
	return c.statementCounter.TraceBatchStart(ctx, conn, data)
}

// TestTheRulesAddNoGitHubRequestAndOneStatementToTheResultsRead: a results read of an issue
// whose check CI proves is read at two heads, of two repositories, reads the CI checks maps of
// both in one statement, the one statement of the read that reads ci_check_map_heads or
// ci_check_maps, whether or not either holds a map. The read sends no statement for each head: at
// both heads it sends as many statements as the same read at the first head alone, but for the
// reading of the rate ledger (github_rate_limits) that comes before each GitHub request, so a
// statement the read repeats for each head, of the maps or of any other table, fails it. Its
// GitHub requests, counted at a proxy in front of the stand-in, are those of the same read of the
// same heads before any map was stored: one page of each head's check runs, as every read made
// before the rules once the token is minted, though the map then gives the check's name two
// others, whose runs decide it; the facts of each run's suite come from the listener's record,
// which costs no statement. The read writes nothing while the record holds a run of each listed
// suite; once GitHub lists a run of a suite the record never got, the read sends one statement
// more, which asks the CI reconcile for a whole read of the head, and still no GitHub request
// more; at two such heads that one statement asks for both. An issue whose check is no check CI
// proves, and one whose check CI proves has no head, send no statement that reads either table
// and read no check run. Each count is of the statements the read's request sent
// (requestStatements).
func TestTheRulesAddNoGitHubRequestAndOneStatementToTheResultsRead(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	record := newCIRecordRig(t)
	options := resultsGitHubOptions(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	options.ciRecords = record.reader
	statements := &requestStatements{}
	options.tracer = statements
	requests := countGitHubRequests(t, &options)
	handler, database, _, _ := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "RESMS", "acme/widgets", "The cost of the rules")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	widgetsRuns := []map[string]any{completedRun(91, ciMapUnit, "success"), completedRun(92, ciMapRace, "success")}
	github.set("acme/widgets", ciEachHeadH1, widgetsRuns...)
	deliverCIRuns(t, record, "acme/widgets", 70, ciEachHeadH1, widgetsRuns)
	plain := issueOfProject(t, handler, "RESMS", "No check CI proves", ciCheckBlock("k1", ciCheckOrdinary))
	writeHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", plain)
	github.set("acme/widgets", ciEachHeadH2, completedRun(94, "go-checks", "success"))
	headless := issueOfProject(t, handler, "RESMS", "A check CI proves with no head", ciEachHeadVerification)

	// readCost is what one read sent: its statements that read the CI checks maps, those that ask
	// a whole read, every statement but the rate ledger's readings, and its GitHub requests.
	type readCost struct{ mapReads, asks, statements, requests int }
	read := func(key string) (issueResults, readCost) {
		t.Helper()
		counter := &statements.statementCounter
		since, before := counter.mark(), requests.count()
		answer := readResults(t, handler, key)
		return answer, readCost{
			mapReads:   ciMapReads(counter, since),
			asks:       ciWholeReadAsks(counter, since),
			statements: counter.mark() - since - statementsHolding(counter, since, "github_rate_limits"),
			requests:   requests.count() - before,
		}
	}
	// The first read of a head mints the installation token and learns what later reads keep, so
	// each read counted below makes only what every read makes.
	readResults(t, handler, issue.Key)
	_, oneHead := read(issue.Key)
	writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
	github.set("acme/infra", ciEachHeadH3, completedRun(93, "go-checks", "success"))
	deliverCIRuns(t, record, "acme/infra", 9, ciEachHeadH3, []map[string]any{completedRun(93, "go-checks", "success")})
	readResults(t, handler, issue.Key)

	unmapped, unmappedCost := read(issue.Key)
	if unmappedCost.mapReads != 1 || unmappedCost.asks != 0 {
		t.Errorf("the read with no map stored sent %d statements that read the CI checks maps and %d that ask a whole read, want 1 for both repositories and none",
			unmappedCost.mapReads, unmappedCost.asks)
	}
	if unmappedCost.statements != oneHead.statements {
		t.Errorf("the read at two heads sent %d statements beside the rate ledger's readings, want the %d of the same read at #70 alone: no statement for each head",
			unmappedCost.statements, oneHead.statements)
	}
	if ci := checkOf(t, unmapped, "c1").CI; ci.Case != ciCaseAbsent {
		t.Errorf("with no map stored, c1 reads %+v at #70, want absent: no run there is named go-checks", *ci)
	}

	storeCIChecksMap(t, database, "acme/widgets", ciMapCommit, nil, nil, map[string][]string{"go-checks": {ciMapUnit, ciMapRace}})
	storeCIChecksMap(t, database, "acme/infra", ciMapCommit, new(int64(15368)), nil, nil)
	widgets, infra := github.requests("acme/widgets", ciEachHeadH1), github.requests("acme/infra", ciEachHeadH3)
	mapped, mappedCost := read(issue.Key)
	if mappedCost.mapReads != 1 || mappedCost.asks != 0 {
		t.Errorf("the read with both maps stored sent %d statements that read the CI checks maps and %d that ask a whole read, want 1 for both repositories and none",
			mappedCost.mapReads, mappedCost.asks)
	}
	if mappedCost.requests != unmappedCost.requests || mappedCost.requests != 2 {
		t.Errorf("the read with both maps stored sent GitHub %d requests, want the %d of the same read with none: one page of each head's check runs",
			mappedCost.requests, unmappedCost.requests)
	}
	if pages := github.requests("acme/widgets", ciEachHeadH1) - widgets; pages != 1 {
		t.Errorf("the read asked for %d pages of #70's check runs, want 1", pages)
	}
	if pages := github.requests("acme/infra", ciEachHeadH3) - infra; pages != 1 {
		t.Errorf("the read asked for %d pages of #9's check runs, want 1", pages)
	}
	if ci := checkOf(t, mapped, "c1").CI; ci.State != model.CIStatePass || ci.Result != "ci-run:91+92" {
		t.Errorf("with the maps stored, c1 reads %+v at #70, want the pass of the result ci-run:91+92 the map's runs derive", *ci)
	}

	github.set("acme/widgets", ciEachHeadH1, append(widgetsRuns, completedRun(95, ciMapRace, "success"))...)
	if _, cost := read(issue.Key); cost.mapReads != 1 || cost.asks != 1 || cost.requests != 2 {
		t.Errorf("the read of a head whose record never got a listed run's suite sent %d statements that read the CI checks maps, %d that ask a whole read and %d GitHub requests, want 1, 1 and 2",
			cost.mapReads, cost.asks, cost.requests)
	}

	github.set("acme/infra", ciEachHeadH3, completedRun(93, "go-checks", "success"), completedRun(96, "go-checks", "success"))
	if _, cost := read(issue.Key); cost.mapReads != 1 || cost.asks != 1 || cost.requests != 2 {
		t.Errorf("the read of two heads whose records never got a listed run's suite sent %d statements that read the CI checks maps, %d that ask a whole read and %d GitHub requests, want 1, 1 and 2",
			cost.mapReads, cost.asks, cost.requests)
	}
	for _, head := range []struct {
		repo   string
		number int
		sha    string
	}{{"acme/widgets", 70, ciEachHeadH1}, {"acme/infra", 9, ciEachHeadH3}} {
		if asked := ciReadWholeSHA(t, database, head.repo, head.number); asked != head.sha {
			t.Errorf("after the read of both heads, %s#%d asks a whole read of %q, want its head %s", head.repo, head.number, asked, head.sha)
		}
	}

	for _, key := range []string{plain, headless} {
		if _, cost := read(key); cost.mapReads != 0 {
			t.Errorf("the read of %s sent %d statements that read the CI checks maps, want none", key, cost.mapReads)
		}
	}
	if runs := github.requests("acme/widgets", ciEachHeadH2); runs != 0 {
		t.Errorf("the reads asked for %d pages of the check runs of %s, whose issue holds no check CI proves, want none", runs, ciEachHeadH2)
	}
}

// ciWholeReadAsks is how many statements counter recorded since mark that ask the CI reconcile
// for a whole read: each that sets ci_read_whole_sha (delivery.RequestCIWholeReads). The read of
// the attributed heads names the column too, and asks nothing.
func ciWholeReadAsks(counter *statementCounter, since int) int {
	counter.mu.Lock()
	defer counter.mu.Unlock()
	asks := 0
	for _, statement := range counter.sent[since:] {
		if strings.Contains(statement.sql, "set ci_read_whole_sha = v.sha") {
			asks++
		}
	}
	return asks
}

// TestAResultThroughTheMapCarriesTheOutputBoundOfOneRun: a result derived through the map from
// several runs carries at most ciObservedOutputRunes of their output together, each run's output
// cut to its equal share, as a result derived from one run carries at most that of its run
// (TestCIResultCutsTheRunsOutputToTwoThousandRunes). So the observed text of a check mapped to up
// to a hundred names is no longer than one run's.
func TestAResultThroughTheMapCarriesTheOutputBoundOfOneRun(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", 3*ciObservedOutputRunes)
	runs := []*ciRun{
		{id: 71, name: ciMapUnit, status: ciRunCompleted, conclusion: "success", summary: long, htmlURL: ciRunURL(71)},
		nil,
		{id: 72, name: ciMapRace, status: ciRunCompleted, conclusion: "success", summary: long, htmlURL: ciRunURL(72)},
	}
	result := ciMappedResult(displaymodel.CheckBlock{BlockID: "c1"}, delivery.NewestHead{Repo: "acme/widgets", Number: 1, HeadSHA: ciMapCommit}, runs, model.CIStatePass)
	if result.ID != ciResultIDPrefix+"71+72" {
		t.Fatalf("the derived result's id is %q, want %q", result.ID, ciResultIDPrefix+"71+72")
	}
	parts := strings.Split(result.Observed, "\n\n")
	if len(parts) != 2 {
		t.Fatalf("the observed text holds %d runs' parts, want 2: %q", len(parts), result.Observed)
	}
	for index, part := range parts {
		if got := strings.Count(part, "é"); got != ciObservedOutputRunes/2 {
			t.Errorf("run %d's part carries %d runes of its output, want its share, %d", index, got, ciObservedOutputRunes/2)
		}
		if !strings.Contains(part, ciRunURL(int64(71+index))) {
			t.Errorf("run %d's part %q names no URL of its run", index, part)
		}
	}
}

// TestAStoredMapThatDoesNotDecodeIsAFailedReadOfEveryHeadsChecks: c1 is read at #70 of
// acme/widgets and #9 of acme/infra, where go-checks passed at each. The CI checks maps of every
// repository of a read's heads are read in one statement (cichecks.ReadHeads), so where the version
// of acme/widgets's map its head row names does not decode, that read fails: c1 is unread for
// read_failed at each head, naming the map's error, GitHub is asked for neither head's check runs,
// and the read answers.
func TestAStoredMapThatDoesNotDecodeIsAFailedReadOfEveryHeadsChecks(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubServed(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "RESMD", "acme/widgets", "A map that does not decode")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
	github.set("acme/widgets", ciEachHeadH1, completedRun(95, "go-checks", "success"))
	github.set("acme/infra", ciEachHeadH3, completedRun(96, "go-checks", "success"))
	if _, err := database.Pool.Exec(t.Context(), `
		with version as (
			insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, entries, workflows)
			values ('acme/widgets', $1, 'blob-undecodable', null, '{"CodeQL": "57789"}', '{}', '{}')
			returning id
		)
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
		select 'acme/widgets', id, $1, nextval('ci_check_map_read_seq') from version
	`, ciMapCommit); err != nil {
		t.Fatalf("store a CI checks map of acme/widgets whose apps names an App id that is no number: %v", err)
	}

	read := readResults(t, handler, issue.Key)
	check := checkOf(t, read, "c1")
	assertCI(t, check, "go-checks", model.CIStateUnread, ciCaseReadFailed, ciUnconcludedLineOf("c1", "go-checks", ciCaseReadFailed))
	if want := "CI checks map of acme/widgets"; !strings.Contains(check.CI.Detail, want) {
		t.Errorf("c1's detail %q does not name the %s", check.CI.Detail, want)
	}
	if check.CI.Commit != ciEachHeadH1 {
		t.Errorf("c1's ci names %s, want #70's head %s", check.CI.Commit, ciEachHeadH1)
	}
	subjects := ciEachHeadRead(t, handler, issue.Key)
	ciEachHeadWants(t, "the head whose map does not decode", subjects, ciEachHeadH1, "unknown", "read_failed")
	ciEachHeadWants(t, "the head of another repository", subjects, ciEachHeadH3, "unknown", "read_failed")
	for _, head := range []struct{ repo, sha string }{{"acme/widgets", ciEachHeadH1}, {"acme/infra", ciEachHeadH3}} {
		if asked := github.requests(head.repo, head.sha); asked != 0 {
			t.Errorf("GitHub was asked %d times for the check runs of %s at %s, want never: no map was read", asked, head.repo, head.sha)
		}
	}
}
