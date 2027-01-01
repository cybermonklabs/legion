package api

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestAPhaseWorkersMoveBackNamesTheEntryItsClaimServes(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name  string
		take  bool
		entry int64
	}{
		{"the tester's move names the entry its claim serves", true, 2},
		{"the control: a claim that took no task of an entry names none", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, facts, _ := newArchitectHarness(t, nil, nil)
			seedIssueAt(t, h, key, phase.Testing)
			tester := newLiveClaim(t, h, key, claim.RoleTester)
			if tc.take {
				takeTask(t, h, tester.token, "outbox:77", "test "+key, 2, 1)
			}

			answer := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: tester.grant(t), To: phase.Implementing,
				Reason: "the build is broken"}, nil)

			if answer.Code != http.StatusOK {
				t.Fatalf("the tester's move = %d %s, want 200", answer.Code, answer.Body)
			}
			want := []intake.Fact{intake.BackwardMove{Issue: key, Requester: claim.RoleTester, To: phase.Implementing, Reason: "the build is broken", By: tester.token,
				Generation: 1, PhaseEntry: tc.entry, Task: plan.DefaultTask}}
			if got := facts.recorded(); !reflect.DeepEqual(got, want) {
				t.Fatalf("facts = %#v, want %#v", got, want)
			}
		})
	}
}

// A worker can ask for its move while its turn's start is still in its stream, and until that start is applied the claim
// serves the task before it.
func TestAMoveBackNamesTheRunWhoseTurnStartsInTheStreamItWaitsFor(t *testing.T) {
	t.Parallel()
	const key, second = "LEGION-208", "outbox:tester-of-run-2"
	r := newAwaitRig(t)
	recordtest.Seed(t, r.h.store.Pool(), record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: testProject, Title: key, Generation: 2, Status: "in_progress"}, phase.Testing)
	tester := newLiveClaim(t, r.h, key, claim.RoleTester)
	r.runs(t, key, testingPlace, tester.token)
	machine := tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:tester-of-run-1", Task: "Test.", Phase: phase.Testing, Generation: 1, Entry: 3, Role: claim.RoleTester})
	if err := machine.Handle(t.Context(), supervise.StreamTurnEnd{Claim: tester.token}); err != nil {
		t.Fatalf("end the turn of run 1: %v", err)
	}
	if err := machine.Handle(t.Context(), supervise.RequestDeliver{Claim: tester.token, ID: second, Task: "Test again.", Phase: phase.Testing,
		Generation: 2, Entry: 9, Role: claim.RoleTester}); err != nil {
		t.Fatalf("deliver the task of run 2: %v", err)
	}
	if served := machine.Claim(); served.ServingRun() != 1 || served.ServingEntry(claim.RoleTester) != 3 {
		t.Fatalf("before the stream is read the claim serves run %d at entry %d, want run 1 at entry 3: the case's own premise", served.ServingRun(), served.ServingEntry(claim.RoleTester))
	}
	r.drains = func(ctx context.Context, token claim.Token) {
		if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token, DeliveryID: second}); err != nil {
			t.Errorf("start the turn of run 2: %v", err)
		}
	}

	answer := r.h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: tester.grant(t), To: phase.Implementing,
		Reason: "the build is broken"}, nil)

	if answer.Code != http.StatusOK || len(r.made()) != 1 {
		t.Fatalf("the tester's move = %d %s after %d waits for its stream, want 200 after one", answer.Code, answer.Body, len(r.made()))
	}
	want := []intake.Fact{intake.BackwardMove{Issue: key, Requester: claim.RoleTester, To: phase.Implementing, Reason: "the build is broken", By: tester.token,
		Generation: 2, PhaseEntry: 9, Task: plan.DefaultTask}}
	if got := r.facts.recorded(); !reflect.DeepEqual(got, want) {
		t.Fatalf("facts = %#v, want %#v", got, want)
	}
}

