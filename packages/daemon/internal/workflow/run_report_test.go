package workflow

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func reportPayload(generation int64, details any, counts any) map[string]any {
	group := func(names ...string) map[string]any { return map[string]any{"count": len(names), "checks": names} }
	payload := map[string]any{"kind": "checks", "repo": "sjawhar/legion", "number": "42", "sha": "head1",
		"generation": generation, "snapshot": fmt.Sprintf("head1-%d", generation), "check_runs": []map[string]any{{"name": "test", "id": 102, "conclusion": "success"}},
		"passed": group("test"), "failed": group(), "cancelled": group(), "skipped": group(), "queued": group(), "running": group()}
	if details != nil {
		payload["check_run_details"] = details
	}
	if counts != nil {
		payload["run_counts"] = counts
	}
	return payload
}

func reportPair(conclusion, disposition string) []map[string]any {
	group := "failed"
	if conclusion == "success" {
		group = "passed"
	} else if conclusion == "cancelled" {
		group = "cancelled"
	}
	return []map[string]any{
		{"name": "test", "id": 101, "status": "completed", "conclusion": conclusion, "group": group, "disposition": disposition,
			"app_id": 15368, "check_suite_id": "501", "workflow": "experiment-tests", "workflow_run_id": "701", "url": "https://example.test/runs/101",
			"workflow_path": ".github/workflows/experiment-tests.yaml", "workflow_event": "pull_request"},
		{"name": "test", "id": 102, "status": "completed", "conclusion": "success", "group": "passed", "disposition": "current",
			"app_id": 15368, "check_suite_id": "502", "workflow": "grade-tests", "workflow_run_id": "702", "url": "https://example.test/runs/102",
			"workflow_path": ".github/workflows/grade-tests.yaml", "workflow_event": "pull_request"},
	}
}

func reportNoticeRig(t *testing.T) wakeRig {
	t.Helper()
	rig := newWakeRig(t)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeToken(t, claim.RoleImplementer)})
	return rig
}

var reportReplaySeq atomic.Uint64

func replayReportPayload(t *testing.T, rig wakeRig, payload map[string]any) {
	t.Helper()
	before := issuePhase(t, rig.pool)
	seq := reportReplaySeq.Add(1)
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("report-%d-%v-%v", seq, payload["generation"], payload["snapshot"])
	envelope, err := json.Marshal(map[string]any{"event_id": id, "source": "github", "source_event_id": id, "topic": "checks", "dedupe_key": id,
		"issued_at": 1, "payload_summary": "checks settled", "payload": string(raw), "trace_id": id})
	if err != nil {
		t.Fatal(err)
	}
	var given record.IntakeFailure
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		failure, err := records.NoteFailure(t.Context(), tx, record.IntakeMessage{Project: "LEGION", Consumer: "legion-go-LEGION-github",
			Subject: "notifications.github.sjawhar.legion.pr.42.checks", StreamSeq: seq,
			StoredAt: wakeAt.Add(-time.Hour), Payload: envelope, EventSource: "github", EventID: id}, 2, "the handler failed", wakeAt.Add(-time.Minute))
		if err != nil {
			return err
		}
		given, _, err = records.GiveUpIntakeMessage(t.Context(), tx, "LEGION", failure.ID, record.GiveUpBound, "the handler failed", wakeAt)
		return err
	})
	spec := intake.ConsumerSpec{Project: "LEGION", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	giveUps, err := intake.NewGiveUps(intake.Records{Pool: testpg.ForProject(rig.pool), Spec: spec, Repositories: func() []ghrepo.Repository { return spec.Repositories }}, rig.engine, admissionStub{})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := giveUps.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayApplied {
		t.Fatalf("replay = %+v, %v, want the stored settlement applied through intake and workflow", answer, err)
	}
	if starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start"); len(starts) != 0 {
		t.Fatalf("settlement generated supervise starts = %+v, want notices without starting either recipient", starts)
	}
	assertPhase(t, rig.pool, before)
	assertOutboxCount(t, rig.pool, "dispatch_status", 0)
}

func generatedReportNotices(t *testing.T, rig wakeRig, wantPerRole int) []record.RoleMessage {
	t.Helper()
	messages := roleMessagesOf(t, rig.pool, "LEGION-208")
	if len(messages) != 2*wantPerRole {
		t.Fatalf("persisted role notices = %+v, want %d per recipient", messages, wantPerRole)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		token, count := string(wakeToken(t, role)), 0
		for _, message := range messages {
			if message.Role == token {
				count++
			}
		}
		if count != wantPerRole {
			t.Fatalf("persisted notices for %s = %d, want %d: %+v", role, count, wantPerRole, messages)
		}
	}
	return messages
}

func latestGeneratedReportNotices(t *testing.T, rig wakeRig, wantPerRole int) []record.RoleMessage {
	t.Helper()
	messages := generatedReportNotices(t, rig, wantPerRole)
	latest := messages[len(messages)-2:]
	architect, implementer := string(wakeToken(t, claim.RoleArchitect)), string(wakeToken(t, claim.RoleImplementer))
	if latest[0].Role == latest[1].Role ||
		(latest[0].Role != architect && latest[0].Role != implementer) ||
		(latest[1].Role != architect && latest[1].Role != implementer) {
		t.Fatalf("latest persisted role notices = %+v, want one each for architect and implementer", latest)
	}
	return latest
}

func assertUnknownReport(t *testing.T, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "unknown") || strings.Contains(lower, "run counts:") {
		t.Fatalf("notice = %q, want an unknown complete result that states no run counts", text)
	}
}

func assertUnknownNotice(t *testing.T, text string) {
	t.Helper()
	assertUnknownReport(t, text)
	if listed := strings.Index(text, `"test"`); listed >= 0 && strings.Index(text, "unknown") > listed {
		t.Fatalf("notice = %q, want it to call the result unknown before it lists a check, since an inbox shows its start alone", text)
	}
}

func unknownReportControl(t *testing.T, details any, counts any) {
	t.Helper()
	rig := reportNoticeRig(t)
	replayReportPayload(t, rig, reportPayload(1, details, counts))
	pr := probePullRequest(t, rig.pool)
	if pr.Report == nil || !pr.Report.Unknown || len(pr.Report.Details) != 0 || pr.Report.Head != "head1" || pr.Report.Generation != 1 ||
		len(pr.SettledHeads) != 1 || !pr.SettledHeads[0].Report.Equal(pr.Report) {
		t.Fatalf("persisted record = %+v, want unknown at the accepted version in the row and head memory", pr)
	}
	for _, message := range generatedReportNotices(t, rig, 1) {
		assertUnknownNotice(t, message.Body)
	}
}

func TestSettlementAbsentRunEvidenceRemainsUnknownAcrossReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, nil, map[string]any{"passed": 20})
}

func TestSettlementEmptyRunEvidenceRemainsUnknownAcrossReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, []any{}, map[string]any{"passed": 20})
}

func TestSettlementNullRunEvidenceRemainsUnknownAcrossReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, json.RawMessage("null"), map[string]any{"passed": 20})
}

func TestSettlementUnreadableRunEvidenceRemainsUnknownAcrossReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, "all green", map[string]any{"passed": 20})
}

func TestSettlementUnreadableDetailsAndCountsRemainUnknownAcrossReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, []any{map[string]any{"id": 101}}, "all green")
}

var detailedNoticeRun = regexp.MustCompile(`"([^"]+)" ([a-z_]+) \(([^)]*)\)`)

func assertDetailedReport(t *testing.T, text, conclusion, disposition string) {
	t.Helper()
	entries := detailedNoticeRun.FindAllStringSubmatch(text, -1)
	found := map[int]string{}
	for _, entry := range entries {
		for _, id := range []int{101, 102} {
			if strings.Contains(entry[3], "run "+strconv.Itoa(id)+",") {
				found[id] = entry[0]
			}
		}
	}
	first := found[101]
	if first == "" || !strings.Contains(first, "experiment-tests") || !strings.Contains(first, "workflow run 701") ||
		!strings.Contains(found[102], "grade-tests") || !strings.Contains(found[102], "workflow run 702") {
		t.Fatalf("notice = %q, want both run ids and workflow identities, with no name-only reduction", text)
	}
	if disposition == "unresolved" {
		if !strings.Contains(first, "unresolved") || !strings.Contains(first, conclusion) {
			t.Fatalf("run 101 = %q, want its unresolved membership and actual conclusion", first)
		}
		counted := regexp.MustCompile(`[0-9]+ (passed|failed|cancelled)`).FindStringIndex(text)
		if said := strings.Index(text, "incomplete"); said < 0 || counted == nil || said > counted[0] || said > strings.Index(text, first) {
			t.Fatalf("notice = %q, want it to call the result incomplete before any run or count", text)
		}
	} else if !strings.Contains(first, "\"test\" "+conclusion) {
		t.Fatalf("run 101 = %q, want its actual conclusion %s rather than the successful run's", first, conclusion)
	}
	if !strings.Contains(found[102], `"test" success`) {
		t.Fatalf("run 102 = %q, want its successful outcome separate from run 101", found[102])
	}
	if strings.Index(text, first) > strings.Index(text, found[102]) {
		t.Fatalf("notice = %q, want failed/cancelled/unresolved before success", text)
	}
}

