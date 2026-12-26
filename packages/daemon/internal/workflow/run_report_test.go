package workflow

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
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
			"app_id": 15368, "check_suite_id": "501", "workflow": "experiment-tests", "workflow_run_id": "701", "url": "https://example.test/runs/101"},
		{"name": "test", "id": 102, "status": "completed", "conclusion": "success", "group": "passed", "disposition": "current",
			"app_id": 15368, "check_suite_id": "502", "workflow": "grade-tests", "workflow_run_id": "702", "url": "https://example.test/runs/102"},
	}
}

func reportRig(t *testing.T, released bool) wakeRig {
	t.Helper()
	rig := newWakeRig(t)
	if !released {
		if _, err := rig.pool.Exec(t.Context(), `update claims set state = 'idle', suspended_by = ''`); err != nil {
			t.Fatal(err)
		}
		seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeToken(t, claim.RoleImplementer)})
	}
	return rig
}

var reportReplaySeq atomic.Uint64

func replayReportPayload(t *testing.T, rig wakeRig, payload map[string]any) {
	t.Helper()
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
}

func reportSurface(t *testing.T, rig wakeRig, released bool) string {
	t.Helper()
	if released {
		oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1")
		return wakeStarts(t, rig.pool)[0].Task
	}
	noWake(t, rig, "a settlement while the worker is live")
	messages := roleMessagesOf(t, rig.pool, "LEGION-208")
	if len(messages) != 2 {
		t.Fatalf("working notices = %+v, want the architect and implementer told", messages)
	}
	return messages[1].Body
}

func assertUnknownReport(t *testing.T, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	if !strings.Contains(lower, "unknown") || strings.Contains(lower, "passed every check") || strings.Contains(lower, "all passed") {
		t.Fatalf("notice = %q, want an unknown complete result without any all-passed claim", text)
	}
}

func unknownReportControl(t *testing.T, details any, counts any) {
	t.Helper()
	for _, released := range []bool{false, true} {
		t.Run(fmt.Sprintf("released=%t", released), func(t *testing.T) {
			rig := reportRig(t, released)
			replayReportPayload(t, rig, reportPayload(1, details, counts))
			pr := probePullRequest(t, rig.pool)
			if pr.Report == nil || !pr.Report.Unknown || len(pr.Report.Details) != 0 || pr.Report.Head != "head1" || pr.Report.Generation != 1 ||
				len(pr.SettledHeads) != 1 || !pr.SettledHeads[0].Report.Equal(pr.Report) {
				t.Fatalf("restarted record = %+v, want unknown at the accepted version in the row and head memory", pr)
			}
			assertUnknownReport(t, reportSurface(t, rig, released))
			assertPhase(t, rig.pool, phase.Implementing)
			assertOutboxCount(t, rig.pool, "dispatch_status", 0)
		})
	}
}

func TestSettlementAbsentRunEvidenceRemainsUnknownAcrossReplayAndWake(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, nil, map[string]any{"passed": 20})
}

func TestSettlementEmptyRunEvidenceRemainsUnknownAcrossReplayAndWake(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, []any{}, map[string]any{"passed": 20})
}

func TestSettlementNullRunEvidenceRemainsUnknownAcrossReplayAndWake(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, json.RawMessage("null"), map[string]any{"passed": 20})
}

func TestSettlementUnreadableRunEvidenceRemainsUnknownAcrossReplayAndWake(t *testing.T) {
	t.Parallel()
	unknownReportControl(t, "all green", map[string]any{"passed": 20})
}

func TestSettlementUnreadableDetailsAndCountsRemainUnknownAcrossReplayAndWake(t *testing.T) {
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
	} else if !strings.Contains(first, "\"test\" "+conclusion) {
		t.Fatalf("run 101 = %q, want its actual conclusion %s rather than the successful run's", first, conclusion)
	}
	if strings.Index(text, first) > strings.Index(text, found[102]) || strings.Contains(text, "passed every check") || strings.Contains(text, "all passed") {
		t.Fatalf("notice = %q, want failed/cancelled/unresolved before success and no all-passed claim", text)
	}
}

