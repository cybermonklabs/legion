package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A phase prompt must reach the worker while an admission holds the supervisor's lock.
// The claim's own decision and send have no need to wait for another claim's store write.
func TestAPhasePromptIsSentWhileAdmissionHoldsTheSupervisorsLock(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := launchedClaim(t, sup, issue, issue, claim.RolePlanner)
	machine, _ := sup.Machine(token)
	registered, _ := sup.deps.Conns.Conn(token)
	conn := registered.(*fake.Conn)

	sup.mu.Lock()
	result := make(chan error, 1)
	go func() {
		result <- machine.Handle(t.Context(), supervise.RequestDeliver{Claim: token, Task: "Plan the gateway.", ID: "outbox:1",
			Phase: phase.Planning, Generation: machine.Claim().Generation, Branch: "legion/LEGION-209.gateway"})
	}()
	sent := testwait.Holds(3*time.Second, testwait.Poll, func() bool { return len(conn.Prompts()) > 0 })
	sup.mu.Unlock()
	if err := testwait.Receive(t, "the phase delivery decision", result); err != nil {
		t.Fatalf("deliver the planner's task: %v", err)
	}
	machine.Wait()
	if prompts := conn.Prompts(); !sent || len(prompts) != 1 || prompts[0].DeliveryID != "outbox:1" {
		t.Fatalf("while the admission lock was held, sent = %t; prompts = %+v, want just outbox:1 before the lock was released", sent, prompts)
	}
}