func mixedReportControl(t *testing.T, conclusion, disposition string) {
	t.Helper()
	rig := reportNoticeRig(t)
	replayReportPayload(t, rig, reportPayload(1, reportPair(conclusion, disposition), map[string]any{"passed": "unreadable", "failed": 0}))
	pr := probePullRequest(t, rig.pool)
	if pr.Report == nil || pr.Report.Unknown || len(pr.Report.Details) != 2 || len(pr.Failing) != 0 || len(pr.Cancelled) != 0 {
		t.Fatalf("persisted record = %+v, want the two run details without altering policy", pr)
	}
	for _, message := range generatedReportNotices(t, rig, 1) {
		assertDetailedReport(t, message.Body, conclusion, disposition)
		if disposition == "current" && conclusion == "failure" && (!strings.Contains(message.Body, "1 passed") || !strings.Contains(message.Body, "1 failed")) {
			t.Fatalf("notice = %q, want counts derived as one failure and one success despite unreadable counters", message.Body)
		}
	}
}

func TestSettlementContradictoryRunsSurviveUnreadableCountsReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	mixedReportControl(t, "failure", "current")
}

func TestSettlementIdentifiesAFailureAnEarlierCheckNoticeReported(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	rig.apply("failed check", intake.DispatchCheckState{Key: "LEGION-208", Repo: "sjawhar/legion", Head: "head1",
		PullRequests: []int{42}, Checks: []string{"k1"}, Check: "k1", State: "no", Reason: "fail", CICase: "failure",
		FailedCIRunIDs: []int64{101}, Mark: record.EventMark{Seq: 1001, At: wakeAt}})
	implementer := string(wakeToken(t, claim.RoleImplementer))
	early := roleMessagesOf(t, rig.pool, "LEGION-208")
	if len(early) != 1 || early[0].Role != implementer || strings.Contains(early[0].Body, "101") {
		t.Fatalf("persisted early failure notices = %+v, want one to the implementer that names no run", early)
	}
	replayReportPayload(t, rig, reportPayload(1, reportPair("failure", "current"), nil))
	messages := roleMessagesOf(t, rig.pool, "LEGION-208")
	if len(messages) != 3 || messages[1].Role == messages[2].Role {
		t.Fatalf("persisted role notices = %+v, want the early failure and one settlement notice each", messages)
	}
	for _, message := range messages[1:] {
		assertDetailedReport(t, message.Body, "failure", "current")
		if !strings.Contains(message.Body, "1 passed") || !strings.Contains(message.Body, "1 failed") || strings.Contains(message.Body, "not listed") || strings.Contains(message.Body, "omitted") {
			t.Fatalf("persisted settlement notice = %q, want both runs listed and counted, and none left out", message.Body)
		}
	}
	pr := probePullRequest(t, rig.pool)
	if pr.Report == nil || len(pr.Report.Details) != 2 {
		t.Fatalf("stored report = %+v, want both runs retained independently of recipient delivery", pr.Report)
	}
}

func TestAToldFailureThatWasReplacedIsNotCalledOmitted(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	rig.apply("failed check", intake.DispatchCheckState{Key: "LEGION-208", Repo: "sjawhar/legion", Head: "head1",
		PullRequests: []int{42}, Checks: []string{"k1"}, Check: "k1", State: "no", Reason: "fail", CICase: "failure",
		FailedCIRunIDs: []int64{301}, Mark: record.EventMark{Seq: 1001, At: wakeAt}})
	payload := reportPayload(1, reportPair("success", "current"), nil)
	payload["check_runs"], payload["superseded_run_ids"] = []map[string]any{{"name": "test", "id": 301, "conclusion": "failure"}}, []int64{301}
	payload["passed"], payload["failed"] = map[string]any{"count": 0, "checks": []string{}}, map[string]any{"count": 1, "checks": []string{"test"}}
	replayReportPayload(t, rig, payload)
	messages := roleMessagesOf(t, rig.pool, "LEGION-208")
	if len(messages) != 3 || messages[1].Body != messages[2].Body {
		t.Fatalf("persisted role notices = %+v, want the early failure, then one text for both roles: no current failure was told before", messages)
	}
	unread := reportPayload(2, nil, nil)
	unread["check_runs"], unread["passed"], unread["failed"] = payload["check_runs"], payload["passed"], payload["failed"]
	replayReportPayload(t, rig, unread)
	if messages = roleMessagesOf(t, rig.pool, "LEGION-208"); len(messages) != 5 || messages[3].Body != messages[4].Body || strings.Contains(messages[4].Body, "omitted") {
		t.Fatalf("persisted role notices = %+v, want one text for both roles after an event without run details too: the failure told before was replaced", messages[3:])
	}
}

func TestSettlementCancelledRunSurvivesReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	mixedReportControl(t, "cancelled", "current")
}

func TestSettlementUnresolvedRunSurvivesReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	mixedReportControl(t, "failure", "unresolved")
}

func TestSettlementNewerLegacyReportClearsDetailsAcrossReplayAndGeneratedNotices(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	replayReportPayload(t, rig, reportPayload(1, reportPair("failure", "current"), nil))
	for _, message := range generatedReportNotices(t, rig, 1) {
		assertDetailedReport(t, message.Body, "failure", "current")
	}
	replayReportPayload(t, rig, reportPayload(2, nil, map[string]any{"passed": 20}))
	pr := probePullRequest(t, rig.pool)
	if pr.Report == nil || !pr.Report.Unknown || pr.Report.Generation != 2 || len(pr.Report.Details) != 0 {
		t.Fatalf("report after newer legacy-only observation = %+v, want unknown at generation 2", pr.Report)
	}
	for _, message := range latestGeneratedReportNotices(t, rig, 2) {
		assertUnknownNotice(t, message.Body)
		if strings.Contains(message.Body, "run 101") {
			t.Fatalf("newer unknown report retains obsolete failure: %s", message.Body)
		}
	}
	alone := reportPair("success", "current")[1:]
	sparse := func(generation int64) map[string]any { return reportPayload(generation, alone, nil) }
	replayReportPayload(t, rig, sparse(3))
	for _, message := range latestGeneratedReportNotices(t, rig, 3) {
		if !strings.Contains(message.Body, "run 101") || !strings.Contains(message.Body, "1 unresolved") || strings.Contains(message.Body, "1 failed") {
			t.Fatalf("after the unknown report the notice is %q, want run 101 unresolved again and never a current failure", message.Body)
		}
	}
	if pr = probePullRequest(t, rig.pool); pr.CurrentReport() == nil || !pr.Report.Incomplete() {
		t.Fatalf("the stored report after the unknown one is %+v, want it incomplete", pr.Report)
	}
	retired := sparse(4)
	retired["superseded_run_ids"] = []int64{101}
	replayReportPayload(t, rig, retired)
	for _, message := range latestGeneratedReportNotices(t, rig, 4) {
		if strings.Contains(message.Body, "run 101") || !strings.Contains(message.Body, "1 passed") || !strings.Contains(message.Body, "0 unresolved") {
			t.Fatalf("once run 101 is named as superseded the notice is %q, want run 102 alone", message.Body)
		}
	}
	if pr = probePullRequest(t, rig.pool); pr.CurrentReport() == nil || pr.Report.Incomplete() {
		t.Fatalf("the stored report once run 101 is superseded is %+v, want it complete", pr.Report)
	}
}

