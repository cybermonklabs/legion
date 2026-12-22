package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// retroStepStartedAt is when the retro step row of seedRetroAfterClose's run started: the moment
// the retro after the close counts its bound from (workflow.RetroAfterCloseBound). The run itself
// started a day before, and the close opened the retro a minute after its step row's start.
var retroStepStartedAt = time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)

// retroRating and retroReason are the rating of the plan, and its reason, a retro's report in these
// tests carries.
const (
	retroRating = 4
	retroReason = "The plan named the tests the change needed before the code."
)

// seedRetroAfterClose records the run key stands on as started, its retro step row as started,
// and the retro Legion runs after key's close as open on that run, its agent the claim token
// agent: what the close leaves for a run that had no retro (workflow's openRetroAfterClose), and
// what the completion route reads to take the retro's report. entry is the phase
// entry of the retro's own turn that was running at the close and that the close kept
// (record.RunRetro.Entry), and 0 for a retro the close started. key is a root, its own tree, as
// seedIssueAt records it. It answers the run.
func seedRetroAfterClose(t *testing.T, h *harness, key string, agent claim.Token, entry int64) uint64 {
	t.Helper()
	return seedTaskRetro(t, h, key, plan.DefaultTask, agent, entry)
}

func seedTaskRetro(t *testing.T, h *harness, key, task string, agent claim.Token, entry int64) uint64 {
	t.Helper()
	run := issueGeneration(t, h, key)
	retroKey := record.TaskRetroKey{Issue: key, Generation: run, Task: task}
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, key, run, key, retroStepStartedAt.Add(-24*time.Hour), true); err != nil {
			return err
		}
		if err := records.MarkTaskRetroStarted(ctx, tx, retroKey, retroStepStartedAt); err != nil {
			return err
		}
		return records.OpenTaskRetro(ctx, tx, retroKey, key, retroStepStartedAt.Add(time.Minute),
			retroStepStartedAt.Add(workflow.RetroAfterCloseBound), agent, entry)
	}); err != nil {
		t.Fatalf("open the retro after the close of %s: %v", key, err)
	}
	return run
}

