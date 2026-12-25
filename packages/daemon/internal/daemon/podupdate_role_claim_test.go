package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const checkerRolesDrift = "roles implementer, without checker"

func (r *podUpdateRig) refuseRoleThePodLacks(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	refuse := func(method string) func(context.Context) error {
		return func(context.Context) error {
			launches := r.rt.CallsOf(method)
			spec := launches[len(launches)-1].Spec
			if spec.Claim != token {
				return nil
			}
			return fmt.Errorf("launch %s: %w", token, runtime.AwaitsPodUpdate(awaitedLocator(token, podUpdatePod, spec.Generation), podUpdateIssue, string(role)))
		}
	}
	r.rt.OnResume, r.rt.OnSpawn = refuse("Resume"), refuse("Spawn")
	r.rt.ScriptPodDrift(token, runtime.DriftReason{Kind: runtime.DriftRoles, Text: checkerRolesDrift})
	r.rt.ScriptPodRepository(token, podUpdateRepo)
}

func (r *podUpdateRig) operatorResumes() error {
	r.t.Helper()
	r.refuseRoleThePodLacks(checkerRole)
	m, ok := r.sup.Machine(r.tokens[checkerRole])
	if !ok {
		r.t.Fatal("the checker is not supervised")
	}
	return m.Handle(r.ctx, supervise.RequestResume{Claim: r.tokens[checkerRole], By: supervise.SuspendedByOperator})
}

func suspendedChecker() podUpdateRole {
	return podUpdateRole{role: checkerRole, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByOperator}
}

func (r *podUpdateRig) wantCheckerWaitsUncharged(what string, err error) {
	r.t.Helper()
	if !errors.Is(err, runtime.ErrAwaitingPodRound) {
		r.t.Fatalf("%s answered %v, want the runtime's wait for the pod's round", what, err)
	}
	r.wantCheckerAwaitsUncharged(what)
}

func (r *podUpdateRig) wantCheckerAwaitsUncharged(what string) {
	r.t.Helper()
	c := r.claimOf(checkerRole)
	if c.Budgets.LaunchFailures != 0 || c.State == supervise.StateFailed || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
		r.t.Fatalf("after %s the checker is %s with %d launch failures, process %+v, waiting on %+v; want no failure charged, no process and the pod %s",
			what, c.State, c.Budgets.LaunchFailures, c.Locator, c.AwaitsPod, podUpdatePod)
	}
}

func TestAClaimOfARoleThePodLacksWaitsUnchargedAndOpensARound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		roles  []podUpdateRole
		launch func(*podUpdateRig) error
		member claim.Role
	}{
		{name: "a resume", roles: []podUpdateRole{readyWorker(claim.RoleImplementer), suspendedChecker()},
			launch: (*podUpdateRig).operatorResumes, member: claim.RoleImplementer},
		{name: "a resume of the issue's only claim", roles: []podUpdateRole{suspendedChecker()},
			launch: (*podUpdateRig).operatorResumes, member: checkerRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, tc.roles...)
			rig.wantCheckerWaitsUncharged(tc.name, tc.launch(rig))
			spawns, resumes := len(rig.rt.CallsOf("Spawn")), len(rig.rt.CallsOf("Resume"))
			rig.retryLaunch()
			if after := len(rig.rt.CallsOf("Spawn")) + len(rig.rt.CallsOf("Resume")); after != spawns+resumes+1 {
				t.Fatalf("the minute's retry asked the runtime for %d launches, want one", after-spawns-resumes)
			}
			rig.wantCheckerAwaitsUncharged("the minute's retry of " + tc.name)

			rig.tick()
			opened := rig.awaitRound(tc.member, podUpdateRound)
			if opened.UpdateReasons != checkerRolesDrift || runtime.Breaks(opened.UpdateReasons) {
				t.Errorf("the round records reasons %q, want %q read through the waiting checker, with no mark of a drift that breaks",
					opened.UpdateReasons, checkerRolesDrift)
			}
		})
	}
}

type declineWriter struct {
	name  string
	write func(*podUpdateRig, time.Time)
}

