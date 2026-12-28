package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAStaleEntrysCompletionDoesNotTakeTheNextTestingPhases(t *testing.T) {
	t.Parallel()
	h, engine, _ := newEntryHarness(t)
	ctx := context.Background()
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: testProject, Title: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}

	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	firstTesting := takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)

	if result, err := intake.ApplyFact(ctx, h.store.Pool(), "api", "move-back", intake.BackwardMove{Issue: "LEGION-208",
		Requester: claim.RoleTester, To: phase.Implementing, Reason: "the fix does not cover the empty list"}, engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the tester's move back = %+v, %v", result.Refusal, err)
	}
	assertIssuePhase(t, h, phase.Implementing)
	testerMachine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	if p := testerMachine.Claim().Pending; p == nil || p.ConfirmedAt.IsZero() || p.Entry != firstTesting {
		t.Fatalf("the tester's delivery after its move back is %+v, want the task of its first entry still confirmed and pending", p)
	}

	takeStart(t, h, implementer.token, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "covered the empty list", Commit: headSHA,
		Report: implementer.report("implement", 2)}))
	assertIssuePhase(t, h, phase.Testing)
	_, secondStart := queuedStart(t, h, "LEGION-208", claim.RoleTester)
	if secondStart.Entry != firstTesting+1 {
		t.Fatalf("the second testing start is of entry %d, want the %d after the first: each entry of the phase raises the row by one",
			secondStart.Entry, firstTesting+1)
	}
	if run := issueGeneration(t, h, "LEGION-208"); run != 1 {
		t.Fatalf("the issue is on run %d, want 1: the run never moved, which is why it cannot refuse this completion", run)
	}

	firstRecord := tester.report("test", 1)
	complete := func() string {
		t.Helper()
		recorder := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Report: firstRecord})
		return refused(t, recorder, http.StatusConflict, "HANDOFF_STALE_ENTRY")
	}
	before := recordedCompletions(t, h, claim.RoleTester)
	message := complete()
	for _, want := range []string{
		fmt.Sprintf("LEGION-208 handed the tester phase testing again: this completion is of entry %d, which is 1 behind the entry %d the phase is on",
			firstTesting, secondStart.Entry),
		"nothing was recorded",
		"The daemon has queued the task of the entry the phase is on to this claim",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal is %q, want it to say %q", message, want)
		}
	}
	if strings.Contains(message, "your turn began before") {
		t.Fatalf("the refusal is %q, want it to name no queued task: no delivery has carried entry %d's to this claim", message, secondStart.Entry)
	}
	if !strings.HasSuffix(message, ". "+coreworkflow.StaleEntryInstruction) {
		t.Fatalf("the refusal is %q, want it to end with the instruction the legion tool's description carries, %q", message, coreworkflow.StaleEntryInstruction)
	}
	if !strings.Contains(message, "a report of its own") {
		t.Fatalf("the refusal is %q, want it to tell the worker to complete the new task with a report of its own", message)
	}
	if strings.Contains(message, "at the same commit") {
		t.Fatalf("the refusal is %q, want it never to offer this completion's commit again: the new entry's work is its own", message)
	}
	complete()
	if got := recordedCompletions(t, h, claim.RoleTester); got != before {
		t.Fatalf("the refused completions left %d recorded tester completions, want the %d there were: the core's refusal of a stale entry spends no key", got, before)
	}
	assertIssuePhase(t, h, phase.Testing)

	second := takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
	if second != secondStart.Entry {
		t.Fatalf("the tester took entry %d, want the start's %d", second, secondStart.Entry)
	}
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass on the fix", Verdict: "pass",
		Report: tester.report("test", 2)}))
	assertIssuePhase(t, h, phase.Reviewing)
	if got := recordedCompletions(t, h, claim.RoleTester); got != before+1 {
		t.Fatalf("%d tester completions are recorded, want the %d there were and the one the new entry reported", got, before)
	}
}

