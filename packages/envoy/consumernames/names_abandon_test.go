package consumernames

import (
	"context"
	"errors"
	"reflect"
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

// SelectLeavingOpen is for a caller that a later call follows which can create. It leaves the record
// of an open operation as it is, whatever the operation's age, and does not wait for that age. A
// candidate that the server holds it adopts, as Select does. Control: Select with nothing to create.
func TestASelectThatLeavesAnOpenOperationKeepsItsSavedStart(t *testing.T) {
	const key, old, candidate = "ses-1", "session~A", "session~B"
	replace := Record{Key: key, Current: old, Start: 4, Op: &Op{Kind: OpReplace, Old: old, Candidate: candidate, Owner: "p1"}}
	unsaved := Record{Key: key, Current: old, Op: &Op{Kind: OpReplace, Old: old, Candidate: candidate, Owner: "p1", StartPending: true}}
	create := Record{Key: key, Start: 4, Op: &Op{Kind: OpCreate, Candidate: candidate, Owner: "p1"}}
	for _, row := range []struct {
		name     string
		record   Record
		age      time.Duration
		held     bool
		gives    bool
		oldGoes  bool
		selected string
	}{
		{name: "a replace just begun", record: replace},
		{name: "a replace past the settle age", record: replace, age: time.Hour},
		{name: "a replace whose predecessor is gone", record: replace, oldGoes: true},
		{name: "a replace with its start still to be saved", record: unsaved},
		{name: "a create", record: create, oldGoes: true},
		{name: "a replace whose candidate the server holds", record: replace, held: true, selected: candidate},
		{name: "control: Select gives the replace up", record: replace, gives: true, selected: old},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, h := context.Background(), newHarness()
				for name, stands := range map[string]bool{old: !row.oldGoes, candidate: row.held} {
					if !stands {
						continue
					}
					if _, err := h.server.create(key)(ctx, name, Start{Seq: 4}); err != nil {
						t.Fatal(err)
					}
				}
				record := row.record.clone()
				record.Op.ReservedAt = time.Now().Add(-row.age)
				h.store.put(key, record)
				before, began := h.store.record(t, key), time.Now()
				names := h.names("p2")
				if row.gives {
					sel, err := names.Select(ctx, key, nil)
					if err != nil || sel.Record.Current != row.selected || sel.Record.Op != nil || time.Since(began) < testSettleAge {
						t.Fatalf("Select with nothing to create = %+v (%v) after %s; want %s with no operation, after the settle age", sel.Record, err, time.Since(began), row.selected)
					}
					return
				}
				sel, err := names.SelectLeavingOpen(ctx, key)
				if took := time.Since(began); took != 0 {
					t.Errorf("SelectLeavingOpen waited %s; want it to answer at once", took)
				}
				after := h.store.record(t, key)
				if row.selected != "" {
					if err != nil || sel.Info == nil || after.Current != row.selected || after.Op != nil {
						t.Fatalf("SelectLeavingOpen = %+v (%v), with the record %+v; want %s adopted", sel, err, after, row.selected)
					}
					return
				}
				if !errors.Is(err, ErrOpen) || !reflect.DeepEqual(after, before) {
					t.Fatalf("SelectLeavingOpen = %v, with the record %+v; want ErrOpen and the record %+v", err, after, before)
				}
			})
		})
	}
}