// A no-phase retro keeps its step run even when its task is no longer in the active plan.
func seedRetroStepRun(t *testing.T, h *harness, key string, run uint64, task string, agent claim.Token) {
	t.Helper()
	at := record.TaskPlace{Kind: record.PlaceRetro}.StepPlace(task)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var starts int64
		if err := tx.QueryRow(ctx, `select coalesce(max(starts), 0) + 1 from step_starts
			where issue = $1 and task = $2 and kind = 'retro' and place = 0`, key, task).Scan(&starts); err != nil {
			return err
		}
		kept, err := json.Marshal(record.StepRecord{
			ID: workflow.StepID(key, run, at, starts), Task: task, Kind: record.PlaceRetro,
			Role: string(claim.RoleImplementer), Type: string(plan.TypeImplementation), Agent: string(agent),
			Generation: run, StartedAt: &retroStepStartedAt,
		})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into step_starts
			(issue, generation, task, kind, place, starts, claim, started_at, run, record, role, entry, branch)
			values ($1, $2, $3, 'retro', 0, $4, $5, $6, 'open', $7, 'implementer', 0, $8)`,
			key, int64(run), task, starts, agent, retroStepStartedAt, kept, claim.IssueBranch(key))
		return err
	}); err != nil {
		t.Fatalf("seed the retro step run of %s task %s: %v", key, task, err)
	}
}

// worksRetro hands c's claim the task of the retro after its issue's close of run and starts its
// turn, as the retro's own start row does (a task of no phase carrying the run,
// record.SuperviseRequest.RetroRun), by worksTask.
func (c liveClaim) worksRetro(t *testing.T, run uint64) {
	t.Helper()
	c.worksTaskRetro(t, run, plan.DefaultTask)
}

func (c liveClaim) worksTaskRetro(t *testing.T, run uint64, task string) *supervise.Machine {
	t.Helper()
	machine := c.worksTask(t, supervise.RequestDeliver{Task: retroTaskOf(c.issue), ID: fmt.Sprintf("outbox:retro:%s:%d:%s", c.token, run, task),
		Generation: issueGeneration(t, c.h, c.issue), RetroRun: supervise.RetroRun(run), PlanTask: task})
	if got, want := machine.Claim().ServingRetroRef(), (supervise.RetroRef{Run: supervise.RetroRun(run), Task: task}); got != want {
		t.Fatalf("the claim serves retro %+v, want %+v", got, want)
	}
	return machine
}

// retroTaskOf is the first line of the retro's task on key, as every retro task opens.
func retroTaskOf(key string) string {
	return fmt.Sprintf("Continue %s. Issue: %s. Phase: retro.", key, key)
}

// retroReportBy is the report of the retro after a close the plugin posts for grant: the summary
// and the rating of the plan with its reason, and no verdict, no commit and no wake.
func retroReportBy(grant string) HandoffCompleteRequest {
	rating, reason := retroRating, retroReason
	return HandoffCompleteRequest{GrantID: grant, Summary: "the retro of the closed run", PlanRating: &rating, PlanReason: &reason}
}

// newRetroAfterCloseClaim records LEGION-208 done with its retro after the close open on its run,
// the implementer's (the agent of the retro on main), and answers the implementer's live claim
// working that retro's task, and the run.
func newRetroAfterCloseClaim(t *testing.T, h *harness) (liveClaim, uint64) {
	t.Helper()
	seedIssueAt(t, h, "LEGION-208", phase.Done)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	run := seedRetroAfterClose(t, h, "LEGION-208", implementer.token, 0)
	seedRetroStepRun(t, h, implementer.issue, run, plan.DefaultTask, implementer.token)
	implementer.worksRetro(t, run)
	return implementer, run
}

// newClosedInRetroClaim records the issue done with the retro its close kept open on its run
// (workflow's retroAtClose, a retro running at the close): the implementer, the agent of the retro
// on main, took the task of the retro phase of entry served before the close and is still in that
// turn, and the run's record names kept as the entry of the retro's turn the close kept. The close
// sent the claim no task of its own, so the claim serves no retro after a close (ServingRetro), and
// serves the run and entry served of the retro's role. It answers the implementer's live claim and
// the run.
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

// The report of the retro Legion runs after a done issue's close (INFRA-5602's s2, s3). The
// claim whose worker took that retro's task completes with the rating of the plan and its reason
// and with no verdict: the route answers 200 and applies the one fact of that report, carrying
// the run the claim serves, and does nothing else: no status write, since the status stays as
// the close left it, and no read of GitHub, since the retro pushed nothing. The same report sent
// again is answered as already recorded, with nothing more applied.
//
// Each other shape is refused before the fact is applied, with nothing recorded, so the same
// report sent again in its right shape is then taken under the key the refused one would have
// taken: one with no rating (PLAN_RATING_REQUIRED, since the report of a retro rates the plan),
// and one that carries what no retro's report carries: a verdict, a commit, or the wake of a
// production check's pending report. Each refusal names the field.
func TestACompletionOfADoneIssuesRetroAfterItsCloseIsTakenWithItsRating(t *testing.T) {
	t.Run("a rating and its reason, and no verdict", func(t *testing.T) {
		github := newHandoffGitHub(t)
		h, facts := newHandoffHarness(t, github, nil, nil)
		implementer, run := newRetroAfterCloseClaim(t, h)
		// A delivery queued before task markers existed can still name the unique retro.
		implementer.worksTaskRetro(t, run, "")

		completion(t, h.complete(retroReportBy(implementer.grant(t))))
		want := intake.RetroReport{Issue: "LEGION-208", Claim: implementer.token, Generation: run, Task: plan.DefaultTask,
			PlanRating: record.PlanRating{Rating: retroRating, Reason: retroReason}}
		if got := facts.recorded(); len(got) != 1 || got[0] != want {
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
		{name: "no rating", change: func(req *HandoffCompleteRequest) { req.PlanRating, req.PlanReason = nil, nil },
			status: http.StatusBadRequest, code: "PLAN_RATING_REQUIRED", field: "planRating"},
		{name: "a verdict", change: func(req *HandoffCompleteRequest) { req.Verdict = "pass" },
			status: http.StatusBadRequest, code: "RETRO_VERDICT_UNEXPECTED", field: "verdict"},
		{name: "a commit", change: func(req *HandoffCompleteRequest) { req.Commit = headSHA },
			status: http.StatusBadRequest, code: "RETRO_COMMIT_UNEXPECTED", field: "commit"},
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

// The retro's own turn that was running when a person closed its issue reports the retro the close
// kept for it (readCompletionRetro). The retro phase's task carries no no-phase marker,
// and the record of that retro names the phase entry of the turn it kept (record.RunRetro.Entry).
// A completion from the retro's agent serving that run and that entry of the retro's stored role
// (record.Run.Role) is the retro's report: answered 200, with the one fact of that report applied.
// The control: the same turn on an earlier entry of the retro, which the record does not name, is
// no report of that retro, and the done issue refuses it, CHECK_LOOK_NOT_SERVED, with nothing
// recorded.
func TestTheRetrosOwnTurnRunningAtTheCloseReportsTheRetroTheCloseKept(t *testing.T) {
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
			want := intake.RetroReport{Issue: "LEGION-208", Claim: implementer.token, Generation: run, Task: plan.DefaultTask,
				PlanRating: record.PlanRating{Rating: retroRating, Reason: retroReason}}
			if got := facts.recorded(); len(got) != 1 || got[0] != want {
				t.Fatalf("facts = %#v, want the one report %#v", got, want)
			}
			if got := h.handoffs.writes; len(got) != 0 {
				t.Fatalf("status writes = %+v, want none: the retro after a close moves the issue nowhere", got)
			}
		})
	}
}

// The retro Legion runs after a done issue's close is what its agent owes while the record holds
// it open (owedBy, by the same readCompletionRetro rule as the completion route),
// as an open look of a check is what a tester owes there: the end-of-turn reminder of the claim
// whose worker took the retro's task names that retro, where the issue's phase, done, names
// nothing. Once the record ends the retro, here at its bound, the claim owes nothing, though it
// still serves the retro's run.
func TestClaimOwedIsTheRetroAfterTheCloseItsAgentWorks(t *testing.T) {
	h, _, _ := newEntryHarness(t)
	implementer, run := newRetroAfterCloseClaim(t, h)
	implementer.owes(t, "the retro after the close of LEGION-208")

	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.NewStore().EndTaskRetro(ctx, tx, record.TaskRetroKey{Issue: "LEGION-208", Generation: run, Task: plan.DefaultTask},
			retroStepStartedAt.Add(workflow.RetroAfterCloseBound),
			record.RetroOutcomeStopped, record.RetroEndBound)
		return err
	}); err != nil {
		t.Fatalf("end the retro after the close of LEGION-208 at its bound: %v", err)
	}
	implementer.owesNothing(t)
}

// A completion that carries no rating, from a claim that still serves a retro of no phase whose
// report the record already holds, is no second report of that retro (answerCompletion,
// retroReportRecorded): in implementing, the route reads it as the phase completion it is, and
// every report of a retro answers as before. The claim keeps the retro's marker until a turn
// confirms a phase's or a look's task (supervise.Claim.ServingRetro), so a worker whose retro after
// the close was reported, and whose issue then moved on to a new run in implementing, holds that
// run's task queued behind the retro's turn while it still serves the retro. The test holds that it
// does before step 1, which proves nothing without the marker.
//
//  1. The worker's completion of implementing, with no rating, is refused HANDOFF_STALE_GENERATION,
//     naming the queued task, with nothing recorded: no fact and no processed event under the
//     completion's key. The step reports with t.Errorf, so the steps after it run where it fails.
//  2. The retro's report sent again, rated, still reaches the retro's route and is answered as
//     already recorded, with no new fact: the marker stays for it.
//  3. Once the queued task's turn starts, the same completion is taken as generation 2's one
//     completion: step 1 spent no key of it.
//
// An open retro, one beside the merge, answers as before, in the one order a single retro allows,
// since its rated report ends it:
//
//  4. Its report with no rating is refused PLAN_RATING_REQUIRED, with nothing recorded and the
//     retro left open.
//  5. Its rated report, carrying a commit, is taken as one RetroReport, and no phase completion is
//     recorded.
func TestAnUnratedCompletionAfterItsRetrosReportIsAPhaseCompletion(t *testing.T) {
	const key = "LEGION-208"
	t.Run("a retro already reported, with the next run's task queued", func(t *testing.T) {
		h, _, facts := newEntryHarness(t)
		implementer, run := newRetroAfterCloseClaim(t, h)
		completion(t, h.complete(retroReportBy(implementer.grant(t))))
		if retro := runRetroRow(t, h, key, run); retro.EndedAt == nil || retro.EndedBy != record.RetroEndReport {
			t.Fatalf("the record of %s run %d after the report = %+v, want the retro ended by its report", key, run, retro)
		}
		// The issue moves on to generation 2 in implementing, its pull request open at headSHA,
		// the head GitHub's stand-in lists. The retro's turn ends, and generation 2's task of
		// implementing is queued, its turn not started.
		h.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: testProject, Title: key,
			Phase: phase.Implementing, Generation: 2, Status: "in_progress"})
		seedPullRequest(t, h, key, headSHA)
		const queued = "outbox:implement:2"
		deliverPhaseTask(t, h, implementer.token, queued, "the task", phase.Implementing, 0, 2)
		machine, ok := h.supervisor.Machine(implementer.token)
		if !ok {
			t.Fatalf("no machine for %s", implementer.token)
		}
		if got := machine.Claim().ServingRetro(); got != supervise.RetroRun(run) {
			t.Fatalf("with generation 2's task queued the claim serves retro run %d, want run %d: without the marker this case proves nothing", got, run)
		}
		reported := len(facts.recorded())

		recorder := h.complete(completionOf(t, implementer, "implement", headSHA, 1))
		if recorder.Code != http.StatusConflict {
			t.Errorf("step 1: the unrated completion of implementing = %d %s, want 409 HANDOFF_STALE_GENERATION: it is no report of the retro already reported", recorder.Code, recorder.Body)
		} else {
			var failure Failure
			decodeInto(t, recorder, &failure)
			if failure.Code != "HANDOFF_STALE_GENERATION" || !strings.Contains(failure.Error, queued) || !strings.Contains(failure.Error, "generation-2 task") {
				t.Errorf("step 1: the refusal of the unrated completion of implementing = %+v, want HANDOFF_STALE_GENERATION naming generation 2's task %s", failure, queued)
			}
		}
		if got := facts.recorded(); len(got) != reported {
			t.Errorf("step 1: facts = %#v, want the retro's report alone: the refusal is written before any fact is applied", got)
		}
		if keys := completionKeys(t, h, key); len(keys) != 0 {
			t.Errorf("step 1: the refused completion left the processed_events keys %v, want none", keys)
		}

		if message := refused(t, h.complete(retroReportBy(implementer.grant(t))), http.StatusConflict, "HANDOFF_ALREADY_RECORDED"); !strings.Contains(message, "retro") {
			t.Fatalf("step 2: the refusal of the report sent again is %q, want it to name the retro it already recorded", message)
		}
		if got := facts.recorded(); len(got) != reported {
			t.Fatalf("step 2: facts after the report sent again = %#v, want the first report alone", got)
		}

		if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: implementer.token, DeliveryID: queued}); err != nil {
			t.Fatalf("start generation 2's turn: %v", err)
		}
		completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 1)))
		var runs []uint64
		for _, fact := range facts.recorded() {
			if done, ok := fact.(intake.HandoffComplete); ok {
				runs = append(runs, done.Generation)
			}
		}
		if len(runs) != 1 || runs[0] != 2 {
			t.Fatalf("step 3: the completions recorded are of runs %v, want generation 2's one", runs)
		}
	})

	t.Run("an open retro beside the merge", func(t *testing.T) {
		h, _, facts := newEntryHarness(t)
		implementer, run := newRetroBesideMergeClaim(t, h)

		unrated := retroReportBy(implementer.grant(t))
		unrated.PlanRating, unrated.PlanReason = nil, nil
		if message := refused(t, h.complete(unrated), http.StatusBadRequest, "PLAN_RATING_REQUIRED"); !strings.Contains(message, "planRating") {
			t.Fatalf("step 4: the PLAN_RATING_REQUIRED refusal is %q, want it to name planRating", message)
		}
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("step 4: facts = %#v, want none: the refusal is written before any fact is applied", got)
		}
		if retro := taskRetroRow(t, h, key, run, "a"); !retro.Open() {
			t.Fatalf("step 4: the record of %s run %d after the refusal = %+v, want the retro beside the merge still open", key, run, retro)
		}

		rated := retroReportBy(implementer.grant(t))
		rated.Commit = headSHA
		completion(t, h.complete(rated))
		want := intake.RetroReport{Issue: key, Claim: implementer.token, Generation: run, Task: "a",
			PlanRating: record.PlanRating{Rating: retroRating, Reason: retroReason}}
		if got := facts.recorded(); len(got) != 1 || got[0] != want {
			t.Fatalf("step 5: facts = %#v, want the one report %#v and no phase completion", got, want)
		}
	})
}

// A reported retro beside the merge leaves its marker on the claim until a phase task's turn
// starts. When the merger sends the work back within that run, an unrated implementing completion
// must reach the entry fence, not ask for another retro rating. Its refusal records nothing, the
// rated retro report remains idempotent, and the same completion applies in the returned task's turn.
func TestAnUnratedCompletionAfterARetroReportWaitsForTheSameRunsReturnedPhaseTask(t *testing.T) {
	const key = "LEGION-208"
	h, engine, facts := newEntryHarness(t)
	implementer, run := seedRetroBesideMergeClaim(t, h)

	// Take the implementation entry before the retro's first task. A claim that never took an
	// entry could adopt the unread returned task's entry instead of reaching the entry fence.
	seedEntry(t, h, key, claim.RoleImplementer, 1)
	machine := implementer.worksTask(t, supervise.RequestDeliver{ID: "outbox:implement:1", Task: "implement LEGION-208",
		Phase: phase.Implementing, Generation: run, Entry: 1})
	implementer.worksTaskRetro(t, run, "a")
	seedPullRequest(t, h, key, headSHA)

	rated := retroReportBy(implementer.grant(t))
	completion(t, h.complete(rated))
	if retro := taskRetroRow(t, h, key, run, "a"); retro.EndedAt == nil || retro.EndedBy != record.RetroEndReport {
		t.Fatalf("the record of %s run %d after the report = %+v, want the retro ended by its report", key, run, retro)
	}
	wantReport := intake.RetroReport{Issue: key, Claim: implementer.token, Generation: run, Task: "a",
		PlanRating: record.PlanRating{Rating: retroRating, Reason: retroReason}}
	if got := facts.recorded(); len(got) != 1 || got[0] != wantReport {
		t.Fatalf("facts after the rated report = %#v, want the one report %#v", got, wantReport)
	}
	assertIssuePhase(t, h, phase.Merging)

	applyEntryFact(t, h, engine, "merger-move-back", intake.BackwardMove{Issue: key,
		Requester: claim.RoleMerger, To: phase.Implementing, Reason: "the change needs another implementation pass"})
	assertIssuePhase(t, h, phase.Implementing)
	if current := issueGeneration(t, h, key); current != run {
		t.Fatalf("the issue is on run %d, want the retro's run %d: the move back must stay within the run", current, run)
	}
	row, start := queuedStart(t, h, key, claim.RoleImplementer)
	if start.Phase != phase.Implementing || start.Generation != run || start.Entry != 2 {
		t.Fatalf("the returned phase's start = %+v, want implementing entry 2 of run %d", start, run)
	}
	queued := fmt.Sprintf("outbox:%d", row)
	deliverPhaseTask(t, h, implementer.token, queued, start.Task, start.Phase, start.Entry, start.Generation)
	c := machine.Claim()
	if pending := c.Pending; pending == nil || pending.ID != queued || pending.Phase != start.Phase ||
		pending.Entry != start.Entry || pending.Generation != start.Generation || !pending.ConfirmedAt.IsZero() {
		t.Fatalf("the implementer's delivery = %+v, want %s of phase %s entry %d run %d pending and unconfirmed",
			pending, queued, start.Phase, start.Entry, start.Generation)
	}
	if got := c.ServingRetro(); got != supervise.RetroRun(run) {
		t.Fatalf("with the returned phase's task queued the claim serves retro run %d, want run %d", got, run)
	}
	if serving, entry := c.ServingAt(run, phase.Implementing, claim.RoleImplementer); serving != run || entry != 1 {
		t.Fatalf("the claim serves run %d entry %d, want run %d entry 1: the unread task must not supply its entry", serving, entry, run)
	}
	unrated := completionOf(t, implementer, "implement", headSHA, 1)
	recorder := h.complete(unrated)
	if recorder.Code != http.StatusConflict {
		t.Errorf("the unrated implementing completion = %d %s, want 409 HANDOFF_STALE_ENTRY, not PLAN_RATING_REQUIRED",
			recorder.Code, recorder.Body)
	} else {
		var failure Failure
		decodeInto(t, recorder, &failure)
		if failure.Code != "HANDOFF_STALE_ENTRY" || !strings.HasSuffix(failure.Error, coreworkflow.StaleEntryInstruction) {
			t.Errorf("the unrated implementing completion's refusal = %+v, want HANDOFF_STALE_ENTRY", failure)
		}
	}
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Errorf("the refused completion left processed completion keys %v, want none", keys)
	}
	reported := len(facts.recorded())

	refused(t, h.complete(rated), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	if got := facts.recorded(); len(got) != reported {
		t.Fatalf("facts after the rated retro report sent again = %#v, want no fact beyond the %d already recorded", got, reported)
	}

	if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: implementer.token, DeliveryID: queued}); err != nil {
		t.Fatalf("start the returned phase task's turn: %v", err)
	}
	completion(t, h.complete(unrated))
	got := facts.recorded()
	if len(got) != reported+1 {
		t.Fatalf("facts after the same completion in the task's turn = %#v, want one new phase completion", got)
	}
	// The refused completion wrote its record under its own key, the entry it was behind on, so the
	// accepted one names the record written last.
	last := h.handoffs.written[len(h.handoffs.written)-1]
	done := lastCompletion(t, facts)
	if done.Issue != key || done.Role != claim.RoleImplementer || done.Claim != implementer.token ||
		done.Generation != run || done.Entry != start.Entry || last.body != unrated.Report || done.HandoffRecord != last.record.ID ||
		done.Report != unrated.Report || done.Commit != unrated.Commit {
		t.Fatalf("the phase completion = %+v, want the same report at entry %d of run %d, naming the record written last, %+v", done, start.Entry, run, last.record)
	}
	if keys := completionKeys(t, h, key); len(keys) != 1 {
		t.Fatalf("processed completion keys after the accepted completion = %v, want its one key: the refusal spent none", keys)
	}
	assertIssuePhase(t, h, phase.Testing)
	if current := issueGeneration(t, h, key); current != run {
		t.Fatalf("the issue is on run %d after the phase completion, want run %d", current, run)
	}
}

// A late report with no rating of the retro beside the merge that the merger's return stopped is
// refused RETRO_NOT_OPEN, naming that stop, with nothing recorded, as the rated one is
// (TestTheReportOfARetroBesideTheMergeIsTaken). The route reads an unrated completion as no
// report only of a retro its own report ended (retroReportRecorded), so a retro that ended any
// other way still answers its agent's late report, rated or not, with the stop.
func TestAnUnratedLateReportOfARetroTheMergersReturnStoppedIsRefusedNotOpen(t *testing.T) {
	const key = "LEGION-208"
	h, _, facts := newEntryHarness(t)
	implementer, run := newRetroBesideMergeClaim(t, h)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := record.NewStore().EndTaskRetro(ctx, tx, record.TaskRetroKey{Issue: key, Generation: run, Task: "a"}, retroStepStartedAt.Add(time.Hour),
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
