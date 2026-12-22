package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// completionRetroPhaseRun records the retro phase work a retained-turn fixture says it worked.
// The task identity is read from the stored plan and StartRun supplies the run reference.
func completionRetroPhaseRun(t *testing.T, h *harness, worker liveClaim) {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, worker.issue)
		if err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, worker.issue, issue.Generation)
		if err != nil {
			return err
		}
		task, found := stored.MergingTask()
		if !found {
			t.Fatal("the retained retro phase has no stored task")
		}
		_, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, worker.issue, issue.Generation, task),
			record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{Claim: worker.token, StartedAt: retroStepStartedAt,
				Entry: record.RunEntry{Entry: 1}, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task, Kind: record.PlaceRetro, Role: string(claim.RoleImplementer),
						Agent: string(worker.token), Generation: issue.Generation, StartedAt: &retroStepStartedAt}
				}})
		return err
	}); err != nil {
		t.Fatalf("record the retained retro phase run: %v", err)
	}
}

// An after-close retro has no workflow phase or stored step run. Its descriptor routes the rated
// call to RetroReport independently of the omitted completionPhase.
func TestTheClaimedRecordDescribesAnAfterCloseRetroWithoutChangingItsCompletionPhase(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	worker, run := newRetroAfterCloseClaim(t, h)
	handler := completionMetadataHandler(h, worker.issue)
	current := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, current, "")
	wantCompletionRetroReport(t, current, "true")
	if string(current["phase"]) != `"done"` {
		t.Fatalf("issue phase = %s, want done: no metadata changes the workflow standing", current["phase"])
	}

	legacy := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, entryNumber(completionPhaseContract)-1)
	wantCompletionPhase(t, legacy, "")
	wantCompletionRetroReport(t, legacy, "")
	current = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, current, "")
	wantCompletionRetroReport(t, current, "true")

	unrated := retroReportBy(worker.grant(t))
	unrated.PlanRating, unrated.PlanReason = nil, nil
	refused(t, h.complete(unrated), http.StatusBadRequest, "PLAN_RATING_REQUIRED")
	if retro := runRetroRow(t, h, worker.issue, run); !retro.Open() {
		t.Fatalf("retro after the unrated call = %+v, want it still open", retro)
	}
	if got := ratedStepRecords(t, h, worker.issue); got != 0 {
		t.Fatalf("rated step records before the report = %d, want none", got)
	}
	assertIssuePhase(t, h, phase.Done)

	completion(t, h.complete(retroReportBy(worker.grant(t))))
	if got := ratedStepRecords(t, h, worker.issue); got != 1 {
		t.Fatalf("rated step records = %d, want the retro's one rating", got)
	}
	if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil || retro.EndedBy != record.RetroEndReport {
		t.Fatalf("retro = %+v, want its report recorded", retro)
	}
	assertIssuePhase(t, h, phase.Done)
	if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
		t.Fatalf("phase-completion keys = %q, want none for the no-phase report", keys)
	}
}

func TestTheClaimedRecordKeepsARatedRetroReplayMarkedAfterItsReport(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	worker, run := newRetroAfterCloseClaim(t, h)
	completion(t, h.complete(retroReportBy(worker.grant(t))))
	machine, found := h.supervisor.Machine(worker.token)
	if !found {
		t.Fatal("the retro's claim has no supervised machine")
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatalf("retire the confirmed retro delivery: %v", err)
	}
	var stored supervise.Claim
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = store.ClaimTx(ctx, tx, worker.token)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if stored.ServingRetroRun != supervise.RetroRun(run) {
		t.Fatalf("stored retro marker = %d, want %d after the report and turn end", stored.ServingRetroRun, run)
	}
	handler := completionMetadataHandler(h, worker.issue)
	body := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, body, "")
	wantCompletionRetroReport(t, body, "true")
	refused(t, h.complete(retroReportBy(worker.grant(t))), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil || retro.EndedBy != record.RetroEndReport || retro.Outcome != record.RetroOutcomePassed {
		t.Fatalf("retro after the replay = %+v, want its first report unchanged", retro)
	}
	if got := ratedStepRecords(t, h, worker.issue); got != 1 {
		t.Fatalf("rated step records after the replay = %d, want the first rating alone", got)
	}
	assertIssuePhase(t, h, phase.Done)
	if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
		t.Fatalf("phase-completion keys after the replay = %q, want none", keys)
	}
}

