package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedListed(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values
			('PRIV', 'Private', 'olga@example.com'),
			('OWNED', 'Owned', 'owner@other.example'),
			('GROUPED', 'Grouped', 'olga@example.com');
		insert into access_groups (name, owner) values ('crew', 'olga@example.com');
		insert into access_group_members (group_name, person) values ('crew', 'member@other.example');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'outsider@other.example', '{"kind":"user","id":"olga@example.com"}'),
			('GROUPED', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}'),
			('GROUPED', 'group', 'lookalike@other.example', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("seed access lists: %v", err)
	}
	return database
}

func invitedOf(t *testing.T, database *store.Store, email string) bool {
	t.Helper()
	invited, err := Invited(context.Background(), database.Pool, email)
	if err != nil {
		t.Fatalf("Invited(%q): %v", email, err)
	}
	return invited
}

func TestInvitedNamesAPersonOnAnAccessList(t *testing.T) {
	if !invitedOf(t, seedListed(t), "outsider@other.example") {
		t.Fatal("Invited(outsider@other.example) = false, want true: PRIV's access list names it")
	}
}

// Owning a project is no invitation of its own: only a listing or a registration invites.
func TestInvitedIsFalseForAnOwnerNoListNames(t *testing.T) {
	if invitedOf(t, seedListed(t), "owner@other.example") {
		t.Fatal("Invited(owner@other.example) = true, want false: it owns OWNED, and no list names it")
	}
}

func TestInvitedNamesAMemberOfAListedGroup(t *testing.T) {
	if !invitedOf(t, seedListed(t), "member@other.example") {
		t.Fatal("Invited(member@other.example) = false, want true: the group crew on GROUPED's list holds it")
	}
}

func TestInvitedIsFalseForAnEmailNoListNames(t *testing.T) {
	if invitedOf(t, seedListed(t), "stranger@other.example") {
		t.Fatal("Invited(stranger@other.example) = true, want false: no list names it")
	}
}

func TestInvitedIsFalseForAGroupNamedLikeTheEmail(t *testing.T) {
	if invitedOf(t, seedListed(t), "lookalike@other.example") {
		t.Fatal("Invited(lookalike@other.example) = true, want false: only a group of that name is listed")
	}
}

func TestInvitedComparesTheEmailInLowerCase(t *testing.T) {
	if !invitedOf(t, seedListed(t), " Outsider@Other.example ") {
		t.Fatal("Invited(\" Outsider@Other.example \") = false, want true: PRIV names outsider@other.example")
	}
}

// An admin's registration invites an email no list names, from before its person's first sign-in,
// and stops inviting it once an admin removes it.
func TestInvitedNamesARegisteredEmailUntilItsRegistrationGoes(t *testing.T) {
	database := seedListed(t)
	const registered = "registered@other.example"
	if invitedOf(t, database, registered) {
		t.Fatal("Invited(registered@other.example) before any registration = true, want false")
	}
	if err := inTx(t, database, func(tx pgx.Tx) error {
		_, err := SetMemberKind(context.Background(), tx, registered, model.MemberRestricted)
		return err
	}); err != nil {
		t.Fatalf("register %s: %v", registered, err)
	}
	if !invitedOf(t, database, registered) {
		t.Fatal("Invited(registered@other.example) once an admin registered it = false, want true")
	}
	if err := inTx(t, database, func(tx pgx.Tx) error {
		_, err := RemoveRegistration(context.Background(), tx, registered, true, "admin@example.com")
		return err
	}); err != nil {
		t.Fatalf("remove the registration of %s: %v", registered, err)
	}
	if invitedOf(t, database, registered) {
		t.Fatal("Invited(registered@other.example) once an admin removed the registration = true, want false")
	}
}
