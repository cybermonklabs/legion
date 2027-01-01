package agentrun

import (
	"context"
	"net"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/journal"
)

const UnsavedTurns = unsavedTurns

func Held(orders Orders) int {
	r := orders.(*runner)
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.messages)
}

func StoppedBeforeItsPrompt(t *testing.T, orders Orders, id, actor string, blocks []acp.ContentBlock) string {
	t.Helper()
	r := orders.(*runner)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages[id] = &message{actor: actor, blocks: blocks}
	if err := r.begin(journal.KindWork, id, blocks); err != nil {
		t.Fatal(err)
	}
	if err := r.journal.Stop(r.turn.id); err != nil {
		t.Fatal(err)
	}
	r.turn.stopped = true
	return r.turn.id
}

func RunOn(ctx context.Context, settings Settings, program Program, host Host, daemon Daemon, dispatch Dispatch, listener, clients net.Listener, now func() time.Time) error {
	return run(ctx, settings, program, host, daemon, dispatch, func(socket string) (net.Listener, error) {
		if socket == settings.Clients {
			return clients, nil
		}
		return listener, nil
	}, now)
}
