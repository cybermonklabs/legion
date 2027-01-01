package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

var retroStepStartedAt = time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)

const (
	retroRating = 4
	retroReason = "The plan named the tests the change needed before the code."
)

func seedRetroAfterClose(t *testing.T, h *harness, key string, agent claim.Token, entry int64) uint64 {
	t.Helper()
	run := issueGeneration(t, h, key)
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, key, run, key, retroStepStartedAt.Add(-24*time.Hour), true); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, key, run, retroStepStartedAt); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(ctx, tx, key, run, key, retroStepStartedAt.Add(time.Minute), agent, entry)
	}); err != nil {
		t.Fatalf("open the retro after the close of %s: %v", key, err)
	}
	return run
}

func (c liveClaim) worksRetro(t *testing.T, run uint64) {
	t.Helper()
	machine := c.worksTask(t, supervise.RequestDeliver{Task: retroTaskOf(c.issue), ID: fmt.Sprintf("outbox:retro:%s:%d", c.token, run),
		Generation: issueGeneration(t, c.h, c.issue), RetroRun: supervise.RetroRun(run)})
	if got := machine.Claim().ServingRetro(); got != supervise.RetroRun(run) {
		t.Fatalf("the claim serves retro run %d, want run %d", got, run)
	}
}

func retroTaskOf(key string) string {
	return fmt.Sprintf("Continue %s. Issue: %s. Phase: retro.", key, key)
}

func retroReportBy(grant string) HandoffCompleteRequest {
	rating, reason := retroRating, retroReason
	return HandoffCompleteRequest{GrantID: grant, Summary: "the retro of the closed run", PlanRating: &rating, PlanReason: &reason}
}

func ratedReport(key string, agent claim.Token, run uint64) intake.RetroReport {
	return intake.RetroReport{Issue: key, Claim: agent, Generation: run, PlanRating: &record.PlanRating{Rating: retroRating, Reason: retroReason}}
}

func oneRetroReport(got []intake.Fact, want intake.RetroReport) bool {
	return len(got) == 1 && reflect.DeepEqual(got[0], intake.Fact(want))
}

func lastRetroReport(t *testing.T, facts *factRecorder) intake.RetroReport {
	t.Helper()
	recorded := facts.recorded()
	if len(recorded) == 0 {
		t.Fatal("no fact reached the intake")
	}
	fact, ok := recorded[len(recorded)-1].(intake.RetroReport)
	if !ok {
		t.Fatalf("the fact recorded is %T, want a retro report", recorded[len(recorded)-1])
	}
	return fact
}

func newRetroAfterCloseClaim(t *testing.T, h *harness) (liveClaim, uint64) {
	t.Helper()
	return newRetroAfterCloseClaimOf(t, h, "LEGION-208")
}

// newRetroAfterCloseClaimOf closes key and has its implementer serve the
// retro after that close.
func newRetroAfterCloseClaimOf(t *testing.T, h *harness, key string) (liveClaim, uint64) {
	t.Helper()
	seedIssueAt(t, h, key, phase.Done)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	run := seedRetroAfterClose(t, h, key, implementer.token, 0)
	implementer.worksRetro(t, run)
	return implementer, run
}

func seedRetroStepRun(t *testing.T, h *harness, worker liveClaim, generation uint64, task string, ended bool) record.StepRef {
	t.Helper()
	var ref record.StepRef
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, worker.issue, generation, task),
			record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{Claim: worker.token, StartedAt: retroStepStartedAt,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(worker.issue, generation, ref.Place(), ref.Starts()),
						Task: task, Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(worker.token),
						Generation: generation, StartedAt: &retroStepStartedAt}
				}})
		if err != nil {
			return err
		}
		ref = run.Ref
		if ended {
			_, _, err = records.EndRun(ctx, tx, ref, "")
		}
		return err
	}); err != nil {
		t.Fatalf("record the retro step of task %s on %s run %d: %v", task, worker.issue, generation, err)
	}
	return ref
}

