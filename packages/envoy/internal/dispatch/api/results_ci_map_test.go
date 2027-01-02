// results_ci_map_test.go holds the results read to the resolution of a check through the CI checks
// map, and to its cost: at a head of repository R, a check CI proves whose ci_check is N is decided
// by the run named N by its App where Dispatch's CI record of the head holds one (rule 1), else by
// the runs of the names the CI checks map in force for R gives N in its place, each by its own App,
// which pass only where each of them passed (rule 2), else it reads absent (rule 3). The maps are
// read in one statement for each results read that reads a head, and GitHub is asked for no CI.
// Each version of a map is a row of ci_check_maps, and the version in force for R is the one R's
// row of ci_check_map_heads names; these tests write both by SQL: the importer that writes them is
// not under test here. Each record here is written as the CI-lane intake writes it (deliverCIRuns).
package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	ciMapOldJob = "test / test"
	ciMapUnit   = "go / unit"
	ciMapRace   = "go / race"
)

const ciMapCommit = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"

var ciMapCheck = ciCheckBlock("c1", `negative_control="`+ciCheckNegativeControl+`" ci_check="`+ciMapOldJob+`"`)

func storeCIChecksMap(t *testing.T, database *store.Store, repo, commit string, appID *int64, apps map[string]int64, checks map[string][]string) {
	t.Helper()
	storeCIChecksMapWith(t, database, repo, commit, appID, apps, checks, nil)
}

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

func storeCIJobMap(t *testing.T, database *store.Store, names ...string) {
	t.Helper()
	storeCIChecksMap(t, database, "acme/widgets", ciMapCommit, nil, nil, map[string][]string{ciMapOldJob: names})
}

type ciMappedRun struct {
	id         int64
	name       string
	conclusion string
}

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
	handler, database, record, _ := resultsGitHubCI(t)
	issue := issueInRepository(t, handler, "RESME", "acme/widgets", "The exact run")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciMapCheck)
	writeHead(t, database, "acme/widgets", 7, headCommit, "open", issue.Key)
	deliverCIRuns(t, record, "acme/widgets", headCommit,
		[]map[string]any{completedRun(41, ciMapOldJob, "failure"), completedRun(42, ciMapUnit, "success"), completedRun(43, ciMapRace, "success")})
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
	handler, database, record, _ := resultsGitHubCIOf(t, map[string]bool{"acme/widgets": true, "Acme/Widgets": true})
	issue := issueInRepository(t, handler, "RESMR", "acme/widgets", "A renamed job")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciMapCheck)
	writeHead(t, database, "acme/widgets", 8, newHeadCommit, "open", issue.Key)
	deliverCIRuns(t, record, "acme/widgets", newHeadCommit, []map[string]any{completedRun(51, ciMapUnit, "success"), completedRun(52, "lint", "success")})
	spelled := issueOfProject(t, handler, "RESMR", "A renamed job at a row spelled in capitals", ciMapCheck)
	spelledHead := fmt.Sprintf("%040x", 9)
	writeHead(t, database, "Acme/Widgets", 9, spelledHead, "open", spelled)
	deliverCIRuns(t, record, "Acme/Widgets", spelledHead, []map[string]any{completedRun(53, ciMapUnit, "success")})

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