func TestASettlementThatLeavesOutHeldRunsReportsThemBesideItsOwn(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	build := map[string]any{"name": "build", "id": 100, "status": "completed", "conclusion": "failure", "group": "failed", "disposition": "current",
		"app_id": 57789, "check_suite_id": "503"}
	whole := reportPayload(9, append(reportPair("success", "current"), build), nil)
	whole["check_runs"] = []map[string]any{{"name": "build", "id": 100, "conclusion": "failure"}, {"name": "test", "id": 102, "conclusion": "success"}}
	whole["failed"] = map[string]any{"count": 1, "checks": []string{"build"}}
	replayReportPayload(t, rig, whole)
	generatedReportNotices(t, rig, 1)

	partial := func(generation, id int64, attempt int, conclusion string, superseded ...int64) map[string]any {
		runs := reportPair(conclusion, "current")
		runs[0]["id"], runs[0]["run_attempt"] = id, attempt
		runs[1]["id"], runs[1]["run_attempt"] = 206, 2
		payload := reportPayload(generation, runs, nil)
		payload["superseded_run_ids"] = superseded
		payload["check_runs"] = []map[string]any{{"name": "test", "id": max(id, 206), "conclusion": "success"}}
		return payload
	}
	replayReportPayload(t, rig, partial(1, 205, 2, "failure", 101, 102))
	for _, message := range latestGeneratedReportNotices(t, rig, 2) {
		said := strings.Index(message.Body, "incomplete")
		if said < 0 || said > strings.Index(message.Body, `"test" failure (run 205,`) || !strings.Contains(message.Body, `"build" unresolved (run 100, observed failure`) ||
			!strings.Contains(message.Body, "1 passed, 1 failed") || !strings.Contains(message.Body, "1 unresolved") || strings.Contains(message.Body, "unknown") {
			t.Fatalf("notice = %q, want an incomplete result that names run 205's failure and the held failure of build", message.Body)
		}
	}
	replayReportPayload(t, rig, partial(2, 205, 2, "failure", 101, 102))
	generatedReportNotices(t, rig, 2)
	replayReportPayload(t, rig, partial(3, 305, 3, "success", 101, 102, 205))
	for _, message := range latestGeneratedReportNotices(t, rig, 3) {
		if !strings.Contains(message.Body, `"test" success (run 305,`) || strings.Contains(message.Body, "run 205") ||
			!strings.Contains(message.Body, `"build" unresolved (run 100, observed failure`) {
			t.Fatalf("notice = %q, want run 305 in place of 205 and build still held", message.Body)
		}
	}
}

func TestAFailureKnownByNameAloneQualifiesTheNotice(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	legacy := reportPayload(1, nil, nil)
	legacy["failed"] = map[string]any{"count": 1, "checks": []string{"deploy"}}
	replayReportPayload(t, rig, legacy)
	generatedReportNotices(t, rig, 1)
	detailed := reportPayload(2, reportPair("success", "current"), nil)
	replayReportPayload(t, rig, detailed)
	for _, message := range latestGeneratedReportNotices(t, rig, 2) {
		said, named, counted := strings.Index(message.Body, "incomplete"), strings.Index(message.Body, `"deploy" failed`), strings.Index(message.Body, "2 passed")
		if said < 0 || named < said || counted < named {
			t.Fatalf("notice = %q, want the incomplete result and deploy's failure before any count", message.Body)
		}
	}
	detailed["generation"], detailed["snapshot"] = 3, "head1-3"
	replayReportPayload(t, rig, detailed)
	generatedReportNotices(t, rig, 2)
	if pr := probePullRequest(t, rig.pool); len(pr.Report.NamedOnly) != 1 || pr.Report.NamedOnly[0].Name != "deploy" || pr.Report.Generation != 3 {
		t.Fatalf("stored report = %+v, want deploy's failure kept by name at generation 3", pr.Report)
	}
}

func TestSettlementDetailOnlyChangeGeneratesNotices(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	replayReportPayload(t, rig, reportPayload(1, reportPair("success", "current"), nil))
	generatedReportNotices(t, rig, 1)
	payload := reportPayload(2, reportPair("failure", "current"), nil)
	payload["check_runs"] = []map[string]any{{"name": "test", "id": 102, "conclusion": "success"}, {"name": "skipped-job", "id": 103, "conclusion": "skipped"}}
	payload["skipped"] = map[string]any{"count": 1, "checks": []string{"skipped-job"}}
	replayReportPayload(t, rig, payload)
	for _, message := range latestGeneratedReportNotices(t, rig, 2) {
		assertDetailedReport(t, message.Body, "failure", "current")
	}
}