func TestAMoveBackOfAWorkerWhoseClaimPassedOnDuringItsWaitIsRefused(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	next := supervise.RequestDeliver{ID: "outbox:tester-of-run-2", Task: "Test again.", Phase: phase.Testing, Generation: 2, Entry: 9, Role: claim.RoleTester}
	for name, tc := range map[string]struct {
		during func(*testing.T, *awaitRig, *liveClaim)
		task   string
		stands bool
	}{
		"another registration of the claim works the next run": {during: func(t *testing.T, _ *awaitRig, tester *liveClaim) {
			tester.replaceRegistration(t)
			tester.worksTask(t, next)
		}},
		"another registration of the claim works another task than the move names": {task: "gone", during: func(t *testing.T, _ *awaitRig, tester *liveClaim) {
			tester.replaceRegistration(t)
			tester.worksTask(t, next)
		}},
		"the claim has gone": {during: func(_ *testing.T, r *awaitRig, tester *liveClaim) {
			r.h.supervisor.mu.Lock()
			defer r.h.supervisor.mu.Unlock()
			delete(r.h.supervisor.machines, tester.token)
		}},
		"the control: the same registration works the next run": {stands: true, during: func(t *testing.T, _ *awaitRig, tester *liveClaim) {
			tester.worksTask(t, next)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newAwaitRig(t)
			recordtest.Seed(t, r.h.store.Pool(), record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: key, Project: testProject, Title: key, Generation: 2, Status: "in_progress"}, phase.Testing)
			tester := newLiveClaim(t, r.h, key, claim.RoleTester)
			r.runs(t, key, testingPlace, tester.token)
			tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:tester-of-run-1", Task: "Test.", Phase: phase.Testing, Generation: 1, Entry: 3, Role: claim.RoleTester})
			asked := tester.grant(t)
			r.drains = func(context.Context, claim.Token) {
				r.drains = nil
				tc.during(t, r, &tester)
			}

			answer := r.h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: asked, To: phase.Implementing,
				Reason: "the build is broken", Task: tc.task}, nil)

			if r.drains != nil {
				t.Fatal("the move did not wait for its agent's stream")
			}
			if tc.stands {
				if answer.Code != http.StatusOK || len(r.facts.recorded()) != 1 {
					t.Fatalf("the move in the same registration = %d %s with %d facts, want 200 with one", answer.Code, answer.Body, len(r.facts.recorded()))
				}
				return
			}
			refused(t, answer, http.StatusForbidden, "GRANT_REVOKED")
			if got := r.facts.recorded(); len(got) != 0 {
				t.Fatalf("the move = %#v, want no fact: it is of a run that this worker no longer serves", got)
			}
		})
	}
}

