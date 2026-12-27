package daemon

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func handedOff(id string) shimwire.Response {
	return shimwire.Response{ID: id, Command: handoffType, Success: true, Data: json.RawMessage(`{}`)}
}

func TestAClaimReadsStartingFromItsReadyUntilItsFirstTurnTakesItsTask(t *testing.T) {
	t.Parallel()
	r := newHandoffRow(t, handedOff)
	if c := r.d.claim(r.token); c.State != string(api.ClaimStarting) || c.InTurn || c.LastReady == nil || c.Pending == nil || c.Pending.ConfirmedAt != nil {
		t.Fatalf("the claim that said ready and was sent its task, which no turn has taken, reads %+v; want starting, out of a turn, its ready recorded and its task unconfirmed", c)
	}
	r.peer.send(shimwire.AgentStart{})
	testwait.Eventually(t, "the turn that takes the task to read running", func() bool {
		c := r.d.claim(r.token)
		return c.State == string(api.ClaimRunning) && c.InTurn
	})
	r.peer.send(shimwire.AgentEnd{})
	r.peer.send(shimwire.PromptResult{ID: r.first.ID, AgentInvoked: true})
	testwait.Eventually(t, "the claim to read running out of the turn that took its task", func() bool {
		c := r.d.claim(r.token)
		return c.State == string(api.ClaimRunning) && !c.InTurn && (c.Pending == nil || c.Pending.ConfirmedAt != nil)
	})
}

func TestACompactionAskedForWhileAClaimIsReadyReadsRunningUntilItEnds(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	r := newHandoffRow(t, func(id string) shimwire.Response {
		<-release
		return handedOff(id)
	})
	type asked struct {
		status int
		body   []byte
	}
	answered := make(chan asked, 1)
	go func() {
		status, body := handoffDoors()[0].ask(r)
		answered <- asked{status: status, body: body}
	}()
	testwait.Eventually(t, "the compaction to take the claim that said ready and took no task", func() bool {
		return r.d.claim(r.token).Compacting
	})
	if c := r.d.claim(r.token); c.State != string(api.ClaimRunning) || c.LastTurnStart != nil {
		close(release)
		t.Fatalf("the claim under a compaction asked for while it was ready reads %+v; want running, the edge the claim word cannot tell from a turn, with no turn started", c)
	}
	close(release)
	got := testwait.Receive(t, "the compaction's answer", answered)
	if got.status != http.StatusOK {
		t.Fatalf("the compaction answered %d %s, want 200", got.status, got.body)
	}
	testwait.Eventually(t, "the claim to read starting again once the compaction ends, its task still untaken", func() bool {
		c := r.d.claim(r.token)
		return !c.Compacting && c.State == string(api.ClaimStarting) && !c.InTurn
	})
}