func TestAnUnratedReportWithCompletionRetroMetadataTakesThePhaseRefusalRoute(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	worker, run := newRetroAfterCloseClaim(t, h)
	completion(t, h.complete(retroReportBy(worker.grant(t))))
	handler := completionMetadataHandler(h, worker.issue)
	body := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, body, "")
	wantCompletionRetroReport(t, body, "true")

	unrated := retroReportBy(worker.grant(t))
	unrated.PlanRating, unrated.PlanReason = nil, nil
	refused(t, h.complete(unrated), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
	if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil || retro.EndedBy != record.RetroEndReport || retro.Outcome != record.RetroOutcomePassed {
		t.Fatalf("retro after the unrated call = %+v, want its report unchanged", retro)
	}
	if got := ratedStepRecords(t, h, worker.issue); got != 1 {
		t.Fatalf("rated step records after the unrated call = %d, want the retro's rating alone", got)
	}
	assertIssuePhase(t, h, phase.Done)
	if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
		t.Fatalf("refused phase-completion keys = %q, want none", keys)
	}
}

// The workflow, not the route, refuses a rating outside the retro, inside the fact's transaction.
// The harness's fact recorder runs beside the engine and logs that attempt whatever the engine
// answers (intake.ApplyHandlers), so it is no evidence of an effect. What the refusal must leave
// is persisted: no completion on the implementer's row, the issue still in implementing, no rated
// step record, and no processed key of the completion (completionKeys).
func TestARatingWithoutAServedRetroHasFalseCompletionMetadata(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	const key = "LEGION-208"
	seedIssueAt(t, h, key, phase.Implementing)
	worker := newLiveClaim(t, h, key, claim.RoleImplementer)
	seedPullRequest(t, h, key, headSHA)
	handler := completionMetadataHandler(h, key)
	body := recordNaming(t, handler, "192.0.2.1:1", key, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, body, "implementing")
	wantCompletionRetroReport(t, body, "false")

	rated := completionOf(t, worker, "implement", headSHA, 1)
	rating, reason := retroRating, retroReason
	rated.PlanRating, rated.PlanReason = &rating, &reason
	refused(t, h.complete(rated), http.StatusBadRequest, "PLAN_RATING_UNEXPECTED")
	if row := phaseRowOf(t, h, key, claim.RoleImplementer); row != nil && row.Completed() {
		t.Fatalf("the implementer's row after the refusal = %+v, want no completion recorded", *row)
	}
	assertIssuePhase(t, h, phase.Implementing)
	if records := ratedStepRecords(t, h, key); records != 0 {
		t.Fatalf("rated step records after the refusal = %d, want none", records)
	}
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("refused phase-completion keys = %q, want none", keys)
	}

	t.Run("a parent held for its open children", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		seedTree(t, h, key, "LEGION-209")
		seedIssueAt(t, h, key, phase.Implementing)
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			issue.Phase = phase.AwaitingChildren
			issue.ChildrenWait = &record.ChildrenWait{
				Owner: storedTaskID(t, tx, records, key, issue.Generation, "default"),
				Start: phase.Implementing, Task: "Continue " + key + ". Phase: implementing.",
				Reason: "its children are open", Since: retroStepStartedAt, Children: []string{"LEGION-209"},
			}
			return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.AwaitingChildren})
		}); err != nil {
			t.Fatalf("hold the parent's start for its children: %v", err)
		}
		worker := newLiveClaim(t, h, key, claim.RoleImplementer)
		stored, found, err := h.store.ReadClaim(context.Background(), worker.token)
		if err != nil || !found {
			t.Fatalf("read the parent's claim: found %t, error %v", found, err)
		}
		if stored.ServingRetro() != 0 {
			t.Fatalf("the parent's claim serves retro run %d, want none", stored.ServingRetro())
		}
		handler := completionMetadataHandler(h, key)
		body := recordNaming(t, handler, "192.0.2.1:1", key, worker.token, DaemonAPIVersion())
		wantCompletionPhase(t, body, "implementing")
		wantCompletionRetroReport(t, body, "false")
		refused(t, h.complete(retroReportBy(worker.grant(t))), http.StatusBadRequest, "MISSING_FIELD")
		issue := readIssue(t, h, key)
		if issue == nil || issue.Phase != phase.AwaitingChildren || issue.ChildrenWait == nil ||
			issue.ChildrenWait.Start != phase.Implementing || len(issue.ChildrenWait.Children) != 1 || issue.ChildrenWait.Children[0] != "LEGION-209" {
			t.Fatalf("parent after the refused report = %+v, want its start still held for LEGION-209", issue)
		}
		if row := phaseRowOf(t, h, key, claim.RoleImplementer); row != nil && row.Completed() {
			t.Fatalf("the parent's implementer row = %+v, want no completion", *row)
		}
		if got := ratedStepRecords(t, h, key); got != 0 {
			t.Fatalf("the parent's rated step records = %d, want none", got)
		}
		if keys := completionKeys(t, h, key); len(keys) != 0 {
			t.Fatalf("the parent's phase-completion keys = %q, want none", keys)
		}
	})
}

