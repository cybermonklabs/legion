package daemon

// A write of the gateway-class mark changes a Sandbox's pod template alone: a role in a turn goes
// on in that same turn, and nothing reaches its claim or its pod.

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// idleRigMidTurn is the issue of the rig whose role holds its turn open.
const idleRigMidTurn = "mid-turn"

// podUIDOf is the uid of the pod name the API holds, "" where it holds none.
func (a *issueSandboxAPI) podUIDOf(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	meta, _ := a.objects["pods"][name]["metadata"].(map[string]any)
	uid, _ := meta["uid"].(string)
	return uid
}

// priorityChange publishes Dispatch's issue.updated of the issue's own priority and the one it
// resolves to, both level, as a person's change of the priority sends it, at seq. The board shows
// that sequence and stores the event before publication, so intake can read it back by its global
// event id (publishDispatch).
func (r *idleWakeRig) priorityChange(issue idleRigIssue, seq, level int) {
	r.t.Helper()
	r.board.sequence(issue.key, "U", int64(seq))
	payload, at := priorityPayload(r.board, issue.key, seq, &liveDispatchPriority{own: new(level), resolved: new(level)},
		"priority", "resolved_priority")
	r.publishDispatch("notifications.dispatch.issue."+issue.key+".issue.updated", issueUpdatedEvent(r.cfg.Project, issue.key, seq, payload, at))
}

// The idle rig (newIdleWakeRigWith) boots the whole daemon under `runtime: kubernetes` with the real
// Sandbox runtime over the package's Kubernetes stand-in, and runs a role process in the issue's
// pod, whose task opens a turn the test holds (idleRigPlan.HoldsTurn). While the turn is open a
// promotion of the issue to P0 and its demotion each reach the Sandbox's pod template, and after
// each the claim is in that same turn: the turn start the supervisor recorded is unchanged, no
// turn's end has reached it, no task, suspension, release or replacement went to the claim or the
// pod, and the pod's uid is unchanged. Only then is the turn let go, and the claim records that
// turn's end once.
func TestAMarkWrittenMidTurnEndsNoTurn(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, map[string]idleRigPlan{idleRigMidTurn: {HoldsTurn: true}}, idleRigMidTurn)
	issue := rig.issue(idleRigMidTurn)
	token := rig.token(issue)
	role := string(issue.role)
	ctx := context.Background()
	st, err := store.Open(ctx, rig.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	stored := func() supervise.Claim {
		t.Helper()
		held, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read the claim %s: found %t, %v", token, found, err)
		}
		return held
	}
	idleRigEventually(t, "the role's task to open the turn the test holds, recorded as its claim's turn", func() bool {
		return rig.agents.heldTurns(issue.key, role) == 1 && stored().State == supervise.StateWorking && !stored().LastTurnStart.IsZero()
	})
	turn := stored()
	pod := rig.kube.podUIDOf(issue.pod)
	prompts := len(rig.agents.prompts(issue.key, role))
	if pod == "" {
		t.Fatalf("the API holds no pod %s for the claim's turn", issue.pod)
	}
	t.Logf("the turn opened at %s in pod %s, generation %d", turn.LastTurnStart.Format(time.RFC3339Nano), pod, turn.Generation)

	// sameTurn fails the test unless the claim is in the turn it opened, nothing reached it or its
	// pod, and the pod is the one the turn runs in.
	sameTurn := func(after string) {
		t.Helper()
		now := stored()
		switch {
		case now.State != supervise.StateWorking:
			t.Fatalf("after %s the claim is %s, want working in its turn", after, now.State)
		case !now.LastTurnStart.Equal(turn.LastTurnStart):
			t.Fatalf("after %s the claim's turn started %s, want the turn of %s", after, now.LastTurnStart, turn.LastTurnStart)
		case !now.LastTurnEnd.Equal(turn.LastTurnEnd):
			t.Fatalf("after %s the claim's last turn ended %s, want no end since %s", after, now.LastTurnEnd, turn.LastTurnEnd)
		case now.Generation != turn.Generation || now.SuspendedBy != turn.SuspendedBy:
			t.Fatalf("after %s the claim is at generation %d suspended by %q, want generation %d as the turn opened it", after,
				now.Generation, now.SuspendedBy, turn.Generation)
		case len(rig.agents.prompts(issue.key, role)) != prompts:
			t.Fatalf("after %s the role was given %d more tasks, want none", after, len(rig.agents.prompts(issue.key, role))-prompts)
		case rig.agents.heldTurns(issue.key, role) != 1:
			t.Fatalf("after %s the role began %d held turns, want the one", after, rig.agents.heldTurns(issue.key, role))
		case rig.kube.podUIDOf(issue.pod) != pod:
			t.Fatalf("after %s the pod %s is %q, want the turn's own %s", after, issue.pod, rig.kube.podUIDOf(issue.pod), pod)
		case rig.kube.mode(issue.pod) != "Running":
			t.Fatalf("after %s the Sandbox %s is %s, want it Running", after, issue.pod, rig.kube.mode(issue.pod))
		}
	}

	for i, change := range []struct {
		what  string
		level int
		label string
	}{
		{what: "the promotion to P0", level: 0, label: "high"},
		{what: "the demotion to P2", level: 2, label: ""},
	} {
		rig.priorityChange(issue, 10+i, change.level)
		idleRigEventually(t, change.what+" on the Sandbox's pod template", func() bool {
			label, counter := rig.kube.templateMark(issue.pod)
			return label == change.label && counter != ""
		})
		label, counter := rig.kube.templateMark(issue.pod)
		t.Logf("%s: the template carries %q at counter %s with the turn open", change.what, label, counter)
		sameTurn(change.what)
	}

	rig.agents.releaseTurn(issue.key, role)
	idleRigEventually(t, "the claim to record the end of the turn it held", func() bool {
		now := stored()
		return now.LastTurnEnd.After(turn.LastTurnStart) && now.State != supervise.StateWorking
	})
	ended := stored()
	time.Sleep(liveSettle)
	if now := stored(); !now.LastTurnEnd.Equal(ended.LastTurnEnd) || !now.LastTurnStart.Equal(turn.LastTurnStart) {
		t.Fatalf("the turn's end moved from %s to %s (start %s), want the one end of the one turn", ended.LastTurnEnd, now.LastTurnEnd, now.LastTurnStart)
	}
	if rig.kube.podUIDOf(issue.pod) != pod {
		t.Fatalf("the pod is %q after the turn, want %s", rig.kube.podUIDOf(issue.pod), pod)
	}
}
