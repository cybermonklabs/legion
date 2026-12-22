package daemon

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestShowNoMidPhaseStopARunningParentKeepsItsStepWhenAChildStarts(t *testing.T) {
	t.Parallel()
	r := newChildBoundaryRig(t)
	worker, step := r.startParentImplementation(false)
	entry := r.implementationEntry(worker)

	child := r.openChild()
	r.personSetsChildTodo(child)
	r.waitPhaseOf(child, phase.Planning, phase.Implementing)
	if stopped := r.parentStopWrites(); stopped != 0 {
		t.Fatalf("opening and releasing the child wrote %d stops for the parent", stopped)
	}
	if got := r.implementationEntry(worker); got != entry {
		t.Fatalf("the child's start replaced parent entry %d with %d", entry, got)
	}
	r.restartAttestation()
	if got := r.implementationEntry(worker); got != entry {
		t.Fatalf("the daemon restart replaced parent entry %d with %d", entry, got)
	}
	r.implement(worker, step)
	r.waitPhase(phase.AwaitingChildren)

	// Control: an actual operator stop uses this same outbox.
	r.person(http.MethodPatch, "/api/v1/issues/"+r.key, map[string]string{"status": "backlog"}, http.StatusOK, nil)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the parent backlog move to write a stop", func() bool {
		return r.parentStopWrites() > 0
	})
}

func TestDefaultIntegrationWaitsAtItsNextBoundaryWithoutRestartingCurrentStep(t *testing.T) {
	t.Parallel()
	for _, explicit := range []bool{false, true} {
		name := "default plan waits"
		if explicit {
			name = "owner plan starts its next step"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newChildBoundaryRig(t)
			worker, step := r.startParentImplementation(explicit)
			entry := r.implementationEntry(worker)
			child := r.openChild()
			if got := r.implementationEntry(worker); got != entry {
				t.Fatalf("filing the child replaced parent entry %d with %d", entry, got)
			}
			r.implement(worker, step)
			if !explicit {
				r.waitPhase(phase.AwaitingChildren)
				if n := r.stepStarts(claim.RoleTester); n != 0 {
					t.Fatalf("default task started testing %d times before its child closed", n)
				}
				r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "done"}, http.StatusOK, nil)
			}
			r.waitPhase(phase.Testing)
			_, next := r.nextStep("the parent's first testing step")
			if next.task != step.task || next.phase != string(phase.Testing) {
				t.Fatalf("next step is %s/%s, want %s/testing", next.task, next.phase, step.task)
			}
			if n := r.stepStarts(claim.RoleTester); n != 1 {
				t.Fatalf("the parent started testing %d times, want once", n)
			}
		})
	}
}

// In an owner's plan no task waits on an unbound child, the task the plan names default among
// them: default's next step starts while the child is open, and no wait stands. An owner's
// version that keeps the default task, given while it waits, ends that wait the same way.
func TestAnOwnerPlanKeepingDefaultStartsItsNextStepWhileAChildIsOpen(t *testing.T) {
	t.Parallel()
	nextStepWithChildOpen := func(r childBoundaryRig, child string) {
		r.t.Helper()
		_, next := r.nextStep("the owner plan's default testing step while its child is open")
		if next.task != "default" || next.phase != string(phase.Testing) {
			r.t.Fatalf("with %s open the owner plan gave %s/%s, want default/testing", child, next.task, next.phase)
		}
		if got := recordOf(r.t, r.st.Pool(), r.records, r.key); got.ChildrenWait != nil {
			r.t.Fatalf("with an owner plan %s holds the wait %+v on %s", r.key, *got.ChildrenWait, child)
		}
	}
	t.Run("an owner plan given before the first step", func(t *testing.T) {
		t.Parallel()
		r := newChildBoundaryRig(t)
		r.giveTasksPlan(tasksPlan{order: []string{"default"}, steps: map[string]string{"default": "implementer tester"}})
		r.openGate(phase.Implementing)
		worker, step := r.nextStep("the owner plan's default implementation")
		if step.task != "default" || step.phase != string(phase.Implementing) {
			t.Fatalf("the owner plan started %s/%s, want default/implementing", step.task, step.phase)
		}
		child := r.openChild()
		r.implement(worker, step)
		nextStepWithChildOpen(r, child)
	})
	t.Run("an owner's version of the waiting default task", func(t *testing.T) {
		t.Parallel()
		r := newChildBoundaryRig(t)
		worker, step := r.startParentImplementation(false)
		child := r.openChild()
		r.implement(worker, step)
		r.waitPhase(phase.AwaitingChildren)
		artifact := r.document("plan.md", textPlan(step.task, "", "Integrate the calibration work into the console."))
		if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
			t.Fatalf("register_plan of the owner's version of the waiting default task = %d %s, want 200", status, body)
		}
		nextStepWithChildOpen(r, child)
	})
}

type childBoundaryRig struct{ *tasksRig }

