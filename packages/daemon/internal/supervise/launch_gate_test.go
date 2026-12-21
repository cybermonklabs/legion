package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A stop written after the outbox's start row was recorded on the claim (StartedBy) ends that
// start: the spawn the row then asks launches nothing, the claim stays queued with no process, and
// the spawn answers ErrStartStopped, so the row finishes without acting. The stop's fence is
// checked where the launch is made, not only where the row is accepted.
//
// The negative control is the launch gate taken out of launchTries (admitTry), under which the
// spawn after the stop starts a process.
func TestAStopAfterItsStartWasRecordedLeavesTheStartUnlaunched(t *testing.T) {
	t.Parallel()
	holds := true
	h, _ := refusingHarness(t, queuedClaim(), func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
	if err := h.m.StartedBy(h.ctx, 7, nil); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.must(operatorStop)

	err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase, StartRow: 7})
	h.wantStarts(testToken, 0)
	if !errors.Is(err, ErrStartStopped) {
		t.Fatalf("the spawn of start row 7 after the stop answered %v, want ErrStartStopped", err)
	}
	if got, stored := h.claim(), h.store.load(testToken); got.State != StateQueued || got.Locator != nil || stored.State != StateQueued {
		t.Fatalf("after the stopped start's spawn the claim is %s with process %+v and stored %s, want it queued with none",
			got.State, got.Locator, stored.State)
	}
}

// A start's launch parked at its issue pod's gate, written launching with no process, is ended by
// an operator's stop while it waits: the grant that comes after starts nothing and the claim stays
// queued. This pins the stop the launch gate's read of the row holds to (admitTry: the row still
// launching at the try's generation); the stop's let-go drops the parked wake first (letGo), so
// the grant's decision finds nothing to run.
func TestAStopWhileAStartWaitsAtThePodsGateLeavesTheStartUnlaunched(t *testing.T) {
	t.Parallel()
	holds := true
	h := podHarness(t, "")
	stepStandsAnswering(&holds, nil)(&h.deps)
	first, second := h.endedPodRole(claim.RoleArchitect), h.endedPodRole(claim.RoleImplementer)
	h.mustPostTo(first.m, RequestSpawn{Claim: first.token, Exempt: true})
	h.wantStarts(first.token, 1)
	h.parks(second, RequestSpawn{Claim: second.token, Start: startOfPhase}, 0)

	if err := h.postPromptly(second, RequestStop{Claim: second.token, By: AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("the operator's stop of the second, whose start waits at the pod's gate: %v", err)
	}
	h.loadEnds(first)
	h.settle(second.m)

	h.wantStarts(second.token, 0)
	if got := h.claimOf(second.m); got.State != StateQueued || got.Locator != nil {
		t.Fatalf("after the stop and the pod's grant the second is %s with process %+v, want it queued with none", got.State, got.Locator)
	}
}

// leavesAfterTheLaunchCheck is the store whose tree lifecycle check of a launch (CheckLaunch)
// answers as memStore's, and then has the claim's issue move to backlog, as a person's move that
// commits after that check and before the launch's try.
type leavesAfterTheLaunchCheck struct {
	*memStore
	leave bool
}

func (s *leavesAfterTheLaunchCheck) CheckLaunch(ctx context.Context, c Claim) error {
	err := s.memStore.CheckLaunch(ctx, c)
	if s.leave {
		s.setIssueStatus(c.Issue, "backlog")
	}
	return err
}

// An issue whose status leaves the workflow after its claim's launch passed the tree lifecycle
// check (CheckLaunch) and before the launch's try starts a process launches nothing: the gate
// right before the start reads the issue's status from the store (admitTry), and a claim that
// holds no task of work its issue still holds ends with no process started, queued. The control
// row is the same launch over an issue that stays in the workflow, which starts once.
//
// The negative control is the gate's read of the issue's status taken out, under which the launch
// over the issue moved to backlog starts a process.
func TestAnIssueThatLeftTheWorkflowAfterTheLaunchCheckLaunchesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		leave  bool
		starts int
	}{
		{"the issue moves to backlog after the launch check", true, 0},
		{"the control: the issue stays in the workflow", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holds := true
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			h.store.setIssueStatus(queuedClaim().Issue, "in_progress")
			h.deps.Store = &leavesAfterTheLaunchCheck{memStore: h.store, leave: tc.leave}
			if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
				t.Fatal(err)
			}
			h.start(queuedClaim())

			_ = h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase})
			h.wantStarts(testToken, tc.starts)
			if got := h.claim(); tc.leave && (got.State != StateQueued || got.Locator != nil) {
				t.Fatalf("after the launch over the issue that left the workflow the claim is %s with process %+v, want it queued with none",
					got.State, got.Locator)
			}
		})
	}
}

