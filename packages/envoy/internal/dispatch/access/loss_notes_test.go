//go:build testhooks

package access

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type lossNote struct {
	Person, Project string
	Limited         bool
}

func lossNotes(t *testing.T, q store.Queryer) []lossNote {
	t.Helper()
	rows, err := q.Query(context.Background(), `select person, project, limited from access_losses order by person, project`)
	if err != nil {
		t.Fatalf("read the notes: %v", err)
	}
	notes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[lossNote])
	if err != nil {
		t.Fatalf("read the notes: %v", err)
	}
	return notes
}

// TestEachWayToLoseAProjectWritesItsNote reads the notes of each write in that write's own
// transaction and then rolls it back, which has to take the notes with it.
func TestEachWayToLoseAProjectWritesItsNote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedAccess(t)
	storetest.TurnRowSecurityOn(t, database)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}
	setOwner := func(key, person string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error { _, _, err := SetOwner(ctx, tx, broker, key, person, by); return err }
	}
	remove := func(key, kind, principal string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, _, err := RemovePrincipal(ctx, tx, broker, key, kind, principal, by)
			return err
		}
	}
	setKind := func(person string, kind model.MemberKind) func(pgx.Tx) error {
		return func(tx pgx.Tx) error { _, err := SetMemberKind(ctx, tx, person, kind); return err }
	}
	setVisibility := func(key, visibility string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error { _, _, err := SetVisibility(ctx, tx, broker, key, visibility, by); return err }
	}
	settle := func(person string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			listed, err := PrepareInvitedMember(ctx, tx, person, nil)
			if err == nil && !listed {
				err = errors.New("PrepareInvitedMember answered that no project lists " + person)
			}
			return err
		}
	}
	const list = `insert into project_access (project_key, principal_kind, principal, added_by) values `
	for _, row := range []struct {
		name  string
		seed  string
		write func(tx pgx.Tx) error
		want  []lossNote
	}{
		{"a person is taken off a private project", "", remove("PRIV", PrincipalPerson, carol), []lossNote{{Person: carol, Project: "PRIV"}}},
		{"a person who never signed in is taken off a private project", list + `('PRIV', 'person', 'newbie@example.com', '{}')`,
			remove("PRIV", PrincipalPerson, newbie), []lossNote{{Person: newbie, Project: "PRIV"}}},
		{"a limited member is taken off a public project", list + `('PUB', 'person', 'bob@other.example', '{}')`,
			remove("PUB", PrincipalPerson, bob), []lossNote{{Person: bob, Project: "PUB"}}},
		{"a full member is taken off a public project", list + `('PUB', 'person', 'carol@example.com', '{}')`,
			remove("PUB", PrincipalPerson, carol), nil},
		{"a person who never signed in is taken off a public project", list + `('PUB', 'person', 'newbie@example.com', '{}')`,
			remove("PUB", PrincipalPerson, newbie), nil},
		{"a person is taken off a project that lists their group", list + `('OTHER', 'person', 'dave@example.com', '{}')`,
			remove("OTHER", PrincipalPerson, dave), nil},
		{"a person whom the list does not name is taken off", "", remove("PRIV", PrincipalPerson, alice), nil},
		{"a group is taken off", "", remove("OTHER", PrincipalGroup, "crew"),
			[]lossNote{{Person: bob, Project: "OTHER"}, {Person: dave, Project: "OTHER"}}},
		{"a group is taken off a project that lists one of its people", list + `('OTHER', 'person', 'dave@example.com', '{}')`,
			remove("OTHER", PrincipalGroup, "crew"), []lossNote{{Person: bob, Project: "OTHER"}}},
		{"a person is taken out of a group", list + `('OTHER', 'person', 'dave@example.com', '{}')`, func(tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "crew", olga, nil, by)
			return err
		}, []lossNote{{Person: bob, Project: "OTHER"}}},
		{"a group is deleted", list + `('OTHER', 'person', 'dave@example.com', '{}')`, func(tx pgx.Tx) error {
			_, err := DeleteGroup(ctx, tx, broker, "crew", by)
			return err
		}, []lossNote{{Person: bob, Project: "OTHER"}}},
		{"a private project gets another owner", "", setOwner("PRIV", carol), []lossNote{{Person: olga, Project: "PRIV"}}},
		{"a public project gets another owner", "", setOwner("PUB", carol), nil},
		{"a project keeps its owner", "", setOwner("PRIV", olga), nil},
		{"a member becomes limited", "", setKind(carol, model.MemberRestricted), []lossNote{{Person: carol, Limited: true}}},
		{"a member who keeps each project becomes limited", `update projects set visibility = 'private'`,
			setKind(carol, model.MemberRestricted), []lossNote{{Person: carol, Limited: true}}},
		{"a member who sees no project becomes limited", `update projects set visibility = 'private'`,
			setKind(alice, model.MemberRestricted), []lossNote{{Person: alice, Limited: true}}},
		{"a member is limited already", "", setKind(bob, model.MemberRestricted), nil},
		{"a member becomes full", "", setKind(bob, model.MemberFull), nil},
		{"a person who never signed in settles their first passkey sign-in", list + `('PRIV', 'person', 'newbie@example.com', '{}')`,
			settle(newbie), []lossNote{{Person: newbie, Limited: true}}},
		{"a full member's invited sign-in is refused and writes no note", "", func(tx pgx.Tx) error {
			switch err := settle(carol)(tx); {
			case errors.Is(err, ErrFullMemberStays):
				return nil
			case err == nil:
				return errors.New("PrepareInvitedMember settled full member carol's invited sign-in, want ErrFullMemberStays")
			default:
				return err
			}
		}, nil},
		{"a limited member settles a passkey sign-in", "", settle(bob), nil},
		{"a project turns private", "", setVisibility("PUB", model.ProjectPrivate), []lossNote{{Project: "PUB"}}},
		{"a public project is restored as private", "", func(tx pgx.Tx) error {
			_, err := RestorePrivate(ctx, tx, broker, LostPrivacy{Project: "PUB", Revision: 1, State: switchCommitted}, nil)
			return err
		}, []lossNote{{Project: "PUB"}}},
		{"a lost project is restored as private", "", func(tx pgx.Tx) error {
			_, err := RestorePrivate(ctx, tx, broker, LostPrivacy{Project: "LOST", Revision: 1, State: switchCommitted}, []string{olga})
			return err
		}, []lossNote{{Project: "LOST"}}},
		{"a project is private already", "", setVisibility("PRIV", model.ProjectPrivate), nil},
		{"a project turns public", "", setVisibility("PRIV", model.ProjectPublic), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, row.seed); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if err := row.write(tx); err != nil {
				t.Fatalf("write: %v", err)
			}
			if got := lossNotes(t, tx); !slices.Equal(got, row.want) {
				t.Errorf("the write's notes = %+v, want %+v", got, row.want)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll back: %v", err)
			}
			if got := lossNotes(t, database.Pool); len(got) > 0 {
				t.Errorf("the notes after the write was rolled back = %+v, want none", got)
			}
		})
	}
}