func TestAnOpenChildHoldsNoAcceptanceOrMergeOfAnExplicitPlan(t *testing.T) {
	t.Parallel()
	r := newChildBoundaryRig(t)
	r.giveTasksPlan(tasksPlan{
		order: []string{"a", "b"}, needs: map[string][]string{"b": {"a"}},
		steps: map[string]string{"a": "implementer reviewer", "b": "implementer tester acceptance:owner"},
	})
	r.openGate(phase.Implementing)
	worker, step := r.nextStep("the plan's prerequisite implementation")
	if step.task != "a" || step.phase != string(phase.Implementing) || worker.role != claim.RoleImplementer {
		t.Fatalf("the prerequisite gives %s/%s to %s, want a/implementing to an implementer", step.task, step.phase, worker.token)
	}
	r.implement(worker, step)
	reviewer, review := r.nextStep("the prerequisite's review")
	if review.task != "a" || review.phase != string(phase.Reviewing) || reviewer.role != claim.RoleReviewer {
		t.Fatalf("the prerequisite gives %s/%s to %s, want a/reviewing to a reviewer", review.task, review.phase, reviewer.token)
	}
	r.review(reviewer, review)

	worker, step = r.nextStep("the plan's final implementation")
	if step.task != "b" || step.phase != string(phase.Implementing) || worker.role != claim.RoleImplementer {
		t.Fatalf("the dependent gives %s/%s to %s, want b/implementing to an implementer", step.task, step.phase, worker.token)
	}
	r.startedAfter("b", "a")
	child := r.openChild()
	r.implement(worker, step)
	tester, test := r.nextStep("the dependent's test while the child is open")
	if test.task != "b" || test.phase != string(phase.Testing) || tester.role != claim.RoleTester {
		t.Fatalf("the dependent gives %s/%s to %s, want b/testing to a tester", test.task, test.phase, tester.token)
	}
	r.test(tester, test)

	r.waitPhase(phase.Accepting)
	if got := r.signOff(r.key); got != r.lastStepInto() {
		t.Fatalf("sign-off with %s open entered %s, want %s", child, got, r.lastStepInto())
	}
	for _, kind := range []string{"retro", "merge"} {
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "task b to start its "+kind+" while the child is open", func() bool {
			var started bool
			if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from step_starts where issue = $1 and task = 'b' and kind = $2)`,
				r.key, kind).Scan(&started); err != nil {
				t.Fatal(err)
			}
			return started
		})
		if kind == "retro" && r.lastStepInto() == phase.Retro {
			retro, step := r.nextStep("the parent's retro")
			r.retroOf(retro, step)
		}
	}
	if shown := scratchIssueOf(t, r.dispatch.base, child); shown.Parent == nil || *shown.Parent != r.key || shown.Status != "triage" {
		t.Fatalf("after acceptance and merge start, Dispatch shows %+v for %s, want an open triage child of %s", shown, child, r.key)
	}
}

func TestAnExplicitPlanCanStartItsFirstStepWithAnOpenChild(t *testing.T) {
	t.Parallel()
	r := newChildBoundaryRig(t)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester"}})
	r.openChild()
	r.openGate(phase.Implementing)
	_, step := r.nextStep("the owner plan's first step")
	if step.task != "a" || step.phase != string(phase.Implementing) {
		t.Fatalf("the parent started %s/%s, want a/implementing", step.task, step.phase)
	}
}

func newChildBoundaryRig(t *testing.T) childBoundaryRig {
	t.Helper()
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{}, nil)
	recordOutboxWrites(t, r.st.Pool())
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)
	return childBoundaryRig{r}
}

func (r childBoundaryRig) startParentImplementation(explicit bool) (*stepClaimant, taskStep) {
	r.t.Helper()
	if explicit {
		r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester"}})
		r.openGate(phase.Implementing)
	} else {
		r.openGate(phase.Planning)
		r.plan()
	}
	worker, step := r.nextStep("the parent's implementation step")
	if step.phase != string(phase.Implementing) {
		r.t.Fatalf("first worker step is %s/%s, want implementing", step.task, step.phase)
	}
	return worker, step
}

func (r childBoundaryRig) openChild() string {
	r.t.Helper()
	var child createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{
		"project": r.cfg.Project, "title": "Collect calibration data from the instrument", "parent": r.key,
	}, http.StatusCreated, &child)
	if child.Key == "" {
		r.t.Fatal("Dispatch created no child")
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the child's open Dispatch state and parent to reach the daemon", func() bool {
		var seen bool
		if err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from dispatch_issues where key = $1 and parent = $2)`, child.Key, r.key).Scan(&seen); err != nil {
			r.t.Fatal(err)
		}
		return seen
	})
	return child.Key
}

func (r childBoundaryRig) implementationEntry(worker *stepClaimant) int64 {
	r.t.Helper()
	var entry int64
	err := r.st.Pool().QueryRow(r.t.Context(), `select entry from step_starts
		where issue = $1 and role = 'implementer' and claim = $2 and run = 'open'`, r.key, string(worker.token)).Scan(&entry)
	if err != nil || entry == 0 {
		r.t.Fatalf("the original implementation claim %s has no live entry: %d, %v", worker.token, entry, err)
	}
	return entry
}

func (r childBoundaryRig) stepStarts(role claim.Role) int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from step_starts where issue = $1 and role = $2`, r.key, string(role)).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r childBoundaryRig) parentStopWrites() int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox_written where issue = $1 and
		(kind in ('phase_ended', 'issue_suspend') or (kind = 'supervise' and payload->>'op' in ('retire_task', 'step_stop', 'suspend', 'issue_close', 'tree_close')))`, r.key).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}