// A person's retry of a claim an operator stopped launches it (dispatch://INFRA-956 R3): the
// stop's end raised the fence to the claim's newest start row (Claim.StoppedStartRow), and the
// fence holds only a launch a workflow start raised (Claim.Start), which a person's retry is not.
//
// The negative control is the gate fencing every launch on the claim's newest start row, a
// person's retry among them, under which the retry starts nothing.
func TestAPersonsRetryOfAClaimAnOperatorStoppedLaunchesIt(t *testing.T) {
	t.Parallel()
	h, _ := refusingHarness(t, queuedClaim())
	h.reach(StateReady)
	if err := h.m.StartedBy(h.ctx, 7, nil); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.must(operatorStop)
	if stored := h.store.load(testToken); stored.State != StateQueued || stored.StoppedStartRow != 7 {
		t.Fatalf("after the stop the store holds %s with the stop's fence at %d, want queued at 7", stored.State, stored.StoppedStartRow)
	}
	started := h.starts(testToken)

	h.must(RequestAskedRetry{Claim: testToken, By: AskedByOperator})
	if n := h.starts(testToken) - started; n != 1 {
		t.Fatalf("the operator's retry of the stopped claim started %d processes, want one", n)
	}
	if got := h.claim(); got.State != StateLaunching || got.Locator == nil {
		t.Fatalf("after the retry the claim is %s with process %+v, want it launching with the process it started", got.State, got.Locator)
	}
}

// A person's retry of a claim an operator stopped while its start's launch waited at its issue
// pod's gate launches it (dispatch://INFRA-956 R3), though the claim still holds that start
// (Claim.Start) and the stop's fence stands at its start row: the fence holds only a try a
// workflow start raised, by that try's own start row, and a person's retry is no such try.
//
// The negative control is the fence weighed for every try, under which the retry starts nothing.
func TestAPersonsRetryOfAStoppedClaimThatHoldsAStartLaunchesIt(t *testing.T) {
	t.Parallel()
	holds := true
	h := podHarness(t, "")
	stepStandsAnswering(&holds, nil)(&h.deps)
	first, second := h.endedPodRole(claim.RoleArchitect), h.endedPodRole(claim.RoleImplementer)
	h.mustPostTo(first.m, RequestSpawn{Claim: first.token, Exempt: true})
	h.wantStarts(first.token, 1)
	if err := second.m.StartedBy(h.ctx, 7, nil); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.parks(second, RequestSpawn{Claim: second.token, Start: startOfPhase}, 0)
	if err := h.postPromptly(second, RequestStop{Claim: second.token, By: AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("the operator's stop of the second, whose start waits at the pod's gate: %v", err)
	}
	h.loadEnds(first)
	h.settle(second.m)
	if got := h.claimOf(second.m); got.State != StateQueued || got.Start == (StartWork{}) || got.StoppedStartRow != 7 {
		t.Fatalf("setup: after the stop the second is %s holding the start %+v with the stop's fence at %d, want it queued, holding its start, fenced at 7",
			got.State, got.Start, got.StoppedStartRow)
	}

	if err := h.postPromptly(second, RequestAskedRetry{Claim: second.token, By: AskedByOperator}); err != nil {
		t.Fatalf("the operator's retry of the stopped second: %v", err)
	}
	h.settle(second.m)
	h.wantStarts(second.token, 1)
}

// leavesWhileTheSpecIsBuilt builds every launch as testSpecs does, and has the claim's issue move
// to backlog while it builds the first one, as a person's move that commits while a launch's spec
// is built.
type leavesWhileTheSpecIsBuilt struct {
	*testSpecs
	store *memStore
	leave bool
}

func (s *leavesWhileTheSpecIsBuilt) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	spec, err := s.testSpecs.SpawnSpec(ctx, c)
	if s.leave {
		s.leave = false
		s.store.setIssueStatus(c.Issue, "backlog")
	}
	return spec, err
}

