package admit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestAFactAndATurnOnOneAdmissionShareNoState bypasses the fact serializer so
// the admission calls use independent transactions concurrently.
func TestAFactAndATurnOnOneAdmissionShareNoState(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, nil)
	ctx := context.Background()
	var wg sync.WaitGroup
	rollback := errors.New("roll back the concurrent test transaction")
	errs := make(chan error, 2)
	for _, worker := range []struct {
		name string
		n    int
		fact intake.Fact
	}{
		{"ordinary", 200, intake.LingerDeadline{}},
		{"turn", 50, intake.ControllerTick{}},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if value := recover(); value != nil {
					errs <- fmt.Errorf("%s panicked: %v", worker.name, value)
				}
			}()
			for range worker.n {
				err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := admission.Apply(ctx, tx, worker.fact); err != nil {
						return err
					}
					return rollback
				})
				if !errors.Is(err, rollback) {
					errs <- fmt.Errorf("%s apply: %w", worker.name, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestConcurrentUnclassifiedLogsAreDeduplicated(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedWaiting(t, pool, "LEGION-1", "a")
	stored := issue(t, pool, "LEGION-1")
	var logs bytes.Buffer
	admission := newAdmission(t, 2, slog.New(slog.NewJSONHandler(&logs, nil)))
	row := record.HeldIssue{Issue: stored.Key, Reason: record.HeldUnclassified}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { admission.logUnclassified([]record.HeldIssue{row}, []record.Issue{stored}) })
	}
	wg.Wait()
	lines := loggedLines(t, &logs, "admission: the record holds an issue no held word is true of")
	if len(lines) != 1 {
		t.Fatalf("logged %d lines for one generation, want one", len(lines))
	}
}