func assertRatedRetroStep(t *testing.T, h *harness, worker liveClaim, ref record.StepRef) {
	t.Helper()
	wantID := workflow.StepID(worker.issue, ref.Generation(), ref.Place(), ref.Starts())
	wantRating := record.PlanRating{Rating: retroRating, Reason: retroReason}
	var count int
	for _, payload := range stepRecordPayloads(t, h, worker.issue) {
		var row record.StepRecord
		if err := json.Unmarshal([]byte(payload), &row); err != nil {
			t.Fatalf("read the step record of %s: %v", worker.issue, err)
		}
		if row.PlanRating == nil {
			continue
		}
		count++
		if row.ID != wantID || row.Task != ref.Task().String() || row.Kind != record.PlaceRetro ||
			row.Generation != ref.Generation() || row.Agent != string(worker.token) || *row.PlanRating != wantRating {
			t.Errorf("rated step record = %s, want step %s of task %s on run %d, agent %s, rating %+v",
				payload, wantID, ref.Task(), ref.Generation(), worker.token, wantRating)
		}
	}
	if count != 1 {
		t.Fatalf("rated step records = %d, want one for %s", count, wantID)
	}
}

func newClosedInRetroClaim(t *testing.T, h *harness, served, kept int64) (liveClaim, uint64) {
	t.Helper()
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	run := issueGeneration(t, h, "LEGION-208")
	machine := implementer.worksTask(t, supervise.RequestDeliver{Task: retroTaskOf("LEGION-208"),
		ID: fmt.Sprintf("outbox:retro-phase:%s:%d", implementer.token, served), Phase: phase.Retro, Generation: run, Entry: served})
	if got := seedRetroAfterClose(t, h, "LEGION-208", implementer.token, kept); got != run {
		t.Fatalf("the retro after the close is of run %d, want run %d, the run of the retro phase's task", got, run)
	}
	role := recordtest.LineRole(phase.Retro)
	if c := machine.Claim(); c.ServingRetro() != 0 || c.ServingRun() != run || c.ServingEntry(role) != served {
		t.Fatalf("the claim serves the retro after a close of run %d, run %d and entry %d of the %s; want none, run %d and entry %d",
			c.ServingRetro(), c.ServingRun(), c.ServingEntry(role), role, run, served)
	}
	return implementer, run
}

func TestACompletionOfADoneIssuesRetroAfterItsCloseIsTakenWithItsRating(t *testing.T) {
	t.Parallel()
	t.Run("a rating and its reason, and no verdict", func(t *testing.T) {
		github := newHandoffGitHub(t)
		h, facts := newHandoffHarness(t, github, nil, nil)
		implementer, run := newRetroAfterCloseClaim(t, h)

		completion(t, h.complete(retroReportBy(implementer.grant(t))))
		want := ratedReport("LEGION-208", implementer.token, run)
		if got := facts.recorded(); !oneRetroReport(got, want) {
			t.Fatalf("facts = %#v, want the one report %#v", got, want)
		}
		if got := h.handoffs.writes; len(got) != 0 {
			t.Fatalf("status writes = %+v, want none: the retro after a close moves the issue nowhere", got)
		}
		if served := github.serves(); len(served) != 0 {
			t.Fatalf("GitHub was asked for %v, want nothing: the retro pushed nothing", served)
		}

		message := refused(t, h.complete(retroReportBy(implementer.grant(t))), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
		if !strings.Contains(message, "retro") {
			t.Fatalf("the refusal of the report sent again is %q, want it to name the retro it already recorded", message)
		}
		if got := facts.recorded(); len(got) != 1 {
			t.Fatalf("facts after the report sent again = %#v, want the first alone", got)
		}
	})

	for _, tc := range []struct {
		name   string
		change func(req *HandoffCompleteRequest)
		status int
		code   string
		field  string
	}{
		{name: "a verdict", change: func(req *HandoffCompleteRequest) { req.Verdict = "pass" },
			status: http.StatusBadRequest, code: "RETRO_VERDICT_UNEXPECTED", field: "verdict"},
		{name: "a wake", change: func(req *HandoffCompleteRequest) { req.WakeAt = &checkWakeAt },
			status: http.StatusBadRequest, code: "CHECK_WAKE_UNEXPECTED", field: "wakeAt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			implementer, run := newRetroAfterCloseClaim(t, h)

			req := retroReportBy(implementer.grant(t))
			tc.change(&req)
			if message := refused(t, h.complete(req), tc.status, tc.code); !strings.Contains(message, tc.field) {
				t.Fatalf("the %s refusal is %q, want it to name %s", tc.code, message, tc.field)
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("facts = %#v, want none: the refusal is written before any fact is applied", got)
			}

			completion(t, h.complete(retroReportBy(implementer.grant(t))))
			got := facts.recorded()
			if len(got) != 1 {
				t.Fatalf("facts after the report in its right shape = %#v, want its one report of run %d: the refusal spent nothing", got, run)
			}
			if report, ok := got[0].(intake.RetroReport); !ok || report.Generation != run {
				t.Fatalf("the fact after the report in its right shape = %#v, want the report of run %d", got[0], run)
			}
		})
	}
}