func TestACompletionIsRefusedWhileTheNextEntrysTaskWaitsUnconfirmed(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)

	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	queueTask(t, h, tester.token, "outbox:78", "test the fixed head of LEGION-208", 2, 1)
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	c := machine.Claim()
	if p := c.Pending; p == nil || !p.ConfirmedAt.IsZero() || p.Entry != 2 {
		t.Fatalf("the tester's delivery is %+v, want entry 2's task pending and unconfirmed", p)
	}
	if c.ServingEntry(claim.RoleTester) != 1 {
		t.Fatalf("the tester serves entry %d, want the 1 its confirmed task carried: an unconfirmed task is none it took", c.ServingEntry(claim.RoleTester))
	}

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	for _, want := range []string{
		"LEGION-208 handed the tester phase testing again: this completion is of entry 1, which is 1 behind the entry 2 the phase is on",
		"nothing was recorded",
		"complete it with a report of its own, never this completion's report, commit or verdict",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal = %q, want it to say %q", message, want)
		}
	}
	if !strings.HasSuffix(message, ". "+coreworkflow.StaleEntryInstruction) {
		t.Fatalf("the refusal = %q, want it to end with the instruction the legion tool's description carries, %q", message, coreworkflow.StaleEntryInstruction)
	}
	if got := recordedCompletions(t, h, claim.RoleTester); got != 0 {
		t.Fatalf("%d tester completions are recorded after the refusal, want none", got)
	}
}

func TestAStaleEntryRefusalQueuesTheTaskOfTheEntryThePhaseIsOn(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 1)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	var queued int
	if err := h.store.Pool().QueryRow(context.Background(), `select count(*) from outbox
		where kind = 'supervise' and issue = 'LEGION-208' and payload->>'op' = 'start' and payload->>'role' = 'tester'`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("the tester has %d starts queued (%v) before the completion, want none", queued, err)
	}

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Commit: pushedSHA}),
		http.StatusConflict, "HANDOFF_STALE_ENTRY")
	if !strings.HasSuffix(message, ". "+coreworkflow.StaleEntryInstruction) {
		t.Fatalf("the refusal is %q, want it to end with %q", message, coreworkflow.StaleEntryInstruction)
	}
	if _, start := queuedStart(t, h, "LEGION-208", claim.RoleTester); start.Entry != 2 || start.Task != "work this phase entry" {
		t.Fatalf("the tester's queued start is %+v, want the task of entry 2", start)
	}
}

// If this test fails because it is brittle, delete it.
func TestACompletionIsHeldToItsEntryOnlyWhenBothSidesNameOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		row     int64
		serving int64
		refused bool
		says    []string
	}{
		{name: "a daemon upgraded in place: neither side names one"},
		{name: "the row names one, the claim's task was given before the upgrade", row: 2},
		{name: "a row no start has stamped, the claim serves its task's entry", serving: 1},
		{name: "both sides name the entry the phase is on", row: 1, serving: 1},
		{
			name: "the claim serves the entry before this phase's", row: 2, serving: 1, refused: true,
			says: []string{"this completion is of entry 1, which is 1 behind the entry 2 the phase is on"},
		},
		{
			name: "the claim serves an entry the phase has not raised to", row: 1, serving: 2, refused: true,
			says: []string{"this completion is of entry 2 of phase testing of LEGION-208, and the tester's phases row is on entry 1",
				"no task it hands out carries an entry above it"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			if tc.row != 0 {
				seedEntry(t, h, "LEGION-208", claim.RoleTester, tc.row)
			}
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			if tc.serving != 0 {
				takeTask(t, h, tester.token, "outbox:77", "test it again", tc.serving, 1)
			}
			recorder := h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
				Report: tester.report("test", 1)})
			if tc.refused {
				message := refused(t, recorder, http.StatusConflict, "HANDOFF_STALE_ENTRY")
				for _, want := range tc.says {
					if !strings.Contains(message, want) {
						t.Fatalf("the refusal = %q, want it to say %q", message, want)
					}
				}
				if got := recordedCompletions(t, h, claim.RoleTester); got != 0 {
					t.Fatalf("%d tester completions are recorded after the refusal, want none", got)
				}
				return
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("the completion = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
		})
	}
}