func mixedReportControl(t *testing.T, conclusion, disposition string) {
	t.Helper()
	for _, released := range []bool{false, true} {
		t.Run(fmt.Sprintf("released=%t", released), func(t *testing.T) {
			rig := reportRig(t, released)
			replayReportPayload(t, rig, reportPayload(1, reportPair(conclusion, disposition), map[string]any{"passed": "unreadable", "failed": 0}))
			pr := probePullRequest(t, rig.pool)
			if pr.Report == nil || pr.Report.Unknown || len(pr.Report.Details) != 2 || len(pr.Failing) != 0 || len(pr.Cancelled) != 0 {
				t.Fatalf("restarted record = %+v, want the two run details without altering policy", pr)
			}
			text := reportSurface(t, rig, released)
			assertDetailedReport(t, text, conclusion, disposition)
			if disposition == "current" && conclusion == "failure" && (!strings.Contains(text, "1 passed") || !strings.Contains(text, "1 failed")) {
				t.Fatalf("notice = %q, want counts derived as one failure and one success despite unreadable counters", text)
			}
			assertPhase(t, rig.pool, phase.Implementing)
			assertOutboxCount(t, rig.pool, "dispatch_status", 0)
		})
	}
}

func TestSettlementContradictoryRunsSurviveUnreadableCountsReplayAndWake(t *testing.T) {
	t.Parallel()
	mixedReportControl(t, "failure", "current")
}

func TestSettlementCountsPreviouslyReportedFailuresAcrossReplayAndWake(t *testing.T) {
	t.Parallel()
	for _, released := range []bool{false, true} {
		t.Run(fmt.Sprintf("released=%t", released), func(t *testing.T) {
			rig := reportRig(t, false)
			rig.apply("failed check", intake.DispatchCheckState{Key: "LEGION-208", Repo: "sjawhar/legion", Head: "head1",
				PullRequests: []int{42}, Checks: []string{"k1"}, Check: "k1", State: "no", Reason: "fail", CICase: "failure",
				FailedCIRunIDs: []int64{101}, Mark: record.EventMark{Seq: 1001, At: wakeAt}})
			if messages := roleMessagesOf(t, rig.pool, "LEGION-208"); len(messages) != 1 || messages[0].Role != string(wakeToken(t, claim.RoleImplementer)) {
				t.Fatalf("early failure notices = %+v, want the implementer told once", messages)
			}
			if released {
				if _, err := rig.pool.Exec(t.Context(), `update claims set state = 'suspended', suspended_by = 'released' where token = $1`,
					string(wakeToken(t, claim.RoleImplementer))); err != nil {
					t.Fatal(err)
				}
			}
			replayReportPayload(t, rig, reportPayload(1, reportPair("failure", "current"), nil))
			var text string
			if released {
				oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeChecks, "head1")
				text = wakeStarts(t, rig.pool)[0].Task
			} else {
				noWake(t, rig, "a settlement while the worker is live")
				for _, message := range roleMessagesOf(t, rig.pool, "LEGION-208") {
					if message.Role == string(wakeToken(t, claim.RoleImplementer)) {
						text = message.Body
					}
				}
			}
			if !strings.Contains(text, "1 passed") || !strings.Contains(text, "1 failed") ||
				!strings.Contains(text, "not listed: 1 failed") ||
				!strings.Contains(text, "run 102") || strings.Contains(text, "run 101") ||
				strings.Contains(text, "passed every check") || strings.Contains(text, "all passed") {
				t.Fatalf("settlement notice = %q, want the delivered failure counted as omitted and retained in the complete counts", text)
			}
			pr := probePullRequest(t, rig.pool)
			if pr.Report == nil || len(pr.Report.Details) != 2 {
				t.Fatalf("stored report = %+v, want both runs retained independently of recipient delivery", pr.Report)
			}
			assertPhase(t, rig.pool, phase.Implementing)
		})
	}
}

func TestSettlementCancelledRunSurvivesReplayAndWake(t *testing.T) {
	t.Parallel()
	mixedReportControl(t, "cancelled", "current")
}

func TestSettlementUnresolvedRunSurvivesReplayAndWake(t *testing.T) {
	t.Parallel()
	mixedReportControl(t, "failure", "unresolved")
}

