package api

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// recordViews is the state source of the tests that read the record route's view of one issue: its
// record's key and phase. The projection that renders the real answer is the daemon's, which
// internal/daemon's tests read.
type recordViews struct{}

func (recordViews) Record(ctx context.Context, tx pgx.Tx, key string, _ *runtime.CallerPod) (State, []supervise.Claim, error) {
	recorded, err := record.NewStore().Issue(ctx, tx, key)
	if err != nil || recorded == nil {
		return State{Issues: map[string]Issue{}}, nil, err
	}
	return State{Issues: map[string]Issue{key: {Key: key, Phase: recorded.Phase}}}, nil, nil
}

func (recordViews) State(context.Context, pgx.Tx) (State, []supervise.Claim, error) {
	return State{}, nil, errors.New("the record views answer one issue's record alone")
}

func (recordViews) ObservedState(context.Context, pgx.Tx) (State, []supervise.Claim, error) {
	return State{}, nil, errors.New("the record views answer one issue's record alone")
}

func (recordViews) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

// recordedChild is the daemon's record of key, nil where it holds none.
func recordedChild(t *testing.T, h *harness, key string) *record.Issue {
	t.Helper()
	var got *record.Issue
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().Issue(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return got
}

// outboxRows is every outbox row queued on issue, by kind: what the workflow started or told for it.
func outboxRows(t *testing.T, h *harness, issue string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		found, err := tx.Query(ctx, `select kind, count(*) from outbox where issue = $1 group by kind`, issue)
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var kind string
			var count int
			if err := found.Scan(&kind, &count); err != nil {
				return err
			}
			rows[kind] = count
		}
		return found.Err()
	}); err != nil {
		t.Fatalf("read the outbox rows of %s: %v", issue, err)
	}
	return rows
}
