package consumernames

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats.go/jetstream"
)

// finishingCall is an entry point that settles ses-1's record (Step 0), answering the delete of
// the current its Step 0 finished, nil where it finished none.
type finishingCall struct {
	name string
	call func(ctx context.Context, n *Names, h *harness) (*Deletion, error)
}

// finishingCalls is every entry point that settles a record, and so finishes an open delete it
// meets: Select, with a create and without, SelectExisting, Resolve, Ensure, Cleanup and Delete.
var finishingCalls = []finishingCall{
	{"Select", func(ctx context.Context, n *Names, _ *harness) (*Deletion, error) {
		sel, err := n.Select(ctx, "ses-1", nil)
		return sel.Deleted, err
	}},
	{"Select with a create", func(ctx context.Context, n *Names, h *harness) (*Deletion, error) {
		sel, err := n.Select(ctx, "ses-1", h.server.create("ses-1"))
		return sel.Deleted, err
	}},
	{"SelectExisting", func(ctx context.Context, n *Names, h *harness) (*Deletion, error) {
		sel, err := n.SelectExisting(ctx, "ses-1", h.server.create("ses-1"))
		return sel.Deleted, err
	}},
	{"Resolve", func(ctx context.Context, n *Names, _ *harness) (*Deletion, error) {
		sel, err := n.Resolve(ctx, "ses-1")
		return sel.Deleted, err
	}},
	{"Ensure", func(ctx context.Context, n *Names, h *harness) (*Deletion, error) {
		sel, _, err := n.Ensure(ctx, "ses-1", CreateRequest{Create: h.server.create("ses-1"), First: first(1)})
		return sel.Deleted, err
	}},
	{"Cleanup", func(ctx context.Context, n *Names, _ *harness) (*Deletion, error) {
		_, deleted, err := n.Cleanup(ctx, "ses-1")
		return deleted, err
	}},
	{"Delete", func(ctx context.Context, n *Names, _ *harness) (*Deletion, error) {
		deleted, err := n.Delete(ctx, "ses-1", nil)
		if !deleted.Deleted {
			return nil, err
		}
		return &deleted, err
	}},
}

// openDelete leaves ses-1's current behind an open delete whose floor, 17, is recorded, as a
// delete whose own server delete failed leaves it, with the consumer still held, and answers the
// current.
func openDelete(t *testing.T, h *harness) string {
	t.Helper()
	sel, _, err := h.names("p1").Ensure(context.Background(), "ses-1", CreateRequest{Create: h.server.create("ses-1"), First: first(1)})
	if err != nil {
		t.Fatal(err)
	}
	h.server.setFloor(sel.Record.Current, 17)
	unanswered := errors.New("the delete went unanswered")
	earlier := h.names("p0")
	earlier.cfg.Server = deleteFails{h.server, unanswered}
	if _, err := earlier.Delete(context.Background(), "ses-1", nil); !errors.Is(err, unanswered) {
		t.Fatalf("the earlier Delete = %v, want its delete's failure", err)
	}
	if rec := h.store.record(t, "ses-1"); rec.Op == nil || rec.Op.Kind != OpDelete || !rec.Op.FloorRecorded || !h.server.holds(sel.Record.Current) {
		t.Fatalf("record %+v, held %t; want the delete open with its floor recorded and the consumer held", rec, h.server.holds(sel.Record.Current))
	}
	return sel.Record.Current
}

// requireFinished fails the row unless deleted is the delete of current that a Step 0 finished
// over openDelete's record: floor 17, deleted, with the info read before it.
func requireFinished(t *testing.T, what string, deleted *Deletion, err error, current string) {
	t.Helper()
	if deleted == nil || !deleted.Deleted || deleted.Floor != 17 || deleted.Info == nil || deleted.Info.Name != current {
		t.Fatalf("%s = %+v, %v; want the delete of %s its Step 0 finished: floor 17, deleted, and its info", what, deleted, err, current)
	}
}

// Every call that settles a key's record finishes an open delete it meets and answers that delete
// as Delete answers its own: the floor the delete recorded, the server's delete and the info read
// before it. A call that dropped it would leave no trace of the delete the server took, since the
// record names the consumer no longer; a second call finishes nothing and answers none.
func TestEveryCallThatSettlesARecordAnswersTheDeleteItsStepZeroFinished(t *testing.T) {
	for _, c := range finishingCalls {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness()
				current := openDelete(t, h)
				names := h.names("p2")
				deleted, err := c.call(context.Background(), names, h)
				if err != nil {
					t.Fatalf("%s = %v", c.name, err)
				}
				requireFinished(t, c.name, deleted, err, current)
				if h.server.holds(current) {
					t.Fatalf("after %s the server still holds %s", c.name, current)
				}
				if again, err := c.call(context.Background(), names, h); err != nil || again != nil {
					t.Fatalf("%s again = %+v, %v; want no delete answered a second time", c.name, again, err)
				}
			})
		})
	}
}