func TestAFailedWorkersRestartKeepsTheEntryItStillServes(t *testing.T) {
	t.Parallel()
	h, engine, facts := newEntryHarness(t)
	ctx := context.Background()
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: testProject, Title: "LEGION-208", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}

	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	assertIssuePhase(t, h, phase.Testing)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	testing := takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)

	applyEntryFact(t, h, engine, "claim-failed", intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleTester,
		Reason: "the launch budget ran out", Cause: supervise.CauseLaunchRefused, Budgets: supervise.Budgets{LaunchFailures: 3},
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}})
	assertIssuePhase(t, h, phase.Testing)
	_, restart := queuedStart(t, h, "LEGION-208", claim.RoleTester)
	if restart.Entry != testing {
		t.Fatalf("the restart's start is of entry %d, want the %d the phase handed the tester: a later one reaches the worker that still holds the old task", restart.Entry, testing)
	}
	if got := roleEntry(t, h, "LEGION-208", claim.RoleTester); got != testing {
		t.Fatalf("after the restart the tester stands on entry %d, want the %d its phase handed out", got, testing)
	}

	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}))
	assertIssuePhase(t, h, phase.Reviewing)
	testers := 0
	for _, fact := range facts.recorded() {
		if completed, ok := fact.(intake.HandoffComplete); ok && completed.Role == claim.RoleTester {
			testers++
		}
	}
	if testers != 1 {
		t.Fatalf("the workflow saw %d tester completions, want the one the retried phase reported", testers)
	}
}