// An issue moved out of the workflow while its claim's launch builds its spec launches nothing:
// the launch gate reads the issue's status right before the runtime is asked to start the
// process, after the spec is built (start, gateTry). A move that lands after that read is met by
// the move's own end, which stops the process the launch started (internal/daemon's
// TestABacklogMoveAfterALaunchsGateReadStopsTheProcessItStarted).
//
// The negative control is the gate read before the spec is built, under which the launch starts a
// process.
func TestABacklogMoveWhileALaunchsSpecIsBuiltLaunchesNothing(t *testing.T) {
	t.Parallel()
	holds := true
	h := newBareHarness(t)
	stepStandsAnswering(&holds, nil)(&h.deps)
	h.store.setIssueStatus(queuedClaim().Issue, "in_progress")
	h.deps.Specs = &leavesWhileTheSpecIsBuilt{testSpecs: h.specs, store: h.store, leave: true}
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())

	_ = h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase})
	h.wantStarts(testToken, 0)
	if got := h.claim(); got.State != StateQueued || got.Locator != nil {
		t.Fatalf("after the launch over the issue moved while its spec was built the claim is %s with process %+v, want it queued with none",
			got.State, got.Locator)
	}
}

// The boot's relaunch of a workflow start's launch the previous daemon left unfinished
// (RequestSpawn.Unfinished) launches nothing where an operator's stop landed between the boot's
// release of that launch and the boot's relaunch of it: the stop ended the boot's relaunch owed
// (Claim.RelaunchOwedAt), which the spawn reads again under the claim's lock, and the launch is
// that workflow start's, by the start row the claim kept (Claim.LastStartRow), which the stop's
// fence holds.
//
// The negative control is the boot's relaunch weighed as the machine's own launch with no read of
// the owed mark, under which it starts a process after the stop.
func TestABootRelaunchAfterAStopThatLandedBeforeItLaunchesNothing(t *testing.T) {
	t.Parallel()
	holds := true
	c := queuedClaim()
	c.State, c.Generation, c.Start, c.LastStartRow = StateLaunching, 1, startOfPhase, 7
	h, _ := refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
	if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
		t.Fatalf("the boot's release = %t, %v; want it released", released, err)
	}
	h.must(operatorStop)

	_ = h.handle(RequestSpawn{Claim: testToken, Unfinished: true})
	h.wantStarts(testToken, 0)
	if got, stored := h.claim(), h.store.load(testToken); got.State != StateQueued || got.Locator != nil || stored.State != StateQueued || stored.OwedBootRelaunch() {
		t.Fatalf("after the boot's relaunch the claim is %s with process %+v and stored %s owing %t, want it queued, owing no boot relaunch",
			got.State, got.Locator, stored.State, stored.OwedBootRelaunch())
	}
}

// An operator's retry of a claim whose workflow start's launch the pacing parked over no process
// takes that launch over (runDroppedLaunchForRetry), and the launch it runs is then the person's:
// a move of the issue out of the workflow committed while the launch waited does not make the
// person's retry start nothing.
//
// The negative control is the taken-over launch keeping the workflow start's origin, under which
// the gate ends it for the issue that left the workflow.
func TestAnOperatorsRetryOfAParkedStartWhoseIssueLeftLaunchesIt(t *testing.T) {
	t.Parallel()
	holds := true
	h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.must(RequestSpawn{Claim: h.token})
	if err := second.StartedBy(h.ctx, 7, nil); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, StartRow: 7})
	h.wantStarts(secondToken, 0)
	h.store.setIssueStatus(second.Claim().Issue, "backlog")

	h.mustPostTo(second, RequestAskedRetry{Claim: secondToken, By: AskedByOperator})
	h.wantStarts(secondToken, 1)
}

