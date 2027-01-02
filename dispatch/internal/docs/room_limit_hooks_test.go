//go:build testhooks

package docs

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestAnAgentsWriteThatWaitsForAMissingRowIsChargedOnce(t *testing.T) {
	t.Parallel()
	pair := newResidentProcessPair(t)
	service, id := pair.taskA, pair.artifactID
	closeDocumentRoom(t, service, id)
	loaded := loadBeforeLock(testwait.Context(t), t, service, id)
	pair.leaveTaskABehind(t, 2, model.Actor{Kind: "user", ID: "bob"}, "Bob's paragraph.\n")
	live, opened := service.srv.GetDoc(id), chargeOf(service, id)
	var waiting atomic.Int64
	service.catchUps.afterRead = func(string) {
		if parksOrGuards(live) {
			waiting.Store(chargeOf(service, id))
		}
	}

	const size = 16 << 10
	text := strings.Repeat("a", size)
	if err := joinedWriteContext(loaded, service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "insert", After: "Bob's paragraph.", Markdown: text}}, limitAgent, nil)
		return err
	}); err != nil {
		t.Fatalf("an agent's write after a paragraph that its open document does not hold: %v", err)
	}
	least := opened + size*heapPerCharacter
	past := least + size*heapPerCharacter
	switch charge := waiting.Load(); {
	case charge == 0:
		t.Fatal("the write never waited for the other process's row, so nothing here is tested")
	case charge < least || charge >= past:
		t.Errorf("the document is charged %d while a write of %d bytes waits in it, want from %d to below %d", charge, size, least, past)
	}
	if service.srv.GetDoc(id) != live || !strings.Contains(liveMarkdown(t, service, id), text) {
		t.Fatal("the document does not hold the write once the catch-up brought the missing row")
	}
	if charge := chargeOf(service, id); charge < least || charge >= past {
		t.Errorf("the document is charged %d once the write has its place, want from %d to below %d, the write counted once",
			charge, least, past)
	}
}
