package record

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestForceStartDecisionCannotBeReplacedOrDeleted(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC()
	request := dispatch.ForceStartRequest{RequestID: "b812db76-195c-432d-a076-389a9ce25b14", Project: "LEGION", Issue: "LEGION-950", Actor: dispatch.ForceStartActor{Kind: "user", ID: "owner@example.test"}}
	saved := ForceStartDecision{Request: request, Result: dispatch.ForceStartResult{RequestID: request.RequestID, Issue: request.Issue, State: "started", Generation: new(uint64(1))}, Action: "force-start", DecidedAt: now}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error { return records.PutForceStartDecision(ctx, tx, saved) }); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`update force_start_decisions set decision = '{}' where request_id = $1`, `delete from force_start_decisions where request_id = $1`} {
		if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, statement, request.RequestID)
			return err
		}); err == nil {
			t.Fatal("immutable decision mutation succeeded")
		}
	}
	replacement := saved
	replacement.Result.State = "refused"
	replacement.Result.Code = "CHANGED"
	replacement.Result.Message = "changed"
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error { return records.PutForceStartDecision(ctx, tx, replacement) }); err == nil {
		t.Fatal("a second decision replaced the first")
	}
	got, err := store.ReadOnly(t.Context(), st.Pool(), "read immutable decision", func(ctx context.Context, tx pgx.Tx) (*ForceStartDecision, error) {
		return NewStore().ForceStartDecision(ctx, tx, request.RequestID)
	})
	if err != nil || got == nil || !reflect.DeepEqual(*got, saved) {
		t.Fatalf("immutable decision = %+v %v; want %+v", got, err, saved)
	}
}

// TestForceStartDecisionRefusesAbsentOrNullMatchingFields writes each receipt with
// SQL and bypasses PutForceStartDecision. Only the table's checks then keep a
// receipt without its matching identity, action or state from becoming immutable.
// A CHECK whose expression is NULL passes, so an absent key and a JSON null are
// tested beside an unequal value.
func TestForceStartDecisionRefusesAbsentOrNullMatchingFields(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	receipt := func(t *testing.T, requestID, state string) (ForceStartDecision, map[string]any) {
		t.Helper()
		request := dispatch.ForceStartRequest{RequestID: requestID, Project: "LEGION", Issue: "LEGION-950", Actor: dispatch.ForceStartActor{Kind: "user", ID: "owner@example.test"}}
		result := dispatch.ForceStartResult{RequestID: requestID, Issue: request.Issue, State: state}
		if state == "started" {
			result.Generation = new(uint64(1))
		} else {
			result.Code, result.Message = "FORCE_START_PROJECT_PAUSED", "the project is paused"
		}
		decision := ForceStartDecision{Request: request, Result: result, Action: "force-start", DecidedAt: time.Now().UTC()}
		raw, err := json.Marshal(decision)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		return decision, body
	}
	insert := func(t *testing.T, requestID string, body map[string]any) error {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into force_start_decisions (request_id, project, issue, decision) values ($1, 'LEGION', 'LEGION-950', $2)`, requestID, raw)
			return err
		})
	}
	stored := func(t *testing.T, requestID string) *ForceStartDecision {
		t.Helper()
		got, err := store.ReadOnly(t.Context(), st.Pool(), "read force start receipt", func(ctx context.Context, tx pgx.Tx) (*ForceStartDecision, error) {
			return NewStore().ForceStartDecision(ctx, tx, requestID)
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	for _, field := range []struct {
		path  []string
		wrong any
	}{
		{[]string{"request", "request_id"}, uuid.NewString()},
		{[]string{"request", "project"}, "OTHER"},
		{[]string{"request", "issue"}, "LEGION-949"},
		{[]string{"result", "request_id"}, uuid.NewString()},
		{[]string{"result", "issue"}, "LEGION-949"},
		{[]string{"action"}, "resume"},
		{[]string{"result", "state"}, "pending"},
	} {
		for _, mode := range []string{"absent", "null", "unequal"} {
			name := strings.Join(field.path, ".")
			t.Run(name+"/"+mode, func(t *testing.T) {
				requestID := uuid.NewString()
				_, body := receipt(t, requestID, "refused")
				parent := body
				for _, key := range field.path[:len(field.path)-1] {
					parent = parent[key].(map[string]any)
				}
				last := field.path[len(field.path)-1]
				switch mode {
				case "absent":
					delete(parent, last)
				case "null":
					parent[last] = nil
				default:
					parent[last] = field.wrong
				}
				err := insert(t, requestID, body)
				var refused *pgconn.PgError
				if !errors.As(err, &refused) || refused.Code != "23514" {
					t.Errorf("a receipt whose %s is %s = %v; want a check violation (23514)", name, mode, err)
				}
				if got := stored(t, requestID); got != nil {
					t.Errorf("a receipt whose %s is %s was stored as immutable: %+v", name, mode, *got)
				}
			})
		}
	}

	for _, state := range []string{"started", "refused"} {
		t.Run("valid "+state, func(t *testing.T) {
			requestID := uuid.NewString()
			decision, body := receipt(t, requestID, state)
			if err := insert(t, requestID, body); err != nil {
				t.Fatalf("a valid %s receipt was refused: %v", state, err)
			}
			if got := stored(t, requestID); got == nil || !reflect.DeepEqual(*got, decision) {
				t.Fatalf("valid %s receipt = %+v; want %+v", state, got, decision)
			}
		})
	}
}
