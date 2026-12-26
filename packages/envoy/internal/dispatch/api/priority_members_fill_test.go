package api

import (
	"context"
	"fmt"
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which RunPriorityMembersFill writes its error lines to.
func TestRunPriorityMembersFillStopsWhenItsProgressRowIsGone(t *testing.T) {
	fillStopsWhenProgressGone(t, "delete from priority_members_fill", "RunPriorityMembersFill", &store.PriorityMembersFill)
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which RunPriorityMembersFill writes its error lines to.
func TestRunPriorityMembersFillStopsWhenItsProgressTableIsGone(t *testing.T) {
	fillStopsWhenProgressGone(t, "drop table priority_members_fill", "RunPriorityMembersFill", &store.PriorityMembersFill)
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which RunPriorityMembersFieldsFill writes its error lines to.
func TestRunPriorityMembersFieldsFillStopsWhenItsProgressRowIsGone(t *testing.T) {
	fillStopsWhenProgressGone(t, "delete from priority_members_fields_fill", "RunPriorityMembersFieldsFill", &store.PriorityMembersFieldsFill)
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which RunPriorityMembersFieldsFill writes its error lines to.
func TestRunPriorityMembersFieldsFillStopsWhenItsProgressTableIsGone(t *testing.T) {
	fillStopsWhenProgressGone(t, "drop table priority_members_fields_fill", "RunPriorityMembersFieldsFill", &store.PriorityMembersFieldsFill)
}

func fillStopsWhenProgressGone(t *testing.T, gone, name string, pass *store.CursorFill) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, gone); err != nil {
		t.Fatalf("remove progress with %q: %v", gone, err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	fake := clocktest.New(fillClockStart)
	fillCtx, stopFill := context.WithCancel(ctx)
	defer stopFill()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		runUnleasedFill(fillCtx, fake, database, pass)
	}()

	errorLines := func() []string {
		var failures []string
		for _, record := range records.Records() {
			if record.Level >= slog.LevelError {
				failures = append(failures, record.Message)
			}
		}
		return failures
	}
	stopped := testwait.Until(t, fmt.Sprintf("%s to return after %q", name, gone), func() (bool, bool) {
		select {
		case <-returned:
			return true, true
		default:
			return false, len(fake.Armed()) > 0
		}
	})
	if !stopped {
		t.Fatalf("%s armed a retry at %v after %q instead of stopping; errors=%v", name, fake.Armed(), gone, errorLines())
	}
	if failures := errorLines(); len(failures) != 1 {
		t.Errorf("logged %d errors after %q, want 1: %v", len(failures), gone, failures)
	}
}
