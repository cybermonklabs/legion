package engine_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Go's JSON scanner accepts an invalid UTF-8 byte in a quoted string, while the database layer
// replaces that byte. Reject it rather than silently delivering a different payload.
func TestInvalidUTF8PayloadIsRefusedBeforeWrite(t *testing.T) {
	t.Parallel()
	payload := []byte{'"', 0xff, '"'}
	if !json.Valid(payload) {
		t.Fatal("control: Go's JSON scanner no longer accepts the invalid UTF-8 payload")
	}
	st := storeRig(t, "")
	e := newEngine(t, engine.Config{Pool: st.PG(), Project: "p"})
	_, err := e.Submit(context.Background(), engine.Task{Name: "invalid utf8", Keys: []engine.Key{engine.Tree("A")}, Root: engine.NoTree(),
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			return engine.Outcome{}, engine.Send(ctx, tx, engine.Tree("B"), "test", payload)
		})})
	if err == nil {
		t.Fatal("Send accepted invalid UTF-8 and could change the payload")
	}
	if got := count(t, st, `select count(*) from messages`); got != 0 {
		t.Fatalf("a refused payload left %d messages, want zero", got)
	}
}