func TestABehindCompletionAtTheRecordedHeadIsTaken(t *testing.T) {
	t.Parallel()
	h, _, facts := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	if got := machine.Claim().ServingEntry(claim.RoleTester); got != 1 {
		t.Fatalf("the tester serves entry %d, want the 1 its task carried while the row is on 2", got)
	}
	const original = "d9493f36-131d-49ae-b7ce-a8e4d57aad83"
	generation := seedImportedHandoffClaim(t, h, tester, claim.RoleTester, original)
	complete := func(summary string) *httptest.ResponseRecorder {
		return h.complete(HandoffCompleteRequest{
			GrantID: tester.grant(t), Summary: summary, Verdict: "pass",
			Commit: headSHA, Report: tester.report("test", 1),
		})
	}

	if response := complete("tests pass"); response.Code != http.StatusOK {
		t.Fatalf("imported completion = %d %s; server errors: %v", response.Code, response.Body, h.serverLog.lines("level=ERROR"))
	}

	// The imported launch keeps its original report. Only Dispatch can decide
	// whether it advances the selected task, so the old phase writer stays idle.
	assertIssuePhase(t, h, phase.Testing)
	reports, err := store.ReadTaskWorkflowReports(t.Context(), h.store.Pool(), tester.issue)
	if err != nil || len(reports) != 1 {
		t.Fatalf("the imported completion was not retained once: %+v (%v)", reports, err)
	}
	got := reports[0]
	if got.Attempt != original || got.Session != tester.session || got.Launch != generation ||
		got.Facts.Commit != headSHA || got.Facts.Verdict != "pass" || got.Facts.Summary != "tests pass" {
		t.Fatalf("the retained report changed its original binding or verdict: %+v", got)
	}
	for _, fact := range facts.recorded() {
		if completed, ok := fact.(intake.HandoffComplete); ok && completed.Role == claim.RoleTester {
			t.Fatalf("the imported completion also used the old phase writer: %+v", completed)
		}
	}
	if got := recordedCompletions(t, h, claim.RoleTester); got != 0 {
		t.Fatalf("%d positional completions were recorded for an imported task, want none", got)
	}

	team, err := store.ReserveImportedTaskTeam(t.Context(), h.store.Pool(), tester.issue)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := h.store.ReserveTaskLaunch(t.Context(), claim.TaskLaunch{
		Issue: tester.issue, Task: "default", Attempt: "acad34d4-8a9a-4611-a3b1-be527bb9837e", Launch: 1,
	}, team, tester.token)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.BindTaskProcess(t.Context(), replacement, generation); err != nil {
		t.Fatal(err)
	}
	bound, err := h.store.ReadTaskLaunch(t.Context(), replacement.TaskLaunch, team)
	if err != nil || bound.ProcessGeneration != generation || bound.Session != "" {
		t.Fatalf("replacement before its session is recorded = %+v (%v), want process generation %d and no session", bound, err, generation)
	}
	refused(t, complete("tests pass"), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
	if err := h.store.RecordTaskSession(t.Context(), replacement, tester.session); err != nil {
		t.Fatal(err)
	}
	refused(t, complete("not a report of the replacement"), http.StatusConflict, "HANDOFF_NOT_CURRENT_PHASE")
	held, err := store.ReadTaskWorkflowReports(t.Context(), h.store.Pool(), tester.issue)
	if err != nil || len(held) != 1 || held[0].Attempt != original || held[0].Facts.Summary != "tests pass" {
		t.Fatalf("the refused completion changed the retained report: %+v (%v)", held, err)
	}
}

func giveLegacyHandoffLaunch(t *testing.T, h *harness, worker liveClaim, run record.Run) record.ReportLaunch {
	t.Helper()
	held := h.stored(worker.token)
	if run.Mark != record.RunOpen || run.Kept.ID == "" || run.Entry.Entry != held.ServingEntry(run.Role) ||
		run.Ref.Generation() != held.ServingRun() || held.Session != worker.session {
		t.Fatalf("the original run %+v is not served by %s in session %s", run, worker.token, worker.session)
	}
	launch := record.ReportLaunch{Issue: worker.issue, Run: run.Kept.ID, Launch: held.Generation,
		Claim: string(worker.token), Role: string(run.Role), Session: held.Session,
		BindingID: "c4d17402-3db1-4a93-87d8-f51027385642"}
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, prepared, err := record.PrepareReportLaunch(ctx, tx, launch); err != nil || !prepared {
			return fmt.Errorf("prepare the original report launch: %t, %v", prepared, err)
		}
		if acknowledged, err := record.AcknowledgeReportLaunch(ctx, tx, launch); err != nil || !acknowledged {
			return fmt.Errorf("acknowledge the original report launch: %t, %v", acknowledged, err)
		}
		chosen, given, err := record.ChooseReportLaunch(ctx, tx, launch)
		if err != nil || !given || chosen.BindingID != launch.BindingID {
			return fmt.Errorf("give the original report launch: %+v, %t, %v", chosen, given, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return launch
}

func recaptureLegacyHandoff(t *testing.T, h *harness, launch record.ReportLaunch, handoffID string) {
	t.Helper()
	ctx := t.Context()
	before, err := store.ReadTaskWorkflowImport(ctx, h.store.Pool(), launch.Issue)
	if err != nil || before.ID != "" {
		t.Fatalf("before capture, import = %+v (%v), want no import", before, err)
	}
	// The API fixture uses the current schema. Fold its positional writes
	// back to the earlier shape, then let the migration capture them.
	back, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.Pool().Exec(ctx, back); err != nil {
		t.Fatalf("restore the schema that the import captures: %v", err)
	}
	if _, err := h.store.Migrate(ctx); err != nil {
		t.Fatalf("capture the original run and its receipt: %v", err)
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, h.store.Pool(), launch.Issue)
	if err != nil || stage.ID == "" {
		t.Fatalf("after capture, import = %+v (%v), want the original run", stage, err)
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatal(err)
	}
	source, err = source.WithEndedReports(launch.Issue)
	if err != nil {
		t.Fatalf("read the positional writer's terminal report: %v", err)
	}
	var keptRun bool
	for _, run := range source.Runs {
		if run.ID(launch.Issue) == launch.Run && run.Claim == launch.Claim && run.Role == launch.Role {
			if run.State != "ended" || run.Record.Report != handoffID || run.Record.Session != launch.Session ||
				run.Record.Result != "passed" {
				t.Fatalf("run %s has no terminal report from the original launch: %+v", launch.Run, run)
			}
			keptRun = true
			break
		}
	}
	if !keptRun {
		t.Fatalf("capture lost run %s of %s", launch.Run, launch.Claim)
	}
	var keptReport bool
	for _, phase := range source.Phases {
		if phase.Handoff == handoffID && phase.Claim == launch.Claim && phase.Session == launch.Session &&
			phase.Role == launch.Role && phase.CompletedAt != nil {
			keptReport = true
			break
		}
	}
	if !keptReport {
		t.Fatalf("capture lost accepted report %s from %s in session %s", handoffID, launch.Claim, launch.Session)
	}
	bindings, err := store.ReadLegacyTaskBindings(ctx, h.store.Pool(), launch.Issue)
	if err != nil || len(bindings) != 1 || !bindings[0].Given || bindings[0].ID != launch.BindingID ||
		bindings[0].Run != launch.Run || bindings[0].Claim != launch.Claim ||
		bindings[0].Number != launch.Launch || bindings[0].Session != launch.Session {
		t.Fatalf("retained launch = %+v (%v), want the given launch %+v", bindings, err, launch)
	}
}

func TestABehindCompletionWhoseEntryAMoveBackRaisedIsRefused(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	seedMovedBackEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Commit: headSHA, Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_ENTRY")
	for _, want := range []string{
		"LEGION-208 handed the tester phase testing again: this completion is of entry 1, which is 1 behind the entry 2 the phase is on",
		"this completion is at commit " + headSHA + " while the pull request the record holds is at head " + headSHA,
		"the move that handed the phase out again moved the issue back, which asks for this phase's work to be done again, so no verdict on either head answers for it",
		"nothing was recorded",
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal = %q, want it to say %q", message, want)
		}
	}
	assertIssuePhase(t, h, phase.Testing)
	if got := recordedCompletions(t, h, claim.RoleTester); got != 0 {
		t.Fatalf("%d tester completions are recorded, want none: the core's refusal of a behind entry spends no key", got)
	}
}

func TestABehindCompletionAwayFromTheRecordedHeadIsRefused(t *testing.T) {
	t.Parallel()
	const earlierSHA = "a99e0000000000000000000000000000000000ff"
	for _, tc := range []struct {
		name   string
		commit string
		says   string
	}{
		{
			name: "the commit before the head the record holds", commit: earlierSHA,
			says: "this completion is at commit " + earlierSHA + " while the pull request the record holds is at head " + headSHA,
		},
		{
			name: "no commit at all",
			says: "this completion names no commit while the pull request the record holds is at head " + headSHA,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			seedPullRequest(t, h, "LEGION-208", headSHA)
			seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)

			message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
				Commit: tc.commit, Report: tester.report("test", 1)}), http.StatusConflict, "HANDOFF_STALE_ENTRY")
			for _, want := range []string{
				"LEGION-208 handed the tester phase testing again: this completion is of entry 1, which is 1 behind the entry 2 the phase is on",
				tc.says,
				"nothing was recorded",
			} {
				if !strings.Contains(message, want) {
					t.Fatalf("the refusal = %q, want it to say %q", message, want)
				}
			}
			if got := recordedCompletions(t, h, claim.RoleTester); got != 0 {
				t.Fatalf("%d tester completions are recorded, want none: the core's refusal of a behind entry spends no key", got)
			}
		})
	}
}

