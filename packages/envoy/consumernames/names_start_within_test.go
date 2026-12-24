package consumernames

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// A family's StartWithin moves every start by sequence the protocol saves inside the stream before
// the record is written: a create's at the saved start, a missing current's at its last floor + 1,
// a replace's at the start it is given or at its predecessor's floor + 1, Step 0's recover's at the
// saved start, and a delete's at its floor + 1. So every create of the operation is sent at the
// moved start, the one at a full cap after the predecessor's delete among them, and the record
// saves that start when each create is sent; StartMoved hears the move once, with the record
// saving it by then. Here the stream holds 1 to 5 and every raw start is 21, which StartWithin
// moves to 1. A StartWithin whose read fails stops the call with its error: the record still saves
// the start it saved before, StartMoved hears nothing, and nothing is created or deleted.
func TestEveryStartTheRecordSavesIsMovedInsideTheStreamBeforeAnyCreate(t *testing.T) {
	const key = "ses-1"
	const raw, moved, lastSeq = 21, 1, 5
	ctx := context.Background()
	held := func(t *testing.T, h *harness) {
		t.Helper()
		if _, err := h.server.create(key)(ctx, "session~A", Start{Seq: 7}); err != nil {
			t.Fatal(err)
		}
		h.server.setFloor("session~A", raw-1)
		h.store.put(key, Record{Key: key, Current: "session~A", Start: 7})
	}
	ensure := func(_ *testing.T, n *Names, create CreateFunc) error {
		_, _, err := n.Ensure(ctx, key, CreateRequest{Create: create, First: first(1)})
		return err
	}
	replaceAt := func(start uint64) func(*testing.T, *Names, CreateFunc) error {
		return func(_ *testing.T, n *Names, create CreateFunc) error {
			sel, err := n.Resolve(ctx, key)
			if err != nil {
				return err
			}
			_, err = n.Replace(ctx, sel, start, create)
			return err
		}
	}
	deleteCurrent := func(t *testing.T, n *Names, _ CreateFunc) error {
		deletion, err := n.Delete(ctx, key, nil)
		if err == nil && (deletion.Floor != raw-1 || !deletion.Deleted || deletion.Info == nil ||
			deletion.Info.Name != "session~A" || deletion.Info.AckFloor.Stream != raw-1) {
			t.Errorf("Delete = %+v, want the deletion of session~A with the floor %d and its info", deletion, raw-1)
		}
		return err
	}
	cases := []struct {
		name    string
		setup   func(t *testing.T, h *harness)
		call    func(t *testing.T, n *Names, create CreateFunc) error
		creates bool
	}{
		{"a create at the saved start", func(_ *testing.T, h *harness) {
			h.store.put(key, Record{Key: key, Start: raw})
		}, ensure, true},
		{"a missing current at its last floor + 1", func(_ *testing.T, h *harness) {
			h.store.put(key, Record{Key: key, Current: "session~A", Start: 7, LastFloor: &Floor{Floor: raw - 1, Name: "session~A", StreamID: "stream-1"}})
		}, ensure, true},
		{"a replace at the start it is given", held, replaceAt(raw), true},
		{"a replace at its predecessor's floor + 1", held, replaceAt(0), true},
		{"the create after the predecessor's delete at a full cap", func(t *testing.T, h *harness) {
			held(t, h)
			h.server.capacity = 1
		}, replaceAt(0), true},
		{"Step 0's recover of a replace left open", func(t *testing.T, h *harness) {
			held(t, h)
			h.store.put(key, Record{Key: key, Current: "session~A", Start: raw, Op: &Op{
				Kind: OpReplace, Owner: "p0", Old: "session~A", Candidate: "session~B",
				CreateWithin: testCreateBound, ReservedAt: time.Now().Add(-time.Minute),
			}})
		}, ensure, true},
		{"a delete's floor + 1", held, deleteCurrent, false},
	}
	within := func(_ context.Context, _ string, start uint64) (uint64, error) {
		if start > lastSeq+1 {
			return moved, nil
		}
		return start, nil
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness()
			c.setup(t, h)
			n := h.names("p1")
			type move struct{ read, saved, recorded uint64 }
			var moves []move
			n.cfg.StartWithin = within
			n.cfg.StartMoved = func(_ string, read, saved uint64) {
				moves = append(moves, move{read, saved, h.store.record(t, key).Start})
			}
			sent := 0
			create := func(ctx context.Context, name string, start Start) (*jetstream.ConsumerInfo, error) {
				sent++
				if saved := h.store.record(t, key).Start; start != (Start{Seq: moved}) || saved != moved {
					t.Errorf("%s was sent to a create at %+v with the record saving %d; want both at %d", name, start, saved, moved)
				}
				return h.server.create(key)(ctx, name, start)
			}
			if err := c.call(t, n, create); err != nil {
				t.Fatalf("the call = %v", err)
			}
			if (sent > 0) != c.creates {
				t.Errorf("the call sent %d creates; want a create %t", sent, c.creates)
			}
			if rec := h.store.record(t, key); rec.Start != moved || rec.Op != nil {
				t.Errorf("the record after the call = %+v; want its start %d and no operation open", rec, moved)
			}
			if want := []move{{raw, moved, moved}}; !slices.Equal(moves, want) {
				t.Errorf("StartMoved heard %+v; want the move from %d to %d once, with the record saving %d", moves, raw, moved, moved)
			}
		})
	}
	for _, c := range cases {
		t.Run("a failed read/"+c.name, func(t *testing.T) {
			h := newHarness()
			c.setup(t, h)
			before := h.store.record(t, key)
			creates, deletes := len(h.server.creates), len(h.server.deletes)
			n := h.names("p1")
			unread := errors.New("the stream's ends could not be read")
			n.cfg.StartWithin = func(context.Context, string, uint64) (uint64, error) { return 0, unread }
			n.cfg.StartMoved = func(_ string, read, saved uint64) {
				t.Errorf("StartMoved heard %d moved to %d, which no write saved", read, saved)
			}
			if err := c.call(t, n, h.server.create(key)); !errors.Is(err, unread) {
				t.Fatalf("the call = %v, want the failed read %v", err, unread)
			}
			if len(h.server.creates) != creates || len(h.server.deletes) != deletes {
				t.Errorf("past the failed read the server was sent creates %v and deletes %v", h.server.creates[creates:], h.server.deletes[deletes:])
			}
			if rec := h.store.record(t, key); rec.Start != before.Start {
				t.Errorf("the record saves the start %d after the failed read, want %d, the one it saved before the call", rec.Start, before.Start)
			}
		})
	}
}

