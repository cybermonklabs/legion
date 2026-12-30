package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const idleRigMidTurn = "mid-turn"

func (a *issueSandboxAPI) podUIDOf(name string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	meta, _ := a.objects["pods"][name]["metadata"].(map[string]any)
	uid, _ := meta["uid"].(string)
	return uid
}

func (r *idleWakeRig) priorityChange(issue idleRigIssue, seq, level int) {
	r.t.Helper()
	priority := &liveDispatchPriority{own: new(level), resolved: new(level)}
	r.tasks.serveEventLog(issue.key, httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d", issue.key, seq-1), nil))
	got, stored, eventID := r.board.storeIssueUpdateNext(issue.key, int64(seq), priority, func(seq int64, body map[string]any) map[string]any {
		at := time.Now().UTC().Format(time.RFC3339Nano)
		return issueUpdatedEvent(r.cfg.Project, issue.key, int(seq), priorityBody(body, int(seq), at, "priority", "resolved_priority"), at)
	})
	if got != int64(seq) {
		r.t.Fatalf("the priority change of %s is at sequence %d, want %d: the board already holds a later event", issue.key, got, seq)
	}
	r.publish("notifications.dispatch.issue."+issue.key+".issue.updated", "dispatch", eventID, string(stored))
}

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
		case now.Generation != turn.Generation:
			t.Fatalf("after %s the claim is at generation %d, want generation %d as the turn opened it", after,
				now.Generation, turn.Generation)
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
	var now supervise.Claim
	var uid string
	testwait.Holds(liveSettle, testwait.Poll, func() bool {
		now, uid = stored(), rig.kube.podUIDOf(issue.pod)
		return !now.LastTurnEnd.Equal(ended.LastTurnEnd) || !now.LastTurnStart.Equal(turn.LastTurnStart) || uid != pod
	})
	if !now.LastTurnEnd.Equal(ended.LastTurnEnd) || !now.LastTurnStart.Equal(turn.LastTurnStart) {
		t.Fatalf("the turn's end moved from %s to %s (start %s), want the one end of the one turn", ended.LastTurnEnd, now.LastTurnEnd, now.LastTurnStart)
	}
	if uid != pod {
		t.Fatalf("the pod is %q after the turn, want %s", uid, pod)
	}
}