func TestSettlementNewerLegacyReportClearsDetailsAcrossReplayAndWake(t *testing.T) {
	t.Parallel()
	for _, released := range []bool{false, true} {
		t.Run(fmt.Sprintf("released=%t", released), func(t *testing.T) {
			rig := reportRig(t, released)
			replayReportPayload(t, rig, reportPayload(1, reportPair("failure", "current"), nil))
			outboxRan(t, rig.pool)
			if released {
				seedRelease(t, rig.pool, "implementer", wakeAt.Add(time.Minute))
				claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "released")
			}
			replayReportPayload(t, rig, reportPayload(2, nil, map[string]any{"passed": 20}))
			pr := probePullRequest(t, rig.pool)
			if pr.Report == nil || !pr.Report.Unknown || pr.Report.Generation != 2 || len(pr.Report.Details) != 0 {
				t.Fatalf("report after newer legacy-only observation = %+v, want unknown at generation 2", pr.Report)
			}
			var text string
			if released {
				starts := wakeStarts(t, rig.pool)
				if len(starts) != 1 {
					t.Fatalf("new wake starts = %+v, want one unknown-evidence wake", starts)
				}
				text = starts[0].Task
			} else {
				messages := roleMessagesOf(t, rig.pool, "LEGION-208")
				if len(messages) != 4 {
					t.Fatalf("new role notices = %+v, want both recipients told of the detailed settlement and of the downgrade", messages)
				}
				text = messages[3].Body
			}
			assertUnknownReport(t, text)
			if strings.Contains(text, "run 101") {
				t.Fatalf("newer unknown report retains obsolete failure: %s", text)
			}
			assertPhase(t, rig.pool, phase.Implementing)
		})
	}
}