func TestTheRetroDescriptorSurvivesAClaimWithNoTaskOfItsPlan(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	worker, run := newRetroBesideMergeClaim(t, h)
	// The claim worked task a, which a later plan version removed while its retro stayed open.
	// writeVersion never leaves that state, since it ends the retro of a task a version removes,
	// so the test writes it by hand. Its stored run, not a phases row or the remaining merge
	// task, keeps that completion outside the current plan. record.Store.DeleteTasks removes only
	// a waiting task, so task a is moved back to waiting at no act first.
	ranStep(t, h, worker.issue, "a", 1, worker.token, false)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, worker.issue, 1, "a"), record.TaskPlace{}, record.TaskWaiting); err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, worker.issue, 1, []string{"a"}); err != nil {
			return err
		}
		return records.PutPlan(ctx, tx, record.PlanVersion{Issue: worker.issue, Generation: 1, Version: 2,
			ArtifactID: "replacement-plan", Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: retroStepStartedAt},
			[]record.PlanTask{{Issue: worker.issue, Generation: 1, Task: "b", PlanVersion: 2, State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceMerge}}},
			[]record.PlanStep{{Issue: worker.issue, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation"}})
	}); err != nil {
		t.Fatalf("replace the claim's previous task: %v", err)
	}
	handler := completionMetadataHandler(h, worker.issue)
	body := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, body, "")
	wantCompletionRetroReport(t, body, "true")
	legacy := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, entryNumber(completionPhaseContract)-1)
	wantCompletionPhase(t, legacy, "")
	wantCompletionRetroReport(t, legacy, "")
	body = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, body, "")
	wantCompletionRetroReport(t, body, "true")

	unrated := retroReportBy(worker.grant(t))
	unrated.PlanRating, unrated.PlanReason = nil, nil
	refused(t, h.complete(unrated), http.StatusBadRequest, "PLAN_RATING_REQUIRED")
	if retro := runRetroRow(t, h, worker.issue, run); !retro.Open() {
		t.Fatalf("retro after the unrated call = %+v, want it still open", retro)
	}
	if got := ratedStepRecords(t, h, worker.issue); got != 0 {
		t.Fatalf("rated step records after the refusal = %d, want none", got)
	}
	completion(t, h.complete(retroReportBy(worker.grant(t))))
	if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil || retro.EndedBy != record.RetroEndReport || retro.Outcome != record.RetroOutcomePassed {
		t.Fatalf("retro = %+v, want its report recorded without a selected phase", retro)
	}
	if got := ratedStepRecords(t, h, worker.issue); got != 1 {
		t.Fatalf("rated step records = %d, want the retro's one rating", got)
	}
	assertIssuePhase(t, h, phase.Merging)
	if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
		t.Fatalf("phase-completion keys = %q, want none for the no-phase report", keys)
	}
}