// TestARenamedJobResolvesThroughTheMapAtANewHeadInLegacyMode: rule 2 where the results read lists
// each head's check runs from GitHub and reads the facts of their suites from the listener's
// record. The check reads absent at the new head while the repository's CI checks map names no new
// name for its old one, and once the map gives the old name the new one, the new job's run decides
// it through the one result made of that run, at the head of acme/widgets and at the head whose
// pull request row spells the repository Acme/Widgets alike.
func TestARenamedJobResolvesThroughTheMapAtANewHeadInLegacyMode(t *testing.T) {
	t.Parallel()
	github := newLegacyEachHeadGitHub()
	handler, database, _ := resultsLegacyOfHeads(t, map[string]bool{"acme/widgets": true, "Acme/Widgets": true}, github)
	issue := issueInRepository(t, handler, "RESMR", "acme/widgets", "A renamed job")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciMapCheck)
	writeHead(t, database, "acme/widgets", 8, newHeadCommit, "open", issue.Key)
	github.set("acme/widgets", newHeadCommit, completedRun(51, ciMapUnit, "success"), completedRun(52, "lint", "success"))
	github.deliver(t, "acme/widgets", 8, newHeadCommit)
	spelled := issueOfProject(t, handler, "RESMR", "A renamed job at a row spelled in capitals", ciMapCheck)
	spelledHead := fmt.Sprintf("%040x", 9)
	writeHead(t, database, "Acme/Widgets", 9, spelledHead, "open", spelled)
	github.set("Acme/Widgets", spelledHead, completedRun(53, ciMapUnit, "success"))
	github.deliver(t, "Acme/Widgets", 9, spelledHead)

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
	handler, database, record, _ := resultsGitHubCI(t)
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
		deliverCIRuns(t, record, "acme/widgets", old.head, []map[string]any{completedRun(old.run, ciMapOldJob, old.conclusion)})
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

type ciMapRow struct {
	name    string
	runs    []map[string]any
	verdict string
	ciCase  string
	derived []ciMappedRun
	detail  []string
}

func readMapRows(t *testing.T, project string, rows []ciMapRow) {
	t.Helper()
	handler, database, record, _ := resultsGitHubCI(t)
	issueInRepository(t, handler, project, "acme/widgets", "A split job")
	storeCIJobMap(t, database, ciMapUnit, ciMapRace)
	for index, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := issueOfProject(t, handler, project, row.name, ciMapCheck)
			head := fmt.Sprintf("%040x", index+1)
			writeHead(t, database, "acme/widgets", 100+index, head, "open", key)
			deliverCIRuns(t, record, "acme/widgets", head, row.runs)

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

func ciMapReads(counter *statementCounter, since int) int {
	counter.mu.Lock()
	defer counter.mu.Unlock()
	reads := 0
	for _, statement := range counter.sent[since:] {
		if strings.Contains(statement.sql, "ci_check_map") {
			reads++
		}
	}
	return reads
}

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
// ci_check_maps, whether or not either holds a map: the read sends one statement more than the
// same read with the map read taken out. Dispatch's CI record of each head, which decides the
// check, is read in statements that name neither table. Once the first read learned what later
// reads keep, the read sends GitHub no request, with the maps stored as with none, though the map
// then gives the check's name two others, whose runs decide it; and no read asks GitHub for CI.
// An issue whose check is no check CI proves, and one whose check CI proves has no head, send no
// statement that reads either table. Each count is of the statements the read's request sent
// (requestStatements).
func TestTheRulesAddNoGitHubRequestAndOneStatementToTheResultsRead(t *testing.T) {
	t.Parallel()
	record := newCIRecordRig(t)
	options, github := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.ciRecord = record
	statements := &requestStatements{}
	options.tracer = statements
	handler, database, _, _ := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "RESMS", "acme/widgets", "The cost of the rules")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
	deliverCIRuns(t, record, "acme/widgets", ciEachHeadH1, []map[string]any{completedRun(91, ciMapUnit, "success"), completedRun(92, ciMapRace, "success")})
	deliverCIRuns(t, record, "acme/infra", ciEachHeadH3, []map[string]any{completedRun(93, "go-checks", "success")})
	plain := issueOfProject(t, handler, "RESMS", "No check CI proves", ciCheckBlock("k1", ciCheckOrdinary))
	writeHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", plain)
	deliverCIRuns(t, record, "acme/widgets", ciEachHeadH2, []map[string]any{completedRun(94, "go-checks", "success")})
	headless := issueOfProject(t, handler, "RESMS", "A check CI proves with no head", ciEachHeadVerification)
	readResults(t, handler, issue.Key)

	read := func(key string) (issueResults, int, int) {
		t.Helper()
		counter := &statements.statementCounter
		since, before := counter.mark(), len(github.Requests())
		answer := readResults(t, handler, key)
		return answer, ciMapReads(counter, since), len(github.Requests()) - before
	}
	unmapped, mapReads, unmappedRequests := read(issue.Key)
	if mapReads != 1 {
		t.Errorf("the read with no map stored sent %d statements that read the CI checks maps, want 1 for both repositories", mapReads)
	}
	if ci := checkOf(t, unmapped, "c1").CI; ci.Case != ciCaseAbsent {
		t.Errorf("with no map stored, c1 reads %+v at #70, want absent: no run there is named go-checks", *ci)
	}

	storeCIChecksMap(t, database, "acme/widgets", ciMapCommit, nil, nil, map[string][]string{"go-checks": {ciMapUnit, ciMapRace}})
	storeCIChecksMap(t, database, "acme/infra", ciMapCommit, new(int64(15368)), nil, nil)
	mapped, mapReads, mappedRequests := read(issue.Key)
	if mapReads != 1 {
		t.Errorf("the read with both maps stored sent %d statements that read the CI checks maps, want 1 for both repositories", mapReads)
	}
	if mappedRequests != unmappedRequests || mappedRequests != 0 {
		t.Errorf("the read with both maps stored sent GitHub %d requests and the same read with none %d, want none for both: the read takes CI from Dispatch's record alone",
			mappedRequests, unmappedRequests)
	}
	if ci := checkOf(t, mapped, "c1").CI; ci.State != model.CIStatePass || ci.Result != "ci-run:91+92" {
		t.Errorf("with the maps stored, c1 reads %+v at #70, want the pass of the result ci-run:91+92 the map's runs derive", *ci)
	}

	for _, key := range []string{plain, headless} {
		if _, mapReads, _ := read(key); mapReads != 0 {
			t.Errorf("the read of %s sent %d statements that read the CI checks maps, want none", key, mapReads)
		}
	}
	requireNoCIReadOfGitHub(t, github, "the results reads of the three issues")
}

