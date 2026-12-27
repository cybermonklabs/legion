package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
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
	return m.Handle(r.ctx, supervise.RequestSpawn{Claim: r.tokens[checkerRole], Exempt: true})
}

func suspendedChecker() podUpdateRole {
	return podUpdateRole{role: checkerRole, state: supervise.StateQueued}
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

			rig.walk()
			opened := rig.awaitRound(tc.member, podUpdateRound)
			if opened.UpdateReasons != checkerRolesDrift+awaitedRoundMark || runtime.Breaks(opened.UpdateReasons) {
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

func (r *podUpdateRig) podWaitHeldNotices() []record.ControllerNotice {
	r.t.Helper()
	var held []record.ControllerNotice
	for _, notice := range r.notices() {
		if notice.Kind == record.PodWaitHeldNotice {
			held = append(held, notice)
		}
	}
	return held
}

func (r *podUpdateRig) wantPodWaitToldOnce(what string, role claim.Role) string {
	r.t.Helper()
	notices := r.podWaitHeldNotices()
	if len(notices) != 1 {
		r.t.Fatalf("%s: the controller was told %d pod-wait-held notices (%+v), want one", what, len(notices), notices)
	}
	if notices[0].Role != role {
		r.t.Errorf("%s: the notice is of %q, want %q", what, notices[0].Role, role)
	}
	for _, want := range []string{string(role), podUpdateIssue, podUpdatePod} {
		if !strings.Contains(notices[0].Reason, want) {
			r.t.Errorf("%s: the notice %q does not name %q", what, notices[0].Reason, want)
		}
	}
	return notices[0].Reason
}

func (r *podUpdateRig) wantPodWaitToldNothing(what string) {
	r.t.Helper()
	if notices := r.podWaitHeldNotices(); len(notices) != 0 {
		r.t.Errorf("%s: the controller was told %+v, want nothing", what, notices)
	}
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
				rig.wantPodWaitToldNothing("the round opened")
			})
			t.Run(writer.name+" after "+w.name, func(t *testing.T) {
				t.Parallel()
				rig := podBuiltBeforeChecker(t, append([]podUpdateRole{readyWorker(claim.RoleImplementer)}, w.roles...)...)
				w.wait(rig)
				rig.clock.advance(time.Minute)
				writer.write(rig, rig.clock.Now())
				rig.sweepsSettled(2)
				rig.noRoundOver("while a decline read after the wait began stands", claim.RoleImplementer)
				told := rig.wantPodWaitToldOnce("two sweeps while the decline stands", checkerRole)
				for _, want := range []string{"work that no branch or tag on origin holds", "starts or runs a turn"} {
					if !strings.Contains(told, want) {
						t.Errorf("the notice %q does not name %q", told, want)
					}
				}
			})
		}
	}
}

func TestAWaitingRoleBehindANoReaderDeclineGetsTheRecoveryGuide(t *testing.T) {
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
				noReaderRead(podUpdateIssue, podUpdatePod), work)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.st.DeclinePodReplacement(rig.ctx, podUpdateProject, podUpdateIssue, declined); err != nil {
				t.Fatal(err)
			}
			rig.clock.advance(2 * pods.DeclineUnreadRetry)
			rig.sweepsSettled(2)
			rig.noRoundOver("while the no-reader decline stands", claim.RoleImplementer)
			told := rig.wantPodWaitToldOnce("two sweeps while the no-reader decline stands", checkerRole)
			if hasGuide := strings.Contains(told, noReaderRules); hasGuide == tc.knownWork {
				t.Errorf("the notice %q includes the no-reader recovery guide = %t, want %t", told, hasGuide, !tc.knownWork)
			}
		})
	}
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

func (r *podUpdateRig) fenceTry(row record.OutboxRow, role claim.Role) (record.OutboxRow, error) {
	r.t.Helper()
	return r.fenceTryIn(row, claim.Agent(role), role)
}

func (r *podUpdateRig) fenceTryIn(row record.OutboxRow, slot claim.Agent, role claim.Role) (record.OutboxRow, error) {
	r.t.Helper()
	lane := &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: r.sup,
		project: podUpdateProject, now: r.clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
	_, err := lane.roleWaitsForItsPod(r.ctx, row, record.Issue{Key: podUpdateIssue, Tree: podUpdateIssue, Project: "LEGION"}, slot, role, nil)
	if err != nil {
		row = retriedAfter(row, err, time.Now().UTC())
		r.startTried(row.ID, row.LastError, errors.Is(err, runtime.ErrAwaitsPodUpdate))
	}
	return row, err
}

