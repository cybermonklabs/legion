package gateway

import (
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestQuarantineAnswersPendingPromptAndNewClients(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	sid := c.newSession()
	p := c.prompt(sid, "start work", "pending")
	seq := r.waitInput(sid, "pending")
	if p.answered() {
		t.Fatal("control: prompt returned before any turn or quarantine")
	}
	const why = "event seq 1: unsupported version 99"
	for i := range 3 {
		epoch, err := r.log.Acquire(r.ctx, sid, "driver")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.log.RecordSessionFault(r.ctx, sid, epoch, seq, why); err != nil {
			t.Fatal(err)
		}
		if i < 2 {
			if err := r.log.Release(r.ctx, sid, epoch); err != nil {
				t.Fatal(err)
			}
		}
	}
	c.waitUntil("the live set-aside explanation", func() bool { return strings.Contains(strings.Join(c.texts(sid, "agent"), ""), why) })
	testwait.Eventually(t, "the pending prompt to return the set-aside error", p.answered)
	check := func(err error) {
		t.Helper()
		_, data := errorData(t, err)
		if data.Code != legionacp.ErrSessionQuarantined || data.Detail != why {
			t.Fatalf("quarantine: %+v, want code %q and reason %q", data, legionacp.ErrSessionQuarantined, why)
		}
	}
	check(p.err)
	fresh := r.dialStdio()
	fresh.initialize()
	_, err := fresh.conn.LoadSession(r.ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/work"})
	check(err)
	newPrompt := fresh.prompt(sid, "new work", "new")
	testwait.Eventually(t, "a new prompt to return without committing", newPrompt.answered)
	check(newPrompt.err)
	h, err := r.log.Head(r.ctx, sid)
	if err != nil || h.HeadSeq != seq || h.State != sessionlog.StateOpen {
		t.Fatalf("quarantine changed the transcript: head=%d state=%s error=%v", h.HeadSeq, h.State, err)
	}
	state := actorExtension[legionacp.StateResult](fresh, legionacp.MethodState, legionacp.SessionParams{SessionID: sid.String()})
	if state.QuarantineReason != why {
		t.Fatalf("new client's state omits the reason: %+v", state)
	}
	if err := r.log.ClearQuarantine(r.ctx, sid); err != nil {
		t.Fatal(err)
	}
	c.waitUntil("the live release notification", func() bool {
		return strings.Contains(strings.Join(c.texts(sid, "agent"), ""), "Session released")
	})
}
