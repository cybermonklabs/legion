package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The held-wake read sees only this project's held controller todo, keeps its original event
// time and payload, and leaves publishable todos alone. The normal pending read counts the held
// row, but the outbox cannot claim it before payment.
func TestTheHeldTodoWakeReadKeepsItsProjectKindAndOriginalEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	created := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	insert := func(issue string, notice ControllerNotice, next time.Time) OutboxRow {
		t.Helper()
		row, err := NewOutboxRow(issue, notice, next)
		must(t, err)
		row.CreatedAt = created
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.Enqueue(ctx, tx, row))
			must(t, tx.QueryRow(ctx, "select id from outbox where issue = $1", issue).Scan(&row.ID))
		})
		return row
	}
	read := func(project string) OutboxRow {
		t.Helper()
		var row OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			row, err = HeldTodoWake(ctx, tx, project)
			must(t, err)
		})
		return row
	}
	if row := read("LEGION"); row.ID != 0 {
		t.Fatalf("empty outbox answered %+v; want no held row", row)
	}
	held := insert("LEGION-FIRST", ControllerNotice{Kind: TodoNotice}, TodoHeldAt)
	insert("OTHER-1", ControllerNotice{Kind: TodoNotice}, TodoHeldAt)
	insert("LEGION-TICK", ControllerNotice{Kind: TickNotice}, TodoHeldAt)
	insert("OTHER-2", ControllerNotice{Kind: TodoNotice}, created)
	row := read("LEGION")
	if row.ID != held.ID || row.Issue != held.Issue || !row.CreatedAt.Equal(created) || !row.NextAt.Equal(TodoHeldAt) {
		t.Fatalf("held wake = %+v; want original %+v", row, held)
	}
	payload, err := DecodeOutboxPayload(row)
	must(t, err)
	if !reflect.DeepEqual(payload, ControllerNotice{Kind: TodoNotice}) {
		t.Fatalf("held payload = %#v, want a normal controller todo notice", payload)
	}
	inTx(t, st, func(tx pgx.Tx) {
		pending, err := records.ControllerNoticePending(ctx, tx, "LEGION", TodoNotice, "", "", "")
		must(t, err)
		if !pending {
			t.Fatal("the held todo did not coalesce through the normal project-wide pending read")
		}
		_, claimed, err := records.ClaimRow(ctx, tx, held.ID, created.Add(time.Hour), time.Minute)
		must(t, err)
		if claimed {
			t.Fatal("the outbox claimed a held todo wake before an admission pass judged it")
		}
	})
	insert("LEGION-PUBLISHABLE", ControllerNotice{Kind: TodoNotice}, created.Add(30*time.Second))
	if row := read("LEGION"); row.ID != held.ID {
		t.Fatalf("held wake beside a publishable todo = %+v; want held row %d", row, held.ID)
	}
	inTx(t, st, func(tx pgx.Tx) {
		moved, err := records.ExpediteOutbox(ctx, tx, held, created.Add(30*time.Second))
		must(t, err)
		if !moved {
			t.Fatal("the judged held row was not released at its original due time")
		}
	})
	if row := read("LEGION"); row.ID != 0 {
		t.Fatalf("released row still reads held: %+v", row)
	}
}

func TestControllerNoticePendingScopesEveryFilter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const token = claim.Token("legion-legion-1-implementer")
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('controller_notice', 'LEGION-1', jsonb_build_object('kind', $1::text, 'role', $2::text, 'claim', $3::text), 0, now(), '')`,
			string(TodoNotice), string(claim.RoleImplementer), string(token))
		must(t, err)
	})
	for _, tc := range []struct {
		name, project, issue string
		kind                 NoticeKind
		role                 claim.Role
		token                claim.Token
		want                 bool
	}{
		{"all filters", "LEGION", "LEGION-1", TodoNotice, claim.RoleImplementer, token, true},
		{"project wide", "LEGION", "", TodoNotice, "", "", true},
		{"other project", "OTHER", "LEGION-1", TodoNotice, claim.RoleImplementer, token, false},
		{"other kind", "LEGION", "LEGION-1", TickNotice, claim.RoleImplementer, token, false},
		{"other issue", "LEGION", "LEGION-2", TodoNotice, claim.RoleImplementer, token, false},
		{"other role", "LEGION", "LEGION-1", TodoNotice, claim.RoleArchitect, token, false},
		{"other claim", "LEGION", "LEGION-1", TodoNotice, claim.RoleImplementer, "other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				got, err := records.ControllerNoticePending(ctx, tx, tc.project, tc.kind, tc.issue, tc.role, tc.token)
				must(t, err)
				if got != tc.want {
					t.Errorf("pending = %t, want %t", got, tc.want)
				}
			})
		})
	}
}