// A call whose Step 0 finished a delete answers it beside any error it meets after that delete:
// every write that would clear the record refused past the conflict bound, and the record's read
// failing after a refused clear. So does an Ensure whose create's reservation a conflict sends
// back to read the record again, which finds no delete left to finish, an Ensure whose create the
// server refuses, a Cleanup whose write of the names it dropped fails, and a Delete whose round
// after a refused clear finds a current another process created and fails to delete it.
func TestADeleteStepZeroFinishedIsAnsweredBesideTheCallsLaterError(t *testing.T) {
	unreadable := errors.New("the record's read failed after the server deleted the current")
	clearing := func(next Record) bool { return next.Current == "" && next.Op == nil }
	for _, c := range finishingCalls {
		for _, row := range []struct {
			name  string
			fault func(h *harness)
			want  error
		}{
			{"every clear refused", func(h *harness) {
				h.store.beforeWrite = func(_ string, next Record) error {
					if clearing(next) {
						return ErrConflict
					}
					return nil
				}
			}, ErrConflict},
			{"the read after a refused clear fails", func(h *harness) {
				h.store.beforeWrite = func(_ string, next Record) error {
					if !clearing(next) {
						return nil
					}
					h.store.mu.Lock()
					h.store.missing = unreadable
					h.store.mu.Unlock()
					return ErrConflict
				}
			}, unreadable},
		} {
			t.Run(c.name+": "+row.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					h := newHarness()
					current := openDelete(t, h)
					row.fault(h)
					deleted, err := c.call(context.Background(), h.names("p2"), h)
					if !errors.Is(err, row.want) {
						t.Fatalf("%s = %+v, %v; want %v", c.name, deleted, err, row.want)
					}
					requireFinished(t, c.name, deleted, err, current)
				})
			})
		}
	}
	t.Run("Ensure whose create's reservation a conflict sends back", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness()
			current := openDelete(t, h)
			refused := 0
			h.store.beforeWrite = func(_ string, next Record) error {
				if next.Op != nil && next.Op.Kind == OpCreate && refused == 0 {
					refused++
					return ErrConflict
				}
				return nil
			}
			sel, created, err := h.names("p2").Ensure(context.Background(), "ses-1", CreateRequest{Create: h.server.create("ses-1"), First: first(1)})
			if err != nil || !created || refused != 1 {
				t.Fatalf("Ensure = %+v, created %t, %v with %d reservations refused; want a current created after the one refused", sel.Record, created, err, refused)
			}
			requireFinished(t, "Ensure", sel.Deleted, err, current)
		})
	})
	t.Run("Ensure whose create the server refuses", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness()
			current := openDelete(t, h)
			h.server.createFault = func(string) (bool, error) {
				return false, &jetstream.APIError{Code: 500, Description: "the create was refused"}
			}
			sel, created, err := h.names("p2").Ensure(context.Background(), "ses-1", CreateRequest{Create: h.server.create("ses-1"), First: first(1)})
			var refused *jetstream.APIError
			if !errors.As(err, &refused) || created {
				t.Fatalf("Ensure = %+v, created %t, %v; want the server's refusal of the create", sel.Record, created, err)
			}
			requireFinished(t, "Ensure", sel.Deleted, err, current)
		})
	})
	t.Run("Cleanup whose write of the names it dropped fails", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness()
			current := openDelete(t, h)
			rec := h.store.record(t, "ses-1")
			rec.Retired = append(rec.Retired, "session~R")
			h.store.put("ses-1", rec)
			failed := errors.New("the write of the dropped names failed")
			h.store.beforeWrite = func(_ string, next Record) error {
				if next.Op == nil && len(next.Retired) == 0 {
					return failed
				}
				return nil
			}
			_, deleted, err := h.names("p2").Cleanup(context.Background(), "ses-1")
			if !errors.Is(err, failed) {
				t.Fatalf("Cleanup = %+v, %v; want %v", deleted, err, failed)
			}
			requireFinished(t, "Cleanup", deleted, err, current)
		})
	})
	t.Run("Delete whose next round fails to delete a current another process created", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness()
			current := openDelete(t, h)
			const created = "session~C"
			if _, err := h.server.create("ses-1")(context.Background(), created, Start{Seq: 18}); err != nil {
				t.Fatal(err)
			}
			refused := errors.New("the delete of the new current was refused")
			h.server.deleteFault = func(name string) error {
				if name == created {
					return refused
				}
				return nil
			}
			cleared := false
			h.store.beforeWrite = func(_ string, next Record) error {
				if !clearing(next) || cleared {
					return nil
				}
				cleared = true
				h.store.put("ses-1", Record{Current: created, Start: 18})
				return ErrConflict
			}
			deleted, err := h.names("p2").Delete(context.Background(), "ses-1", nil)
			if !errors.Is(err, refused) || !h.server.holds(created) {
				t.Fatalf("Delete = %+v, %v, %s held %t; want the refusal of the delete of %s", deleted, err, created, h.server.holds(created), created)
			}
			requireFinished(t, "Delete", &deleted, err, current)
		})
	})
	t.Run("Delete whose next round finds a current another process created already gone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness()
			current := openDelete(t, h)
			const created = "session~C"
			cleared := false
			h.store.beforeWrite = func(_ string, next Record) error {
				if !clearing(next) || cleared {
					return nil
				}
				cleared = true
				h.store.put("ses-1", Record{Current: created, Start: 18})
				return ErrConflict
			}
			deleted, err := h.names("p2").Delete(context.Background(), "ses-1", nil)
			if err != nil || h.server.holds(created) {
				t.Fatalf("Delete = %+v, %v, %s held %t; want no error and %s gone", deleted, err, created, h.server.holds(created), created)
			}
			requireFinished(t, "Delete", &deleted, err, current)
		})
	})
	t.Run("Delete whose next round finds a current another process created already gone and cannot clear it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness()
			current := openDelete(t, h)
			const created = "session~C"
			unwritten := errors.New("the write that clears the gone current failed")
			clears := 0
			h.store.beforeWrite = func(_ string, next Record) error {
				if !clearing(next) {
					return nil
				}
				if clears++; clears == 1 {
					h.store.put("ses-1", Record{Current: created, Start: 18})
					return ErrConflict
				}
				return unwritten
			}
			deleted, err := h.names("p2").Delete(context.Background(), "ses-1", nil)
			if !errors.Is(err, unwritten) || h.server.holds(created) {
				t.Fatalf("Delete = %+v, %v, %s held %t; want %v and %s gone", deleted, err, created, h.server.holds(created), unwritten, created)
			}
			requireFinished(t, "Delete", &deleted, err, current)
		})
	})
}

