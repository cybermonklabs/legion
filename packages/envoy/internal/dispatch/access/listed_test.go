package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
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

func listedOf(t *testing.T, database *store.Store, email string) bool {
	t.Helper()
	listed, err := Listed(context.Background(), database.Pool, email)
	if err != nil {
		t.Fatalf("Listed(%q): %v", email, err)
	}
	return listed
}

func TestListedNamesAPersonOnAnAccessList(t *testing.T) {
	if !listedOf(t, seedListed(t), "outsider@other.example") {
		t.Fatal("Listed(outsider@other.example) = false, want true: PRIV's access list names it")
	}
}

func TestListedNamesAnOwner(t *testing.T) {
	if !listedOf(t, seedListed(t), "owner@other.example") {
		t.Fatal("Listed(owner@other.example) = false, want true: it owns OWNED")
	}
}

func TestListedIsFalseForAMemberOfAListedGroup(t *testing.T) {
	if listedOf(t, seedListed(t), "member@other.example") {
		t.Fatal("Listed(member@other.example) = true, want false: only the group crew on GROUPED's list holds it")
	}
}

func TestListedIsFalseForAnEmailNoListNames(t *testing.T) {
	if listedOf(t, seedListed(t), "stranger@other.example") {
		t.Fatal("Listed(stranger@other.example) = true, want false: no list names it")
	}
}

func TestListedIsFalseForAGroupNamedLikeTheEmail(t *testing.T) {
	if listedOf(t, seedListed(t), "lookalike@other.example") {
		t.Fatal("Listed(lookalike@other.example) = true, want false: only a group of that name is listed")
	}
}

func TestListedComparesTheEmailInLowerCase(t *testing.T) {
	if !listedOf(t, seedListed(t), " Outsider@Other.example ") {
		t.Fatal("Listed(\" Outsider@Other.example \") = false, want true: PRIV names outsider@other.example")
	}
}

func TestPasskeyInvitationFollowsTheLastListing(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"unlist_group", "remove_person", "delete_group"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			database := seedListed(t)
			const member, direct = "member@other.example", "outsider@other.example"
			if listedOf(t, database, member) {
				t.Fatal("the group-only control unexpectedly has a direct listing")
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into people (email, member_kind) values ('olga@example.com', 'full');
				insert into access_group_members (group_name, person) values ('crew', 'outsider@other.example');
				insert into passkey_links (token_sha256, email, made_by, expires_at)
				select decode(repeat(id, 32), 'hex'), email, 'olga@example.com', now() + interval '1 hour'
				from (values ('00', 'member@other.example'), ('01', 'outsider@other.example')) as sample(id, email);
			`); err != nil {
				t.Fatal(err)
			}
			check := func(email string, want bool) {
				t.Helper()
				invited, err := PasskeyInvited(ctx, database.Pool, email)
				if err != nil || invited != want {
					t.Fatalf("invitation for %s = %t, %v, want %t", email, invited, err, want)
				}
				var withdrawn bool
				if err := database.Pool.QueryRow(ctx, `select withdrawn from passkey_links where email = $1`, email).Scan(&withdrawn); err != nil || withdrawn == want {
					t.Fatalf("withdrawn for %s = %t, %v, want %t", email, withdrawn, err, !want)
				}
			}
			check(member, true)
			check(direct, true)
			if invited, err := PasskeyInvited(ctx, database.Pool, "lookalike@other.example"); err != nil || invited {
				t.Fatalf("a group name alone invited its namesake: %t, %v", invited, err)
			}
			broker := events.NewBroker()
			by := model.Actor{Kind: "user", ID: "olga@example.com"}
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				switch operation {
				case "unlist_group":
					if _, err := LockForAccessWrite(ctx, tx, "GROUPED", "crew", "", false); err != nil {
						return err
					}
					_, _, err := RemovePrincipal(ctx, tx, broker, "GROUPED", PrincipalGroup, "crew", by)
					return err
				case "remove_person":
					_, _, err := PutGroup(ctx, tx, broker, "crew", by.ID, nil, by)
					return err
				default:
					_, err := DeleteGroup(ctx, tx, broker, "crew", by)
					return err
				}
			}); err != nil {
				t.Fatal(err)
			}
			check(member, false)
			check(direct, true)
		})
	}
}
