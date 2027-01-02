package sessionlog

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestChildEndDeliveryReserved(t *testing.T) {
	l := migratedActorLog(t)
	l.operators = []string{"operator@example.com"}
	l.maxActiveDescendants = 1
	ctx := testwait.Context(t)
	root := createAs(t, l, testOwner, SessionSpec{})
	child := createAs(t, l, testOwner, SessionSpec{Parent: &root})
	outsider := createAs(t, l, testOwner, SessionSpec{})
	other := createAs(t, l, testOwner, SessionSpec{Parent: &outsider})
	id := event.ChildEndDeliveryID(child)
	completion := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{DeliveryID: id, Source: event.SourceChildEnd, Wake: true, ChildEnd: &event.ChildEndRef{Child: child}, Items: []event.Item{event.Text(event.RoleUser, "legitimate child end")}})
	relayed := event.SessionActor(child)
	relayed.Via = "dispatch"
	for _, tc := range []struct {
		name  string
		actor event.Actor
		in    event.Event
	}{
		{"owner", testOwner, input(t, id, true, "poison")},
		{"operator", event.Person("operator@example.com"), input(t, id, false, "poison")},
		{"other child", event.SessionActor(other), completion},
		{"forged relay", relayed, completion},
		{"child while live", event.SessionActor(child), completion},
	} {
		if seq, dup, err := l.AppendInput(ctx, root, tc.actor, tc.in, AppendOpts{}); seq != 0 || dup || !(errors.Is(err, ErrForbidden) || errors.Is(err, ErrWriter)) {
			t.Errorf("%s preclaimed child end: (%d,%t,%v)", tc.name, seq, dup, err)
		}
	}
	epoch := acquire(t, l, child, "old-driver")
	mustEnd(t, l, other)
	wrongParent := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{DeliveryID: event.ChildEndDeliveryID(other), Source: event.SourceChildEnd})
	if _, _, err := l.AppendInput(ctx, root, event.SessionActor(other), wrongParent, AppendOpts{}); !errors.Is(err, ErrWriter) {
		t.Fatalf("an ended child of a different parent: %v", err)
	}
	mustWrite(t, l, child, epoch, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
	seq, dup, err := l.AppendInput(ctx, root, event.SessionActor(child), completion, AppendOpts{})
	if err != nil || dup || seq != 1 {
		t.Fatalf("authentic child end: (%d,%t,%v)", seq, dup, err)
	}
	expireAuditLease(t, l, child)
	replacement := acquire(t, l, child, "replacement")
	if got, dup, err := l.AppendInput(ctx, root, event.SessionActor(child), completion, AppendOpts{}); got != seq || !dup || err != nil {
		t.Fatalf("replacement retry: (%d,%t,%v)", got, dup, err)
	}
	mustWrite(t, l, child, replacement, mustEvent(t, event.KindChildEndPublished, event.AuthorDriver, event.ChildEndPublished{Parent: root, DeliveryID: id}))
	if _, err := l.Create(ctx, testOwner, SessionSpec{Parent: &root}); err != nil {
		t.Fatalf("published child did not free capacity: %v", err)
	}
}

func TestChildEndDeliverySurvivesLegacyCollision(t *testing.T) {
	l := migratedActorLog(t)
	ctx := testwait.Context(t)
	parent := createAs(t, l, testOwner, SessionSpec{})
	child := createAs(t, l, testOwner, SessionSpec{Parent: &parent})
	id := event.ChildEndDeliveryID(child)
	// Seed pre-upgrade rows without passing through the new reservation.
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		h, err := lockHead(ctx, tx, parent, nil)
		if err != nil {
			return err
		}
		for _, claimed := range []string{id, id + ":1"} {
			row := input(t, claimed, false, "legacy claim")
			row.Actor = testOwner
			if _, err := h.insert(ctx, tx, row); err != nil {
				return err
			}
		}
		return h.save(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	mustEnd(t, l, child)
	in := mustEvent(t, event.KindInput, event.AuthorDriver, event.Input{Source: event.SourceChildEnd, DeliveryID: id, Wake: true})
	for _, wantDup := range []bool{false, true} {
		seq, dup, err := l.AppendInput(ctx, parent, event.SessionActor(child), in, AppendOpts{})
		if err != nil || seq != 3 || dup != wantDup {
			t.Fatalf("child end despite legacy claims: (%d,%t,%v), want (3,%t,nil)", seq, dup, err, wantDup)
		}
	}
	rows, err := l.Range(ctx, parent, 1, 4)
	if err != nil || len(rows) != 3 || rows[0].Actor != testOwner || rows[1].Actor != testOwner || rows[2].Actor != event.SessionActor(child) {
		t.Fatalf("legacy rows or child end changed: %+v (%v)", rows, err)
	}
}