func TestTheClaimedRecordDescribesARetroBesideTheMergeAndItsLaterReports(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "merging"
		if held {
			name = "held from merging"
		}
		t.Run(name, func(t *testing.T) {
			h, engine, _ := newEntryHarness(t)
			worker, run := newRetroBesideMergeClaim(t, h)
			ranStep(t, h, worker.issue, "a", 1, worker.token, false)
			stands, completionPhase := phase.Merging, "implementing"
			if held {
				applyEntryFact(t, h, engine, "merger-failed", intake.ClaimFailed{
					Issue: worker.issue, Role: claim.RoleMerger, Reason: "the merger's process died",
				})
				issue := readIssue(t, h, worker.issue)
				if issue == nil || issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Merging {
					t.Fatalf("issue after the merger's claim failed = %+v, want held from merging", issue)
				}
				stands = phase.Held
			}
			handler := completionMetadataHandler(h, worker.issue)
			body := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
			wantCompletionPhase(t, body, completionPhase)
			wantCompletionRetroReport(t, body, "true")

			unrated := retroReportBy(worker.grant(t))
			unrated.PlanRating, unrated.PlanReason = nil, nil
			refused(t, h.complete(unrated), http.StatusBadRequest, "PLAN_RATING_REQUIRED")
			if retro := runRetroRow(t, h, worker.issue, run); !retro.Open() {
				t.Fatalf("retro before the rated report = %+v, want it still open", retro)
			}
			if got := ratedStepRecords(t, h, worker.issue); got != 0 {
				t.Fatalf("rated step records before the report = %d, want none", got)
			}
			assertIssuePhase(t, h, stands)
			if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
				t.Fatalf("phase-completion keys before the report = %q, want none", keys)
			}

			assertReported := func() {
				t.Helper()
				if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil ||
					retro.EndedBy != record.RetroEndReport || retro.Outcome != record.RetroOutcomePassed {
					t.Fatalf("retro = %+v, want its first report recorded", retro)
				}
				if got := ratedStepRecords(t, h, worker.issue); got != 1 {
					t.Fatalf("rated step records = %d, want the first rating alone", got)
				}
				assertIssuePhase(t, h, stands)
				if held {
					if issue := readIssue(t, h, worker.issue); issue.Hold == nil || issue.Hold.From != phase.Merging {
						t.Fatalf("hold after the report = %+v, want held from merging", issue.Hold)
					}
				}
				if row := phaseRowOf(t, h, worker.issue, claim.RoleImplementer); row != nil && row.Completed() {
					t.Fatalf("implementer row = %+v, want no phase completion", *row)
				}
				if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
					t.Fatalf("phase-completion keys = %q, want none", keys)
				}
			}
			completion(t, h.complete(retroReportBy(worker.grant(t))))
			assertReported()

			machine, found := h.supervisor.Machine(worker.token)
			if !found {
				t.Fatal("the retro's claim has no supervised machine")
			}
			if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
				t.Fatalf("retire the confirmed retro delivery: %v", err)
			}
			stored, found, err := h.store.ReadClaim(context.Background(), worker.token)
			if err != nil || !found {
				t.Fatalf("read the retro's stored claim: found %t, error %v", found, err)
			}
			if stored.ServingRetroRun != supervise.RetroRun(run) || stored.Pending != nil {
				t.Fatalf("stored retro run = %d, pending = %+v, want retained run %d and no pending delivery", stored.ServingRetroRun, stored.Pending, run)
			}
			body = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
			wantCompletionPhase(t, body, completionPhase)
			wantCompletionRetroReport(t, body, "true")
			refused(t, h.complete(retroReportBy(worker.grant(t))), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			assertReported()

			body = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
			wantCompletionPhase(t, body, completionPhase)
			wantCompletionRetroReport(t, body, "true")
			unrated.GrantID = worker.grant(t)
			// Unlike done, these phase routes require the implementer's commit. The retained
			// retro marker must not turn an unrated call into another retro report.
			refused(t, h.complete(unrated), http.StatusBadRequest, "MISSING_FIELD")
			assertReported()
		})
	}
}

