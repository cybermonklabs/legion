package access

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestInvitedNamesAListingAListedGroupOrARegistration: Invited is true while a project's access
// list names the email as a person, or names a group that holds the email, or an admin's
// registration of the email stands, and only then. Owning a project, a group no list names, a
// signed-in row, a registration since removed and a group principal spelled like the email invite
// nobody. Each email is read as stored and as typed with spaces and capitals, since the read
// compares it in its stored form (model.CanonicalLogin).
func TestInvitedNamesAListingAListedGroupOrARegistration(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values
			('olga@example.com', 'full'), ('signed@outside.example', 'full'), ('removed@outside.example', 'full');
		insert into people (email, member_kind, signed_in_at, registered_at) values
			('registered@outside.example', 'restricted', null, now()),
			('both@outside.example', 'restricted', null, now());
		insert into projects (key, name, default_assignee, visibility) values
			('PRIV', 'Private', 'olga@example.com', 'private'),
			('OWNED', 'Owned', 'owner@outside.example', 'public');
		insert into access_groups (name, owner) values ('crew', 'olga@example.com'), ('unlisted', 'olga@example.com');
		insert into access_group_members (group_name, person) values
			('crew', 'grouped@outside.example'), ('unlisted', 'loner@outside.example');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('PRIV', 'person', 'listed@outside.example', '{"kind":"user","id":"olga@example.com"}'),
			('PRIV', 'person', 'both@outside.example', '{"kind":"user","id":"olga@example.com"}'),
			('PRIV', 'group', 'crew', '{"kind":"user","id":"olga@example.com"}'),
			('PRIV', 'group', 'lookalike@outside.example', '{"kind":"user","id":"olga@example.com"}');
	`); err != nil {
		t.Fatalf("seed the access lists, groups and registrations: %v", err)
	}
	// An admin registers removed@outside.example, a signed-in full member, and then removes the
	// registration: the row stays, with no registration.
	if err := inTx(t, database, func(tx pgx.Tx) error {
		if _, _, err := SetMemberKind(ctx, tx, noBucket(), "removed@outside.example", model.MemberFull); err != nil {
			return err
		}
		return RemoveRegistration(ctx, tx, noBucket(), "removed@outside.example", model.MemberFull)
	}); err != nil {
		t.Fatalf("register removed@outside.example and remove the registration: %v", err)
	}

	for _, row := range []struct {
		name, email string
		want        bool
	}{
		{"listed_directly", "listed@outside.example", true},
		{"through_a_listed_group", "grouped@outside.example", true},
		{"registered", "registered@outside.example", true},
		{"listed_and_registered", "both@outside.example", true},
		{"member_of_a_group_no_list_names", "loner@outside.example", false},
		{"owner_of_a_project_only", "owner@outside.example", false},
		{"signed_in_with_no_invitation", "signed@outside.example", false},
		{"registration_removed", "removed@outside.example", false},
		{"no_row", "stranger@outside.example", false},
		{"a_group_principal_spelled_like_the_email", "lookalike@outside.example", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, typed := range []string{row.email, " " + strings.ToUpper(row.email) + " "} {
				invited, err := Invited(ctx, database.Pool, typed)
				if err != nil {
					t.Fatalf("Invited(%q): %v", typed, err)
				}
				if invited != row.want {
					t.Errorf("Invited(%q) = %t, want %t", typed, invited, row.want)
				}
			}
		})
	}
}
