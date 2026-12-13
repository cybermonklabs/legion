package daemon

// A launcher of an image before the credential wait starts a child at once, as the App its slot's
// gh files hold, and a launcher of an image before role-init by the start's role readies a child by
// its slot, so a start that gives the slot's claim another role waits on its row (the outbox's
// reroleWaitsForCredential). The image drains: the old launcher alone is no drift that opens a
// round, and the pod keeps working until its release. Only such a waiting start opens the pod's
// update round, at once, over a reason of runtime.DriftCredentialWait (waitingStartDrift), so a
// deployment with no idle release, whose release never comes, still ends the wait.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// oldImplementerLauncher is the rig's pod-update rig whose issue pod runs a launcher of the slot
// `implementer` that said no credential wait in its hello (podRolesRuntime.oldLaunchers), with
// the implementer ready in that pod, its process recorded there.
func oldImplementerLauncher(t *testing.T) *podUpdateRig {
	t.Helper()
	return newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{oldLaunchers: map[claim.Agent]string{claim.Agent(claim.RoleImplementer): podUpdatePod}}},
		readyWorker(claim.RoleImplementer))
}

// testersEntryOfTheKey moves the rig's issue to the tester's step of a key's agent, `…-implementer`,
// the rig's implementer claim: the runs of the implementer's step and of the tester's name that
// claim (keyedRun), and the issue stands in testing at the tester's entry 2. It answers the outbox
// over the
// rig's supervisor, store and runtime, with the deployment's idle release off (idle_minutes: 0),
// and the start of the tester's entry, which names that claim as the workflow names a step's claim
// that is not its role's own (record.SuperviseClaimNamed), queued (queueStart).
func (r *podUpdateRig) testersEntryOfTheKey() (*outbox, record.OutboxRow) {
	r.t.Helper()
	issue := r.issue()
	issue.Phase, issue.Status = phase.Testing, "testing"
	putOutboxIssue(r.t, r.pool, r.records, issue)
	keyed := r.tokens[claim.RoleImplementer]
	keyedRun(r.t, r.pool, r.records, podUpdateIssue, claim.RoleImplementer, keyed, 1)
	keyedRun(r.t, r.pool, r.records, podUpdateIssue, claim.RoleTester, keyed, 2)
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: r.sup, notices: &outboxPublisher{},
		trees: r.st, tokens: outboxTokens{}, project: podUpdateProject, stateDir: r.t.TempDir(), now: r.clock.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/" + podUpdateIssue}, nil
		}},
	}
	return runner, r.queueStart(record.SuperviseRequest{Op: "start", Tree: podUpdateIssue, Role: claim.RoleTester, Claim: keyed, Phase: phase.Testing,
		Entry: 2, Task: "Test it.", Generation: 1})
}