func TestRunReportBoundKeepsBadOutcomesAndCountsOmittedRuns(t *testing.T) {
	t.Parallel()
	details := []record.CheckRunDetail{
		{Name: "zz-failed", ID: 101, Status: "completed", Conclusion: "failure", Group: "failed", Disposition: "current", Workflow: "experiment-tests", WorkflowRunID: "701"},
		{Name: "zz-cancelled", ID: 102, Status: "completed", Conclusion: "cancelled", Group: "cancelled", Disposition: "current", Workflow: "grade-tests", WorkflowRunID: "702"},
		{Name: "zz-unresolved", ID: 103, Status: "completed", Conclusion: "success", Group: "passed", Disposition: "unresolved", AppID: 15368, CheckSuiteID: "503"},
	}
	for i := range 150 {
		details = append(details, record.CheckRunDetail{Name: fmt.Sprintf("a-%03d-%s", i, strings.Repeat("x", 80)), ID: int64(200 + i),
			Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current"})
	}
	pr := record.PullRequest{CheckedHead: "head", HeadSHA: "head", Generation: 1, Snapshot: "head-1",
		Report: &record.CheckRunReport{Head: "head", Generation: 1, Snapshot: "head-1", Details: details}}
	checks, _ := ciListed(pr, false)
	if len(checks) > wakeChecksBytes || !strings.Contains(checks, "run 101") || !strings.Contains(checks, "run 102") || !strings.Contains(checks, "run 103") {
		t.Fatalf("bounded check list has %d bytes: %s; want all failed, cancelled and unresolved identities first inside %d", len(checks), checks, wakeChecksBytes)
	}
	listedPasses := strings.Count(checks, "\" success (")
	omitted := 150 - listedPasses
	if omitted <= 0 || !strings.Contains(checks, fmt.Sprintf("%d passed", omitted)) {
		t.Fatalf("bounded check list = %q, want %d omitted successful runs counted by outcome", checks, omitted)
	}
	t.Run("every run is unresolved", func(t *testing.T) {
		unresolved := slices.Clone(details)
		for i := range unresolved {
			unresolved[i].Disposition = record.DispositionUnresolved
		}
		report := &record.CheckRunReport{Head: "head", Generation: 1, Snapshot: "head-1", Details: unresolved}
		checks, _ := ciListed(record.PullRequest{CheckedHead: "head", HeadSHA: "head", Generation: 1, Snapshot: "head-1", Report: report}, false)
		failed, cancelled, passed := strings.Index(checks, "(run 101, observed failure"), strings.Index(checks, "(run 102, observed cancelled"), strings.Index(checks, "observed success")
		if len(checks) > wakeChecksBytes || !strings.Contains(checks, "not listed") || failed < 0 || cancelled < failed || passed < cancelled {
			t.Fatalf("bounded list of unresolved runs = %q, want failed run 101 and cancelled run 102 before any that passed", checks)
		}
	})
	t.Run("commit statuses share the listing budget", func(t *testing.T) {
		for i := range 100 {
			pr.Statuses = append(pr.Statuses, record.CommitStatus{
				Context: fmt.Sprintf("status-%03d-%s", i, strings.Repeat("x", 80)),
				State:   record.CommitStatusFailure, Head: pr.CheckedHead,
			})
		}
		checks, statuses := ciListed(pr, true)
		if len(checks)+len(statuses)+len(reportSkippedClause(pr.Report)) > wakeChecksBytes {
			t.Fatalf("combined run and status listing has %d bytes, limit %d", len(checks)+len(statuses), wakeChecksBytes)
		}
	})
	t.Run("no run entry fits beside commit statuses", func(t *testing.T) {
		report := &record.CheckRunReport{Head: "head", Generation: 1, Snapshot: "head-1"}
		for i, run := range []record.CheckRunDetail{
			{Status: "completed", Conclusion: "failure", Group: "failed", Disposition: "current"},
			{Status: "completed", Conclusion: "cancelled", Group: "cancelled", Disposition: "current"},
			{Status: "completed", Conclusion: "success", Group: "passed", Disposition: "unresolved"},
			{Status: "in_progress", Group: "running", Disposition: "current"},
			{Status: "queued", Group: "queued", Disposition: "current"},
			{Status: "completed", Conclusion: "neutral", Group: "skipped", Disposition: "current"},
			{Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current"},
		} {
			run.ID, run.Name = int64(i+1), strings.Repeat("x", 9000)
			report.Details = append(report.Details, run)
		}
		pr := record.PullRequest{HeadSHA: "head", CheckedHead: "head", Generation: 1, Snapshot: "head-1", Report: report}
		for i := range 33 {
			width := 238
			if i == 31 {
				width = 71
			} else if i == 32 {
				width = 9000
			}
			pr.Statuses = append(pr.Statuses, record.CommitStatus{Context: fmt.Sprintf("%02d%s", i, strings.Repeat("x", width-2)),
				State: record.CommitStatusFailure, Head: "head"})
		}
		checks, statuses := ciListed(pr, false)
		if size := len(checks) + len(statuses) + len(reportSkippedClause(report)); size > wakeChecksBytes {
			t.Fatalf("listing without a fitting run uses %d bytes, limit %d", size, wakeChecksBytes)
		}
		for _, outcome := range []string{"failed", "cancelled", "unresolved", "running", "queued", "skipped", "passed"} {
			if !strings.Contains(checks, "1 "+outcome) {
				t.Fatalf("oversized run's %s outcome vanished from %q", outcome, checks)
			}
		}
	})
}

func TestAFailureWithNoConclusionWordIsShownFailed(t *testing.T) {
	t.Parallel()
	for _, disposition := range []record.CheckRunDisposition{record.DispositionCurrent, record.DispositionUnresolved} {
		entry := reportEntry(record.CheckRunDetail{Name: "build", ID: 101, Status: "completed", Group: record.GroupFailed, Disposition: disposition})
		if !strings.Contains(entry, "failed") || strings.Contains(entry, "completed") {
			t.Fatalf("a %s failure without GitHub's word reads %q, want it called failed", disposition, entry)
		}
	}
}

func TestAFailureThatOnlyTheRunsByAppNamedIsStillReported(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	legacy := reportPayload(1, nil, nil)
	legacy["check_runs_by_app"] = []map[string]any{{"name": "test", "id": 102, "conclusion": "success", "app_id": 15368},
		{"name": "test", "id": 101, "conclusion": "failure", "app_id": 57789}, {"name": "lint", "id": 103, "app_id": 57789}}
	replayReportPayload(t, rig, legacy)
	for _, message := range generatedReportNotices(t, rig, 1) {
		assertUnknownNotice(t, message.Body)
	}
	replayReportPayload(t, rig, reportPayload(2, reportPair("success", "current")[1:], nil))
	for _, message := range latestGeneratedReportNotices(t, rig, 2) {
		if !strings.Contains(message.Body, `"test" unresolved (run 101, observed failure, App 57789)`) || !strings.Contains(message.Body, "1 passed, 0 failed") ||
			!strings.Contains(message.Body, "incomplete") || strings.Contains(message.Body, "run 103") {
			t.Fatalf("notice = %q, want the failure that only check_runs_by_app named kept beside run 102, and no run without a result", message.Body)
		}
	}
	t.Run("in a settlement whose details leave it out", func(t *testing.T) {
		rig := reportNoticeRig(t)
		settlement := reportPayload(1, reportPair("success", "current")[1:], nil)
		settlement["check_runs_by_app"] = legacy["check_runs_by_app"]
		replayReportPayload(t, rig, settlement)
		for _, message := range generatedReportNotices(t, rig, 1) {
			if !strings.Contains(message.Body, `"test" unresolved (run 101, observed failure, App 57789)`) || !strings.Contains(message.Body, "1 passed, 0 failed") ||
				!strings.Contains(message.Body, "incomplete") || strings.Contains(message.Body, "run 103") {
				t.Fatalf("notice = %q, want failed run 101 listed as unresolved beside run 102", message.Body)
			}
		}
		settlement["generation"], settlement["snapshot"], settlement["superseded_run_ids"] = 2, "head1-2", []int64{101}
		replayReportPayload(t, rig, settlement)
		for _, message := range latestGeneratedReportNotices(t, rig, 2) {
			if strings.Contains(message.Body, "run 101") || strings.Contains(message.Body, "incomplete") {
				t.Fatalf("notice = %q, want run 101 gone once the settlement names it as replaced", message.Body)
			}
		}
	})
}

func TestAReplacedRunIsLeftOutOfANoticeWithoutRunDetails(t *testing.T) {
	t.Parallel()
	group := func(names ...string) map[string]any { return map[string]any{"count": len(names), "checks": names} }
	detail := func(name string, id int64, conclusion, outcome string) map[string]any {
		return map[string]any{"name": name, "id": id, "status": "completed", "conclusion": conclusion, "group": outcome, "disposition": "current", "app_id": 15368, "check_suite_id": "501"}
	}
	named := func(name string, id int64, conclusion string) map[string]any {
		return map[string]any{"name": name, "id": id, "conclusion": conclusion, "app_id": 15368}
	}
	lint := named("lint", 201, "success")
	for _, tc := range []struct {
		name    string
		event   map[string]any
		listed  []string
		leftOut []string
	}{
		{"the replaced run was cancelled", map[string]any{"check_runs": []map[string]any{named("build", 101, "cancelled"), lint}, "passed": group("lint"), "cancelled": group("build")},
			[]string{`"lint" success`}, []string{`"build"`, "run 101"}},
		{"the event leaves the check out", map[string]any{"check_runs": []map[string]any{lint}, "passed": group("lint")},
			[]string{`"lint" success`}, []string{`"build"`, "run 101"}},
		{"the event leaves the check out and has an empty list of details", map[string]any{"check_runs": []map[string]any{lint}, "passed": group("lint"), "check_run_details": []any{}},
			[]string{`"lint" success`}, []string{`"build"`, "run 101"}},
		{"the event still lists the replaced run as failed", map[string]any{"check_runs": []map[string]any{named("build", 101, "failure"), lint}, "passed": group("lint"), "failed": group("build")},
			[]string{`"lint" success`}, []string{`"build"`, "run 101"}},
		{"the event lists a newer failure of the check", map[string]any{"check_runs": []map[string]any{named("build", 301, "failure"), lint}, "passed": group("lint"), "failed": group("build")},
			[]string{`"build" failure (run 301`, `"lint" success`}, []string{"run 101"}},
		{"the listener lost its record and began a new one", map[string]any{"check_runs": []map[string]any{named("deploy", 401, "success")}, "passed": group("deploy")},
			[]string{`"deploy" success`, `"lint" success`}, []string{`"build"`, "run 101"}},
		{"the replaced failure stands under a skipped run", map[string]any{"check_runs": []map[string]any{named("build", 301, "skipped"), lint}, "passed": group("lint"), "skipped": group("build"),
			"concluded_runs": []map[string]any{{"name": "build", "id": 101, "conclusion": "failure", "group": "failed"}}},
			[]string{`"build" skipped`, `"lint" success`}, []string{"run 101", `"build" fail`}},
		{"the event names a failure of the check with no run id", map[string]any{"check_runs": []map[string]any{lint}, "passed": group("lint"), "failed": group("build")},
			[]string{`"build" failed`, `"lint" success`}, []string{"run 101"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := reportNoticeRig(t)
			conclusion, outcome := "failure", "failed"
			if tc.event["cancelled"] != nil {
				conclusion, outcome = "cancelled", "cancelled"
			}
			first := reportPayload(1, []map[string]any{detail("build", 101, conclusion, outcome), detail("lint", 100, "success", "passed")}, nil)
			first["check_runs"] = []map[string]any{named("build", 101, conclusion), named("lint", 100, "success")}
			first["passed"], first[outcome] = group("lint"), group("build")
			replayReportPayload(t, rig, first)
			rerun := reportPayload(2, []map[string]any{detail("lint", 201, "success", "passed")}, nil)
			rerun["superseded_run_ids"] = []int64{100, 101}
			rerun["check_runs"], rerun["passed"], rerun[outcome] = []map[string]any{named("build", 101, conclusion), lint}, group("lint"), group("build")
			replayReportPayload(t, rig, rerun)
			event := reportPayload(3, nil, nil)
			event["passed"] = group()
			maps.Copy(event, tc.event)
			replayReportPayload(t, rig, event)

			pr := probePullRequest(t, rig.pool)
			texts := []string{headChecks(pr)}
			for _, message := range latestGeneratedReportNotices(t, rig, 3) {
				if unknown, first := strings.Index(message.Body, "unknown"), strings.Index(message.Body, `"`); unknown < 0 || first >= 0 && first < unknown {
					t.Errorf("notice = %q, want it to call the result unknown before it lists a check", message.Body)
				}
				texts = append(texts, message.Body)
			}
			for _, text := range texts {
				assertUnknownReport(t, text)
				for _, want := range tc.listed {
					if text == texts[0] {
						want, _, _ = strings.Cut(want, " (run")
					}
					if !strings.Contains(text, want) {
						t.Errorf("the text is %q, want %s listed", text, want)
					}
				}
				for _, gone := range tc.leftOut {
					if strings.Contains(text, gone) {
						t.Errorf("the text is %q, want no %s: run 101 was replaced", text, gone)
					}
				}
			}
			if !slices.ContainsFunc(pr.CheckRuns, func(run record.AttemptRun) bool { return run.Name == "build" }) {
				t.Errorf("the stored check runs are %+v, want the name-level results as the settlements gave them", pr.CheckRuns)
			}
		})
	}
}

func TestAReplacedRunHidesNoKnownFailureOfItsName(t *testing.T) {
	t.Parallel()
	group := func(names ...string) map[string]any { return map[string]any{"count": len(names), "checks": names} }
	detail := func(conclusion, outcome string) []map[string]any {
		return []map[string]any{{"name": "test", "id": 102, "status": "completed", "conclusion": conclusion, "group": outcome, "disposition": "current", "app_id": 15368, "check_suite_id": "501"}}
	}
	run := func(id int64, conclusion string) []map[string]any {
		return []map[string]any{{"name": "test", "id": id, "conclusion": conclusion, "app_id": 15368}}
	}
	unended := []map[string]any{{"name": "test", "id": 110, "app_id": 15368}}
	for _, tc := range []struct {
		name    string
		details []map[string]any
		first   map[string]any
		event   map[string]any
		listed  string
	}{
		{"both runs failed", detail("failure", "failed"), map[string]any{"check_runs": run(110, "failure"), "failed": group("test")}, nil, `"test" failure (run 102`},
		{"the replaced run has no end", detail("failure", "failed"), map[string]any{"check_runs": unended, "failed": group("test")}, nil, `"test" failure (run 102`},
		{"the replaced run was cancelled", detail("failure", "failed"), map[string]any{"check_runs": run(110, "cancelled"), "cancelled": group("test")}, nil, `"test" failure (run 102`},
		{"a cancelled run stands beside the failed one", append(detail("failure", "failed"), map[string]any{"name": "test", "id": 103, "status": "completed", "conclusion": "cancelled",
			"group": "cancelled", "disposition": "current", "app_id": 15368, "check_suite_id": "502"}), map[string]any{"check_runs": run(110, "cancelled"), "cancelled": group("test")}, nil, `"test" failure (run 102`},
		{"the standing run was cancelled", detail("cancelled", "cancelled"), map[string]any{"check_runs": run(110, "failure"), "failed": group("test")}, nil, `"test" cancelled (run 102`},
		{"the replaced run stands under a skipped one", detail("failure", "failed"), map[string]any{"check_runs": run(301, "skipped"), "skipped": group("test"),
			"concluded_runs": []map[string]any{{"name": "test", "id": 110, "conclusion": "failure", "group": "failed"}}}, nil, `"test" failure (run 102`},
		{"a new failure comes with the replaced run's number alone", detail("success", "passed"), map[string]any{"check_runs": unended, "passed": group("test")},
			map[string]any{"passed": group(), "failed": group("test")}, `"test" failed (no App named)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := reportNoticeRig(t)
			first, event := reportPayload(1, tc.details, nil), reportPayload(2, nil, nil)
			first["passed"], event["passed"] = group(), group()
			maps.Copy(first, tc.first)
			first["superseded_run_ids"] = []int64{110}
			maps.Copy(event, tc.first)
			maps.Copy(event, tc.event)
			replayReportPayload(t, rig, first)
			replayReportPayload(t, rig, event)
			stuck, _, _ := strings.Cut(tc.listed, " (")
			if text := headChecks(probePullRequest(t, rig.pool)); !strings.Contains(text, stuck) || !strings.Contains(text, "unknown") {
				t.Errorf("the review-stuck notice says %q, want %s under an unknown result", text, stuck)
			}
			for _, message := range latestGeneratedReportNotices(t, rig, 2) {
				assertUnknownNotice(t, message.Body)
				if !strings.Contains(message.Body, tc.listed) || strings.Contains(message.Body, "run 110") {
					t.Errorf("notice = %q, want %s and never the replaced run 110", message.Body, tc.listed)
				}
			}
		})
	}
}

func TestTheResultUnderAReplacedSkippedRunStaysListed(t *testing.T) {
	t.Parallel()
	for conclusion, listed := range map[string]string{"failure": `"test" failure (run 101`, "success": `"test" success (`} {
		t.Run(conclusion, func(t *testing.T) {
			t.Parallel()
			rig := reportNoticeRig(t)
			details := reportPair(conclusion, "current")[:1]
			event := func(generation int64, details any) map[string]any {
				payload := reportPayload(generation, details, nil)
				payload["check_runs"] = []map[string]any{{"name": "test", "id": 301, "conclusion": "skipped", "app_id": 15368}}
				payload["concluded_runs"] = []map[string]any{{"name": "test", "id": 101, "conclusion": conclusion, "group": reportPair(conclusion, "current")[0]["group"]}}
				payload["passed"], payload["skipped"] = map[string]any{"count": 0, "checks": []string{}}, map[string]any{"count": 1, "checks": []string{"test"}}
				return payload
			}
			first := event(1, details)
			first["superseded_run_ids"] = []int64{301}
			replayReportPayload(t, rig, first)
			replayReportPayload(t, rig, event(2, nil))
			stuck, _, _ := strings.Cut(listed, " (")
			if text := headChecks(probePullRequest(t, rig.pool)); !strings.Contains(text, stuck) || strings.Contains(text, "skipped") || !strings.Contains(text, "unknown") {
				t.Errorf("the review-stuck notice says %q, want %s and nothing of the replaced skipped run", text, stuck)
			}
			for _, message := range latestGeneratedReportNotices(t, rig, 2) {
				assertUnknownNotice(t, message.Body)
				if !strings.Contains(message.Body, listed) || strings.Contains(message.Body, "skipped") || strings.Contains(message.Body, "run 301") {
					t.Errorf("notice = %q, want %s and nothing of the replaced skipped run 301", message.Body, listed)
				}
			}
		})
	}
}

func TestAnUnknownReportWhoseOnlyRunWasReplacedStaysUnknown(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{HeadSHA: "head1", CheckedHead: "head1", Generation: 2, Snapshot: "head1-2", Failing: []string{"build"},
		CheckRuns: []record.AttemptRun{{Name: "build", ID: 101, Head: "head1", Conclusion: record.RunFailed, GitHubConclusion: "failure"}},
		Report:    &record.CheckRunReport{Head: "head1", Generation: 2, Snapshot: "head1-2", Unknown: true, Superseded: []int64{101}}}
	checks, _ := ciListed(withoutReplacedRuns(pr), false)
	stuck := stuckMergeStateReason(pr, classify.MergeWaitsTold)
	if strings.Contains(stuck, headChecksUnrecorded) {
		t.Errorf("the review-stuck reason is %q, want no claim that no check run is stored", stuck)
	}
	for _, text := range []string{headChecks(pr), stuck, checks} {
		assertUnknownReport(t, text)
		if strings.Contains(text, "build") || strings.Contains(text, "passed") {
			t.Errorf("the text is %q, want an unknown result with no check and no pass", text)
		}
	}
	if !slices.Equal(pr.Failing, []string{"build"}) || len(pr.CheckRuns) != 1 {
		t.Errorf("the pull request now has %v failing and %+v, want it unchanged", pr.Failing, pr.CheckRuns)
	}
}

func TestRunReportSkippedAndNeutralNeverClaimExecutionSuccess(t *testing.T) {
	t.Parallel()
	report := &record.CheckRunReport{Head: "head1", Generation: 1, Snapshot: "head1-1", Details: []record.CheckRunDetail{
		{Name: "docs", ID: 101, Status: "completed", Conclusion: "skipped", Group: "skipped", Disposition: "current"},
		{Name: "advice", ID: 102, Status: "completed", Conclusion: "neutral", Group: "skipped", Disposition: "current"},
		{Name: "build", ID: 103, Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current"},
	}}
	deploy := status("deploy", "failure", 1)
	deploy.Head = "head1"
	pr := record.PullRequest{HeadSHA: "head1", CheckedHead: "head1", Generation: 1, Snapshot: "head1-1", Report: report,
		Statuses: []record.CommitStatus{deploy}}
	text := headChecks(pr)
	checks, statuses := ciListed(pr, false)
	if !strings.Contains(text, "1 passed") || !strings.Contains(text, "2 skipped") || strings.Count(text, skippedRanNothing) != 1 ||
		!strings.Contains(text, `"deploy" failure`) || !strings.Contains(checks, `"advice" neutral`) ||
		!strings.Contains(checks, `"docs" skipped`) || !strings.Contains(checks, `"build" success`) ||
		!strings.Contains(statuses, `"deploy" failure`) || !strings.Contains(statuses, listedStatusesEnd) {
		t.Fatalf("summary %q, checks %q, statuses %q, want skipped/neutral preserved separately from successful executions and the failed commit status", text, checks, statuses)
	}
}

func TestRunReportVersionMismatchNeverUsesStaleDetails(t *testing.T) {
	t.Parallel()
	for _, mismatch := range []string{"head", "generation", "snapshot"} {
		t.Run(mismatch, func(t *testing.T) {
			pr := record.PullRequest{HeadSHA: "head1", CheckedHead: "head1", Generation: 2, Snapshot: "head1-2",
				CheckRuns: []record.AttemptRun{{Name: "test", ID: 102, Conclusion: record.RunSucceeded}},
				Report: &record.CheckRunReport{Head: "head1", Generation: 2, Snapshot: "head1-2", Details: []record.CheckRunDetail{
					{Name: "test", ID: 101, Status: "completed", Conclusion: "failure", Group: "failed", Disposition: "current"},
				}}}
			switch mismatch {
			case "head":
				pr.Report.Head = "old-head"
			case "generation":
				pr.Report.Generation = 1
			case "snapshot":
				pr.Report.Snapshot = "old-snapshot"
			}
			checks, _ := ciListed(pr, false)
			assertUnknownReport(t, checks)
			if strings.Contains(checks, "run 101") {
				t.Fatalf("stale report survived %s mismatch: %s", mismatch, checks)
			}
		})
	}
}

func TestSettlementReportsStayWithTheirHeadAcrossPersistenceAndReplay(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	replayReportPayload(t, rig, reportPayload(1, reportPair("failure", "current"), nil))
	for _, message := range generatedReportNotices(t, rig, 1) {
		assertDetailedReport(t, message.Body, "failure", "current")
	}
	const dev = "legion-implementer[bot]"
	rig.apply("head-moved", namedSync("head1", "head2", dev, wakeAt.Add(time.Minute)))
	payload := reportPayload(2, reportPair("cancelled", "current"), nil)
	payload["sha"], payload["snapshot"] = "head2", "head2-2"
	replayReportPayload(t, rig, payload)
	pr := probePullRequest(t, rig.pool)
	if pr.HeadSHA != "head2" || pr.Report == nil || pr.Report.Head != "head2" || pr.Run == nil {
		t.Fatalf("record after head2 settlement = %+v, want its report under an open replay run", pr)
	}
	for _, message := range latestGeneratedReportNotices(t, rig, 2) {
		assertDetailedReport(t, message.Body, "cancelled", "current")
	}
	rig.apply("late-push", sentPush("head1", "head2", dev))
	pr = probePullRequest(t, rig.pool)
	if pr.Run != nil || pr.Report == nil || pr.Report.Details[0].Conclusion != "cancelled" {
		t.Fatalf("record after persistence and late-push replay = %+v, want head2's cancelled report and no open run", pr)
	}
	before := pr.Report.Clone()
	messages := roleMessageCount(t, rig.pool)
	replayReportPayload(t, rig, reportPayload(99, reportPair("success", "current"), nil))
	older := reportPayload(1, reportPair("success", "current"), nil)
	older["sha"], older["snapshot"] = "head2", "head2-1"
	replayReportPayload(t, rig, older)
	pr = probePullRequest(t, rig.pool)
	if !pr.Report.Equal(before) || roleMessageCount(t, rig.pool) != messages {
		t.Fatalf("stale or superseded-head observations replaced or announced %+v, want unchanged %+v", pr.Report, before)
	}
}

func TestASupersededRunsNameLevelChangeIsStoredWithoutANotice(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	settlement := func(generation int64, superseded, current string) map[string]any {
		details := reportPair(current, "current")[:1]
		payload := reportPayload(generation, details, nil)
		payload["check_runs"], payload["superseded_run_ids"] = []map[string]any{{"name": "test", "id": 301, "conclusion": superseded}}, []int64{301}
		payload["passed"] = map[string]any{"count": 0, "checks": []string{}}
		group := "cancelled"
		if superseded == "failure" {
			group = "failed"
		}
		payload[group] = map[string]any{"count": 1, "checks": []string{"test"}}
		return payload
	}
	replayReportPayload(t, rig, settlement(1, "cancelled", "success"))
	generatedReportNotices(t, rig, 1)
	replayReportPayload(t, rig, settlement(2, "failure", "success"))
	generatedReportNotices(t, rig, 1)
	pr := probePullRequest(t, rig.pool)
	if pr.Generation != 2 || !slices.Equal(pr.Failing, []string{"test"}) || len(pr.Cancelled) != 0 ||
		pr.CurrentReport() == nil || pr.Report.Generation != 2 || len(pr.Report.Details) != 1 || pr.Report.Details[0].Conclusion != "success" {
		t.Fatalf("the refreshed name-level result was not stored beside the unchanged report: %+v", pr)
	}
	replayReportPayload(t, rig, settlement(3, "failure", "failure"))
	for _, message := range latestGeneratedReportNotices(t, rig, 2) {
		if !strings.Contains(message.Body, `"test" failure (run 101,`) {
			t.Fatalf("the current run's change was told as %q", message.Body)
		}
	}
}

func TestTheListenersRerunOfFailedJobsReplacesTheFailureItReported(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "checks-settlement", "rerun-of-failed-jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Rounds []struct {
			Settlement map[string]any `json:"settlement"`
		} `json:"rounds"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Rounds) != 2 {
		t.Fatalf("the shared fixture holds %d rounds, %v, want the first attempt and its rerun", len(fixture.Rounds), err)
	}
	rig := reportNoticeRig(t)
	for i, want := range []struct{ said, unsaid string }{{`"test" failure (run 102,`, "incomplete"}, {`"test" success (run 202,`, "run 102"}} {
		payload := reportPayload(int64(i+1), nil, nil)
		maps.Copy(payload, fixture.Rounds[i].Settlement)
		replayReportPayload(t, rig, payload)
		for _, message := range latestGeneratedReportNotices(t, rig, i+1) {
			if !strings.Contains(message.Body, want.said) || strings.Contains(message.Body, want.unsaid) || strings.Contains(message.Body, "incomplete") {
				t.Fatalf("notice of attempt %d = %q, want %s in a complete result without %q", i+1, message.Body, want.said, want.unsaid)
			}
		}
	}
	if pr := probePullRequest(t, rig.pool); pr.Report == nil || pr.Report.Incomplete() || len(pr.Report.Details) != 2 {
		t.Fatalf("report after the rerun = %+v, want its two runs alone", pr.Report)
	}
}

func TestAnIncompleteNoticeKeepsItsBoundAtEverySize(t *testing.T) {
	t.Parallel()
	outcomes := []struct {
		status, conclusion string
		group              record.CheckRunGroup
		disposition        record.CheckRunDisposition
		runs               int
	}{
		{"completed", "failure", record.GroupFailed, record.DispositionCurrent, 300},
		{"completed", "failure", record.GroupFailed, record.DispositionUnresolved, 100},
		{"completed", "cancelled", record.GroupCancelled, record.DispositionCurrent, 100},
		{"completed", "skipped", record.GroupSkipped, record.DispositionCurrent, 100},
		{"completed", "success", record.GroupPassed, record.DispositionCurrent, 100},
		{"in_progress", "", record.GroupRunning, record.DispositionCurrent, 100},
		{"queued", "", record.GroupQueued, record.DispositionCurrent, 100},
	}
	pr := record.PullRequest{HeadSHA: "head1", CheckedHead: "head1"}
	fullest := map[int]int{}
	for size := range 480 {
		pad, named := size/3, []int{0, 3, 400}[size%3]
		var runs []record.CheckRunDetail
		for _, outcome := range outcomes {
			for range outcome.runs {
				id := int64(1000 + len(runs))
				name := fmt.Sprintf("check-%d", id)
				if len(runs) == 0 {
					name += strings.Repeat("x", pad)
				}
				runs = append(runs, record.CheckRunDetail{Name: name, ID: id, Status: outcome.status, Conclusion: outcome.conclusion,
					Group: outcome.group, Disposition: outcome.disposition, AppID: 15368})
			}
		}
		report := &record.CheckRunReport{Head: "head1", Details: runs}
		for i := range named {
			report.NamedOnly = append(report.NamedOnly, record.NamedOutcome{Name: fmt.Sprintf("named-%d", i), Conclusion: []record.RunConclusion{record.RunFailed, record.RunCancelled}[i%2]})
		}
		checks, statuses := detailedCIListed(pr, report, false)
		size := len(checks) + len(statuses) + len(reportSkippedClause(report))
		if size > wakeChecksBytes {
			t.Fatalf("with %d bytes of padding and %d checks known by name alone the notice lists %d bytes of checks, over its bound of %d", pad, named, size, wakeChecksBytes)
		}
		if !strings.Contains(checks, `" failure (run `) {
			t.Fatalf("the notice of %d checks known by name alone lists no failed run: %s", named, checks[:200])
		}
		if named > 0 && !strings.Contains(checks, `"named-1" cancelled`) {
			t.Fatalf("the notice of %d checks known by name alone names no cancelled one: %s", named, checks[:200])
		}
		fullest[named] = max(fullest[named], size)
	}
	for named, size := range fullest {
		if size < wakeChecksBytes-32 {
			t.Fatalf("the fullest notice beside %d checks known by name alone has %d bytes, so no size here reaches the bound of %d", named, size, wakeChecksBytes)
		}
	}
}

func TestAFailedRunIsListedBesideAnyNumberOfNamesWithNoRunID(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"test", strings.Repeat("x", 5000)} {
		report := &record.CheckRunReport{Head: "head1", Details: []record.CheckRunDetail{
			{Name: name, ID: 101, Status: "completed", Conclusion: "failure", Group: record.GroupFailed, Disposition: record.DispositionCurrent},
			{Name: "test", ID: 102, Status: "completed", Conclusion: "success", Group: record.GroupPassed, Disposition: record.DispositionCurrent}}}
		for i := range 600 {
			report.NamedOnly = append(report.NamedOnly, record.NamedOutcome{Name: fmt.Sprintf("named-%03d", i), Conclusion: record.RunFailed})
			checks, _ := detailedCIListed(record.PullRequest{HeadSHA: "head1", CheckedHead: "head1"}, report, false)
			if !strings.Contains(checks, `" failure (run 101,`) || !strings.Contains(checks, `"named-000" failed`) || len(checks) > wakeChecksBytes {
				t.Fatalf("with a name of %d bytes beside %d failures with no run id the notice of %d bytes lists no run 101: %s", len(name), i+1, len(checks), checks[len(checks)-200:])
			}
		}
	}
}

func TestANoticeOfAnUnknownResultStaysInsideItsBound(t *testing.T) {
	t.Parallel()
	for _, skipped := range []bool{false, true} {
		fullest := 0
		for pad := range 90 {
			pr := record.PullRequest{HeadSHA: "head1", CheckedHead: "head1", Report: &record.CheckRunReport{Head: "head1", Unknown: true}}
			for i := range 300 {
				run := record.AttemptRun{Name: fmt.Sprintf("check-%03d", i), ID: int64(1000 + i), Head: "head1", Conclusion: record.RunSucceeded, AppID: 15368}
				if i == 0 {
					run.Name += strings.Repeat("x", pad)
				}
				if i == 1 && skipped {
					run.Conclusion = record.RunSkipped
				}
				pr.CheckRuns = append(pr.CheckRuns, run)
			}
			for i := range 100 {
				pr.Statuses = append(pr.Statuses, record.CommitStatus{Context: fmt.Sprintf("status-%03d", i), State: record.CommitStatusFailure, Head: "head1"})
			}
			checks, statuses := ciListed(pr, true)
			size := len(checks) + len(skippedClause(settledViewOf(pr).shown)) + len(statuses)
			if size > wakeChecksBytes || !strings.Contains(checks, "unknown") {
				t.Fatalf("the notice of an unknown result has %d bytes, over its bound of %d, or does not call it unknown: %s", size, wakeChecksBytes, checks[:200])
			}
			fullest = max(fullest, size)
		}
		if fullest < wakeChecksBytes-32 {
			t.Fatalf("the fullest notice has %d bytes, so no size here reaches the bound of %d", fullest, wakeChecksBytes)
		}
	}
}

func TestSettlementRerunWithUnchangedOutcomesGeneratesNoRepeatNotices(t *testing.T) {
	t.Parallel()
	rig := reportNoticeRig(t)
	replayReportPayload(t, rig, reportPayload(1, reportPair("failure", "current"), nil))
	rerun := reportPair("failure", "current")
	rerun[0]["id"], rerun[0]["run_attempt"], rerun[0]["url"] = 201, 2, "https://example.test/runs/201"
	replacing := func(generation int64, runs []map[string]any, superseded ...int64) map[string]any {
		payload := reportPayload(generation, runs, nil)
		payload["superseded_run_ids"] = superseded
		return payload
	}
	replayReportPayload(t, rig, replacing(2, rerun, 101))
	if pr := probePullRequest(t, rig.pool); pr.Report == nil || len(pr.Report.Details) != 2 || pr.Report.Details[1].ID != 201 {
		t.Fatalf("report after the re-run = %+v, want its new run 201 kept", pr.Report)
	}
	generatedReportNotices(t, rig, 1)
	retriggered := reportPair("failure", "current")
	retriggered[0]["id"], retriggered[0]["check_suite_id"], retriggered[0]["workflow_run_id"] = 301, "601", "801"
	replayReportPayload(t, rig, replacing(3, retriggered, 101, 201))
	generatedReportNotices(t, rig, 1)
	swapped := retriggered
	swapped[0]["conclusion"], swapped[0]["group"] = "success", "passed"
	swapped[1]["conclusion"], swapped[1]["group"] = "failure", "failed"
	replayReportPayload(t, rig, replacing(4, swapped, 101, 201))
	for _, message := range latestGeneratedReportNotices(t, rig, 2) {
		if !strings.Contains(message.Body, `"test" failure (run 102,`) {
			t.Fatalf("changed workflow outcome notice = %q, want the failure on run 102", message.Body)
		}
	}
	t.Run("two workflow runs of one file swap outcomes in one re-run", func(t *testing.T) {
		rig := reportNoticeRig(t)
		of := func(generation int64, first int64, conclusions ...string) map[string]any {
			pair := reportPair(conclusions[0], "current")
			pair[1]["conclusion"], pair[1]["group"] = conclusions[1], map[string]string{"success": "passed", "failure": "failed"}[conclusions[1]]
			for i, run := range pair {
				run["id"], run["workflow"], run["workflow_path"] = first+int64(i), "experiment-tests", ".github/workflows/experiment-tests.yaml"
			}
			payload := reportPayload(generation, pair, nil)
			payload["check_runs"] = []map[string]any{{"name": "test", "id": 102, "conclusion": conclusions[1]}}
			payload["passed"], payload["failed"] = map[string]any{"count": 0, "checks": []string{}}, map[string]any{"count": 1, "checks": []string{"test"}}
			return payload
		}
		before := of(1, 101, "success", "failure")
		replayReportPayload(t, rig, before)
		after := of(2, 201, "failure", "success")
		after["check_runs"], after["superseded_run_ids"] = before["check_runs"], []int64{101, 102}
		replayReportPayload(t, rig, after)
		for _, message := range latestGeneratedReportNotices(t, rig, 2) {
			if !strings.Contains(message.Body, `"test" failure (run 201,`) {
				t.Fatalf("notice of the swap = %q, want workflow run 701's failed run 201", message.Body)
			}
		}
	})
	t.Run("same-suite outcomes swap between existing run IDs", func(t *testing.T) {
		rig := reportNoticeRig(t)
		pair := reportPair("failure", "current")
		pair[1]["check_suite_id"], pair[1]["workflow"], pair[1]["workflow_run_id"] = "501", "experiment-tests", "701"
		replayReportPayload(t, rig, reportPayload(1, pair, nil))
		pair[0]["conclusion"], pair[0]["group"] = "success", "passed"
		pair[1]["conclusion"], pair[1]["group"] = "failure", "failed"
		replayReportPayload(t, rig, reportPayload(2, pair, nil))
		for _, message := range latestGeneratedReportNotices(t, rig, 2) {
			if !strings.Contains(message.Body, `"test" failure (run 102,`) {
				t.Fatalf("swapped same-suite outcome notice = %q, want the failed run 102 reported to both recipients", message.Body)
			}
		}
	})
}

func TestRunReportQuotesWorkflowLabels(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"name", "path"} {
		t.Run(field, func(t *testing.T) {
			label := "ci)\nnew line\t\"quoted\""
			run := record.CheckRunDetail{Name: "test", ID: 101, Status: "completed", Conclusion: "failure",
				Group: record.GroupFailed, Disposition: record.DispositionCurrent}
			if field == "name" {
				run.Workflow = label
			} else {
				run.WorkflowPath = label
			}
			text := reportEntry(run)
			if strings.ContainsAny(text, "\n\t") || !strings.Contains(text, strconv.Quote(label)) || !strings.Contains(text, "run 101") {
				t.Fatalf("workflow label broke the run's single-line identity: %q", text)
			}
		})
	}
}

func reviewReportRig(t *testing.T) wakeRig {
	t.Helper()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateDraft)
	engine := testEngine(config.DesignGateRootIssues, nil)
	return wakeRig{pool: pool, engine: engine, apply: applyFacts(t, pool, engine)}
}

func unsettledReportRig(t *testing.T) wakeRig {
	t.Helper()
	rig := reviewReportRig(t)
	pr := recordedPR(t, rig.pool, "LEGION-208")
	pr.CheckRuns = nil
	seedPR(t, rig.pool, pr)
	return rig
}

func approveReportReview(t *testing.T, rig wakeRig) string {
	t.Helper()
	result := rig.apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)})
	if result.Refusal != nil {
		t.Fatalf("approval refused: %+v", result.Refusal)
	}
	told := reviewStuckNotices(t, rig.pool)
	if len(told) != 1 {
		t.Fatalf("review-stuck notices = %+v, want one generated by the approval", told)
	}
	text := told[0].Reason
	if !strings.Contains(text, headOne) || !strings.Contains(text, "sjawhar/legion#42") || !strings.Contains(text, "draft") {
		t.Fatalf("review-stuck notice = %q, want the approved head, pull request and draft obstruction", text)
	}
	assertPhase(t, rig.pool, phase.Reviewing)
	assertOutboxCount(t, rig.pool, "dispatch_status", 0)
	return text
}

func TestReviewStuckNoticePreservesRunEvidenceAcrossReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		details     any
		counts      any
		newerLegacy bool
		conclusion  string
		disposition string
	}{
		{name: "detailed pair", details: reportPair("failure", "current"), counts: "unreadable", conclusion: "failure", disposition: "current"},
		{name: "cancelled pair", details: reportPair("cancelled", "current"), conclusion: "cancelled", disposition: "current"},
		{name: "unresolved pair", details: reportPair("failure", "unresolved"), conclusion: "failure", disposition: "unresolved"},
		{name: "absent details", counts: map[string]any{"passed": 20}},
		{name: "empty details", details: []any{}, counts: map[string]any{"passed": 20}},
		{name: "null details", details: json.RawMessage("null"), counts: map[string]any{"passed": 20}},
		{name: "unreadable details", details: "all green", counts: map[string]any{"passed": 20}},
		{name: "unreadable details and counts", details: []any{map[string]any{"id": 101}}, counts: "all green"},
		{name: "newer legacy only", details: reportPair("failure", "current"), newerLegacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := unsettledReportRig(t)
			payload := reportPayload(1, tc.details, tc.counts)
			payload["sha"], payload["snapshot"] = headOne, headOne+"-1"
			replayReportPayload(t, rig, payload)
			if tc.newerLegacy {
				pr := recordedPR(t, rig.pool, "LEGION-208")
				if pr.CurrentReport() == nil || len(pr.Report.Details) != 2 {
					t.Fatalf("initial persisted report = %+v, want both detailed runs before the legacy downgrade", pr.Report)
				}
				payload = reportPayload(2, nil, map[string]any{"passed": 20})
				payload["sha"], payload["snapshot"] = headOne, headOne+"-2"
				replayReportPayload(t, rig, payload)
			}
			pr := recordedPR(t, rig.pool, "LEGION-208")
			if pr.Report == nil || pr.Report.Head != headOne || pr.Report.Generation != pr.Generation || pr.Report.Snapshot != pr.Snapshot ||
				len(pr.SettledHeads) != 1 || !pr.SettledHeads[0].Report.Equal(pr.Report) || len(pr.Failing) != 0 || len(pr.Cancelled) != 0 {
				t.Fatalf("persisted pull request = %+v, want the accepted report in the row and head memory without changing legacy policy", pr)
			}
			unknown := tc.conclusion == ""
			if pr.Report.Unknown != unknown || (pr.CurrentReport() == nil) != unknown || unknown && len(pr.Report.Details) != 0 {
				t.Fatalf("persisted report = %+v, want unknown=%t with no obsolete details", pr.Report, unknown)
			}
			text := approveReportReview(t, rig)
			if unknown {
				assertUnknownReport(t, text)
				if !strings.Contains(text, "legacy") || !strings.Contains(text, `"test" success`) ||
					strings.Contains(text, "run 101") || strings.Contains(text, "experiment-tests") || strings.Contains(text, "1 failed") {
					t.Fatalf("review-stuck notice = %q, want qualified legacy success without an obsolete failure identity or count", text)
				}
				return
			}
			assertDetailedReport(t, text, tc.conclusion, tc.disposition)
			outcome := "failed"
			if tc.conclusion == "cancelled" {
				outcome = "cancelled"
			}
			if tc.disposition == "unresolved" {
				outcome = "unresolved"
			}
			if !strings.Contains(text, "1 passed") || !strings.Contains(text, "1 "+outcome) {
				t.Fatalf("review-stuck notice = %q, want one successful run and one %s despite supplied counters", text, outcome)
			}
		})
	}
}

