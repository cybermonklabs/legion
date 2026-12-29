package daemon

import (
	"errors"
	"log/slog"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestARetriedClaimIsNamedInTheRecoveredReplacementsReport(t *testing.T) {
	t.Parallel()
	retired := podUpdateRole{role: claim.RoleReviewer, state: supervise.StateQueued, session: true, contract: api.DaemonAPIVersion()}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester), retired)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
	rig.rt.FailReplacePodAfterItsSuspension(errWaitedOut)
	rig.answerRound(podUpdateDrift, landedRoles...)
	rig.awaitReplacement(1, "for the call whose wait ran out once its suspension landed")

	next := restartedOverIt(rig)
	seedHistory(t, next.pool, true)
	logs := &syncBuffer{}
	next.s.log = slog.New(slog.NewJSONHandler(logs, nil))
	token := next.tokens[claim.RoleReviewer]
	claims, _, err := next.s.sweepClaims(next.ctx)
	if err != nil {
		t.Fatalf("the sweep's read: %v", err)
	}
	if at := slices.IndexFunc(claims, func(c supervise.Claim) bool { return c.Token == token }); at < 0 || claims[at].State != supervise.StateQueued {
		t.Fatalf("the sweep's list holds no queued entry of the reviewer's machine: %v", tokensOf(claims))
	}

	next.refuseUntilReplaced(claim.RoleReviewer)
	machine, ok := next.sup.Machine(token)
	if !ok {
		t.Fatalf("the restarted daemon holds no machine of %s", token)
	}
	if err := machine.Handle(next.ctx, supervise.RequestRetry{Claim: token}); err != nil && !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("retry the reviewer: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if c := next.claimOf(claim.RoleReviewer); podOf(c.AwaitsPod) != podUpdatePod {
		t.Fatalf("the retried reviewer is %s waiting on %+v, want it waiting on pod %s", c.State, c.AwaitsPod, podUpdatePod)
	}

	if _, err := next.s.finishReplacements(next.ctx, claims); err != nil {
		t.Fatalf("finish the replacements: %v", err)
	}
	lines := loggedLines(t, logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the recovery logged %d lines %q, want one; log:\n%s", len(lines), podUpdateReplacedLine, logs.String())
	}
	wantField(t, lines[0], "waitingOnThePodNotWaitedFor", claim.RoleReviewer)
}
