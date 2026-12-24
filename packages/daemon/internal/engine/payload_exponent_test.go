package engine_test

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// JSON numbers can expand far beyond twice their input size when jsonb renders exponents. A
// valid short message must not fail the storage bound after Send accepts it.
func TestAShortJSONPayloadWithLargeExponentsIsStored(t *testing.T) {
	t.Parallel()
	st := storeRig(t, "")
	delivered := make(chan string, 1)
	e := newEngine(t, engine.Config{Pool: st.PG(), Project: "p", Messages: []engine.MessageHandler{{
		Kind: "test", Owner: "test", Handle: func(_ context.Context, _ pg.Tx, _ engine.Key, payload []byte) error {
			delivered <- string(payload)
			return nil
		},
	}}})
	payload := []byte(`[1e131071,1e131071]`)
	_, err := e.Submit(context.Background(), engine.Task{Name: "exponents", Keys: []engine.Key{engine.Tree("A")}, Root: engine.NoTree(),
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			return engine.Outcome{}, engine.Send(ctx, tx, engine.Tree("B"), "test", payload)
		})})
	if err != nil {
		t.Fatalf("valid %d-byte JSON payload was refused: %v", len(payload), err)
	}
	var stored string
	if err := st.Pool().QueryRow(context.Background(), `select payload from messages`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != string(payload) {
		t.Fatalf("stored payload differs from the bytes sent")
	}
	stop := pump(t, e)
	got := testwait.Receive(t, "the exact payload is delivered", delivered)
	testwait.Eventually(t, "the delivery commits", func() bool {
		return count(t, st, `select count(*) from messages`) == 0
	})
	stop()
	if got != string(payload) {
		t.Fatal("delivered payload differs from the bytes sent")
	}
}