func TestReviewStuckNoticeRejectsMismatchedRunReportVersions(t *testing.T) {
	t.Parallel()
	for _, mismatch := range []string{"head", "generation", "snapshot"} {
		t.Run(mismatch, func(t *testing.T) {
			rig := unsettledReportRig(t)
			payload := reportPayload(2, reportPair("failure", "current"), nil)
			payload["sha"], payload["snapshot"] = headOne, headOne+"-2"
			replayReportPayload(t, rig, payload)
			pr := recordedPR(t, rig.pool, "LEGION-208")
			if pr.CurrentReport() == nil {
				t.Fatalf("initial persisted report = %+v, want readable details before the version mismatch", pr.Report)
			}
			switch mismatch {
			case "head":
				pr.Report.Head = headTwo
			case "generation":
				pr.Report.Generation = 1
			case "snapshot":
				pr.Report.Snapshot = "older-snapshot"
			}
			seedPR(t, rig.pool, pr)
			pr = recordedPR(t, rig.pool, "LEGION-208")
			if pr.Report == nil || len(pr.Report.Details) != 2 || pr.CurrentReport() != nil {
				t.Fatalf("persisted report = %+v, want retained but unreadable stale details after %s mismatch", pr.Report, mismatch)
			}
			text := approveReportReview(t, rig)
			assertUnknownReport(t, text)
			if !strings.Contains(text, "legacy") || !strings.Contains(text, `"test" success`) ||
				strings.Contains(text, "run 101") || strings.Contains(text, "experiment-tests") || strings.Contains(text, "1 failed") {
				t.Fatalf("review-stuck notice = %q, want qualified legacy observations, not the %s-mismatched failure", text, mismatch)
			}
		})
	}
}