func TestABehindCompletionOfAPhaseWithNoRecordIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   phase.Phase
		role claim.Role
	}{
		{name: "retro", at: phase.Retro, role: claim.RoleImplementer},
		{name: "merging", at: phase.Merging, role: claim.RoleMerger},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			seedIssueAt(t, h, "LEGION-208", tc.at)
			seedPullRequest(t, h, "LEGION-208", headSHA)
			seedEntry(t, h, "LEGION-208", tc.role, 2)
			worker := newLiveClaim(t, h, "LEGION-208", tc.role)
			takeTask(t, h, worker.token, "outbox:77", "finish LEGION-208", 1, 1)

			message := refused(t, h.complete(HandoffCompleteRequest{GrantID: worker.grant(t), Summary: "done", Commit: headSHA}),
				http.StatusConflict, "HANDOFF_STALE_ENTRY")
			for _, want := range []string{
				fmt.Sprintf("LEGION-208 handed the %s phase %s again: this completion is of entry 1, which is 1 behind the entry 2 the phase is on", tc.role, tc.at),
				"this phase ends with no handoff record this role writes, so nothing this completion names says which entry's work it is",
				"nothing was recorded",
			} {
				if !strings.Contains(message, want) {
					t.Fatalf("the refusal = %q, want it to say %q", message, want)
				}
			}
			if got := recordedCompletions(t, h, tc.role); got != 0 {
				t.Fatalf("%d %s completions are recorded, want none: the core's refusal of a behind entry spends no key", got, tc.role)
			}
		})
	}
}

