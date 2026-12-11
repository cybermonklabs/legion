package store

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestEveryPayloadRewriteKeepsCritAndUnknownFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var id int64
	if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('merge_read', 'LEGION-208', '{"crit":[],"probeKey":"kept","progress":{"stage":"links","probeNested":"kept","refreshes":3}}', 0, now(), '', 'lease') returning id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	inTx(t, st, func(tx pgx.Tx) error {
		updated, err := CheckpointMergeRead(ctx, tx, id, "lease", json.RawMessage(`{"stage":"candidates","attempts":1}`))
		if err != nil {
			return err
		}
		if !updated {
			t.Fatal("checkpoint did not update its leased row")
		}
		return nil
	})
	var payload []byte
	if err := st.Pool().QueryRow(ctx, `select payload from outbox where id=$1`, id).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Crit     []string `json:"crit"`
		Probe    string   `json:"probeKey"`
		Progress struct {
			Stage     string `json:"stage"`
			Probe     string `json:"probeNested"`
			Refreshes int    `json:"refreshes"`
			Attempts  int    `json:"attempts"`
		} `json:"progress"`
	}
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatal(err)
	}
	if got.Crit == nil || got.Probe != "kept" || got.Progress.Probe != "kept" || got.Progress.Stage != "candidates" || got.Progress.Attempts != 1 || got.Progress.Refreshes != 3 {
		t.Fatalf("checkpoint lost or miswrote data: %s", payload)
	}
}