func TestARoundThatAClaimsWaitOpenedGoesOnOnceTheWaitIsForgotten(t *testing.T) {
	t.Parallel()
	opened := func(t *testing.T) (*podUpdateRig, int) {
		t.Helper()
		rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), suspendedChecker())
		rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
		rig.walk()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		rig.walk()
		return rig, rig.askedOf(claim.RoleImplementer)
	}
	goesOn := func(t *testing.T, rig *podUpdateRig, asked int) {
		t.Helper()
		if awaited := rig.claimOf(checkerRole).AwaitsPod; awaited != nil {
			t.Fatalf("the checker waits on %+v, want its wait forgotten: this case needs a round whose wait is unknown", awaited)
		}
		for range 3 {
			rig.clock.advance(time.Minute)
			rig.walk()
		}
		c := rig.claimOf(claim.RoleImplementer)
		if c.UpdateRound != podUpdateRound || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(podUpdateStart) {
			t.Errorf("the implementer records round %q opened at %v, want the round %s of %s", c.UpdateRound, c.UpdateOpenedAt, podUpdateRound, podUpdateStart)
		}
		if again := rig.askedOf(claim.RoleImplementer); asked != 1 || again != asked {
			t.Errorf("the implementer was asked %d times, then %d times in all, want once", asked, again)
		}
	}
	t.Run("by a restart of the daemon", func(t *testing.T) {
		t.Parallel()
		rig, asked := opened(t)
		goesOn(t, rig.restart(), asked)
	})
	t.Run("by a try that fails for another cause", func(t *testing.T) {
		t.Parallel()
		rig, asked := opened(t)
		late := func(context.Context) error { return errors.New("the GitHub credential is late") }
		rig.rt.OnResume, rig.rt.OnSpawn = late, late
		rig.retryLaunch()
		goesOn(t, rig, asked)
	})
}

func TestAStartsFenceLeavesAWaitOnAPodAClaimAwaitsToTheWalk(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, suspendedChecker())
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	rig.startWaits(checkerRole, "", false)
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	row := rig.startRow(checkerRole)
	for _, attempt := range []string{"first", "second"} {
		var err error
		row, err = rig.fenceTry(row, checkerRole)
		if !errors.Is(err, runtime.ErrAwaitsPodUpdate) || strings.HasPrefix(err.Error(), startWaitToldPrefix) {
			t.Fatalf("the %s try answered %v, want a wait for the pod that tells nobody", attempt, err)
		}
	}
	rig.wantPodWaitToldNothing("two tries of the start while the checker's claim waits on the pod")
	rig.sweepsSettled(2)
	rig.wantPodWaitToldOnce("two sweeps while the decline holds back the round", checkerRole)
}

func TestALimitThatHoldsBackTheRoundAStartWaitsOnIsToldOnce(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer)
	if told := rig.wantPodWaitToldOnce("two sweeps while the limit holds the round back", checkerRole); !strings.Contains(told, "pod_update_max_open_rounds (1)") {
		t.Errorf("the notice %q does not name the limit that holds the round back", told)
	}
	rig.s.cfg.PodUpdateMaxOpenRounds = nil
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
}

func TestALimitThatHoldsBackTheRoundAClaimWaitsOnIsToldOnce(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), suspendedChecker())
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer, checkerRole)
	if told := rig.wantPodWaitToldOnce("the sweeps while the limit holds the round back", checkerRole); !strings.Contains(told, "pod_update_max_open_rounds (1)") {
		t.Errorf("the notice %q does not name the limit that holds the round back", told)
	}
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
			if !tc.checker {
				rig.wantPodWaitToldNothing("the sweeps while the limit holds back the round the implementer waits on")
				return
			}
			told := rig.wantPodWaitToldOnce("the sweeps while the limit holds the round back", checkerRole)
			if strings.Contains(told, string(claim.RoleImplementer)) {
				t.Errorf("the notice %q names the implementer, a role the pod was built with", told)
			}
		})
	}
}