func TestReviewStuckNoticeQualifiesLegacyRunsWithoutAReport(t *testing.T) {
	t.Parallel()
	rig := reviewReportRig(t)
	if pr := recordedPR(t, rig.pool, "LEGION-208"); pr.Report != nil {
		t.Fatalf("seeded report = %+v, want a legacy-only persisted record", pr.Report)
	}
	text := approveReportReview(t, rig)
	assertUnknownReport(t, text)
	if !strings.Contains(text, "legacy") || !strings.Contains(text, `"unit tests" succeeded`) {
		t.Fatalf("review-stuck notice = %q, want the readable legacy check outcome qualified as incomplete evidence", text)
	}
}

func TestHeadChecksWithoutCurrentRunsLeavesReviewEvidenceAbsent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pr   record.PullRequest
	}{
		{name: "no report or runs", pr: record.PullRequest{HeadSHA: headOne}},
		{name: "unknown report without runs", pr: record.PullRequest{HeadSHA: headOne, CheckedHead: headOne, Generation: 1, Snapshot: "head-1",
			Report: &record.CheckRunReport{Head: headOne, Generation: 1, Snapshot: "head-1", Unknown: true}}},
		{name: "empty report without runs", pr: record.PullRequest{HeadSHA: headOne, CheckedHead: headOne, Generation: 1, Snapshot: "head-1",
			Report: &record.CheckRunReport{Head: headOne, Generation: 1, Snapshot: "head-1"}}},
		{name: "runs from another head", pr: record.PullRequest{HeadSHA: headOne, CheckedHead: headTwo,
			CheckRuns: []record.AttemptRun{{Name: "old-check", ID: 101, Head: headTwo, Conclusion: record.RunFailed}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if checks := (&Engine{}).HeadChecks(tc.pr); checks != "" {
				t.Fatalf("head checks = %q, want absent review evidence without any current run", checks)
			}
		})
	}
}
