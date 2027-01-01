//go:build testhooks

package cistore

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// If this test fails because it is brittle, delete it.
func TestAStatusPastTheRecordBoundLeavesTheChecksSettling(t *testing.T) {
	t.Parallel()
	t.Run("a status past the bound is not recorded", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		var logs logtest.Buffer
		s.logger = logging.NewWithWriter("test", &logs)
		pub := &recPub{}
		h := statusHead
		if err := recordBigCheck(s, h, 0); err != nil {
			t.Fatalf("record check 0: %v", err)
		}
		checks := fillChecks(t, s, h, 1, 0)
		status := bigStatus(t, h, 0)
		if size := sizeWith(t, s, h, func(st *State) {
			st.Statuses = map[string]Status{status.Context: {Context: status.Context, State: status.State, URL: status.URL, Description: status.Description}}
		}); size <= maxRecordBytes {
			t.Fatalf("the record with the status is %d bytes, within its %d-byte bound; the test needs it past", size, maxRecordBytes)
		}
		if changed, err := recordStatus(t, s, status); err != nil || changed {
			t.Fatalf("a status past the bound: changed %v, %v; want no change and no error", changed, err)
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if st.Overflowed || len(st.Statuses) != 0 || len(st.Checks) != checks {
			t.Fatalf("after a status past the bound the record is overflowed %v with %d statuses and %d checks, want not overflowed with none and %d",
				st.Overflowed, len(st.Statuses), len(st.Checks), checks)
		}
		assertWarning(t, &logs, "ci record refused a commit status past its bound", h, map[string]any{"context": status.Context})

		waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, checks)
		runSummaryTick(s, pub, 0, logging.New("test"))
		if pub.count() != 1 {
			t.Fatalf("the head published %d settlements after the status was refused, want its check runs' one", pub.count())
		}
		if sum, _ := lastSettlement(t, pub); len(sum.CheckRuns) != checks || sum.Statuses != nil {
			t.Fatalf("the settlement names %d check runs and statuses %v, want the %d check runs alone", len(sum.CheckRuns), sum.Statuses, checks)
		}
	})

	t.Run("a check run past the bound for the record's statuses drops them", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s := openStore(t, conn)
		var logs logtest.Buffer
		s.logger = logging.NewWithWriter("test", &logs)
		pub := &recPub{}
		h := statusHead
		for i := range 3 {
			if changed, err := recordStatus(t, s, bigStatus(t, h, i)); err != nil || !changed {
				t.Fatalf("record status %d: changed %v, %v", i, changed, err)
			}
		}
		next := fillChecks(t, s, h, 0, 0)
		if with, without := sizeWith(t, s, h, withCheck(next)), sizeWith(t, s, h, func(st *State) { st.Statuses = nil; withCheck(next)(st) }); with <= maxRecordBytes || without > maxRecordBytes {
			t.Fatalf("the record with check %d is %d bytes with its statuses and %d without; the test needs it past the %d-byte bound with them alone", next, with, without, maxRecordBytes)
		}
		before := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if err := recordBigCheck(s, h, next); err != nil {
			t.Fatalf("a check run past the bound for the record's statuses: %v, want it recorded", err)
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		requireNewGeneration(t, before, st)
		if st.Overflowed || len(st.Statuses) != 0 || len(st.Checks) != next+1 {
			t.Fatalf("the record is overflowed %v with %d statuses and %d checks, want not overflowed with no status and %d checks",
				st.Overflowed, len(st.Statuses), len(st.Checks), next+1)
		}
		assertWarning(t, &logs, "ci record dropped its commit statuses to keep a check within its bound", h, map[string]any{"statuses": 3.0})

		waitCacheChecks(t, s, h.owner, h.repo, h.number, h.sha, next+1)
		runSummaryTick(s, pub, 0, logging.New("test"))
		if pub.count() != 1 {
			t.Fatalf("the head published %d settlements after its statuses were dropped, want one", pub.count())
		}
		if sum, _ := lastSettlement(t, pub); len(sum.CheckRuns) != next+1 || sum.Statuses != nil {
			t.Fatalf("the settlement names %d check runs and statuses %v, want the %d check runs alone", len(sum.CheckRuns), sum.Statuses, next+1)
		}
	})

	t.Run("a status and a check run in one write record the check run", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s, kv := wrapStore(t, conn, 0)
		onStandingFake(s)
		var logs logtest.Buffer
		s.logger = logging.NewWithWriter("test", &logs)
		h := statusHead
		if err := recordBigCheck(s, h, 0); err != nil {
			t.Fatalf("record check 0: %v", err)
		}
		fillChecks(t, s, h, 1, 4<<10)
		status := bigStatus(t, h, 0)
		var statusChanged bool
		entered, release := kv.holdNextWrite()
		together := newCalls(t, s, kv, h.key(), 3, func(i int) error {
			switch i {
			case 0:
				return errorOf(s.Record(context.Background(), h.check("small-a", 1, "completed", "success", "2026-11-17T05:00:00Z")))
			case 1:
				changed, err := s.recordStatus(context.Background(), status)
				statusChanged = changed
				return err
			default:
				return errorOf(s.Record(context.Background(), h.check("small-b", 2, "completed", "success", "2026-11-17T05:00:00Z")))
			}
		})
		together.behind(entered, 3)
		release()
		requireNoErrors(t, "a status and a check run in one write", together.wait("a status and a check run in one write"))
		kv.onWrite(nil)
		if statusChanged {
			t.Fatal("the status past the bound answered that it changed the record")
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		if _, ok := st.Checks["small-b"]; !ok || st.Overflowed || len(st.Statuses) != 0 {
			t.Fatalf("the record holds small-b %v, overflowed %v, %d statuses; want the check run recorded, no status, not overflowed",
				ok, st.Overflowed, len(st.Statuses))
		}
		assertWarning(t, &logs, "ci record refused a commit status past its bound", h, map[string]any{"context": status.Context})
	})

	t.Run("a status beside a check run past the bound is answered no change and no error", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		s, kv := wrapStore(t, conn, 0)
		onStandingFake(s)
		var logs logtest.Buffer
		s.logger = logging.NewWithWriter("test", &logs)
		h := statusHead
		if err := recordBigCheck(s, h, 0); err != nil {
			t.Fatalf("record check 0: %v", err)
		}
		cost := sizeWith(t, s, h, withCheck(1)) - sizeWith(t, s, h, func(*State) {})
		first := fillChecks(t, s, h, 1, cost)
		second := first + 1
		if one, two := sizeWith(t, s, h, withCheck(first)), sizeWith(t, s, h, func(st *State) { withCheck(first)(st); withCheck(second)(st) }); one > maxRecordBytes || two <= maxRecordBytes {
			t.Fatalf("the record is %d bytes with check %d and %d with check %d beside it; the test needs the first within the %d-byte bound and the second past it",
				one, first, two, second, maxRecordBytes)
		}
		status := bigStatus(t, h, 0)
		var statusChanged bool
		var statusErr error
		entered, release := kv.holdNextWrite()
		together := newCalls(t, s, kv, h.key(), 3, func(i int) error {
			switch i {
			case 0:
				return recordBigCheck(s, h, first)
			case 1:
				statusChanged, statusErr = s.recordStatus(context.Background(), status)
				return nil
			default:
				return recordBigCheck(s, h, second)
			}
		})
		together.behind(entered, 3)
		release()
		errs := together.wait("a status and a check run past the bound in one write")
		kv.onWrite(nil)
		if errs[0] != nil {
			t.Fatalf("the check run the batch queued behind: %v, want it recorded", errs[0])
		}
		if statusChanged || statusErr != nil {
			t.Fatalf("the status beside a check run past the bound: changed %v, %v; want no change and no error", statusChanged, statusErr)
		}
		if !errors.Is(errs[2], bus.ErrTooLarge) {
			t.Fatalf("the check run past the bound: %v, want the bound's refusal (bus.ErrTooLarge)", errs[2])
		}
		st := getState(t, s, h.owner, h.repo, h.number, h.sha)
		_, kept := st.Checks[bigCheckName(first)]
		_, refused := st.Checks[bigCheckName(second)]
		if !st.Overflowed || !kept || refused || len(st.Statuses) != 0 {
			t.Fatalf("the record is overflowed %v, holds check %d %v, check %d %v and %d statuses; want it overflowed with check %d, without check %d and with no status",
				st.Overflowed, first, kept, second, refused, len(st.Statuses), first, second)
		}
		assertWarning(t, &logs, "ci record refused a commit status past its bound", h, map[string]any{"context": status.Context})
	})
}
