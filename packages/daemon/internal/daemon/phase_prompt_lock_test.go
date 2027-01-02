package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
