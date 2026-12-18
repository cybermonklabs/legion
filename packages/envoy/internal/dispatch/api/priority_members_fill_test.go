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

// TestRunPriorityMembersFillStopsWhenItsProgressRowIsGone verifies that RunPriorityMembersFill
// logs one error and exits when priority_members_fill has no row, rather than retrying forever.
func TestRunPriorityMembersFillStopsWhenItsProgressRowIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which RunPriorityMembersFill writes its error lines to.
	fillStopsWhenProgressGone(t, "delete from priority_members_fill", "RunPriorityMembersFill", &store.PriorityMembersFill)
}

// TestRunPriorityMembersFillStopsWhenItsProgressTableIsGone verifies the same stop when the
// priority_members_fill table itself is absent (SQLSTATE 42P01).
func TestRunPriorityMembersFillStopsWhenItsProgressTableIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which RunPriorityMembersFill writes its error lines to.
	fillStopsWhenProgressGone(t, "drop table priority_members_fill", "RunPriorityMembersFill", &store.PriorityMembersFill)
}

// TestRunPriorityMembersFieldsFillStopsWhenItsProgressRowIsGone verifies that
// RunPriorityMembersFieldsFill logs one error and exits when priority_members_fields_fill has no
// row, rather than retrying forever.
func TestRunPriorityMembersFieldsFillStopsWhenItsProgressRowIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which RunPriorityMembersFieldsFill writes its error lines to.
	fillStopsWhenProgressGone(t, "delete from priority_members_fields_fill", "RunPriorityMembersFieldsFill", &store.PriorityMembersFieldsFill)
}

// TestRunPriorityMembersFieldsFillStopsWhenItsProgressTableIsGone verifies the same stop when the
// priority_members_fields_fill table itself is absent (SQLSTATE 42P01).
func TestRunPriorityMembersFieldsFillStopsWhenItsProgressTableIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which RunPriorityMembersFieldsFill writes its error lines to.
	fillStopsWhenProgressGone(t, "drop table priority_members_fields_fill", "RunPriorityMembersFieldsFill", &store.PriorityMembersFieldsFill)
}

// TestRunPriorityMembersChainFillStopsWhenItsProgressRowIsGone verifies that
// RunPriorityMembersChainFill logs one error and exits when priority_members_chain_fill has no
// row, rather than retrying forever.
func TestRunPriorityMembersChainFillStopsWhenItsProgressRowIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which RunPriorityMembersChainFill writes its error lines to.
	fillStopsWhenProgressGone(t, "delete from priority_members_chain_fill", "RunPriorityMembersChainFill", &store.PriorityMembersChainFill)
}

// TestRunPriorityMembersChainFillStopsWhenItsProgressTableIsGone verifies the same stop when the
// priority_members_chain_fill table itself is absent (SQLSTATE 42P01).
func TestRunPriorityMembersChainFillStopsWhenItsProgressTableIsGone(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault), which RunPriorityMembersChainFill writes its error lines to.
	fillStopsWhenProgressGone(t, "drop table priority_members_chain_fill", "RunPriorityMembersChainFill", &store.PriorityMembersChainFill)
}

// fillStopsWhenProgressGone removes a fill's progress with gone, runs the boot loop of pass, named
// name (runUnleasedFill), on a fake clock, and fails the test unless the loop returns rather than
// arming a retry, having logged exactly one error.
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
