package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func freeForAnOperatorTask(c api.OperatorClaim) bool {
	betweenTurns := slices.ContainsFunc([]supervise.ClaimState{supervise.StateIdle, supervise.StateReady}, func(state supervise.ClaimState) bool {
		return claimHeldIn(c, state, nil) || c.State == string(state)
	})
	return betweenTurns && (c.Pending == nil || c.Pending.ConfirmedAt != nil)
}

func TestTheProofsWaitMatchesTheDeliverRoutesRefusal(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.WorkerRPCTimeout = time.Hour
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
		return claimHeldIn(d.claim(token), supervise.StateShimConnected, d.stored(token))
	})
	readyClaim(t, d, rt, token)
	own := sh.prompt()
	if own.Message != spawn.Task || own.DeliveryID == "" {
		t.Fatalf("the daemon prompted the registered architect with %+v, want its own start task with its delivery id", own)
	}
	held := d.claim(token)
	if !(claimHeldIn(held, supervise.StateReady, nil) || claimHeldIn(held, supervise.StateIdle, nil)) ||
		held.Pending == nil || held.Pending.ID != own.DeliveryID || held.Pending.ConfirmedAt != nil {
		view, _ := json.Marshal(held)
		t.Fatalf("the architect does not stand between turns holding its start task %s untaken, the premise of this test: %s", own.DeliveryID, view)
	}

	const task = "LATE-COMPLETION: accept the reviewed issue with the legion tool."
	deliver := func() (int, string) {
		status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
		return status, string(body)
	}
	status, body := deliver()
	if freeForAnOperatorTask(held) {
		t.Fatalf("the live proof's wait before an operator task passed while the architect held its start task %s untaken; the task it let through was answered %d %s",
			own.DeliveryID, status, body)
	}
	if status != http.StatusConflict || !strings.Contains(body, "a delivery is already pending") {
		t.Fatalf("an operator task over the architect's untaken start task = %d %s, want 409 naming the pending delivery", status, body)
	}

	sh.send(shimwire.Response{ID: own.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{})
	testwait.Eventually(t, "the architect's turn on its start task to start", func() bool {
		return claimHeldIn(d.claim(token), supervise.StateWorking, nil)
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
