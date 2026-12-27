package admit

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestConcurrentFactsKeepAdmissionPassStateSeparate bypasses the fact serializer
// so admission applies independent transactions concurrently. Each transaction counts in facts on
// the counted pool, as a fact's does, so an admission write that takes the fact lock is not refused.
func TestConcurrentFactsKeepAdmissionPassStateSeparate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	seedNoRankRoute(t, pool)
	admission := newAdmission(t, 2, nil)
	timer := timed(admission)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for _, worker := range []struct {
		name string
		n    int
		fact intake.Fact
	}{
		{"tick", 120, intake.ControllerTick{}},
		{"deadline", 120, intake.SignalDeadline{}},
		{"linger", 120, intake.LingerDeadline{}},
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
				err := store.Transact(pg.InClass(ctx, pg.ClassFacts), counted, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, worker.fact)
					return err
				})
				if err != nil {
					errs <- fmt.Errorf("%s apply: %w", worker.name, err)
					return
				}
			}
		}()
	}
	testwait.Returns(t, "the three workers' transactions to end", wg.Wait)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	_, reports := timer.told()
	got := make(map[string]int)
	for _, report := range reports {
		got[report.Fact]++
	}
	want := map[string]int{"intake.ControllerTick": 120, "intake.SignalDeadline": 120}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("committed pass reports = %v, want %v", got, want)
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
	testwait.Returns(t, "the 50 unclassified-issue logs to end", wg.Wait)
	lines := loggedLines(t, &logs, "admission: the record holds an issue no held word is true of")
	if len(lines) != 1 {
		t.Fatalf("logged %d lines for one generation, want one", len(lines))
	}
}