// A Claude Code start the launch gate refuses forgets nothing: a claim whose recorded session ran
// another role profile than this launch is to forget that session and start fresh
// (SessionLossProfileChanged), and the forget is written only once the gate admits the try. Here
// an operator's stop ended the start row the spawn serves, so the gate refuses the try, and the
// claim still records its session for the next launch to resume.
//
// The negative control is the gate read after the forget is written, under which the refused try
// leaves the claim with its session forgotten.
func TestAFencedClaudeStartOnAnotherProfileForgetsNothing(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, runtime.BackendClaude, "legacy")
	r.reach(StateReady)
	recorded := r.claim().Session
	if err := r.m.StartedBy(r.ctx, 7, nil); err != nil {
		t.Fatalf("record start row 7: %v", err)
	}
	r.must(RequestStop{Claim: r.token, By: AskedByOperator, Asked: true})
	r.profiles.set("rebuilt")

	_ = r.handle(RequestSpawn{Claim: r.token, Start: startOfPhase, StartRow: 7})
	r.wantStarts(r.token, 1)
	if stored := r.store.load(r.token); recorded == "" || stored.Session != recorded || stored.State != StateQueued {
		t.Fatalf("after the refused start the store holds %s with session %q, want it queued still recording %q", stored.State, stored.Session, recorded)
	}
	r.wantNothingLost()
}

// launchedOrigin is the origin the newest "supervise: launched" line of token's machine names,
// "" where the machine launched nothing.
func launchedOrigin(h *harness, token claim.Token) string {
	var origin string
	for _, r := range h.records.of("supervise: launched") {
		if c, ok := r.attr("claim"); ok && c.String() == string(token) {
			if o, ok := r.attr("origin"); ok {
				origin = o.String()
			}
		}
	}
	return origin
}