// No call answers a delete the server did not take: a current the server no longer held when Step
// 0 came to delete it, which Step 0 clears, and a delete the server refused, which leaves the
// operation open for the next call. A Cleanup of a record that retires a name and holds no open
// delete answers none either.
func TestNoCallAnswersADeleteTheServerDidNotTake(t *testing.T) {
	refused := errors.New("the delete was refused")
	for _, c := range finishingCalls {
		t.Run(c.name+": the current already gone", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness()
				current := openDelete(t, h)
				if held, err := h.server.Delete(context.Background(), current); err != nil || !held {
					t.Fatalf("the outside delete of %s = %t, %v; want it deleted", current, held, err)
				}
				deleted, err := c.call(context.Background(), h.names("p2"), h)
				if err != nil || deleted != nil {
					t.Fatalf("%s = %+v, %v; want no delete answered", c.name, deleted, err)
				}
				if rec := h.store.record(t, "ses-1"); rec.Op != nil && rec.Op.Kind == OpDelete {
					t.Fatalf("record %+v; want the delete closed", rec)
				}
			})
		})
		t.Run(c.name+": the server refuses the delete", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newHarness()
				current := openDelete(t, h)
				names := h.names("p2")
				names.cfg.Server = deleteFails{h.server, refused}
				deleted, err := c.call(context.Background(), names, h)
				if !errors.Is(err, refused) || deleted != nil {
					t.Fatalf("%s = %+v, %v; want the refusal and no delete answered", c.name, deleted, err)
				}
				if rec := h.store.record(t, "ses-1"); rec.Op == nil || rec.Op.Kind != OpDelete || !h.server.holds(current) {
					t.Fatalf("record %+v, held %t; want the delete still open over %s", rec, h.server.holds(current), current)
				}
			})
		})
	}
	t.Run("Cleanup of a retired name alone", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := newHarness()
			names := h.names("p1")
			sel, _, err := names.Ensure(context.Background(), "ses-1", CreateRequest{Create: h.server.create("ses-1"), First: first(1)})
			if err != nil {
				t.Fatal(err)
			}
			const retired = "session~R"
			if _, err := h.server.create("ses-1")(context.Background(), retired, Start{Seq: 1}); err != nil {
				t.Fatal(err)
			}
			rec := h.store.record(t, "ses-1")
			rec.Retired = append(rec.Retired, retired)
			h.store.put("ses-1", rec)
			count, deleted, err := names.Cleanup(context.Background(), "ses-1")
			if err != nil || count != 1 || deleted != nil || h.server.holds(retired) || !h.server.holds(sel.Record.Current) {
				t.Fatalf("Cleanup = %d, %+v, %v; want %s deleted, %s kept and no delete of the current answered", count, deleted, err, retired, sel.Record.Current)
			}
		})
	})
}
