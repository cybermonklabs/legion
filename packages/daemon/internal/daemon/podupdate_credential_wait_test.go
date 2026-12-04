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
	return newPodUpdateRigWith(t, podUpdateRigOptions{oldLaunchers: map[claim.Agent]string{claim.Agent(claim.RoleImplementer): podUpdatePod}},
		readyWorker(claim.RoleImplementer))
}

// testersEntryOfTheKey moves the rig's issue to the tester's step of a key's agent, `…-implementer`,
// the rig's implementer claim: the phases rows name that claim on the implementer's step and on the
// tester's, and the issue stands in testing at the tester's entry 2. It answers the outbox over the
// rig's supervisor, store and runtime, with the deployment's idle release off (idle_minutes: 0),
// and the start of the tester's entry, which names that claim as the workflow names a step's claim
// that is not its role's own (record.SuperviseClaimNamed), queued (queueStart).
func (r *podUpdateRig) testersEntryOfTheKey() (*outbox, record.OutboxRow) {
	r.t.Helper()
	issue := r.issue()
	issue.Phase, issue.Status = phase.Testing, "testing"
	putOutboxIssue(r.t, r.pool, r.records, issue)
	keyed := r.tokens[claim.RoleImplementer]
	putPhaseRow(r.t, r.pool, r.records, record.PhaseRow{Issue: podUpdateIssue, Role: claim.RoleImplementer, Claim: keyed, StepTask: "t", StepPlace: 1, Entry: 1})
	putPhaseRow(r.t, r.pool, r.records, record.PhaseRow{Issue: podUpdateIssue, Role: claim.RoleTester, Claim: keyed, StepTask: "t", StepPlace: 2, Entry: 2})
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: r.sup, notices: &outboxPublisher{},
		trees: r.st, tokens: outboxTokens{}, project: podUpdateProject, stateDir: r.t.TempDir(), now: r.clock.Now,
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/" + podUpdateIssue}, nil
		},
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
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{oldLaunchers: map[claim.Agent]string{claim.Agent(claim.RoleImplementer): podUpdatePod}},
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
