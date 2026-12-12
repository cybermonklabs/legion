package engine_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// A valid payload at the input bound is stored as the same bytes, without JSONB expansion.
func TestAValidPayloadAtTheBoundIsStoredExactly(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{Pool: st.PG(), Project: "p"})
	payload := "[" + strings.Repeat("0,", (engine.PayloadMax-3)/2) + "0]"
	if len(payload) > engine.PayloadMax || len(payload) < engine.PayloadMax-2 {
		t.Fatalf("payload is %d bytes, want it at or just below %d", len(payload), engine.PayloadMax)
	}
	_, err := e.Submit(context.Background(), engine.Task{
		Name: "edge payload", Keys: []engine.Key{engine.Tree("A")}, Root: engine.TreeRoot("A"),
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			return engine.Outcome{}, engine.Send(ctx, tx, engine.Tree("B"), "test", []byte(payload))
		}),
	})
	if err != nil {
		t.Fatalf("valid %d-byte payload was refused: %v", len(payload), err)
	}
	if got := count(t, st, `select count(*) from messages where octet_length(payload) = $1 and payload = $2`, len(payload), payload); got != 1 {
		t.Fatalf("%d stored messages match the input bytes, want 1", got)
	}
}