func TestALaterWaitTheSameLimitHoldsBackIsToldAgain(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
	row := rig.startWaits(checkerRole, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.wantPodWaitToldOnce("two sweeps while the limit holds the round back", checkerRole)

	rig.startTried(row, "Dispatch is down", false)
	rig.sweepsSettled(1)
	rig.clock.advance(time.Minute)
	rig.startTried(row, checkerWaits, true)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue still holds the one open round", claim.RoleImplementer)
	notices := rig.podWaitHeldNotices()
	if len(notices) != 2 {
		t.Fatalf("the controller was told %d pod-wait-held notices (%+v), want two: one of each wait the limit held back", len(notices), notices)
	}
	for i, notice := range notices {
		if notice.Role != checkerRole || !strings.Contains(notice.Reason, "pod_update_max_open_rounds (1)") {
			t.Errorf("notice %d is of %q and reads %q, want the checker's, naming the limit that holds the round back", i+1, notice.Role, notice.Reason)
		}
	}
}

func TestALaterClaimsWaitAddedToALimitsToldMarkIsNotToldAgain(t *testing.T) {
	t.Parallel()
	const criticRole = claim.Role("critic")
	criticWaits := pods.StartWaitsForPodPrefix + "critic of " + podUpdateIssue + ": the pod " + podUpdatePod +
		" was built before the issue's plan named critic; its update round or its release replaces it"
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{
		pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod, criticRole: podUpdatePod}},
	}, readyWorker(claim.RoleImplementer), suspendedChecker())
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")

	criticRow := rig.startWaits(criticRole, criticWaits, true)
	rig.sweepsSettled(2)
	rig.wantPodWaitToldOnce("two sweeps while only the critic's start waits", criticRole)

	rig.clock.advance(time.Minute)
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	rig.clock.advance(time.Minute)
	rig.sweepsSettled(2)
	if notices := rig.podWaitHeldNotices(); len(notices) != 2 || notices[1].Role != checkerRole {
		t.Fatalf("after the checker's claim began waiting the controller was told %+v, want two notices, the second of the checker", notices)
	}

	rig.startTried(criticRow, "Dispatch is down", false)
	rig.sweepsSettled(2)
	rig.noRoundOver("while the other issue still holds the one open round", claim.RoleImplementer, checkerRole)
	notices := rig.podWaitHeldNotices()
	if len(notices) != 2 {
		t.Fatalf("after the critic's wait ended the controller was told %d pod-wait-held notices (%+v), want two: the checker's wait never ended", len(notices), notices)
	}
	for i, want := range []claim.Role{criticRole, checkerRole} {
		if notices[i].Role != want || !strings.Contains(notices[i].Reason, "pod_update_max_open_rounds (1)") {
			t.Errorf("notice %d is of %q and reads %q, want %q naming the limit that holds the round back", i+1, notices[i].Role, notices[i].Reason, want)
		}
	}
}

func TestAWaitIsMarkedToldOnlyOnceItsNoticeIsWritten(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), suspendedChecker())
	rig.wantCheckerWaitsUncharged("the operator's resume", rig.operatorResumes())
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	enqueue := rig.s.plan.enqueue
	var refused atomic.Bool
	rig.s.plan.enqueue = func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
		if notice, ok := payloads[0].(record.ControllerNotice); ok && notice.Kind == record.PodWaitHeldNotice && !refused.Swap(true) {
			return false, nil
		}
		return enqueue(ctx, issue, payloads...)
	}
	rig.sweepsSettled(1)
	rig.wantPodWaitToldNothing("a sweep whose notice the store wrote nothing of")
	rig.clock.advance(time.Minute)
	rig.sweepsSettled(2)
	rig.wantPodWaitToldOnce("the two sweeps after it", checkerRole)
}