func TestDeleteRecoveryReportsTheObservedFloorWhenStartWasClamped(t *testing.T) {
	const key, current = "ses-1", "session~A"
	ctx := t.Context()
	h := newHarness()
	if _, err := h.server.create(key)(ctx, current, Start{Seq: 7}); err != nil {
		t.Fatal(err)
	}
	h.server.setFloor(current, 20)
	h.store.put(key, Record{Key: key, Current: current, Start: 7})
	first := h.names("p1")
	first.cfg.StartWithin = func(context.Context, string, uint64) (uint64, error) { return 1, nil }
	unanswered := errors.New("delete went unanswered")
	first.cfg.Server = deleteFails{h.server, unanswered}
	if _, err := first.Delete(ctx, key, nil); !errors.Is(err, unanswered) {
		t.Fatalf("first Delete error = %v, want %v", err, unanswered)
	}
	if rec := h.store.record(t, key); rec.Start != 1 || rec.Op == nil || !rec.Op.FloorRecorded {
		t.Fatalf("record after unanswered delete = %+v, want start 1 and an open delete with its floor recorded", rec)
	}
	h.server.setFloor(current, 22)
	recovered := h.names("p2")
	recovered.cfg.StartWithin = first.cfg.StartWithin
	recovered.cfg.RecordFloor = func(context.Context, string, uint64) (uint64, error) {
		t.Fatal("Step 0 recorded the same delete's floor twice")
		return 0, nil
	}
	deletion, err := recovered.Delete(ctx, key, nil)
	if err != nil || !deletion.Deleted || deletion.Floor != 22 || deletion.Info == nil ||
		deletion.Info.Name != current || deletion.Info.AckFloor.Stream != 22 {
		t.Fatalf("Step 0 Delete = %+v, %v; want the deletion with observed floor 22 and info for %s", deletion, err, current)
	}
	if rec := h.store.record(t, key); rec.Start != 1 || rec.Current != "" || rec.Op != nil {
		t.Fatalf("record after recovered delete = %+v, want start 1 and no current or open operation", rec)
	}
}