func TestTheCurrentEntrysTaskIsDroppedAfterAnAcceptedBehindCompletion(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	wireStepStands(h)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Commit: headSHA, Report: tester.report("test", 1)}))
	assertIssuePhase(t, h, phase.Reviewing)

	conn := connected(h, tester.token)
	deliverPhaseTask(t, h, tester.token, "outbox:78", "test LEGION-208 again", phase.Testing, 2, 1)
	settled(h, tester.token)
	machine, ok := h.supervisor.Machine(tester.token)
	if !ok {
		t.Fatal("no machine for the tester")
	}
	if p := machine.Claim().Pending; p != nil {
		t.Fatalf("the tester holds %+v, want entry 2's task dropped: the issue has left the phase it was queued for", p)
	}
	for _, prompt := range conn.Prompts() {
		if prompt.DeliveryID == "outbox:78" {
			t.Fatalf("entry 2's task was sent as %+v, want it dropped rather than worked a second time", prompt)
		}
	}
}

func TestARepeatOfAnAcceptedBehindCompletionIsAnsweredAsARepeat(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)
	request := HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Commit: headSHA, Report: tester.report("test", 1)}
	completion(t, h.complete(request))
	assertIssuePhase(t, h, phase.Reviewing)

	request.GrantID = tester.grant(t)
	recorder := h.complete(request)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("the repeat = %d: %s, want 409: the first completion was taken and the issue has left testing", recorder.Code, recorder.Body)
	}
	var failure Failure
	decodeInto(t, recorder, &failure)
	switch failure.Code {
	case "HANDOFF_ALREADY_RECORDED", "HANDOFF_NOT_CURRENT_PHASE":
	default:
		t.Fatalf("the repeat of a taken behind completion is refused %s (%q), want HANDOFF_ALREADY_RECORDED or HANDOFF_NOT_CURRENT_PHASE, as the repeat of a level completion is", failure.Code, failure.Error)
	}
	assertIssuePhase(t, h, phase.Reviewing)
}

func TestAFurtherCompletionAfterATakenBehindCompletionIsAnsweredAsChanged(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Testing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	seedEntry(t, h, "LEGION-208", claim.RoleTester, 2)
	tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
	takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Commit: headSHA, Report: tester.report("test", 1)}))
	assertIssuePhase(t, h, phase.Reviewing)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass, record corrected", Verdict: "pass",
		Commit: headSHA, Report: tester.report("test", 2)}), http.StatusConflict, "HANDOFF_RETRY_CHANGED")
	if strings.Contains(message, "owed to this claim") || strings.Contains(message, "queued the task") {
		t.Fatalf("the refusal = %q, want no task named as owed: the issue has left testing and the tester's answer stands", message)
	}
	assertIssuePhase(t, h, phase.Reviewing)
}

