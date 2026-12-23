package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestStateFlowRunsFromOneSnapshot(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	ctx := t.Context()
	const key, project = "LEGION-301", "LEGION"
	const before, after = "acme/widgets", "acme/corrected"
	at := observedAt.Add(-time.Hour)
	var id int64
	r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return tx.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by, delivered_at, delivery_repo, delivery_pr_repo, delivery_pr_number)
			values ($1, $2, $3, 'admission', $3, $4, $4, 11) returning id`, project, key, at, before).Scan(&id)
	})
	tx, err := r.claims.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var original string
	if err := tx.QueryRow(ctx, `select repo from issues where key=$1`, key).Scan(&original); err != nil || original != before {
		t.Fatalf("repository in the first snapshot: got %q (%v), want %q", original, err, before)
	}
	r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		_, err := tx.Exec(ctx, `update issues set repo=$2 where key=$1`, key, after)
		return err
	})
	assert := func(tx pgx.Tx, wantRepo string) {
		t.Helper()
		state, _, err := r.src.State(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		var served struct {
			Admission struct {
				Flow struct {
					Runs []struct {
						ID           int64
						Repo         string
						DeliveryRepo string
					}
					Repositories []struct {
						Repo      string
						InFlight  int
						Delivered int
					}
				}
			}
		}
		if err := json.Unmarshal(body, &served); err != nil {
			t.Fatal(err)
		}
		flow := served.Admission.Flow
		if len(flow.Runs) != 1 || flow.Runs[0].ID != id || flow.Runs[0].Repo != wantRepo || flow.Runs[0].DeliveryRepo != before {
			t.Fatalf("snapshot's flow runs: got %+v, want ID %d with repo %s and deliveryRepo %s", flow.Runs, id, wantRepo, before)
		}
		inFlight, delivered := map[string]int{}, map[string]int{}
		for _, reading := range flow.Repositories {
			inFlight[reading.Repo], delivered[reading.Repo] = reading.InFlight, reading.Delivered
		}
		if inFlight[wantRepo] != 1 || delivered[before] != 1 || delivered[after] != 0 || (wantRepo == after && inFlight[before] != 0) {
			t.Fatalf("snapshot's flow readings: got in-flight %v and delivered %v, want one in-flight in %s and one delivered in %s",
				inFlight, delivered, wantRepo, before)
		}
	}
	assert(tx, before)
	r.readOnly(t, func(_ context.Context, fresh pgx.Tx) { assert(fresh, after) })
}