func TestTheRetroEntryFallbackEndsWithItsReport(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	// Unlike a newly opened no-phase retro, this retained phase worked a task before the close.
	seedTaskPlan(t, h, "LEGION-208", taskStanding{task: "a"})
	worker, run := newRetroAfterCloseClaim(t, h)
	completionRetroPhaseRun(t, h, worker)
	machine := worker.worksTask(t, supervise.RequestDeliver{
		ID: "outbox:retained-retro-entry", Task: "the retro's phase task retained at the close",
		Generation: run, Entry: 1, Phase: phase.Retro,
	})
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
		t.Fatalf("retire the retained phase delivery: %v", err)
	}
	// This is a retro phase already running at the close, rather than a task carrying RetroRun.
	if _, err := h.store.Pool().Exec(context.Background(),
		"update run_retros set entry = 1 where issue = $1 and generation = $2", worker.issue, int64(run)); err != nil {
		t.Fatalf("record the retro's retained phase entry: %v", err)
	}
	stored, found, err := h.store.ReadClaim(context.Background(), worker.token)
	if err != nil || !found {
		t.Fatalf("read the retained claim: found %t, error %v", found, err)
	}
	if stored.ServingRetroRun != 0 || stored.ServingRetro() != 0 || stored.Pending != nil ||
		stored.ServingRun() != run || stored.ServingEntry(claim.RoleImplementer) != 1 {
		t.Fatalf("retained claim = %+v, want only run %d and phase entry 1, with no retro marker", stored, run)
	}
	if retro := runRetroRow(t, h, worker.issue, run); !retro.Open() || retro.Entry != 1 || retro.Agent != worker.token {
		t.Fatalf("retro = %+v, want the open retro of the claim's retained entry", retro)
	}
	handler := completionMetadataHandler(h, worker.issue)
	body := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, body, "retro")
	wantCompletionRetroReport(t, body, "true")
	unrated := retroReportBy(worker.grant(t))
	unrated.PlanRating, unrated.PlanReason = nil, nil
	refused(t, h.complete(unrated), http.StatusBadRequest, "PLAN_RATING_REQUIRED")
	if retro := runRetroRow(t, h, worker.issue, run); !retro.Open() {
		t.Fatalf("retro after the unrated call = %+v, want it still open", retro)
	}
	if got := ratedStepRecords(t, h, worker.issue); got != 0 {
		t.Fatalf("rated step records before the report = %d, want none", got)
	}
	completion(t, h.complete(retroReportBy(worker.grant(t))))
	body = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
	wantCompletionPhase(t, body, "retro")
	wantCompletionRetroReport(t, body, "false")
	refused(t, h.complete(retroReportBy(worker.grant(t))), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
	if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil ||
		retro.EndedBy != record.RetroEndReport || retro.Outcome != record.RetroOutcomePassed {
		t.Fatalf("retro after the replay = %+v, want its first report unchanged", retro)
	}
	if got := ratedStepRecords(t, h, worker.issue); got != 1 {
		t.Fatalf("rated step records after the replay = %d, want the first rating alone", got)
	}
	assertIssuePhase(t, h, phase.Done)
	if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
		t.Fatalf("phase-completion keys after the replay = %q, want none", keys)
	}
}