func TestAPodWaitNoticeNamesWhetherThePodLacksARoleOrASlot(t *testing.T) {
	t.Parallel()
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	slotWaits := func(r *podUpdateRig) int64 {
		return r.startWaitsClaim(claim.RoleImplementer, second, implementerWaits, true)
	}
	checkerStartWaits := func(r *podUpdateRig) int64 { return r.startWaits(checkerRole, checkerWaits, true) }
	const slotMade = "was made without implementer-2, the slot of the claim's agent"
	waits := []struct {
		name          string
		lacks         map[claim.Role]string
		starts        []func(*podUpdateRig) int64
		role          claim.Role
		want, refused string
	}{
		{name: "a slot the pod lacks", lacks: map[claim.Role]string{"implementer-2": podUpdatePod},
			starts: []func(*podUpdateRig) int64{slotWaits}, role: claim.RoleImplementer,
			want: slotMade, refused: "before the issue's plan named"},
		{name: "a role the pod lacks", lacks: map[claim.Role]string{checkerRole: podUpdatePod},
			starts: []func(*podUpdateRig) int64{checkerStartWaits}, role: checkerRole,
			want: "was made before the issue's plan named checker", refused: "the slot of the claim's agent"},
		{name: "a slot and a role the pod lacks", lacks: map[claim.Role]string{"implementer-2": podUpdatePod, checkerRole: podUpdatePod},
			starts: []func(*podUpdateRig) int64{slotWaits, checkerStartWaits}, role: claim.RoleImplementer,
			want: slotMade + ", and before the issue's plan named checker"},
	}
	holders := []struct {
		name   string
		member podUpdateRole
		hold   func(r *podUpdateRig, wait func() []int64)
	}{
		{name: "a standing decline", member: readyWorker(claim.RoleImplementer), hold: func(r *podUpdateRig, wait func() []int64) {
			wait()
			r.clock.advance(time.Minute)
			declineWriters[0].write(r, r.clock.Now())
		}},
		{name: "pod_update_max_open_rounds", member: readyWorker(claim.RoleImplementer), hold: func(r *podUpdateRig, wait func() []int64) {
			r.s.cfg.PodUpdateMaxOpenRounds = new(1)
			r.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
			wait()
		}},
	}
	for _, holder := range holders {
		for _, w := range waits {
			t.Run(w.name+" behind "+holder.name, func(t *testing.T) {
				t.Parallel()
				rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: w.lacks}}, holder.member)
				holder.hold(rig, func() []int64 {
					rows := make([]int64, 0, len(w.starts))
					for _, start := range w.starts {
						rows = append(rows, start(rig))
					}
					return rows
				})
				rig.sweepsSettled(2)
				told := rig.wantPodWaitToldOnce("two sweeps while "+holder.name+" holds the round back", w.role)
				if !strings.Contains(told, w.want) {
					t.Errorf("the notice %q does not say %q", told, w.want)
				}
				if w.refused != "" && strings.Contains(told, w.refused) {
					t.Errorf("the notice %q says %q", told, w.refused)
				}
			})
		}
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
	if _, err := rig.fenceTry(rig.startRow(checkerRole), checkerRole); !errors.Is(err, runtime.ErrAwaitsPodUpdate) ||
		strings.HasPrefix(err.Error(), startWaitToldPrefix) {
		t.Fatalf("the try of the checker's start answered %v, want a wait for the pod that tells nobody", err)
	}
	rig.wantPodWaitToldNothing("the sweeps and the start's try while the claims record two pods")

	rig.rt.OnSpawn, rig.rt.OnResume = nil, nil
	rig.retryLaunch()
	if c := rig.claimOf(checkerRole); c.Locator == nil || c.AwaitsPod != nil || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("after its next try the checker records process %+v, waits on %+v and has %d launch failures; want it launched, waiting on nothing, uncharged",
			c.Locator, c.AwaitsPod, c.Budgets.LaunchFailures)
	}
}

type replacedPodRuntime struct {
	*fake.Runtime
	reads int
}

func (r *replacedPodRuntime) PodLacks(_ string, _ claim.Agent, role claim.Role) (string, runtime.PodLack) {
	r.reads++
	if r.reads == 1 && role == checkerRole {
		return podUpdatePod, runtime.PodLack{Role: true}
	}
	return podUpdateReplacementPod, runtime.PodLack{}
}