var declineWriters = []declineWriter{
	{name: "a round's keep", write: func(r *podUpdateRig, at time.Time) {
		r.t.Helper()
		if _, err := r.st.DeclinePodReplacement(r.ctx, podUpdateProject, podUpdateIssue, declineOf(claim.RoleImplementer, podUpdatePod, at, roundUnpushed, nil)); err != nil {
			r.t.Fatalf("record a round's keep of the pod: %v", err)
		}
	}},
	{name: "a left pod's close", write: func(r *podUpdateRig, at time.Time) {
		r.t.Helper()
		if _, err := r.st.DeclineLeftPodClose(r.ctx, podUpdateProject, podUpdateIssue, declineOf(claim.RoleImplementer, podUpdatePod, at, roundUnpushed, nil)); err != nil {
			r.t.Fatalf("record a left pod's close declined: %v", err)
		}
	}},
}

func TestADeclineHoldsBackOnlyTheRoundOfAWaitThatBeganBeforeItsRead(t *testing.T) {
	t.Parallel()
	waits := []struct {
		name  string
		roles []podUpdateRole
		wait  func(*podUpdateRig)
	}{
		{name: "a start that waits", wait: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
		{name: "a claim that waits", roles: []podUpdateRole{suspendedChecker()},
			wait: func(r *podUpdateRig) { r.wantCheckerWaitsUncharged("the operator's resume", r.operatorResumes()) }},
	}
	for _, writer := range declineWriters {
		for _, w := range waits {
			t.Run(w.name+" after "+writer.name, func(t *testing.T) {
				t.Parallel()
				rig := podBuiltBeforeChecker(t, append([]podUpdateRole{readyWorker(claim.RoleImplementer)}, w.roles...)...)
				writer.write(rig, rig.clock.Now())
				rig.clock.advance(time.Minute)
				w.wait(rig)
				rig.tick()
				rig.awaitRound(claim.RoleImplementer, podUpdateRound)
				rig.wantNoControllerNotice("the round opened")
			})
			t.Run(writer.name+" after "+w.name, func(t *testing.T) {
				t.Parallel()
				rig := podBuiltBeforeChecker(t, append([]podUpdateRole{readyWorker(claim.RoleImplementer)}, w.roles...)...)
				w.wait(rig)
				rig.clock.advance(time.Minute)
				writer.write(rig, rig.clock.Now())
				rig.sweepsSettled(2)
				rig.noRoundOver("while a decline read after the wait began stands", claim.RoleImplementer)
				rig.wantNoControllerNotice("two sweeps while the decline stands")
			})
		}
	}
}

func TestANoReaderDeclineKeepsThePodWithoutTellingTheController(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		knownWork bool
	}{
		{name: "no known work"},
		{name: "known work", knownWork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			rig.startWaits(checkerRole, checkerWaits, true)
			rig.clock.advance(time.Minute)
			if tc.knownWork {
				declineWriters[0].write(rig, rig.clock.Now())
			}
			work, err := rig.st.DeclinedWorkOf(rig.ctx, podUpdateProject, podUpdateIssue, podUpdatePod)
			if err != nil {
				t.Fatal(err)
			}
			declined, err := noReaderDecline(podUpdateIssue, claim.RoleImplementer, store.PodReleaseUpdateRound, rig.clock.Now(),
				noReaderRead(podUpdateIssue, podUpdatePod), work, false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.st.DeclinePodReplacement(rig.ctx, podUpdateProject, podUpdateIssue, declined); err != nil {
				t.Fatal(err)
			}
			rig.clock.advance(2 * pods.DeclineUnreadRetry)
			rig.sweepsSettled(2)
			rig.noRoundOver("while the no-reader decline stands", claim.RoleImplementer)
			rig.wantNoControllerNotice("two sweeps while the no-reader decline stands")
		})
	}
}

func (r *podUpdateRig) projectPause(open *atomic.Int64) *projectPause {
	r.t.Helper()
	pods, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		r.t.Fatalf("read the pod records of LEGION: %v", err)
	}
	p := &projectPause{ctx: r.ctx, store: r.st, records: projectRecords{Store: r.records, project: "LEGION"}, pods: pods,
		project: "LEGION", token: podUpdateProject, now: r.clock.Now, log: quietLogger(),
		workflow: &workflowRuntime{pool: r.pool, log: quietLogger()}, supervisor: r.sup}
	r.sup.deps.Paused = func() (int64, bool) {
		id := open.Load()
		return id, id > 0
	}
	r.sup.deps.PauseStopped = p.stopped
	return p
}

