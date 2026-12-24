package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The deliver route refuses an operator's task behind a task the claim holds and its agent has not
// taken (supervise.ErrDeliveryPending), and a claim between turns can hold one: a late agent's own
// start task stands sent but untaken from its ready until its first turn.
func freeForAnOperatorTask(c api.OperatorClaim) bool {
	betweenTurns := c.State == string(supervise.StateIdle) || c.State == string(supervise.StateReady)
	return betweenTurns && (c.Pending == nil || c.Pending.ConfirmedAt != nil)
}

func TestAnOperatorTaskWaitsForTheTaskALateArchitectHasNotTaken(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	spawn := architect()
	spawn.Task = "Start the tree."
	token := d.spawn(spawn)
	launch := lastLaunch(t, rt, token)
	admitIssue(t, cfg, spawn.Issue, claim.RoleArchitect, token)

	sh := dialShim(t, record.address, launch.BootToken)
	testwait.Eventually(t, "the architect's hello to reach its machine", func() bool {
		return d.claim(token).State == string(supervise.StateShimConnected)
	})
	readyClaim(t, d, rt, token)
	own := sh.prompt()
	if own.Message != spawn.Task || own.DeliveryID == "" {
		t.Fatalf("the daemon prompted the registered architect with %+v, want its own start task with its delivery id", own)
	}
	held := d.claim(token)
	if (held.State != string(supervise.StateReady) && held.State != string(supervise.StateIdle)) ||
		held.Pending == nil || held.Pending.ID != own.DeliveryID || held.Pending.ConfirmedAt != nil {
		view, _ := json.Marshal(held)
		t.Fatalf("the architect does not stand between turns holding its start task %s untaken, the premise of this test: %s", own.DeliveryID, view)
	}

	const task = "LATE-COMPLETION: accept the reviewed issue with the legion tool."
	deliver := func() (int, string) {
		status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
		return status, string(body)
	}
	if freeForAnOperatorTask(held) {
		status, body := deliver()
		t.Fatalf("the live proof's wait before an operator task passed while the architect held its start task %s untaken; the task it let through was answered %d %s",
			own.DeliveryID, status, body)
	}
	if status, body := deliver(); status != http.StatusConflict || !strings.Contains(body, "a delivery is already pending") {
		t.Fatalf("an operator task over the architect's untaken start task = %d %s, want 409 naming the pending delivery", status, body)
	}

	sh.send(shimwire.Response{ID: own.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{})
	testwait.Eventually(t, "the architect's turn on its start task to start", func() bool {
		return d.claim(token).State == string(supervise.StateWorking)
	})
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: own.ID, AgentInvoked: true})
	testwait.Eventually(t, "the live proof's wait before an operator task to pass once the architect's turn took its start task", func() bool {
		return freeForAnOperatorTask(d.claim(token))
	})
	if status, body := deliver(); status != http.StatusOK {
		t.Fatalf("an operator task after the architect's turn took its start task = %d %s, want 200", status, body)
	}
	if next := sh.prompt(); !strings.Contains(next.Message, task) {
		t.Fatalf("the daemon prompted the architect with %q after the operator's task was taken, want that task", next.Message)
	}
}