func TestWaitingRolesKeepsTheLackReadWhenThePodChangesMidSweep(t *testing.T) {
	t.Parallel()
	rt := &replacedPodRuntime{Runtime: fake.NewRuntime()}
	s := &supervision{runtime: rt, log: quietLogger()}
	checker := waitingOn(t, checkerRole, podUpdatePod, "", true)
	waiters := s.waitingRoles(podUpdateIssue, podUpdatePod, []supervise.Claim{checker}, nil, podPlanRoles{}, nil)
	want := []podWaiter{{role: checkerRole, slot: claim.Agent(checkerRole), lack: runtime.PodLack{Role: true}}}
	if !slices.Equal(waiters, want) {
		t.Errorf("waitingRoles = %+v, want %+v: the checker's claim, with the role the read that took it found the pod lacks", waiters, want)
	}
	if made, wantMade := podMadeList(waiters), "before the issue's plan named checker"; made != wantMade {
		t.Errorf("podMadeList = %q, want %q", made, wantMade)
	}
	if rt.reads != 1 {
		t.Errorf("the runtime read what the pod lacks of the checker's claim %d times, want once", rt.reads)
	}
}

func TestAPodWaitNoticeSaysNoPlanNamedARoleItsReadingDidNotAsk(t *testing.T) {
	t.Parallel()
	const prober claim.Role = "prober"
	const unasked = "without a slot or a role this start needs"
	const planNamed = "before the issue's plan named checker"
	implementer := claim.Agent(claim.RoleImplementer)
	rt := podRolesRuntime{Runtime: fake.NewRuntime(), podFacts: podFacts{lacks: map[claim.Role]string{prober: podUpdatePod, checkerRole: podUpdatePod}}}
	s := &supervision{runtime: rt, log: quietLogger()}
	keyedClaim := func(t *testing.T, role claim.Role) supervise.Claim {
		token := agentClaimToken(t, podUpdateIssue, implementer)
		awaited := awaitedLocator(token, podUpdatePod, waitingGeneration)
		return supervise.Claim{Token: token, Issue: podUpdateIssue, Role: role, State: supervise.StateLaunching, AwaitsPod: &awaited}
	}
	for _, tc := range []struct {
		name    string
		waiters func(*testing.T) []podWaiter
		role    claim.Role
		slot    claim.Agent
		want    string
	}{
		{name: "a claim of prober in the implementer's slot", role: prober, slot: implementer, want: unasked,
			waiters: func(t *testing.T) []podWaiter {
				return s.waitingRoles(podUpdateIssue, podUpdatePod, []supervise.Claim{keyedClaim(t, prober)}, nil, podPlanRoles{}, nil)
			}},
		{name: "the control: a claim of the checker in its own slot", role: checkerRole, slot: claim.Agent(checkerRole), want: planNamed,
			waiters: func(t *testing.T) []podWaiter {
				return s.waitingRoles(podUpdateIssue, podUpdatePod, []supervise.Claim{waitingOn(t, checkerRole, podUpdatePod, "", true)}, nil, podPlanRoles{}, nil)
			}},
		{name: "the control: the walk's start of the checker in the implementer's slot, asked of the plan", role: checkerRole, slot: implementer, want: planNamed,
			waiters: func(t *testing.T) []podWaiter {
				waiting := []record.WaitingStart{{Role: checkerRole, Slot: implementer}}
				var asked []claim.Role
				reader := &supervision{runtime: rt, log: quietLogger(), planRole: func(_ context.Context, _ string, role claim.Role) (record.PlanRole, bool, error) {
					asked = append(asked, role)
					return record.PlanRole{}, false, nil
				}}
				plans := reader.readPodPlanRoles(context.Background(), podUpdateIssue, waiting, nil)
				if plans.err() != nil || !slices.Equal(asked, []claim.Role{checkerRole}) {
					t.Fatalf("the walk's reading asked the plan for %v and failed with %v, want one read of the checker, which answers", asked, plans.err())
				}
				return s.waitingRoles(podUpdateIssue, podUpdatePod, nil, waiting, plans, nil)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			waiters := tc.waiters(t)
			if len(waiters) != 1 {
				t.Fatalf("the waits = %+v, want the one wait of the %s", waiters, tc.role)
			}
			w := waiters[0]
			if w.role != tc.role || w.slot != tc.slot || w.lack != (runtime.PodLack{Role: true}) || !w.lack.Any() {
				t.Errorf("the wait = %+v, want the %s's in the slot %s, taken for the role the pod lacks", w, tc.role, tc.slot)
			}
			if made := podMadeList(waiters); made != tc.want {
				t.Errorf("podMadeList = %q, want %q", made, tc.want)
			}
		})
	}
}