// Every place a launch is raised names where it came from, and the launch carries that origin to
// the launch gate (admitTry) and to the line that records it (supervise: launched). Each row
// raises a launch through one setter and pins the origin the launched line names: a workflow
// start's spawn and retry, and the boot's relaunch of a workflow start's launch, are started; the
// operator's spawn, an asked retry, a fresh session and the paced launch an operator's retry takes
// over are asked; the controller keeper's spawn, the boot's relaunch of a launch no workflow start
// raised, a death's relaunch and the relaunch of a launch no process carries are automatic. A
// launch that names no origin is refused at the gate (launchUnset, errLaunchOriginUnset), so a
// new setter cannot leave its origin out and still launch.
//
// Not walked here: the admission at a reopened tree's open epoch (admitForOpenRun), the relaunch
// after an end from outside the pod, and the relaunch a replacement or a prompt failure makes
// through launch; each states automaticLaunch() at its one call site.
func TestEveryLaunchSetterNamesItsOrigin(t *testing.T) {
	t.Parallel()
	queued := func(t *testing.T, c Claim) *harness {
		holds := true
		h, _ := refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
		return h
	}
	unfinished := func(start StartWork, row int64) Claim {
		c := queuedClaim()
		c.State, c.Generation, c.Start, c.LastStartRow = StateLaunching, 1, start, row
		return c
	}
	failed := queuedClaim()
	failed.State = StateFailed
	for _, tc := range []struct {
		name  string
		raise func(t *testing.T) (*harness, claim.Token)
		want  launchOrigin
	}{
		{"the operator's spawn", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			h.must(RequestSpawn{Claim: testToken, Exempt: true})
			return h, testToken
		}, launchAsked},
		{"the controller keeper's spawn", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			h.must(RequestSpawn{Claim: testToken})
			return h, testToken
		}, launchAutomatic},
		{"a workflow start's spawn", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			if err := h.m.StartedBy(h.ctx, 7, nil); err != nil {
				t.Fatal(err)
			}
			h.must(RequestSpawn{Claim: testToken, Start: startOfPhase, StartRow: 7})
			return h, testToken
		}, launchStarted},
		{"a workflow start's retry", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, failed)
			if err := h.m.StartedBy(h.ctx, 7, nil); err != nil {
				t.Fatal(err)
			}
			h.must(RequestRetry{Claim: testToken, Start: startOfPhase, StartRow: 7})
			return h, testToken
		}, launchStarted},
		{"an asked retry", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, failed)
			h.must(RequestAskedRetry{Claim: testToken, By: AskedByOperator})
			return h, testToken
		}, launchAsked},
		{"a fresh session", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			h.must(RequestFreshSession{Claim: testToken, By: AskedByOperator})
			return h, testToken
		}, launchAsked},
		{"the boot's relaunch of a workflow start's launch", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, unfinished(startOfPhase, 7))
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
				t.Fatalf("release = %t, %v", released, err)
			}
			h.must(RequestSpawn{Claim: testToken, Unfinished: true})
			return h, testToken
		}, launchStarted},
		{"the boot's relaunch of a launch no workflow start raised", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, unfinished(StartWork{}, 0))
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); !released || err != nil {
				t.Fatalf("release = %t, %v", released, err)
			}
			h.must(RequestSpawn{Claim: testToken, Unfinished: true})
			return h, testToken
		}, launchAutomatic},
		{"a death's relaunch", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, queuedClaim())
			h.reach(StateReady)
			h.dies()
			h.relaunched()
			return h, testToken
		}, launchAutomatic},
		{"the relaunch of a launch no process carries", func(t *testing.T) (*harness, claim.Token) {
			h := queued(t, unfinished(StartWork{}, 0))
			h.m.RelaunchUnfinished()
			h.advance(testProbe)
			return h, testToken
		}, launchAutomatic},
		{"the paced launch an operator's retry takes over", func(t *testing.T) (*harness, claim.Token) {
			holds := true
			h := pacedHarness(t, wakeRate, stepStandsAnswering(&holds, nil))
			second := h.machineFor(wakeClaim(secondToken, StateQueued))
			h.must(RequestSpawn{Claim: h.token})
			if err := second.StartedBy(h.ctx, 7, nil); err != nil {
				t.Fatal(err)
			}
			h.mustPostTo(second, RequestSpawn{Claim: secondToken, Start: startOfPhase, StartRow: 7})
			h.mustPostTo(second, RequestAskedRetry{Claim: secondToken, By: AskedByOperator})
			return h, secondToken
		}, launchAsked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, token := tc.raise(t)
			if got := launchedOrigin(h, token); got != tc.want.String() {
				t.Fatalf("the launch names the origin %q, want %q", got, tc.want)
			}
		})
	}
}

// A launch that names no origin is refused at the gate: it starts nothing, and the claim's
// session ends, queued (errLaunchOriginUnset).
func TestALaunchThatNamesNoOriginStartsNothing(t *testing.T) {
	t.Parallel()
	holds := true
	c := queuedClaim()
	c.State, c.Generation = StateLaunching, 1
	h, _ := refusingHarness(t, c, func(h *harness) { stepStandsAnswering(&holds, nil)(&h.deps) })
	err := h.insideDecision(h.m, func() error { return h.m.launchTries(h.ctx, launchTry{}, nil) })
	h.wantStarts(testToken, 0)
	if !errors.Is(err, errLaunchOriginUnset) {
		t.Fatalf("the launch with no origin answered %v, want errLaunchOriginUnset", err)
	}
	if got := h.claim(); got.State != StateQueued || got.Locator != nil {
		t.Fatalf("after the launch with no origin the claim is %s with process %+v, want it queued with none", got.State, got.Locator)
	}
}