func (r *podUpdateRig) startRow(role claim.Role) record.OutboxRow {
	r.t.Helper()
	for _, row := range r.rows(record.OutboxKindSupervise) {
		var start record.SuperviseRequest
		if err := json.Unmarshal(row.Payload, &start); err != nil {
			r.t.Fatalf("decode supervise row %d: %v", row.ID, err)
		}
		if row.Issue == podUpdateIssue && start.Op == "start" && string(start.Role) == string(role) {
			return row
		}
	}
	r.t.Fatalf("no start of %s is queued on %s", role, podUpdateIssue)
	return record.OutboxRow{}
}

func (r *podUpdateRig) fenceTry(row record.OutboxRow, role claim.Role, idleReleases bool) (record.OutboxRow, error) {
	r.t.Helper()
	return r.fenceTryIn(row, claim.Agent(role), role, idleReleases)
}

func (r *podUpdateRig) fenceTryIn(row record.OutboxRow, slot claim.Agent, role claim.Role, idleReleases bool) (record.OutboxRow, error) {
	r.t.Helper()
	lane := &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: r.sup,
		project: podUpdateProject, idleReleases: idleReleases, now: r.clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
	_, err := lane.roleWaitsForItsPod(r.ctx, row, record.Issue{Key: podUpdateIssue, Tree: podUpdateIssue, Project: "LEGION"}, slot, role, nil)
	if err != nil {
		row = retriedAfter(row, err, time.Now().UTC())
		r.startTried(row.ID, row.LastError, errors.Is(err, runtime.ErrAwaitsPodUpdate))
	}
	return row, err
}

func TestAPauseHoldOfAPodWhoseOnlyOwedLaunchesAreRolesItLacksHoldsNothingAfterTheResume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		implementerOwed bool
		noIdleRelease   bool
		declined        bool
	}{
		{name: "the checker is the one launch owed"},
		{name: "the implementer is owed a launch too", implementerOwed: true},
		{name: "the implementer is owed a launch too, under no idle release", implementerOwed: true, noIdleRelease: true},
		{name: "the implementer is owed a launch too, with a decline of the pod standing", implementerOwed: true, declined: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var open atomic.Int64
			var pauses *projectPause
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{
				pod:    podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}},
				paused: func() (int64, bool) { id := open.Load(); return id, id > 0 },
				pauseStopped: func(ctx context.Context, c supervise.Claim, stop supervise.PauseStop) error {
					return pauses.stopped(ctx, c, stop)
				},
			}, suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon), suspendedChecker())
			pauses = rig.projectPause(&open)
			rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())

			held := openLegionPause(t, rig.pool, rig.clock.Now())
			open.Store(held)
			if err := rig.machineOf(checkerRole).Handle(rig.ctx, supervise.RequestSuspend{Claim: rig.tokens[checkerRole],
				By: supervise.SuspendedByReleased, Pause: held, Reason: "the project is paused"}); err != nil && !errors.Is(err, supervise.ErrSuspendHeld) {
				t.Fatalf("the pause's stop of the checker: %v", err)
			}
			rig.retryLaunch()
			if c := rig.claimOf(checkerRole); c.State != supervise.StateSuspended || c.AwaitsPod != nil {
				t.Fatalf("after the pause's stop the checker is %s waiting on %+v, want suspended and waiting on nothing", c.State, c.AwaitsPod)
			}
			if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != "" {
				t.Fatalf("after the pause's stop the pod's hold ended as %q, want it standing", end)
			}
			if tc.implementerOwed {
				if err := pauses.stopped(rig.ctx, rig.claimOf(claim.RoleImplementer), supervise.PauseStop{Pause: held, LaunchOwed: true}); err != nil {
					t.Fatalf("the pause's stop of the implementer: %v", err)
				}
			}
			rig.clock.advance(time.Minute)
			endLegionPause(t, rig.pool, held, rig.clock.Now())
			open.Store(0)
			pauses.Resumed(rig.ctx, store.Pause{ID: held, Project: "LEGION"})
			if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != "" {
				t.Fatalf("the resume ended the pod's hold as %q, want it standing: no role of the pod is live", end)
			}
			if !tc.implementerOwed {
				hold, stands, err := rig.st.PausePodHoldOf(rig.ctx, "LEGION", podUpdateIssue)
				if err != nil || !stands || !slices.Equal(hold.RolesOnly, []claim.Role{checkerRole}) {
					t.Fatalf("after the resume the pod's hold stands = %t (%v) and only %v still need it; want it standing for the checker alone", stands, err, hold.RolesOnly)
				}
			}

			if tc.declined {
				declineWriters[0].write(rig, rig.clock.Now())
			}
			if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole, !tc.noIdleRelease); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("the try of the checker's pause-wake start answered %v, want a wait for the pod", err)
			}
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.sweepsSettled(2)
			end := podHoldEnd(t, rig.pool, podUpdateIssue)
			if !tc.implementerOwed {
				rig.wantNoControllerNotice("two sweeps after the resume, while the hold that only the checker, a role the pod lacks, needs holds nothing")
				return
			}
			if end != "" {
				t.Fatalf("after the resume the pod's hold ended as %q, want it standing until the implementer is ready", end)
			}
			rig.wantNoControllerNotice("two sweeps while the hold of the ended pause stands")
		})
	}
}

