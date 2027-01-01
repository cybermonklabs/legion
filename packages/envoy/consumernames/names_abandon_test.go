package consumernames

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestACallThatCreatesNothingDeletesAConvertsFixedNameBeforeItClosesTheReplace(t *testing.T) {
	const key, fixed, candidate = "ses-1", "s-ses-1", "session~C"
	calls := map[string]func(context.Context, *Names) error{
		"Resolve": func(ctx context.Context, n *Names) error { _, err := n.Resolve(ctx, key); return err },
		"Delete":  func(ctx context.Context, n *Names) error { _, err := n.Delete(ctx, key, nil); return err },
		"Cleanup": func(ctx context.Context, n *Names) error { _, _, err := n.Cleanup(ctx, key); return err },
	}
	for _, name := range []string{"Resolve", "Delete", "Cleanup"} {
		call := calls[name]
		for _, c := range []struct {
			name        string
			start       uint64
			failDelete  bool
			closed      bool
			fixedIsHeld bool
		}{
			{name: "with a saved start", start: 3, closed: true},
			{name: "with a saved start and a delete that fails", start: 3, failDelete: true, fixedIsHeld: true},
			{name: "with no saved start", start: 0, fixedIsHeld: true},
		} {
			t.Run(name+" "+c.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx := context.Background()
					h := newHarness()
					if _, err := h.server.create(key)(ctx, fixed, Start{Seq: 3}); err != nil {
						t.Fatal(err)
					}
					h.store.put(key, Record{Key: key, Start: c.start, Op: &Op{Kind: OpReplace, Old: fixed, Candidate: candidate, Owner: "converter", ReservedAt: time.Now().Add(-time.Hour)}})
					if c.failDelete {
						h.server.deleteFault = func(name string) error {
							if name == fixed {
								return errors.New("the server refused the delete")
							}
							return nil
						}
					}
					names := h.names("p1")
					names.cfg.Fixed = func(logical string) string { return "s-" + logical }
					err := call(ctx, names)
					record := h.store.record(t, key)
					switch {
					case c.failDelete && err == nil:
						t.Fatalf("%s over a failed delete of %s = nil; want the delete's error", name, fixed)
					case !c.failDelete && err != nil:
						t.Fatalf("%s = %v; want it served", name, err)
					case h.server.holds(fixed) != c.fixedIsHeld:
						t.Fatalf("after %s the server holds %s: %t; want %t", name, fixed, h.server.holds(fixed), c.fixedIsHeld)
					case c.closed && record.Op != nil:
						t.Fatalf("after %s the record is %+v; want the replace closed", name, record)
					case !c.closed && (record.Op == nil || record.Op.Old != fixed):
						t.Fatalf("after %s the record is %+v; want the replace open, naming %s", name, record, fixed)
					case slices.Contains(record.Retired, fixed):
						t.Fatalf("after %s the record retires the fixed name: %+v", name, record)
					}
				})
			})
		}
	}
}

func TestSelectStandingGivesUpNoReplaceAndAdoptsACandidateThatLanded(t *testing.T) {
	const key, old, candidate = "ses-1", "session~O", "session~C"
	for _, c := range []struct {
		name         string
		start        uint64
		startPending bool
		landed       bool
		current      string
	}{
		{name: "with a saved start", start: 3, current: old},
		{name: "before its start is saved", start: 1, startPending: true, current: old},
		{name: "whose candidate landed", start: 3, landed: true, current: candidate},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				h := newHarness()
				held := []string{old}
				if c.landed {
					held = append(held, candidate)
				}
				for _, name := range held {
					if _, err := h.server.create(key)(ctx, name, Start{Seq: 3}); err != nil {
						t.Fatal(err)
					}
				}
				h.store.put(key, Record{Key: key, Current: old, Start: c.start, Op: &Op{Kind: OpReplace, Old: old, Candidate: candidate, Owner: "p0", ReservedAt: time.Now(), StartPending: c.startPending}})
				began := time.Now()
				sel, err := h.names("p1").SelectStanding(ctx, key)
				if err != nil || sel.Record.Current != c.current || sel.Info == nil || sel.Info.Name != c.current {
					t.Fatalf("SelectStanding = %+v, %v; want %s with what the server says of it", sel, err, c.current)
				}
				if waited := time.Since(began); waited != 0 {
					t.Fatalf("SelectStanding waited %s for a replace that it does not give up", waited)
				}
				record := h.store.record(t, key)
				if open := record.Op != nil; open == c.landed || record.Start != c.start {
					t.Fatalf("record %+v; want the replace open: %t, and the start %d", record, !c.landed, c.start)
				}
			})
		})
	}
}

func TestADoubtedStartGivesUpAReplaceOnceItsPredecessorIsGone(t *testing.T) {
	const key, old = "ses-1", "session~O"
	for stands, want := range map[bool]uint64{true: 3, false: 9} {
		t.Run(fmt.Sprintf("the predecessor stands: %t", stands), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				h := newHarness()
				create := h.server.create(key)
				if stands {
					if _, err := create(ctx, old, Start{Seq: 1}); err != nil {
						t.Fatal(err)
					}
				}
				h.store.put(key, Record{Key: key, Current: old, Start: 3, Op: &Op{Kind: OpReplace, Old: old, Candidate: "session~C", Owner: "p0", ReservedAt: time.Now().Add(-time.Hour)}})
				sel, _, err := h.names("p1").Ensure(ctx, key, CreateRequest{Create: create, First: first(9), StartDoubted: true})
				if err != nil || sel.Record.Current == old {
					t.Fatalf("Ensure = %+v, %v; want a new consumer", sel, err)
				}
				if start := h.server.startOf(sel.Record.Current); start.Seq != want {
					t.Fatalf("the consumer starts at %d, want %d", start.Seq, want)
				}
			})
		})
	}
}