func TestArchitectUnchangedByItsCompletionAtAdmitted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		served int64
		code   string
	}{
		{name: "behind its entry at admitted", at: phase.Admitted, served: 1, code: "ACCEPTANCE_IS_SIGN_OFF"},
		{name: "level with its entry at admitted", at: phase.Admitted, served: 2, code: "ACCEPTANCE_IS_SIGN_OFF"},
		{name: "behind its entry at accepting", at: phase.Accepting, served: 1, code: "ACCEPTANCE_IS_SIGN_OFF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			seedIssueAt(t, h, "LEGION-208", tc.at)
			seedEntry(t, h, "LEGION-208", claim.RoleArchitect, 2)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			takeTask(t, h, architect.token, "outbox:77", "architect LEGION-208", tc.served, 1)

			refused(t, h.complete(HandoffCompleteRequest{GrantID: architect.grant(t), Summary: "spec written"}), http.StatusConflict, tc.code)
			assertIssuePhase(t, h, tc.at)
			if entry := roleEntry(t, h, "LEGION-208", claim.RoleArchitect); entry != 2 {
				t.Fatalf("the architect's row is on entry %d after the refusal, want 2, where it stood", entry)
			}
		})
	}
}

func newEntryHarness(t *testing.T) (*harness, *workflow.Engine, *factRecorder) {
	t.Helper()
	return newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
}

func applyEntryFact(t *testing.T, h *harness, engine *workflow.Engine, id string, fact intake.Fact) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "test", id, fact, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s (%T) = %+v, %v; want it taken", id, fact, result.Refusal, err)
	}
}

func roleEntry(t *testing.T, h *harness, issue string, role claim.Role) int64 {
	t.Helper()
	if role != claim.RoleArchitect {
		return entryRunOf(t, h, issue, role).Entry.Entry
	}
	var entry int64
	if err := h.store.Pool().QueryRow(context.Background(),
		"select entry from phases where issue = $1 and role = $2", issue, string(role)).Scan(&entry); err != nil {
		t.Fatalf("read the %s's entry on %s: %v", role, issue, err)
	}
	return entry
}

func assertIssuePhase(t *testing.T, h *harness, want phase.Phase) {
	t.Helper()
	var got phase.Phase
	if err := h.store.Pool().QueryRow(context.Background(), "select phase from issues where key = 'LEGION-208'").Scan(&got); err != nil {
		t.Fatalf("read the phase: %v", err)
	}
	if got != want {
		t.Fatalf("the issue is in %s, want %s", got, want)
	}
}

func seedEntry(t *testing.T, h *harness, issue string, role claim.Role, entry int64) {
	t.Helper()
	putEntry(t, h, issue, role, entry, false)
}

func seedMovedBackEntry(t *testing.T, h *harness, issue string, role claim.Role, entry int64) {
	t.Helper()
	putEntry(t, h, issue, role, entry, true)
}

func putEntry(t *testing.T, h *harness, issue string, role claim.Role, entry int64, movedBack bool) {
	t.Helper()
	ctx := context.Background()
	task := ""
	if entry > 0 {
		task = "work this phase entry"
	}
	row := record.PhaseRow{Issue: issue, Role: role, Claim: claim.Token(string(role) + "-claim")}
	if role == claim.RoleArchitect {
		row.Entry, row.EntryTask = entry, task
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, row)
	}); err != nil {
		t.Fatalf("put the %s's row of %s on entry %d: %v", role, issue, entry, err)
	}
	if role != claim.RoleArchitect && entry > 0 {
		seedEntryRun(t, h, issue, role, record.RunEntry{Entry: entry, Task: task, MovedBack: movedBack})
	}
}