func TestTheRetrosOwnTurnRunningAtTheCloseReportsTheRetroTheCloseKept(t *testing.T) {
	t.Parallel()
	const kept = 3
	for _, tc := range []struct {
		name   string
		served int64
		taken  bool
	}{
		{"the turn on the entry the record names", kept, true},
		{"the control: a turn on an earlier entry of the retro", kept - 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
			implementer, run := newClosedInRetroClaim(t, h, tc.served, kept)

			answer := h.complete(retroReportBy(implementer.grant(t)))
			if !tc.taken {
				refused(t, answer, http.StatusConflict, "CHECK_LOOK_NOT_SERVED")
				if got := facts.recorded(); len(got) != 0 {
					t.Fatalf("facts = %#v, want none: a turn on an entry the retro's record does not name reports no retro", got)
				}
				return
			}
			completion(t, answer)
			want := ratedReport("LEGION-208", implementer.token, run)
			if got := facts.recorded(); !oneRetroReport(got, want) {
				t.Fatalf("facts = %#v, want the one report %#v", got, want)
			}
			if got := h.handoffs.writes; len(got) != 0 {
				t.Fatalf("status writes = %+v, want none: the retro after a close moves the issue nowhere", got)
			}
		})
	}
}

func TestClaimOwedIsTheRetroAfterTheCloseItsAgentWorks(t *testing.T) {
	t.Parallel()
	h, _, _ := newEntryHarness(t)
	implementer, run := newRetroAfterCloseClaim(t, h)
	implementer.owes(t, "the retro after the close of LEGION-208")

	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.NewStore().EndRetroAfterClose(ctx, tx, "LEGION-208", run, retroStepStartedAt.Add(time.Hour),
			record.RetroOutcomeStopped, record.RetroEndAgentGone)
		return err
	}); err != nil {
		t.Fatalf("end the retro after the close of LEGION-208 at its bound: %v", err)
	}
	implementer.owesNothing(t)
}

func TestAnUnratedLateReportOfARetroTheMergersReturnStoppedIsRefusedNotOpen(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, facts := newEntryHarness(t)
	implementer, run := newRetroBesideMergeClaim(t, h)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.NewStore().EndRetroAfterClose(ctx, tx, key, run, retroStepStartedAt.Add(time.Hour),
			record.RetroOutcomeStopped, record.RetroEndReturn)
		return err
	}); err != nil {
		t.Fatalf("end the retro beside the merge by the merger's return: %v", err)
	}

	unrated := retroReportBy(implementer.grant(t))
	unrated.PlanRating, unrated.PlanReason = nil, nil
	message := refused(t, h.complete(unrated), http.StatusConflict, "RETRO_NOT_OPEN")
	if !strings.Contains(message, "stopped when the merger sent the work back") {
		t.Fatalf("the RETRO_NOT_OPEN refusal is %q, want it to name the merger's return stop", message)
	}
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("facts = %#v, want none: the refusal is written before any fact is applied", got)
	}
}