func TestAStartWaitingOnAHeldPodWithOnlyRetiredClaimsStaysWaiting(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateRetired})
	held := openLegionPause(t, rig.pool, rig.clock.Now())
	holdLegionPod(t, rig.st, held, podUpdateIssue, rig.clock.Now())
	rig.clock.advance(time.Minute)
	endLegionPause(t, rig.pool, held, rig.clock.Now())

	rig.startWaits(checkerRole, "", false)
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set held_by_pause = $2 where id = $1`, rig.startRow(checkerRole).ID, held); err != nil {
		t.Fatalf("mark the checker's start held by pause %d: %v", held, err)
	}
	if hold, stands, err := rig.st.PausePodHoldOf(rig.ctx, "LEGION", podUpdateIssue); err != nil || !stands || !hold.UnusedSince.IsZero() {
		t.Fatalf("the pod's hold = %+v, %t, %v; want it standing over a pod the held start still needs", hold, stands, err)
	}
	if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole, true); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("the try of the checker's start answered %v, want a wait for the pod that tells nobody", err)
	}
	rig.wantNoControllerNotice("the start's fence while a pause's hold keeps the pod")

	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.sweepsSettled(2)
	rig.wantNoControllerNotice("two sweeps while the hold of the ended pause stands")
}

func TestAStartWaitingOnAnUnusedHeldPodWithOnlyRetiredClaimsStaysWaiting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		idleReleases bool
		declined     bool
	}{
		{name: "under no idle release"},
		{name: "with the idle release on and a decline of the pod standing", idleReleases: true, declined: true},
		{name: "with the idle release on", idleReleases: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateRetired})
			held := openLegionPause(t, rig.pool, rig.clock.Now())
			holdLegionPod(t, rig.st, held, podUpdateIssue, rig.clock.Now())
			rig.clock.advance(time.Minute)
			ended := rig.clock.Now()
			endLegionPause(t, rig.pool, held, ended)
			if tc.declined {
				declineWriters[0].write(rig, ended)
			}
			if hold, stands, err := rig.st.PausePodHoldOf(rig.ctx, "LEGION", podUpdateIssue); err != nil || !stands || !hold.UnusedSince.Equal(ended) {
				t.Fatalf("the pod's hold = %+v, %t, %v; want it standing over a pod unused since the pause's end %s", hold, stands, err, ended)
			}

			rig.startWaits(checkerRole, "", false)
			row := rig.startRow(checkerRole)
			for _, attempt := range []string{"first", "second"} {
				var err error
				row, err = rig.fenceTry(row, checkerRole, tc.idleReleases)
				if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
					t.Fatalf("the %s try of the checker's start answered %v, want a wait for the pod", attempt, err)
				}
			}
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.sweepsSettled(2)

			rig.wantNoControllerNotice("two tries and two sweeps over a pod nothing needs")
		})
	}
}

func TestARoundOnlyAClaimsWaitOpenedOpensAgainAfterARestart(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), suspendedChecker())
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	next := rig.restart()
	for _, token := range next.tokens {
		next.rt.ScriptPodDrift(token)
		next.rt.ScriptPodRepository(token, podUpdateRepo)
	}
	next.sweepsSettled(1)
	next.awaitClaim(claim.RoleImplementer, "the round ended at the restart's first reading", func(c supervise.Claim) bool { return c.UpdateRound == "" })

	next.refuseRoleThePodLacks(checkerRole)
	next.refusedFirstLaunch(checkerRole)
	next.sweepsSettled(2)
	opened := next.awaitRound(claim.RoleImplementer, podUpdateRound)
	if opened.UpdateReasons != checkerRolesDrift {
		t.Errorf("the round opened again records reasons %q, want %q read through the waiting checker", opened.UpdateReasons, checkerRolesDrift)
	}
}

func TestAStartsFenceLeavesAWaitOnAPodAClaimAwaitsToTheWalk(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, suspendedChecker())
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	rig.startWaits(checkerRole, "", false)
	row := rig.startRow(checkerRole)
	for _, attempt := range []string{"first", "second"} {
		var err error
		row, err = rig.fenceTry(row, checkerRole, false)
		if !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the %s try answered %v, want a wait for the pod that tells nobody", attempt, err)
		}
	}
	rig.wantNoControllerNotice("two tries of the start while the checker's claim waits on the pod")
	rig.tick()
	rig.awaitRound(checkerRole, podUpdateRound)
	rig.wantNoControllerNotice("the sweep that opened the round")
}

func TestARoundCapKeepsAStartWaitingWithoutACopy(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer)
	rig.wantNoControllerNotice("two sweeps while the limit holds the round back")
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
}

func TestARoundCapKeepsAClaimWaitingWithoutACopy(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), suspendedChecker())
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer, checkerRole)
	rig.wantNoControllerNotice("the sweeps while the limit holds the round back")
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.tick()
	if opened := rig.awaitRound(claim.RoleImplementer, podUpdateRound); opened.UpdateReasons != checkerRolesDrift {
		t.Errorf("the round records reasons %q, want %q read through the waiting checker", opened.UpdateReasons, checkerRolesDrift)
	}
}

func TestALimitHeldClaimThatWaitsOnThePodForAnotherCauseIsToldNothingOfIt(t *testing.T) {
	t.Parallel()
	const otherIssue, otherPod = "LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47"
	for _, tc := range []struct {
		name    string
		checker bool
	}{
		{name: "the implementer alone"},
		{name: "beside a claim of a role the pod lacks", checker: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			roles := []podUpdateRole{readyWorker(claim.RoleImplementer)}
			if tc.checker {
				roles = append(roles, suspendedChecker())
			}
			rig := podBuiltBeforeChecker(t, roles...)
			rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
			other := rig.driftingIssue(otherIssue, otherPod)
			rig.drifts(podUpdateExchangeDrift)
			rig.refuseUntilReplaced(claim.RoleImplementer)
			rig.diesRefused(claim.RoleImplementer)
			waiting := []claim.Role{claim.RoleImplementer}
			if tc.checker {
				rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
				waiting = append(waiting, checkerRole)
			}
			rig.sweepsSettled(1)
			testwait.Eventually(t, otherIssue+" to record the one open round", func() bool {
				return rig.machineClaim(other).UpdateRound == supervise.PodRound(otherPod)
			})
			rig.sweepsSettled(2)
			rig.noRoundOver("while the other issue holds the one open round", waiting...)
			rig.wantNoControllerNotice("the sweeps while the limit holds the round back")
		})
	}
}

func TestAWaitWhileTheClaimsRecordTwoPodsEndsAtTheClaimsNextTry(t *testing.T) {
	t.Parallel()
	implementer := readyWorker(claim.RoleImplementer)
	implementer.pod = podUpdateReplacementPod
	rig := podBuiltBeforeChecker(t, implementer, suspendedChecker())
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.noRoundOver("while the claims record two pods", claim.RoleImplementer, checkerRole)
	if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole, true); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("the try of the checker's start answered %v, want a wait for the pod that tells nobody", err)
	}
	rig.wantNoControllerNotice("the sweeps and the start's try while the claims record two pods")

	rig.rt.OnSpawn, rig.rt.OnResume = nil, nil
	rig.retryLaunch()
	if c := rig.claimOf(checkerRole); c.Locator == nil || c.AwaitsPod != nil || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("after its next try the checker records process %+v, waits on %+v and has %d launch failures; want it launched, waiting on nothing, uncharged",
			c.Locator, c.AwaitsPod, c.Budgets.LaunchFailures)
	}
}