func queuedStart(t *testing.T, h *harness, issue string, role claim.Role) (int64, record.SuperviseRequest) {
	t.Helper()
	var id int64
	var payload []byte
	err := h.store.Pool().QueryRow(context.Background(), `select id, payload from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2
			and coalesce(payload->>'task', '') <> ''
		order by id desc limit 1`, issue, string(role)).Scan(&id, &payload)
	if err != nil {
		t.Fatalf("read the %s's queued start on %s: %v", role, issue, err)
	}
	var request record.SuperviseRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatalf("decode the %s's start: %v", role, err)
	}
	return id, request
}

func takeStart(t *testing.T, h *harness, token claim.Token, issue string, role claim.Role) int64 {
	t.Helper()
	row, start := queuedStart(t, h, issue, role)
	if start.Entry == 0 {
		t.Fatalf("the %s's start on %s is of no entry: %+v", role, issue, start)
	}
	takeTask(t, h, token, fmt.Sprintf("outbox:%d", row), start.Task, start.Entry, start.Generation)
	return start.Entry
}

func takeTask(t *testing.T, h *harness, token claim.Token, id, task string, entry int64, generation uint64) {
	t.Helper()
	queueTask(t, h, token, id, task, entry, generation)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: token, DeliveryID: id}); err != nil {
		t.Fatalf("start the turn of %s: %v", token, err)
	}
}

func queueTask(t *testing.T, h *harness, token claim.Token, id, task string, entry int64, generation uint64) {
	t.Helper()
	deliverPhaseTask(t, h, token, id, task, "", entry, generation)
}

func recordedCompletions(t *testing.T, h *harness, role claim.Role) int {
	t.Helper()
	var stored int
	if err := h.store.Pool().QueryRow(context.Background(),
		"select count(*) from processed_events where event_id like $1", "handoff:LEGION-208:%:"+string(role)+":%").Scan(&stored); err != nil {
		t.Fatalf("count the recorded %s completions: %v", role, err)
	}
	return stored
}

func wireStepStands(h *harness) {
	h.supervisor.deps.StepStands = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		stands := true
		err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(ctx, tx, c.Issue)
			if err != nil || issue == nil {
				return err
			}
			generation := d.Generation
			switch {
			case generation == 0:
				generation = issue.Generation
			case generation != issue.Generation:
				stands = false
				return nil
			}
			stands, err = records.StepStands(ctx, tx, c.Issue, generation, c.Token, d.Phase, "")
			return err
		})
		return stands, err
	}
}

func deliverPhaseTask(t *testing.T, h *harness, token claim.Token, id, task string, p phase.Phase, entry int64, generation uint64) {
	t.Helper()
	ctx := context.Background()
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	if machine.Claim().State == supervise.StateWorking {
		if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
			t.Fatalf("end the turn of %s: %v", token, err)
		}
	}
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: token, Task: task, ID: id,
		Phase: p, Generation: generation, Entry: entry}); err != nil {
		t.Fatalf("deliver %s to %s: %v", id, token, err)
	}
}

func TestACompletionCarriesTheEntryItsClaimServes(t *testing.T) {
	t.Parallel()
	for _, row := range []int64{2, 1} {
		t.Run(fmt.Sprintf("the row on %d", row), func(t *testing.T) {
			h, _, facts := newEntryHarness(t)
			seedIssueAt(t, h, "LEGION-208", phase.Testing)
			seedPullRequest(t, h, "LEGION-208", headSHA)
			seedEntry(t, h, "LEGION-208", claim.RoleTester, row)
			tester := newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
			takeTask(t, h, tester.token, "outbox:77", "test LEGION-208", 1, 1)

			completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
				Commit: headSHA, Report: tester.report("test", 1)}))

			var entries []int64
			for _, fact := range facts.recorded() {
				if completed, ok := fact.(intake.HandoffComplete); ok && completed.Role == claim.RoleTester {
					entries = append(entries, completed.Entry)
				}
			}
			if len(entries) != 1 || entries[0] != 1 {
				t.Fatalf("the tester's completions carried the entries %v, want the one completion's 1, the entry its claim serves", entries)
			}
		})
	}
}
