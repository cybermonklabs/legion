package consumernames

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestAFailedDeleteOfAFixedOldNameKeepsTheReplaceOpenForStep0(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const key, fixed, candidate = "ses-1", "s-ses-1", "session~C"
		ctx := context.Background()
		h := newHarness()
		for _, name := range []string{fixed, candidate} {
			if _, err := h.server.create(key)(ctx, name, Start{Seq: 3}); err != nil {
				t.Fatal(err)
			}
		}
		h.store.put(key, Record{Key: key, Start: 3, Op: &Op{Kind: OpReplace, Old: fixed, Candidate: candidate, Owner: "converter", ReservedAt: time.Now()}})
		failures := 1
		h.server.deleteFault = func(name string) error {
			if name == fixed && failures > 0 {
				failures--
				return errors.New("the server refused the delete")
			}
			return nil
		}
		names := h.names("p1")
		names.cfg.Fixed = func(logical string) string { return "s-" + logical }
		request := CreateRequest{Create: h.server.create(key), First: first(3)}

		sel, _, err := names.Ensure(ctx, key, request)
		if err != nil || sel.Record.Current != candidate {
			t.Fatalf("the first Ensure = %+v, %v; want the candidate %s published", sel.Record, err, candidate)
		}
		record := h.store.record(t, key)
		if op := record.Op; op == nil || op.Kind != OpReplace || op.Old != fixed || record.Current != candidate || !h.server.holds(fixed) {
			t.Fatalf("after the failed delete the record is %+v (server holds %s: %t); want the replace open, naming %s, with %s current", record, fixed, h.server.holds(fixed), fixed, candidate)
		}

		creates, deletes := len(h.server.creates), len(h.server.deletes)
		sel, _, err = names.Ensure(ctx, key, request)
		if err != nil || sel.Record.Current != candidate || sel.Record.Op != nil {
			t.Fatalf("the next Ensure = %+v, %v; want %s current and the replace closed", sel.Record, err, candidate)
		}
		if h.server.holds(fixed) || !slices.Contains(h.server.deletes[deletes:], fixed) || len(h.server.creates) != creates {
			t.Fatalf("the next Ensure's Step 0 sent deletes %v and creates %v; want %s deleted and nothing created", h.server.deletes[deletes:], h.server.creates[creates:], fixed)
		}
		if record := h.store.record(t, key); record.Op != nil || slices.Contains(record.Retired, fixed) {
			t.Fatalf("the record after Step 0 is %+v; want no operation and %s never retired", record, fixed)
		}
	})
}

func TestStep0DeletesAPublishedReplacesFixedNameFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const key, fixed, current = "ses-1", "s-ses-1", "session~C"
		ctx := context.Background()
		h := newHarness()
		if _, err := h.server.create(key)(ctx, fixed, Start{Seq: 3}); err != nil {
			t.Fatal(err)
		}
		h.store.put(key, Record{Key: key, Current: current, Start: 3, Op: &Op{Kind: OpReplace, Old: fixed, Candidate: current, Owner: "p0", ReservedAt: time.Now().Add(-time.Hour)}})
		names := h.names("p1")
		names.cfg.Fixed = func(logical string) string { return "s-" + logical }
		if _, err := names.Resolve(ctx, key); err != nil {
			t.Fatalf("Resolve = %v; want it served", err)
		}
		record := h.store.record(t, key)
		if h.server.holds(fixed) || record.Op != nil || record.Current != current || slices.Contains(record.Retired, current) {
			t.Fatalf("after Resolve the record is %+v and the server holds %s: %t; want %s deleted, the replace closed, and %s current and never retired",
				record, fixed, h.server.holds(fixed), fixed, current)
		}
	})
}
