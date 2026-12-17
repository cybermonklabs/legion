package fault_test

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

// checkFault checks the recorded fields and that callers can still read the
// outside error, without testing the formatting of that outside system.
func checkFault(t *testing.T, got *fault.Error, boundary fault.Boundary, op fault.Op, class fault.Class, code string, cause error) {
	t.Helper()
	if got == nil || got.Boundary != boundary || got.Op != op || got.Class != class || got.Code != code {
		t.Fatalf("classification of %v = %+v, want %s/%s %s (%s)", cause, got, boundary, op, class, code)
	}
	if cause != nil && !errors.Is(got, cause) {
		t.Errorf("%v does not unwrap to %v", got, cause)
	}
}

// TestAnErrorNoPolicyKnowsIsTransientAndRecordedUnknown also checks that a
// wrapped classification retains its original cause.
func TestAnErrorNoPolicyKnowsIsTransientAndRecordedUnknown(t *testing.T) {
	t.Parallel()
	cause := errors.New("the test's outside error")
	got := fault.Unknown(fault.PostgresBoundary, fault.ClaimWrite, cause)
	checkFault(t, got, fault.PostgresBoundary, fault.ClaimWrite, fault.Transient, "unknown", cause)
	outer := fmt.Errorf("outer: %w", errors.Join(errors.New("another error"), got))
	if !errors.Is(outer, cause) {
		t.Fatalf("could not read the original cause from %v", outer)
	}
	checkPostgres(t, fault.ClaimWrite, cause, fault.Transient, "unknown")
	checkFault(t, fault.ProcError(fault.ProcSignal, cause), fault.ProcBoundary, fault.ProcSignal, fault.Transient, "unknown", cause)
	checkFault(t, fault.ProviderTurn(0, "unrecognized", cause), fault.ProviderBoundary, fault.Turn, fault.Transient, "unknown", cause)
	for _, row := range []struct {
		class fault.Class
		name  string
	}{{0, ""}, {fault.Transient, "transient"}, {fault.Permanent, "permanent"}, {fault.CallerFault, "caller_fault"}, {fault.Gone, "gone"}} {
		if got := row.class.String(); got != row.name {
			t.Errorf("Class(%d).String() = %q, want %q", row.class, got, row.name)
		}
	}
}

// TestTheBackoffDoublesFromOneSecondToSixtyFour holds the zero-based schedule
// for transaction, startup and outbox retries.
func TestTheBackoffDoublesFromOneSecondToSixtyFour(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ attempt, seconds int }{
		{math.MinInt, 1}, {-1, 1}, {0, 1}, {1, 2}, {2, 4}, {3, 8}, {4, 16}, {5, 32}, {6, 64}, {7, 64}, {40, 64}, {math.MaxInt, 64},
	} {
		if got := fault.Backoff(row.attempt); got != time.Duration(row.seconds)*time.Second {
			t.Errorf("Backoff(%d) = %s, want %ds", row.attempt, got, row.seconds)
		}
	}
}

// TestBackoffUpToDoublesToItsBound holds the delay of a read that retries up to a bound: one
// second at attempt zero and below, doubled at each attempt, then the bound from the first doubling
// past it on, including at an attempt whose shift would pass the duration's width.
func TestBackoffUpToDoublesToItsBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		attempt int
		want    time.Duration
	}{
		{-1, time.Second}, {0, time.Second}, {6, 64 * time.Second}, {7, 128 * time.Second},
		{11, 2048 * time.Second}, {12, time.Hour}, {63, time.Hour},
	} {
		if got := fault.BackoffUpTo(row.attempt, time.Hour); got != row.want {
			t.Errorf("BackoffUpTo(%d, 1h) = %s, want %s", row.attempt, got, row.want)
		}
	}
}

// TestEveryPolicyOperationNamesItsRecipient walks the inventory, checking
// completeness as well as the recorded class and destination of each entry.
func TestEveryPolicyOperationNamesItsRecipient(t *testing.T) {
	t.Parallel()
	want := map[fault.Op]struct {
		boundary  fault.Boundary
		recipient fault.Recipient
	}{
		fault.StoreOpen:          {fault.PostgresBoundary, fault.Log},
		fault.Transact:           {fault.PostgresBoundary, fault.Controller},
		fault.ClaimWrite:         {fault.PostgresBoundary, fault.Architect},
		fault.SchemaProbe:        {fault.PostgresBoundary, fault.Controller},
		fault.SessionStoreRepair: {fault.PostgresBoundary, fault.Controller},
		fault.ProcRead:           {fault.ProcBoundary, fault.Log},
		fault.ProcScan:           {fault.ProcBoundary, fault.Log},
		fault.ProcAlive:          {fault.ProcBoundary, fault.Log},
		fault.ProcSignal:         {fault.ProcBoundary, fault.Log},
		fault.Turn:               {fault.ProviderBoundary, fault.Architect},
	}
	for _, operation := range fault.Operations() {
		expected, ok := want[operation.Op]
		if !ok {
			t.Errorf("unexpected or duplicate operation %s/%s", operation.Boundary, operation.Op)
			continue
		}
		delete(want, operation.Op)
		if expected.boundary != operation.Boundary || expected.recipient != operation.Recipient {
			t.Errorf("operation %s is %s/%s, want %s/%s", operation.Op, operation.Boundary, operation.Recipient, expected.boundary, expected.recipient)
		}
		if len(operation.Known) == 0 {
			t.Errorf("operation %s lists no known error", operation.Op)
		}
		seen := map[string]bool{}
		for _, row := range operation.Known {
			if row.Input == "" || seen[row.Input] || row.Class.String() == "" {
				t.Errorf("operation %s has an invalid or repeated error row: %+v", operation.Op, row)
			}
			seen[row.Input] = true
		}
	}
	for op := range want {
		t.Errorf("inventory is missing operation %s", op)
	}
}