func TestAKeyedClaimsBackwardMoveUsesItsStepsRoleAndServedEntry(t *testing.T) {
	t.Parallel()
	const key = "LEGION-212"
	for _, tc := range []struct {
		name  string
		entry int64
	}{
		{"the reviewer moves its own entry back", 2},
		{"a stale reviewer entry is refused", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, facts := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories})
			seedIssueAt(t, h, key, phase.Implementing)
			ctx, records := context.Background(), record.NewStore()
			version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
				GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
			tasks := []record.PlanTask{
				{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
				{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
				{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Task z.", Needs: []string{"a", "b", plan.DefaultTask}, State: record.TaskWaiting},
			}
			steps := []record.PlanStep{
				{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
				{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing", AgentKey: "k", Agent: "tester"},
				{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Issue: key, Generation: 1, Task: "b", Position: 2, Role: "reviewer", Type: "review", AgentKey: "k", Agent: "tester"},
				{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-3"},
			}
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
					return err
				}
				if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
					return err
				}
				return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "b"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning)
			}); err != nil {
				t.Fatalf("seed the plan of %s: %v", key, err)
			}
			keyed := newLiveClaim(t, h, key, claim.RoleTester)
			keyed.worksTask(t, supervise.RequestDeliver{ID: "outbox:tester-entry-4", Task: "Test task a.",
				Phase: phase.Testing, Generation: 1, Entry: 4, Role: claim.RoleTester, PlanTask: "a"})
			machine := keyed.worksTask(t, supervise.RequestDeliver{ID: "outbox:reviewer-entry-2", Task: "Review task b.",
				Phase: phase.Reviewing, Generation: 1, Entry: 2, Role: claim.RoleReviewer, PlanTask: "b"})
			if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: keyed.token}); err != nil {
				t.Fatalf("retire the reviewer's entry 2: %v", err)
			}
			if c := machine.Claim(); c.Pending != nil || c.ServingEntry(claim.RoleTester) != 4 || c.ServingEntry(claim.RoleReviewer) != 2 {
				t.Fatalf("the retired claim = %+v, want no pending task, tester entry 4 and reviewer entry 2", c)
			}
			if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				task := storedTaskID(t, tx, records, key, 1, "b")
				place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
				if _, err := records.StartRun(ctx, tx, task, place, record.RunStart{
					Claim: keyed.token, StartedAt: version.GivenAt, Entry: record.RunEntry{Entry: tc.entry, Task: "Review task b."},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: "b", Step: 2,
							Kind: record.PlaceStep, Role: string(claim.RoleReviewer), Type: "review", Agent: string(keyed.token),
							Generation: 1, StartedAt: &version.GivenAt}
					},
				}); err != nil {
					return err
				}
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: keyed.token,
					StepTask: "b", StepPlace: 2})
			}); err != nil {
				t.Fatalf("seed the reviewer's entry: %v", err)
			}

			request := PhaseBackwardRequest{GrantID: keyed.grant(t), To: phase.Implementing, Reason: "the review found a defect", Task: "a", ReturnTo: new(1)}
			refused(t, h.request(http.MethodPost, "/legion/v1/phase/backward", request, nil), http.StatusBadRequest, "TASK_NOT_GRANTS")
			other := newLiveClaim(t, h, key, claim.RoleReviewer)
			refused(t, h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{
				GrantID: other.grant(t), To: request.To, Reason: request.Reason, Task: "b"}, nil), http.StatusBadRequest, "TASK_NOT_GRANTS")
			request.GrantID, request.Task = keyed.grant(t), ""
			phaseBefore, reviewerBefore := recordedPhase(t, h, key), phaseRowOf(t, h, key, claim.RoleReviewer)
			reviewerRunBefore := entryRunOf(t, h, key, claim.RoleReviewer)
			if reviewerBefore == nil || reviewerRunBefore.Entry.Entry != tc.entry {
				t.Fatalf("the reviewer's row before the move = %+v and its entry's run = %+v, want it on entry %d", reviewerBefore, reviewerRunBefore, tc.entry)
			}
			answer := h.request(http.MethodPost, "/legion/v1/phase/backward", request, nil)
			wantPlace := 1
			if tc.entry > 2 {
				refused(t, answer, http.StatusConflict, "BACKWARD_REFUSED")
				if got := recordedPhase(t, h, key); got != phaseBefore {
					t.Fatalf("%s after the refused move stands in %s, want %s, where it stood", key, got, phaseBefore)
				}
				if got := phaseRowOf(t, h, key, claim.RoleReviewer); !reflect.DeepEqual(got, reviewerBefore) {
					t.Fatalf("the reviewer's row after the refused move = %+v, want it as it stood, %+v", got, reviewerBefore)
				}
				if got := entryRunOf(t, h, key, claim.RoleReviewer); !reflect.DeepEqual(got, reviewerRunBefore) {
					t.Fatalf("the reviewer's entry's run after the refused move = %+v, want it as it stood, %+v", got, reviewerRunBefore)
				}
				wantPlace = 2
			} else if answer.Code != http.StatusOK {
				t.Fatalf("the keyed claim's reviewer move = %d %s, want 200", answer.Code, answer.Body)
			}
			want := []intake.Fact{intake.BackwardMove{Issue: key, Requester: claim.RoleReviewer, To: request.To,
				Reason: request.Reason, By: keyed.token, Generation: 1, PhaseEntry: 2, Task: "b", ReturnTo: 1}}
			if got := facts.recorded(); !reflect.DeepEqual(got, want) {
				t.Fatalf("facts = %#v, want %#v", got, want)
			}
			standing := planTasksOf(t, h, key)
			for task, place := range map[string]int{"a": 1, "b": wantPlace} {
				if got := standing[task]; got.State != record.TaskRunning || got.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: place}) {
					t.Fatalf("task %s after the move = %+v, want running at step %d", task, got, place)
				}
			}
		})
	}
}