// TestTheRulesAddNoGitHubRequestAndOneStatementToTheResultsReadInLegacyMode: where the results
// read lists each head's check runs from GitHub, a read of c1 at two heads, of two repositories,
// reads the CI checks maps of both in one statement, and lists one page of each head's check runs
// with the maps stored as with none, though the map then gives the check's name two others, whose
// runs decide it. While the listener's record holds a run of each suite GitHub lists, the read
// sends no statement that asks the CI reconcile for a whole read; once GitHub lists a run of a
// suite the record never got, it sends one, and at two such heads that one statement asks for both,
// still with no GitHub request more. An issue whose check is no check CI proves, and one whose
// check CI proves has no head, send no statement that reads the maps, and the head of the first is
// never listed. Each count is of the statements the read's request sent (requestStatements).
func TestTheRulesAddNoGitHubRequestAndOneStatementToTheResultsReadInLegacyMode(t *testing.T) {
	t.Parallel()
	github := newLegacyEachHeadGitHub()
	github.record = newListenerCIRig(t)
	options, requests := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRunsRoute(github.serve))
	options.stagedCI, options.ciRecords = true, github.record.reader
	statements := &requestStatements{}
	options.tracer = statements
	handler, database, _, _ := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "RESMS", "acme/widgets", "The cost of the rules")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
	widgetsRuns := []map[string]any{completedRun(91, ciMapUnit, "success"), completedRun(92, ciMapRace, "success")}
	github.set("acme/widgets", ciEachHeadH1, widgetsRuns...)
	github.deliver(t, "acme/widgets", 70, ciEachHeadH1)
	github.set("acme/infra", ciEachHeadH3, completedRun(93, "go-checks", "success"))
	github.deliver(t, "acme/infra", 9, ciEachHeadH3)
	plain := issueOfProject(t, handler, "RESMS", "No check CI proves", ciCheckBlock("k1", ciCheckOrdinary))
	writeHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", plain)
	github.set("acme/widgets", ciEachHeadH2, completedRun(94, "go-checks", "success"))
	headless := issueOfProject(t, handler, "RESMS", "A check CI proves with no head", ciEachHeadVerification)
	readResults(t, handler, issue.Key)

	type readCost struct{ mapReads, asks, requests, widgetsPages, infraPages int }
	read := func(key string) (issueResults, readCost) {
		t.Helper()
		sent := &statements.statementCounter
		since, before := sent.mark(), len(requests.Requests())
		widgets, infra := github.requests("acme/widgets", ciEachHeadH1), github.requests("acme/infra", ciEachHeadH3)
		answer := readResults(t, handler, key)
		return answer, readCost{
			mapReads: ciMapReads(sent, since), asks: ciWholeReadAsks(sent, since), requests: len(requests.Requests()) - before,
			widgetsPages: github.requests("acme/widgets", ciEachHeadH1) - widgets, infraPages: github.requests("acme/infra", ciEachHeadH3) - infra,
		}
	}
	unmapped, unmappedCost := read(issue.Key)
	if unmappedCost.mapReads != 1 || unmappedCost.asks != 0 {
		t.Errorf("the read with no map stored sent %d statements that read the CI checks maps and %d that ask a whole read, want 1 for both repositories and none",
			unmappedCost.mapReads, unmappedCost.asks)
	}
	if ci := checkOf(t, unmapped, "c1").CI; ci.Case != ciCaseAbsent {
		t.Errorf("with no map stored, c1 reads %+v at #70, want absent: no run there is named go-checks", *ci)
	}

	storeCIChecksMap(t, database, "acme/widgets", ciMapCommit, nil, nil, map[string][]string{"go-checks": {ciMapUnit, ciMapRace}})
	storeCIChecksMap(t, database, "acme/infra", ciMapCommit, new(int64(15368)), nil, nil)
	mapped, mappedCost := read(issue.Key)
	if mappedCost.mapReads != 1 || mappedCost.asks != 0 {
		t.Errorf("the read with both maps stored sent %d statements that read the CI checks maps and %d that ask a whole read, want 1 for both repositories and none",
			mappedCost.mapReads, mappedCost.asks)
	}
	if mappedCost.requests != unmappedCost.requests || mappedCost.requests != 2 {
		t.Errorf("the read with both maps stored sent GitHub %d requests and the same read with none %d, want 2 for both: one page of each head's check runs",
			mappedCost.requests, unmappedCost.requests)
	}
	if mappedCost.widgetsPages != 1 || mappedCost.infraPages != 1 {
		t.Errorf("the read with both maps stored asked for %d pages of #70's check runs and %d of #9's, want 1 of each", mappedCost.widgetsPages, mappedCost.infraPages)
	}
	if ci := checkOf(t, mapped, "c1").CI; ci.State != model.CIStatePass || ci.Result != "ci-run:91+92" {
		t.Errorf("with the maps stored, c1 reads %+v at #70, want the pass of the result ci-run:91+92 the map's runs derive", *ci)
	}

	github.set("acme/widgets", ciEachHeadH1, append(widgetsRuns, completedRun(95, ciMapRace, "success"))...)
	if _, cost := read(issue.Key); cost.mapReads != 1 || cost.asks != 1 || cost.requests != 2 {
		t.Errorf("the read of a head whose record never got a listed run's suite sent %d statements that read the CI checks maps, %d that ask a whole read and %d GitHub requests, want 1, 1 and 2",
			cost.mapReads, cost.asks, cost.requests)
	}
	if asked, other := ciReadWholeSHA(t, database, "acme/widgets", 70), ciReadWholeSHA(t, database, "acme/infra", 9); asked != ciEachHeadH1 || other != "" {
		t.Errorf("after the read of one head whose record lacks a suite, #70 asks a whole read of %q and #9 of %q, want #70's head %s and none", asked, other, ciEachHeadH1)
	}
	if err := delivery.ClearCIWholeRead(t.Context(), database.Pool, "acme/widgets", 70, ciEachHeadH1); err != nil {
		t.Fatalf("clear #70's whole-read request: %v", err)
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
	if pages := github.requests("acme/widgets", ciEachHeadH2); pages != 0 {
		t.Errorf("the reads asked for %d pages of the check runs of %s, whose issue holds no check CI proves, want none", pages, ciEachHeadH2)
	}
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
	check := displaymodel.CheckBlock{BlockID: "c1"}
	head := delivery.NewestHead{Repo: "acme/widgets", Number: 1, HeadSHA: ciMapCommit}
	result, url := ciMappedResult(check, head, runs, model.CIStatePass)
	if url != "" {
		t.Fatalf("the aggregate result has a single-job URL %q, want none", url)
	}
	if _, url := ciMappedResult(check, head, runs[:1], model.CIStatePass); url != ciRunURL(71) {
		t.Fatalf("the single-run mapped result's job URL is %q, want %q", url, ciRunURL(71))
	}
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
// acme/widgets and #9 of acme/infra, where Dispatch's CI record holds a pass of go-checks at each.
// The CI checks maps of every repository of a read's heads are read in one statement
// (cichecks.ReadHeads), so where the version of acme/widgets's map its head row names does not
// decode, that read fails: c1 is unread for read_failed at each head, naming the map's error,
// though the record passes it there, GitHub is asked for no CI, and the read answers.
func TestAStoredMapThatDoesNotDecodeIsAFailedReadOfEveryHeadsChecks(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
	issue := issueInRepository(t, handler, "RESMD", "acme/widgets", "A map that does not decode")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
	github.deliver(t, "acme/widgets", ciEachHeadH1, completedRun(95, "go-checks", "success"))
	github.deliver(t, "acme/infra", ciEachHeadH3, completedRun(96, "go-checks", "success"))
	storeUndecodableCIChecksMap(t, database)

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
	github.requireNoCIRead(t, "the reads of heads whose maps were not read")
}

func storeUndecodableCIChecksMap(t *testing.T, database *store.Store) {
	t.Helper()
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
}

// TestAStoredMapThatDoesNotDecodeIsAFailedReadOfEveryHeadsChecksInLegacyMode: c1 is read at #70
// of acme/widgets and #9 of acme/infra, where GitHub lists a pass of go-checks at each and the
// listener's record holds the facts of its suite. Where the version of acme/widgets's map its head
// row names does not decode, c1 is unread for read_failed at each head, naming the map's error,
// GitHub is asked for neither head's check runs, and the read answers. The one statement that read
// every repository's map failed once, so each read writes one cause line for it, naming no head.
func TestAStoredMapThatDoesNotDecodeIsAFailedReadOfEveryHeadsChecksInLegacyMode(t *testing.T) {
	t.Parallel()
	github := newLegacyEachHeadGitHub()
	logged := &logtest.Buffer{}
	options := resultsGitHubOfHeadsOptions(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
	options.logger = slog.New(slog.NewJSONHandler(logged, nil))
	handler, database, _, _ := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "RESMD", "acme/widgets", "A map that does not decode")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	writeHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
	github.set("acme/widgets", ciEachHeadH1, completedRun(95, "go-checks", "success"))
	github.deliver(t, "acme/widgets", 70, ciEachHeadH1)
	github.set("acme/infra", ciEachHeadH3, completedRun(96, "go-checks", "success"))
	github.deliver(t, "acme/infra", 9, ciEachHeadH3)
	storeUndecodableCIChecksMap(t, database)

	check := checkOf(t, readResults(t, handler, issue.Key), "c1")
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
	lines := map[string]int{}
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] != resultsCauseMessage || line["dependency"] != dependencyCIMaps {
			continue
		}
		id, _ := line["log_id"].(string)
		lines[id]++
		_, repo := line["repo"]
		_, commit := line["commit"]
		if repo || commit || !slices.Equal(causeChecks(line), []string{"c1"}) {
			t.Errorf("the failed read of the CI checks maps wrote the line %v, want one naming c1 and no head", line)
		}
	}
	if len(lines) == 0 {
		t.Fatalf("no read wrote a line naming the failed read of the CI checks maps:\n%s", logged.String())
	}
	for id, count := range lines {
		if count != 1 {
			t.Errorf("the read %q wrote %d lines naming its one failed read of the CI checks maps, want one", id, count)
		}
	}
}