func TestSettlementDetailOnlyChangeNotifiesWorkingAndReleasedWorkers(t *testing.T) {
	t.Parallel()
	for _, released := range []bool{false, true} {
		t.Run(fmt.Sprintf("released=%t", released), func(t *testing.T) {
			rig := reportRig(t, released)
			replayReportPayload(t, rig, reportPayload(1, reportPair("success", "current"), nil))
			outboxRan(t, rig.pool)
			if released {
				seedRelease(t, rig.pool, "implementer", wakeAt.Add(time.Minute))
				claimSuspendedBy(t, rig.pool, claim.RoleImplementer, "released")
			}
			payload := reportPayload(2, reportPair("failure", "current"), nil)
			payload["check_runs"] = []map[string]any{{"name": "test", "id": 102, "conclusion": "success"}, {"name": "skipped-job", "id": 103, "conclusion": "skipped"}}
			payload["skipped"] = map[string]any{"count": 1, "checks": []string{"skipped-job"}}
			replayReportPayload(t, rig, payload)
			var text string
			if released {
				starts := wakeStarts(t, rig.pool)
				if len(starts) != 1 {
					t.Fatalf("detail-only change left %+v wake starts, want one despite skipped-only legacy change", starts)
				}
				text = starts[0].Task
			} else {
				messages := roleMessagesOf(t, rig.pool, "LEGION-208")
				if len(messages) != 4 {
					t.Fatalf("detail-only change left %+v role notices, want both recipients told again despite the skipped-only legacy change", messages)
				}
				text = messages[3].Body
			}
			assertDetailedReport(t, text, "failure", "current")
			assertPhase(t, rig.pool, phase.Implementing)
		})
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

func TestRunReportSkippedAndNeutralNeverClaimExecutionSuccess(t *testing.T) {
	t.Parallel()
	report := &record.CheckRunReport{Head: "head1", Generation: 1, Snapshot: "head1-1", Details: []record.CheckRunDetail{
		{Name: "docs", ID: 101, Status: "completed", Conclusion: "skipped", Group: "skipped", Disposition: "current"},
		{Name: "advice", ID: 102, Status: "completed", Conclusion: "neutral", Group: "skipped", Disposition: "current"},
		{Name: "build", ID: 103, Status: "completed", Conclusion: "success", Group: "passed", Disposition: "current"},
	}}
	fact := settlement("head1")
	fact.Snapshot, fact.Report = "head1-1", report
	fact.Statuses = []record.CommitStatus{status("deploy", "failure", 1)}
	text := settlementDetail(fact)
	pr := record.PullRequest{HeadSHA: "head1", CheckedHead: "head1", Generation: 1, Snapshot: "head1-1", Report: report}
	checks, statuses := ciListed(pr, false)
	if strings.Contains(text, "passed every check") || strings.Count(text, skippedRanNothing) != 1 ||
		!strings.Contains(text, "failed commit status deploy") || !strings.Contains(checks, `"advice" neutral`) ||
		!strings.Contains(checks, `"docs" skipped`) || !strings.Contains(statuses, listedStatusesEnd) {
		t.Fatalf("summary %q, checks %q, statuses %q, want skipped/neutral preserved separately from successful executions and commit statuses", text, checks, statuses)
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

func TestSettlementReportsStayWithTheirHeadAcrossRestartAndReplay(t *testing.T) {
	t.Parallel()
	for _, released := range []bool{false, true} {
		t.Run(fmt.Sprintf("released=%t", released), func(t *testing.T) {
			rig := reportRig(t, released)
			replayReportPayload(t, rig, reportPayload(1, reportPair("failure", "current"), nil))
			const dev = "legion-implementer[bot]"
			rig.apply("head-moved", namedSync("head1", "head2", dev, wakeAt.Add(time.Minute)))
			payload := reportPayload(2, reportPair("cancelled", "current"), nil)
			payload["sha"], payload["snapshot"] = "head2", "head2-2"
			replayReportPayload(t, rig, payload)
			pr := probePullRequest(t, rig.pool)
			if pr.HeadSHA != "head2" || pr.Report == nil || pr.Report.Head != "head2" || pr.Run == nil {
				t.Fatalf("record after head2 settlement = %+v, want its report under an open replay run", pr)
			}
			rig.apply("late-push", sentPush("head1", "head2", dev))
			pr = probePullRequest(t, rig.pool)
			if pr.Run != nil || pr.Report == nil || pr.Report.Details[0].Conclusion != "cancelled" {
				t.Fatalf("record after restart and late-push replay = %+v, want head2's cancelled report and no open run", pr)
			}
			before := pr.Report.Clone()
			messages, starts := roleMessageCount(t, rig.pool), len(wakeStarts(t, rig.pool))
			replayReportPayload(t, rig, reportPayload(99, reportPair("success", "current"), nil))
			older := reportPayload(1, reportPair("success", "current"), nil)
			older["sha"], older["snapshot"] = "head2", "head2-1"
			replayReportPayload(t, rig, older)
			pr = probePullRequest(t, rig.pool)
			if !pr.Report.Equal(before) || roleMessageCount(t, rig.pool) != messages || len(wakeStarts(t, rig.pool)) != starts {
				t.Fatalf("stale or superseded-head observations replaced or announced %+v, want unchanged %+v", pr.Report, before)
			}
			assertPhase(t, rig.pool, phase.Implementing)
		})
	}
}

func TestSettlementRerunWithUnchangedOutcomesTellsNobodyAgain(t *testing.T) {
	t.Parallel()
	rig := reportRig(t, false)
	replayReportPayload(t, rig, reportPayload(1, reportPair("failure", "current"), nil))
	rerun := reportPair("failure", "current")
	rerun[0]["id"], rerun[0]["run_attempt"], rerun[0]["url"] = 201, 2, "https://example.test/runs/201"
	replayReportPayload(t, rig, reportPayload(2, rerun, nil))
	if pr := probePullRequest(t, rig.pool); pr.Report == nil || len(pr.Report.Details) != 2 || pr.Report.Details[1].ID != 201 {
		t.Fatalf("report after the re-run = %+v, want its new run 201 kept", pr.Report)
	}
	if messages := roleMessagesOf(t, rig.pool, "LEGION-208"); len(messages) != 2 {
		t.Fatalf("a re-run with every outcome unchanged left %d notices, want the first settlement's 2", len(messages))
	}
	swapped := reportPair("success", "current")
	swapped[1]["conclusion"], swapped[1]["group"] = "failure", "failed"
	replayReportPayload(t, rig, reportPayload(3, swapped, nil))
	if messages := roleMessagesOf(t, rig.pool, "LEGION-208"); len(messages) != 4 {
		t.Fatalf("a failure that moved to the other workflow left %d notices, want both recipients told again", len(messages))
	}
	t.Run("same-suite outcomes swap between existing run IDs", func(t *testing.T) {
		rig := reportRig(t, false)
		pair := reportPair("failure", "current")
		pair[1]["check_suite_id"], pair[1]["workflow"], pair[1]["workflow_run_id"] = "501", "experiment-tests", "701"
		replayReportPayload(t, rig, reportPayload(1, pair, nil))
		pair[0]["conclusion"], pair[0]["group"] = "success", "passed"
		pair[1]["conclusion"], pair[1]["group"] = "failure", "failed"
		replayReportPayload(t, rig, reportPayload(2, pair, nil))
		messages := roleMessagesOf(t, rig.pool, "LEGION-208")
		if len(messages) != 4 || !strings.Contains(messages[3].Body, `"test" failure (run 102,`) {
			t.Fatalf("swapped same-suite outcomes left %+v notices, want the failed run 102 reported to both recipients", messages)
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