// queueStart writes payload as a start row of the rig's issue, due a day from now so that no lane
// runs it, and answers the row as the outbox reads it.
func (r *podUpdateRig) queueStart(payload record.SuperviseRequest) record.OutboxRow {
	r.t.Helper()
	row := mustOutboxRow(r.t, podUpdateIssue, payload, r.clock.Now())
	if err := r.pool.QueryRow(r.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3, 0, now() + interval '1 day', '') returning id`, string(row.Kind), row.Issue, row.Payload).Scan(&row.ID); err != nil {
		r.t.Fatalf("queue the start of %s: %v", payload.Role, err)
	}
	return row
}

// tryStart runs row through runner once, as a lane runs it, and ends a try that failed as the
// outbox's retry ends it (startTried, retriedAfter): the error's text as the row's last error, and
// a wait for the issue's pod recorded in the row's awaits_pod_since, which is what the sweep reads
// a waiting start by (startsWaitingForPod).
func (r *podUpdateRig) tryStart(runner *outbox, row *record.OutboxRow) error {
	r.t.Helper()
	err := runner.execute(r.worker(), *row)
	if err == nil {
		return nil
	}
	*row = retriedAfter(*row, err, r.clock.Now())
	r.startTried(row.ID, row.LastError, errors.Is(err, runtime.ErrAwaitsPodUpdate))
	return err
}

// Under a deployment with no idle release, the start of the tester's step of a key's agent, whose
// claim the implementer's step left ready in the issue pod, waits on its row while the pod's
// launcher of the claim's slot makes no credential wait: the outbox tells nobody, since a claim
// records a process in the pod, and the claim keeps the implementer's role. That waiting start
// opens the pod's update round at the next sweep, over one reason of runtime.DriftCredentialWait
// naming the role, the slot and the pod, with no mark of a drift that breaks, and the line that
// opens the round names the kind. Once the implementer has answered and the round has replaced the
// pod, whose launchers wait, the start's next try runs: the claim takes the tester's role and is
// launched in it.
//
// The same holds where the key's claim has retired and another claim, the architect's, records the
// process in the pod: the start waits on its row before it re-roles the retired claim, told to
// nobody, and that wait opens the round though the sweep groups no retired claim
// (podUpdateGroups). Once the architect has answered and the round has replaced the pod, the start
// relaunches the claim as the tester.
//
// The control is the same pod with no re-role waiting on it: three sweeps open no round, though its
// launcher of the slot still makes no credential wait.
func TestAReroleThatWaitsForTheCredentialOpensTheRoundThatLetsItRun(t *testing.T) {
	t.Parallel()
	t.Run("a re-role of the key's agent waits on the old launcher", func(t *testing.T) {
		t.Parallel()
		rig := oldImplementerLauncher(t)
		runner, row := rig.testersEntryOfTheKey()

		waited := rig.tryStart(runner, &row)
		if !errors.Is(waited, wait.ErrWaiting) || !errors.Is(waited, runtime.ErrAwaitsPodUpdate) ||
			!strings.HasPrefix(waited.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(waited.Error(), startWaitToldPrefix) {
			t.Fatalf("the start's first try = %v, want the credential wait for pod %s, told to nobody", waited, podUpdatePod)
		}
		if held := rig.claimOf(claim.RoleImplementer); held.Role != claim.RoleImplementer {
			t.Fatalf("the key's claim holds the role %s while its start waits, want the implementer's still", held.Role)
		}
		waiting, err := rig.s.startsWaitingForPod(rig.ctx)
		if err != nil {
			t.Fatal(err)
		}
		starts := waiting[podUpdateIssue]
		if len(starts) != 1 {
			t.Fatalf("waiting starts = %+v, want the tester's credential wait", starts)
		}
		dated := waitBegan(rig.s.runtime, rig.sup, podUpdateIssue, podUpdatePod, nil, starts, podPlanRoles{})
		named := rig.s.waitingRoles(podUpdateIssue, podUpdatePod, nil, starts, podPlanRoles{})
		if !dated.Equal(starts[0].Since) || len(named) != 1 || !named[0].lack.Credential ||
			named[0].role != claim.RoleTester || named[0].slot != claim.Agent(claim.RoleImplementer) {
			t.Fatalf("wait date = %s and named waits = %+v, want the same tester's credential wait dated %s",
				dated, named, starts[0].Since)
		}
		if made := podMadeList(named); made != "before its launcher could safely change implementer to tester" {
			t.Errorf("the named wait says %q, want the observed credential-wait cause", made)
		}

		rig.tick()
		want := credentialWaitReason(claim.RoleTester, claim.Agent(claim.RoleImplementer), podUpdatePod)
		if c := rig.awaitRound(claim.RoleImplementer, podUpdateRound); c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
			t.Fatalf("the round over the pod records reasons %q, want %q with no mark of a drift that breaks", c.UpdateReasons, want)
		}
		opened := loggedMessages(t, rig.logs.String(), roundOpensLine)
		if len(opened) != 1 || !strings.Contains(fmt.Sprint(opened[0]["kinds"]), string(runtime.DriftCredentialWait)) {
			t.Fatalf("the sweep wrote the lines %v that open a round, want one naming the kind %s", opened, runtime.DriftCredentialWait)
		}

		rig.answerAskedRound(claim.RoleImplementer)
		rig.awaitReplacement(1, "once the implementer answered the round its key's waiting start opened")
		rig.awaitClaim(claim.RoleImplementer, "the round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })

		launches := len(rig.rt.CallsOf("Resume")) + len(rig.rt.CallsOf("Spawn"))
		testwait.Eventually(t, "the start of the tester's step to run once the pod is replaced", func() bool {
			err := rig.tryStart(runner, &row)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start's try once the pod is replaced = %v, want it to run", err)
			}
			return err == nil
		})
		if held := rig.claimOf(claim.RoleImplementer); held.Role != claim.RoleTester {
			t.Errorf("after the start the key's claim holds the role %s, want the tester's", held.Role)
		}
		if asked := len(rig.rt.CallsOf("Resume")) + len(rig.rt.CallsOf("Spawn")) - launches; asked != 1 {
			t.Errorf("the start asked the runtime %d launches, want the one launch of the key's claim as the tester", asked)
		}
		if notices := outboxPodWaitHeld(t, runner, podUpdateIssue); len(notices) != 0 {
			t.Errorf("the wait queued the pod-wait-held notices %q, want none: its round ended it", notices)
		}
	})
	t.Run("a re-role of the key's retired claim waits on the old launcher", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{oldLaunchers: map[claim.Agent]string{claim.Agent(claim.RoleImplementer): podUpdatePod}}},
			readyWorker(claim.RoleArchitect),
			podUpdateRole{role: claim.RoleImplementer, state: supervise.StateRetired, session: true, contract: api.DaemonAPIVersion()})
		runner, row := rig.testersEntryOfTheKey()

		waited := rig.tryStart(runner, &row)
		if !errors.Is(waited, wait.ErrWaiting) || !errors.Is(waited, runtime.ErrAwaitsPodUpdate) ||
			!strings.HasPrefix(waited.Error(), pods.StartWaitsForPodPrefix) || strings.HasPrefix(waited.Error(), startWaitToldPrefix) {
			t.Fatalf("the start's first try = %v, want the credential wait for pod %s, told to nobody", waited, podUpdatePod)
		}
		if held := rig.claimOf(claim.RoleImplementer); held.Role != claim.RoleImplementer || held.State != supervise.StateRetired {
			t.Fatalf("the key's claim holds the role %s in the state %s while its start waits, want the implementer's, retired", held.Role, held.State)
		}

		rig.tick()
		want := credentialWaitReason(claim.RoleTester, claim.Agent(claim.RoleImplementer), podUpdatePod)
		if c := rig.awaitRound(claim.RoleArchitect, podUpdateRound); c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
			t.Fatalf("the round over the pod records reasons %q, want %q with no mark of a drift that breaks", c.UpdateReasons, want)
		}

		rig.answerAskedRound(claim.RoleArchitect)
		rig.awaitReplacement(1, "once the architect answered the round the key's waiting start opened")
		rig.awaitClaim(claim.RoleArchitect, "the round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })

		testwait.Eventually(t, "the start of the tester's step to run once the pod is replaced", func() bool {
			err := rig.tryStart(runner, &row)
			if err != nil && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the start's try once the pod is replaced = %v, want it to run", err)
			}
			return err == nil
		})
		if held := rig.claimOf(claim.RoleImplementer); held.Role != claim.RoleTester || held.State == supervise.StateRetired {
			t.Errorf("after the start the key's claim holds the role %s in the state %s, want the tester's, relaunched", held.Role, held.State)
		}
	})
	t.Run("control: no re-role waits on the old launcher", func(t *testing.T) {
		t.Parallel()
		rig := oldImplementerLauncher(t)
		if pod, waits, err := rig.s.runtime.(runtime.IssuePodRoles).SlotWaitsForCredential(podUpdateIssue, claim.Agent(claim.RoleImplementer)); err != nil || waits || pod != podUpdatePod {
			t.Fatalf("the launcher of the slot implementer = %q, %t, %v; want pod %s with no credential wait", pod, waits, err, podUpdatePod)
		}
		rig.sweepsSettled(3)
		rig.wantNoRound("three sweeps over a pod whose launcher of the slot implementer makes no credential wait, with no start waiting on it")
	})
}

// slotLauncherUnread is the sweep's runtime as the Sandbox runtime answers right after a daemon's
// restart, before the launcher of slot has connected again: whether that launcher waits for a
// start's credential is unread (runtime.ErrSlotLauncherUnread). Every other answer is the
// podRolesRuntime's it wraps.
type slotLauncherUnread struct {
	podRolesRuntime
	slot claim.Agent
}

// SlotWaitsForCredential answers runtime.ErrSlotLauncherUnread for the slot whose launcher has not
// connected, as the Sandbox runtime does, and the wrapped runtime's answer for every other slot.
func (r slotLauncherUnread) SlotWaitsForCredential(issue string, slot claim.Agent) (string, bool, error) {
	if slot == r.slot {
		return "", false, fmt.Errorf("the credential wait of the slot %s of %s: %w", slot, issue, runtime.ErrSlotLauncherUnread)
	}
	return r.podRolesRuntime.SlotWaitsForCredential(issue, slot)
}

// A round opened over a start's credential wait (runtime.DriftCredentialWait) and found open at a
// daemon's boot, whose pod drifts otherwise only in its image, a kind its roles keep working under,
// is not ended by a sweep that reads no launcher of the waiting start's slot connected, as every
// sweep reads it right after the restart until the pod's launchers connect again
// (runtime.ErrSlotLauncherUnread): whether the start waits on that launcher cannot be read yet, so
// the sweep decides nothing of the round, which stays open over the pod with its reasons, rather
// than ending with no replacement (endRoundOverDrainingDrift) and opening again, under the project's
// limits and with a new ask of every role, once the launcher connects. Once it has connected and
// still makes no credential wait, the next sweep reads the start's wait, and the round goes on with
// its reasons written again. The control is the same round where the connected launcher waits for
// the credential: no start waits on the pod, and the first sweep ends the round with no
// replacement.
func TestARoundOverACredentialWaitIsNotEndedBeforeTheSlotsLauncherConnects(t *testing.T) {
	t.Parallel()
	slot := claim.Agent(claim.RoleImplementer)
	reason := credentialWaitReason(claim.RoleTester, slot, podUpdatePod)
	// atBoot is the rig whose implementer, the key's claim, records the round over its pod for the
	// tester's start, found open at the boot, with that start waiting on its row and the pod
	// drifting otherwise only in its image. The launcher of the slot made no credential wait when
	// the start tried; answering builds, from the runtime that read it so, the one the sweep reads
	// the slot with now.
	atBoot := func(t *testing.T, answering func(podRolesRuntime) runtime.Runtime) *podUpdateRig {
		t.Helper()
		member := readyWorker(claim.RoleImplementer)
		member.round, member.reasons, member.repository = podUpdateRound, reason, podUpdateRepo
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{oldLaunchers: map[claim.Agent]string{slot: podUpdatePod}}}, member)
		runner, row := rig.testersEntryOfTheKey()
		if err := rig.tryStart(runner, &row); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
			t.Fatalf("the tester's start = %v, want it to wait for the pod's round: the case's premise", err)
		}
		rig.driftsBy(driftOf(runtime.DriftImage))
		rig.s.runtime = answering(rig.s.runtime.(podRolesRuntime))
		return rig
	}
	t.Run("no launcher of the slot connected", func(t *testing.T) {
		t.Parallel()
		rig := atBoot(t, func(old podRolesRuntime) runtime.Runtime { return slotLauncherUnread{podRolesRuntime: old, slot: slot} })
		rig.tick()
		if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) != 0 {
			t.Fatalf("the sweep that read no launcher of the slot connected ended the round: %v", ended)
		}
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != reason {
			t.Fatalf("after that sweep the implementer records round %q for %q, want the round %s kept open for %q", c.UpdateRound, c.UpdateReasons, podUpdateRound, reason)
		}

		rig.s.runtime = rig.s.runtime.(slotLauncherUnread).podRolesRuntime
		rig.tick()
		restated := rig.awaitClaim(claim.RoleImplementer, "the round's reasons written again from the reading once the launcher connected", func(c supervise.Claim) bool {
			return c.UpdateReasons != reason
		})
		if restated.UpdateRound != podUpdateRound || !strings.Contains(restated.UpdateReasons, reason) {
			t.Fatalf("once the launcher connected the implementer records round %q for %q, want the round %s going on for reasons that hold %q",
				restated.UpdateRound, restated.UpdateReasons, podUpdateRound, reason)
		}
		if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) != 0 {
			t.Fatalf("the sweep once the launcher connected ended the round: %v", ended)
		}
	})
	t.Run("control: the slot's launcher waits for the credential", func(t *testing.T) {
		t.Parallel()
		rig := atBoot(t, func(old podRolesRuntime) runtime.Runtime { return podRolesRuntime{Runtime: old.Runtime} })
		rig.tick()
		rig.awaitClaim(claim.RoleImplementer, "the round to end with no replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) != 1 {
			t.Fatalf("the sweep wrote %d lines that end the round over drift that drains, want one", len(ended))
		}
	})
}

// The same round where no claim of the issue records a process in the pod, so the sweep reads it
// by the issue (podlessRound, podlessBootReading): key a's claim, the implementer, answered the
// round and the daemon then suspended it, and the tester's start, which re-roles that claim, waits
// on its row for the pod. A sweep that reads no launcher of the start's slot connected, as every
// sweep reads it right after the restart, decides nothing of the round (errBootLauncherUnread),
// which stays open over the pod with its reasons, and says so at INFO, since that state is
// expected after every restart until the pod's launchers connect again: no line of it is an ERROR.
// The control is the same round where the connected launcher waits for the credential: no start
// waits on the pod, and the first sweep ends the round with no replacement.
func TestAPodlessRoundOverACredentialWaitIsNotEndedBeforeTheSlotsLauncherConnects(t *testing.T) {
	t.Parallel()
	slot := claim.Agent(claim.RoleImplementer)
	reason := credentialWaitReason(claim.RoleTester, slot, podUpdatePod)
	// atBoot is the rig whose implementer, the key's claim, records the round over the pod the
	// issue's Sandbox still holds, found open at the boot, with no process in it, the tester's
	// start waiting on its row, and the pod drifting otherwise only in its image. answering builds,
	// from the runtime whose launcher of the slot made no credential wait, the one the sweep reads
	// the slot with now.
	atBoot := func(t *testing.T, answering func(podRolesRuntime) runtime.Runtime) *podUpdateRig {
		t.Helper()
		member := answeredThenSuspended(claim.RoleImplementer)
		member.reasons, member.repository = reason, podUpdateRepo
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{oldLaunchers: map[claim.Agent]string{slot: podUpdatePod}}}, member)
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		rig.rt.ScriptIssuePodDrift(podUpdateIssue, driftOf(runtime.DriftImage))
		rig.startWaitsClaim(claim.RoleTester, rig.tokens[claim.RoleImplementer], testerCredentialWaits, true)
		rig.s.runtime = answering(rig.s.runtime.(podRolesRuntime))
		return rig
	}
	t.Run("no launcher of the slot connected", func(t *testing.T) {
		t.Parallel()
		rig := atBoot(t, func(old podRolesRuntime) runtime.Runtime { return slotLauncherUnread{podRolesRuntime: old, slot: slot} })
		rig.tick()
		if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) != 0 {
			t.Fatalf("the podless sweep that read no launcher of the slot connected ended the round: %v", ended)
		}
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != reason {
			t.Fatalf("after that sweep the implementer records round %q for %q, want the round %s kept open for %q", c.UpdateRound, c.UpdateReasons, podUpdateRound, reason)
		}
		unread := loggedMessages(t, rig.logs.String(), podlessBootUnreadLine)
		if len(unread) != 1 || unread[0]["level"] != "INFO" || unread[0]["error"] != errBootLauncherUnread.Error() {
			t.Fatalf("the sweep logged %+v, want one INFO line that nothing is decided, for %q", unread, errBootLauncherUnread)
		}
		if errorLines := loggedLines(t, rig.logs.String(), `"level":"ERROR"`); len(errorLines) != 0 {
			t.Fatalf("the sweep logged %+v at ERROR, want nothing: an unconnected launcher is what every restart reads", errorLines)
		}
	})
	t.Run("control: the slot's launcher waits for the credential", func(t *testing.T) {
		t.Parallel()
		rig := atBoot(t, func(old podRolesRuntime) runtime.Runtime { return podRolesRuntime{Runtime: old.Runtime} })
		rig.tick()
		rig.awaitClaim(claim.RoleImplementer, "the round to end with no replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) != 1 {
			t.Fatalf("the sweep wrote %d lines that end the round over drift that drains, want one", len(ended))
		}
	})
}
