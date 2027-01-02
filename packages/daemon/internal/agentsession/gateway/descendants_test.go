package gateway

import (
	"encoding/json"
	"fmt"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// The descendant limit applies when a subagent is created, not when an idle one is woken (spec
// R5). The gateway creates no children, so in either layout the only limit it meets is on a wake,
// and there is none: with the tightest limit, a person wakes two idle children of one root and
// both inputs commit.
func TestAGatewayWakesIdleChildrenWhateverTheDescendantLimit(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, Options{Agent: "default", Executor: "local", Version: "test", StdioActor: event.Person(testOwner)},
		sessionlog.Config{MaxActiveDescendants: 1}, nil)
	owner := event.Person(testOwner)
	root, err := r.log.Create(r.ctx, owner, sessionlog.SessionSpec{Agent: "default"})
	if err != nil {
		t.Fatal(err)
	}
	// A child is created by the driver holding its parent's lease, as a spawn does.
	epoch, err := r.log.Acquire(r.ctx, root, "driver")
	if err != nil {
		t.Fatal(err)
	}
	children := make([]uuid.UUID, 2)
	for i := range children {
		spec := sessionlog.SessionSpec{Agent: "default", Parent: &root, Key: fmt.Sprintf("idle-%d", i)}
		if children[i], err = r.log.CreateWithOpts(r.ctx, owner, spec, sessionlog.CreateOpts{ParentEpoch: &epoch}); err != nil {
			t.Fatalf("create idle child %d: %v", i, err)
		}
	}
	c := r.dialStdio()
	c.initialize()
	wake := true
	for i, child := range children {
		raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, legionacp.SubmitParams{
			SessionID: child.String(), DeliveryID: fmt.Sprintf("wake-%d", i), Wake: &wake,
			Prompt: []acp.ContentBlock{acp.TextBlock("go on")},
		})
		if err != nil {
			t.Fatalf("waking idle child %d of 2 at a limit of 1: %v; want it committed, since the limit applies only when a subagent is created", i, err)
		}
		var result legionacp.SubmitResult
		if err := json.Unmarshal(raw, &result); err != nil || result.Seq == 0 {
			t.Fatalf("waking idle child %d answered %s, %v", i, raw, err)
		}
		if in, err := event.Decode[event.Input](r.waitEvent(child, event.KindInput, nil).Body); err != nil || !in.Wake {
			t.Fatalf("child %d's input = %+v, %v; want a wake", i, in, err)
		}
	}
}