func TestTheRetroDescriptorDoesNotAuthorizeTheNextCompletion(t *testing.T) {
	t.Run("an expired retro retains its marker", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		worker, run := newRetroAfterCloseClaim(t, h)
		handler := completionMetadataHandler(h, worker.issue)
		body := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
		wantCompletionPhase(t, body, "")
		wantCompletionRetroReport(t, body, "true")
		machine, found := h.supervisor.Machine(worker.token)
		if !found {
			t.Fatal("the retro's claim has no supervised machine")
		}
		if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
			t.Fatalf("retire the expiring retro's delivery: %v", err)
		}
		retro := runRetroRow(t, h, worker.issue, run)
		if retro.BoundAt == nil {
			t.Fatal("the open retro has no bound")
		}
		if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			_, _, err := record.NewStore().EndRetroAfterClose(ctx, tx, worker.issue, run, *retro.BoundAt,
				record.RetroOutcomeStopped, record.RetroEndBound)
			return err
		}); err != nil {
			t.Fatalf("end the retro at its bound: %v", err)
		}
		stored, found, err := h.store.ReadClaim(context.Background(), worker.token)
		if err != nil || !found {
			t.Fatalf("read the expired retro's claim: found %t, error %v", found, err)
		}
		if stored.ServingRetro() != supervise.RetroRun(run) {
			t.Fatalf("expired retro's served marker = %d, want run %d", stored.ServingRetro(), run)
		}
		body = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
		wantCompletionPhase(t, body, "")
		wantCompletionRetroReport(t, body, "true")
		refused(t, h.complete(retroReportBy(worker.grant(t))), http.StatusConflict, "RETRO_NOT_OPEN")
		if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil ||
			!retro.EndedAt.Equal(*retro.BoundAt) || retro.Outcome != record.RetroOutcomeStopped || retro.EndedBy != record.RetroEndBound {
			t.Fatalf("expired retro after the report = %+v, want its bound stop unchanged", retro)
		}
		if got := ratedStepRecords(t, h, worker.issue); got != 0 {
			t.Fatalf("rated step records after expiry = %d, want none", got)
		}
		assertIssuePhase(t, h, phase.Done)
		if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
			t.Fatalf("phase-completion keys after expiry = %q, want none", keys)
		}
	})

	t.Run("a new phase task clears a reported retro's marker", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		worker, run := newRetroAfterCloseClaim(t, h)
		completion(t, h.complete(retroReportBy(worker.grant(t))))
		handler := completionMetadataHandler(h, worker.issue)
		body := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
		wantCompletionPhase(t, body, "")
		wantCompletionRetroReport(t, body, "true")
		machine := worker.worksTask(t, supervise.RequestDeliver{
			ID: "outbox:phase-after-retro-report", Task: "the next phase task",
			Generation: run, Entry: 1, Phase: phase.Implementing,
		})
		if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
			t.Fatalf("retire the confirmed phase delivery: %v", err)
		}
		stored, found, err := h.store.ReadClaim(context.Background(), worker.token)
		if err != nil || !found {
			t.Fatalf("read the claim after its phase task: found %t, error %v", found, err)
		}
		if stored.ServingRetroRun != 0 || stored.ServingRetro() != 0 {
			t.Fatalf("stored retro marker = %d, served retro = %d, want both cleared", stored.ServingRetroRun, stored.ServingRetro())
		}
		// The GET above served true. This POST must take the current done-issue route,
		// not the retained-marker replay route.
		refused(t, h.complete(retroReportBy(worker.grant(t))), http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
		body = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
		wantCompletionPhase(t, body, "")
		wantCompletionRetroReport(t, body, "false")
		if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil ||
			retro.EndedBy != record.RetroEndReport || retro.Outcome != record.RetroOutcomePassed {
			t.Fatalf("retro after its marker cleared = %+v, want its first report unchanged", retro)
		}
		if got := ratedStepRecords(t, h, worker.issue); got != 1 {
			t.Fatalf("rated step records after the marker cleared = %d, want the first rating alone", got)
		}
		assertIssuePhase(t, h, phase.Done)
		if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
			t.Fatalf("phase-completion keys after the marker cleared = %q, want none", keys)
		}
	})

	t.Run("a retro task is served after a false descriptor was read", func(t *testing.T) {
		h, _, _ := newEntryHarness(t)
		worker, run := newRetroBesideMergeClaim(t, h)
		completionRetroPhaseRun(t, h, worker)
		machine := worker.worksTask(t, supervise.RequestDeliver{
			ID: "outbox:phase-before-record-read", Task: "the preceding phase task",
			Generation: run, Entry: 1, Phase: phase.Retro,
		})
		if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: worker.token}); err != nil {
			t.Fatalf("retire the preceding phase delivery: %v", err)
		}
		stored, found, err := h.store.ReadClaim(context.Background(), worker.token)
		if err != nil || !found {
			t.Fatalf("read the claim before the record GET: found %t, error %v", found, err)
		}
		if stored.ServingRetroRun != 0 || stored.ServingRetro() != 0 {
			t.Fatalf("claim before the GET serves retro run %d with stored marker %d, want neither", stored.ServingRetro(), stored.ServingRetroRun)
		}
		handler := completionMetadataHandler(h, worker.issue)
		body := recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
		wantCompletionPhase(t, body, "retro")
		wantCompletionRetroReport(t, body, "false")
		worker.worksTask(t, supervise.RequestDeliver{
			ID: "outbox:retro-after-record-read", Task: retroTaskOf(worker.issue),
			Generation: run, RetroRun: supervise.RetroRun(run),
		})
		rated := retroReportBy(worker.grant(t))
		rated.Commit = headSHA
		// The POST recomputes the served state. In the workflow, the retro route takes
		// this report and ignores its commit; a stale GET need not lead to a refusal.
		completion(t, h.complete(rated))
		body = recordNaming(t, handler, "192.0.2.1:1", worker.issue, worker.token, DaemonAPIVersion())
		wantCompletionPhase(t, body, "retro")
		wantCompletionRetroReport(t, body, "true")
		if retro := runRetroRow(t, h, worker.issue, run); retro.EndedAt == nil ||
			retro.EndedBy != record.RetroEndReport || retro.Outcome != record.RetroOutcomePassed {
			t.Fatalf("retro served after the GET = %+v, want its report recorded", retro)
		}
		if got := ratedStepRecords(t, h, worker.issue); got != 1 {
			t.Fatalf("rated step records after the changed serving = %d, want the retro's one rating", got)
		}
		assertIssuePhase(t, h, phase.Merging)
		if row := phaseRowOf(t, h, worker.issue, claim.RoleImplementer); row != nil && (row.Completed() || row.HandoffCommit != "") {
			t.Fatalf("implementer row after the retro report = %+v, want no phase completion or commit", *row)
		}
		if keys := completionKeys(t, h, worker.issue); len(keys) != 0 {
			t.Fatalf("phase-completion keys after the changed serving = %q, want none", keys)
		}
	})
}
