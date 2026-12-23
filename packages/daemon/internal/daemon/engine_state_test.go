package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineAttemptStateShowsCurrentAttemptAndRequest(t *testing.T) {
	t.Parallel()
	w, _, fact := newEngineRequestFixture(t)
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for i, attempt := range []record.SessionAttempt{
			{ID: "00000000-0000-4000-8000-000000000012", RequestID: fact.Payload.RequestID, RunEpoch: 2},
			{ID: "00000000-0000-4000-8000-000000000013", RequestID: "00000000-0000-4000-8000-000000000014", RunEpoch: 1},
		} {
			attempt.Issue, attempt.Role, attempt.ModeEpoch, attempt.IntentAt = fact.IssueKey, "implementer", 1, w.clockNow()
			attempt.Claim = []string{"fixture-current", "fixture-old"}[i]
			if _, created, err := record.WantSessionAttempt(ctx, tx, attempt); err != nil || !created {
				t.Fatalf("seed attempt: %v %v", created, err)
			}
		}
		rows, err := readEngineAttemptState(ctx, tx, "TEST")
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			t.Fatalf("state shows %d attempts, want one from the current run", len(rows))
		}
		wire, err := json.Marshal(api.State{EngineAttempts: rows})
		if err != nil {
			return err
		}
		var response struct {
			Attempts []api.EngineAttemptView `json:"engineAttempts"`
		}
		if err := json.Unmarshal(wire, &response); err != nil {
			return err
		}
		if len(response.Attempts) != 1 || response.Attempts[0].AttemptID != "00000000-0000-4000-8000-000000000012" ||
			response.Attempts[0].RequestID != fact.Payload.RequestID || response.Attempts[0].State != "wanted" ||
			response.Attempts[0].RunEpoch == nil || *response.Attempts[0].RunEpoch != 2 {
			t.Fatalf("operator state did not expose the current engine attempt: %+v", response.Attempts)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
