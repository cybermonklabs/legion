//go:build testhooks

package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/payloadcases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// TestEveryAccessWriteAppendsItsEvent: each write of a project's owner, visibility or access list
// appends one project.access_changed on that project, carrying the project, the change and the
// project's visibility as the write left it alone, with the server's own record of the event
// (project_access_changes) naming the person or group the change named - for an owner change, the
// person the project was taken from, and for a removal, only one the list held - and the owner and
// visibility as the write left them; each
// write of a group appends one access_group.changed, and a group's delete also takes it off every
// list that named it, with that list's own event.
func TestEveryAccessWriteAppendsItsEvent(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	broker := events.NewBroker()
	olgaActor := model.Actor{Kind: "user", ID: olga}

	type written struct {
		name   string
		write  func(tx pgx.Tx) ([]model.Event, error)
		checks func(t *testing.T, appended []model.Event)
	}
	projectChange := func(project, change, principal, visibility string, holds func(model.ProjectAccess) bool) func(*testing.T, []model.Event) {
		return func(t *testing.T, appended []model.Event) {
			t.Helper()
			if len(appended) != 1 {
				t.Fatalf("%d events appended, want one project.access_changed", len(appended))
			}
			event := appended[0]
			payload, ok := event.Payload.(model.ProjectAccessEventPayload)
			want := model.ProjectAccessEventPayload{Project: project, Change: change, Visibility: visibility}
			if event.Type != "project.access_changed" || event.ProjectKey == nil || *event.ProjectKey != project || !ok || withoutRankRevision(t, database, payload) != want {
				t.Fatalf("appended %s on %v payload %+v, want project.access_changed on %s carrying %+v and its rank revision alone", event.Type, event.ProjectKey, event.Payload, project, want)
			}
			access, err := ReadProject(ctx, database.Pool, project, viewerArg(t, *model.ServerViewer))
			if err != nil || !holds(access) || access.Visibility != visibility {
				t.Fatalf("%s's access after the write = %+v, %v", project, access, err)
			}
			var named, owner, visibility string
			if err := database.Pool.QueryRow(ctx, `select principal, owner, visibility from project_access_changes where event_id = $1`, event.ID).
				Scan(&named, &owner, &visibility); err != nil || named != principal || owner != access.Owner || visibility != access.Visibility {
				t.Fatalf("event %d's record = %q, %q, %q, %v, want %q and the owner and visibility the write left, %q, %q",
					event.ID, named, owner, visibility, err, principal, access.Owner, access.Visibility)
			}
		}
	}
	for _, step := range []written{
		{"the owner gives PUB to carol, and the event names olga, whom PUB was taken from", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := SetOwner(ctx, tx, broker, "PUB", carol, olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessOwnerChanged, olga, model.ProjectPublic, func(a model.ProjectAccess) bool { return a.Owner == carol })},
		{"PUB is made private", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := SetVisibility(ctx, tx, broker, "PUB", model.ProjectPrivate, olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessVisibilityChanged, "", model.ProjectPrivate, func(a model.ProjectAccess) bool { return a.Visibility == model.ProjectPrivate })},
		{"PUB is made private again, which takes it from nobody", func(tx pgx.Tx) ([]model.Event, error) {
			access, event, err := SetVisibility(ctx, tx, broker, "PUB", model.ProjectPrivate, olgaActor)
			if err == nil && (event.ID != 0 || access.Visibility != model.ProjectPrivate) {
				err = fmt.Errorf("the write answered %+v and appended event %d, want the project as it is and no event", access, event.ID)
			}
			return nil, err
		}, func(*testing.T, []model.Event) {}},
		{"alice is added to PUB", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := AddPrincipal(ctx, tx, broker, "PUB", PrincipalPerson, " Alice@Example.com ", olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessPersonAdded, alice, model.ProjectPrivate, func(a model.ProjectAccess) bool { return slices.Equal(a.People, []string{alice}) })},
		{"the group crew is added to PUB", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := AddPrincipal(ctx, tx, broker, "PUB", PrincipalGroup, "crew", olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessGroupAdded, "crew", model.ProjectPrivate, func(a model.ProjectAccess) bool { return slices.Equal(a.Groups, []string{"crew"}) })},
		{"alice is removed from PUB", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := RemovePrincipal(ctx, tx, broker, "PUB", PrincipalPerson, alice, olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessPersonRemoved, alice, model.ProjectPrivate, func(a model.ProjectAccess) bool { return len(a.People) == 0 && a.People != nil })},
		{"alice is removed from PUB again, whose list no longer names her, and the record names nobody", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := RemovePrincipal(ctx, tx, broker, "PUB", PrincipalPerson, alice, olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessPersonRemoved, "", model.ProjectPrivate, func(a model.ProjectAccess) bool { return len(a.People) == 0 })},
		{"the group reviewers is made", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := PutGroup(ctx, tx, broker, "reviewers", alice, []string{carol, dave, carol}, model.Actor{Kind: "user", ID: alice})
			return []model.Event{event}, err
		}, func(t *testing.T, appended []model.Event) {
			groupChange(t, appended, "reviewers", model.AccessGroupCreated)
			group, err := ReadGroup(ctx, database.Pool, "reviewers")
			if err != nil || group.Owner != alice || !slices.Equal(group.Members, []string{carol, dave}) {
				t.Fatalf("reviewers = %+v, %v, want owner alice and members carol, dave", group, err)
			}
		}},
		{"the group reviewers is written again", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := PutGroup(ctx, tx, broker, "reviewers", alice, []string{dave}, model.Actor{Kind: "user", ID: alice})
			return []model.Event{event}, err
		}, func(t *testing.T, appended []model.Event) {
			groupChange(t, appended, "reviewers", model.AccessGroupUpdated)
			group, err := ReadGroup(ctx, database.Pool, "reviewers")
			if err != nil || !slices.Equal(group.Members, []string{dave}) {
				t.Fatalf("reviewers = %+v, %v, want the one member dave", group, err)
			}
		}},
		{"the group crew, which PUB and OTHER list, is deleted", func(tx pgx.Tx) ([]model.Event, error) {
			return DeleteGroup(ctx, tx, broker, "crew", olgaActor)
		}, func(t *testing.T, appended []model.Event) {
			if len(appended) != 3 {
				t.Fatalf("%d events appended, want one per list that named crew and the group's own", len(appended))
			}
			for index, project := range []string{"OTHER", "PUB"} {
				projectChange(project, model.AccessGroupRemoved, "crew", model.ProjectPrivate, func(a model.ProjectAccess) bool { return len(a.Groups) == 0 })(t, appended[index:index+1])
			}
			groupChange(t, appended[2:], "crew", model.AccessGroupDeleted)
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			var appended []model.Event
			if err := inTx(t, database, func(tx pgx.Tx) error {
				var err error
				appended, err = step.write(tx)
				return err
			}); err != nil {
				t.Fatalf("write: %v", err)
			}
			step.checks(t, appended)
			for _, event := range appended {
				var stored string
				var raw []byte
				if err := database.Pool.QueryRow(ctx, `select type, payload from events where id = $1`, event.ID).Scan(&stored, &raw); err != nil || stored != event.Type {
					t.Fatalf("event %d stored as %q, %v, want %s committed with the write", event.ID, stored, err, event.Type)
				}
				if change, err := model.ProjectAccessChanged.Payload(event); err == nil {
					payloadcases.Require(t, "../model/testdata/event_payloads/project.access_changed-writer.json", raw, map[string]any{
						"project": change.Project, "change": change.Change, "visibility": change.Visibility, "rank_revision": *change.RankRevision,
					})
					continue
				}
				change, err := model.AccessGroupChanged.Payload(event)
				if err != nil {
					t.Fatal(err)
				}
				payloadcases.Require(t, "../model/testdata/event_payloads/access_group.changed-writer.json", raw, map[string]any{"name": change.Name, "change": change.Change})
			}
		})
	}
}

// withoutRankRevision is payload with its delivery-rank revision taken out, after it checks that
// the payload carries the revision the project holds: a number, so no reader learns an email, a
// group or a channel from it.
func withoutRankRevision(t *testing.T, database *store.Store, payload model.ProjectAccessEventPayload) model.ProjectAccessEventPayload {
	t.Helper()
	var stored int64
	if err := database.Pool.QueryRow(context.Background(), `select `+store.ProjectRankRevisionOf("$1"), payload.Project).Scan(&stored); err != nil {
		t.Fatalf("read %s's rank revision: %v", payload.Project, err)
	}
	if payload.RankRevision == nil || *payload.RankRevision != stored {
		t.Fatalf("%s's access event carries rank revision %v, want the %d the project holds", payload.Project, payload.RankRevision, stored)
	}
	payload.RankRevision = nil
	return payload
}

func groupChange(t *testing.T, appended []model.Event, name, change string) {
	t.Helper()
	if len(appended) != 1 {
		t.Fatalf("%d events appended, want one access_group.changed", len(appended))
	}
	payload, ok := appended[0].Payload.(model.AccessGroupEventPayload)
	if appended[0].Type != "access_group.changed" || !ok || payload.Name != name || payload.Change != change {
		t.Fatalf("appended %s %+v, want access_group.changed for %s, %s", appended[0].Type, appended[0].Payload, name, change)
	}
}

func TestAGroupWriteTakesALimitedMember(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name, group, change string
	}{
		{"create", "mixed", model.AccessGroupCreated},
		{"update", "crew", model.AccessGroupUpdated},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := seedAccess(t)
			broker := events.NewBroker()
			by := model.Actor{Kind: "user", ID: olga}
			if _, err := database.Pool.Exec(ctx, `delete from access_group_members where group_name = 'crew' and person = $1`, bob); err != nil {
				t.Fatalf("remove the limited member's initial group access: %v", err)
			}
			if viewer, err := Resolve(ctx, database.Pool, cookie(bob)); err != nil || !slices.Equal(viewer.Sees, []string{"PRIV"}) {
				t.Fatalf("before the group write: viewer %+v, %v, want direct access to PRIV alone", viewer, err)
			}
			var group model.AccessGroup
			var event model.Event
			if err := inTx(t, database, func(tx pgx.Tx) error {
				var err error
				group, event, err = PutGroup(ctx, tx, broker, test.group, olga, []string{dave, " Bob@Other.Example ", bob}, by)
				if err != nil {
					return err
				}
				if test.change == model.AccessGroupCreated {
					_, _, err = AddPrincipal(ctx, tx, broker, "OTHER", PrincipalGroup, test.group, by)
				}
				return err
			}); err != nil {
				t.Fatalf("write a group with a limited member: %v", err)
			}
			groupChange(t, []model.Event{event}, test.group, test.change)
			if group.Name != test.group || group.Owner != olga || !slices.Equal(group.Members, []string{bob, dave}) {
				t.Errorf("written group = %+v, want owner %s and members %v", group, olga, []string{bob, dave})
			}
			stored, err := ReadGroup(ctx, database.Pool, test.group)
			if err != nil || stored.Owner != olga || !slices.Equal(stored.Members, []string{bob, dave}) {
				t.Errorf("stored group = %+v, %v, want the written members", stored, err)
			}
			var eventType string
			if err := database.Pool.QueryRow(ctx, `select type from events where id = $1`, event.ID).Scan(&eventType); err != nil || eventType != "access_group.changed" {
				t.Errorf("stored event = %q, %v, want access_group.changed", eventType, err)
			}
			viewer, err := Resolve(ctx, database.Pool, cookie(bob))
			if err != nil || !viewer.Restricted || !slices.Equal(viewer.Sees, []string{"OTHER", "PRIV"}) {
				t.Errorf("after the group write: viewer %+v, %v, want limited access to OTHER and PRIV", viewer, err)
			}
		})
	}
}

func TestAGroupRevocationRecordsWhatItsMembersSessionsReached(t *testing.T) {
	ctx := context.Background()
	for _, change := range []string{"remove member", "remove principal", "delete group"} {
		t.Run(change, func(t *testing.T) {
			database := seedAccess(t)
			broker := events.NewBroker()
			by := model.Actor{Kind: "user", ID: olga}
			if _, err := database.Pool.Exec(ctx, `
				insert into session_owners (session_id, login) values
					('ses_limited', 'bob@other.example'), ('ses_full', 'dave@example.com'),
					('ses_full_named', 'dave@example.com'), ('ses_full_placed', 'dave@example.com'),
					('ses_retained', 'carol@example.com');
				insert into agent_sessions (id, project_key, target_project_keys) values
					('ses_limited', 'PUB', '{PUB}'), ('ses_full', 'PUB', '{PUB}'),
					('ses_full_named', 'PUB', '{PUB,OTHER}'), ('ses_full_placed', 'OTHER', '{}'),
					('ses_retained', 'OTHER', '{OTHER}');
				insert into access_group_members (group_name, person) values ('crew', 'carol@example.com');
				insert into project_access (project_key, principal_kind, principal, added_by)
					values ('OTHER', 'person', 'carol@example.com', '{"kind":"user","id":"olga@example.com"}');
			`); err != nil {
				t.Fatalf("seed sessions and independently retained access: %v", err)
			}
			if viewer, err := Resolve(ctx, database.Pool, cookie(bob)); err != nil || !slices.Equal(viewer.Sees, []string{"OTHER", "PRIV"}) {
				t.Fatalf("before the revocation: viewer %+v, %v, want OTHER and PRIV", viewer, err)
			}
			if err := inTx(t, database, func(tx pgx.Tx) error {
				switch change {
				case "remove member":
					_, _, err := PutGroup(ctx, tx, broker, "crew", olga, nil, by)
					return err
				case "remove principal":
					_, _, err := RemovePrincipal(ctx, tx, broker, "OTHER", PrincipalGroup, "crew", by)
					return err
				default:
					_, err := DeleteGroup(ctx, tx, broker, "crew", by)
					return err
				}
			}); err != nil {
				t.Fatalf("revoke group access: %v", err)
			}
			for _, test := range []struct {
				session, person string
				want            []string
			}{
				{"ses_limited", bob, []string{"OTHER"}},
				{"ses_full", dave, []string{}},
				{"ses_full_named", dave, []string{"OTHER"}},
				{"ses_full_placed", dave, []string{"OTHER"}},
				{"ses_retained", carol, []string{}},
			} {
				var reached []string
				if err := database.Pool.QueryRow(ctx, `
					select array(select project_key from session_reached_projects
						where session_id = $1 order by project_key)
				`, test.session).Scan(&reached); err != nil || !slices.Equal(reached, test.want) {
					t.Errorf("%s reached %v, %v, want %v", test.session, reached, err, test.want)
				}
				viewer, err := Resolve(ctx, database.Pool, cookie(test.person))
				wantAccess := test.person == carol
				if err != nil || slices.Contains(viewer.Sees, "OTHER") != wantAccess {
					t.Errorf("%s after revocation: viewer %+v, %v, want OTHER visible %t", test.person, viewer, err, wantAccess)
				}
			}
		})
	}
}

func TestAccessWritesRefuseWhatTheRuleCannotHold(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	broker := events.NewBroker()
	by := model.Actor{Kind: "user", ID: olga}
	for _, refused := range []struct {
		name  string
		write func(tx pgx.Tx) error
		want  error
		names string
	}{
		{"an owner who is a restricted member", func(tx pgx.Tx) error {
			_, _, err := SetOwner(ctx, tx, broker, "PRIV", bob, by)
			return err
		}, ErrOwnerNotAllowed, "the new owner is not one"},
		{"an owner nobody has signed in as", func(tx pgx.Tx) error {
			_, _, err := SetOwner(ctx, tx, broker, "PRIV", newbie, by)
			return err
		}, ErrOwnerNotAllowed, "the new owner is not one"},
		{"a group owner who is a restricted member", func(tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "limited-owner", bob, []string{dave}, by)
			return err
		}, ErrOwnerNotAllowed, "the new owner is not one"},
		{"a group owner nobody has signed in as", func(tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "unknown-owner", newbie, []string{dave}, by)
			return err
		}, ErrOwnerNotAllowed, "the new owner is not one"},
		{"an unknown project", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "NOPE", PrincipalPerson, alice, by)
			return err
		}, ErrProjectNotFound, "NOPE"},
		{"an unknown group on a list", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "PUB", PrincipalGroup, "ghosts", by)
			return err
		}, ErrGroupNotFound, "ghosts"},
		{"a person who is no email", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "PUB", PrincipalPerson, "not an email", by)
			return err
		}, ErrPrincipalInput, "not an email"},
		{"an email holding a bidi override", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "PUB", PrincipalPerson, "alice\u202e@example.com", by)
			return err
		}, ErrPrincipalInput, "bidi"},
		{"an email holding a control character", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "PUB", PrincipalPerson, "alice\x07@example.com", by)
			return err
		}, ErrPrincipalInput, "control"},
		// fold.ASCII lowers A-Z alone, and the people table holds only lower(email), so a capital
		// beyond A-Z names nobody who could sign in: it is refused as input, not left to the
		// column's check, which would answer 500.
		{"an email with a capital letter beyond A-Z", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, broker, "PUB", PrincipalPerson, "\u00c4@example.com", by)
			return err
		}, ErrPrincipalInput, "lowercase"},
		{"a group member with a capital letter beyond A-Z", func(tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, broker, "accents", olga, []string{dave, "\u00c4@example.com"}, by)
			return err
		}, ErrPrincipalInput, "lowercase"},
		{"a visibility that is neither", func(tx pgx.Tx) error {
			_, _, err := SetVisibility(ctx, tx, broker, "PUB", "secret", by)
			return err
		}, ErrVisibilityInput, "secret"},
		{"a group no row holds, deleted", func(tx pgx.Tx) error {
			_, err := DeleteGroup(ctx, tx, broker, "ghosts", by)
			return err
		}, ErrGroupNotFound, "ghosts"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			before := countEvents(t, database)
			err := inTx(t, database, refused.write)
			if !errors.Is(err, refused.want) || !strings.Contains(err.Error(), refused.names) {
				t.Fatalf("write = %v, want %v naming %q", err, refused.want, refused.names)
			}
			// An owner refusal reaches the caller, who named the person: it names nobody.
			if errors.Is(err, ErrOwnerNotAllowed) && (strings.Contains(err.Error(), bob) || strings.Contains(err.Error(), newbie)) {
				t.Fatalf("the owner refusal %q names the person", err)
			}
			if after := countEvents(t, database); after != before {
				t.Fatalf("events moved from %d to %d under a refused write", before, after)
			}
		})
	}
	if group, err := ReadGroup(ctx, database.Pool, "accents"); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("the group with invalid member input was stored: %+v, %v", group, err)
	}
}

func countEvents(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&count); err != nil {
		t.Fatalf("count events: %v", err)
	}
	return count
}

// MemberKind and the membership answer read a person as the people table holds them: a full or
// restricted member, and none for a login nobody has signed in as. The answer says whether the
// person sees the project.
func TestTheMembershipAnswerReadsTheRule(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, test := range []struct {
		person string
		kind   model.MemberKind
		answer string
		sees   bool
	}{
		{bob, model.MemberRestricted, model.MemberAnswerRestricted, true},
		{alice, model.MemberFull, model.MemberAnswerFull, false},
		{"Carol@Example.com", model.MemberFull, model.MemberAnswerFull, true},
		{newbie, model.MemberNone, model.MemberAnswerNone, false},
	} {
		kind, err := MemberKind(ctx, database.Pool, test.person)
		if err != nil || kind != test.kind {
			t.Errorf("MemberKind(%s) = %q, %v, want %q", test.person, kind, err, test.kind)
		}
		person, err := PersonAnswer(ctx, database.Pool, test.person)
		if err != nil || person.MemberKind != test.answer || person.Person != model.CanonicalLogin(test.person) {
			t.Errorf("PersonAnswer(%s) = %+v, %v, want member_kind %s", test.person, person, err, test.answer)
		}
		answer, err := Answer(ctx, database.Pool, "PRIV", test.person)
		if err != nil {
			t.Fatalf("Answer(PRIV, %s): %v", test.person, err)
		}
		want := model.AccessAnswer{
			Project: "PRIV", Visibility: model.ProjectPrivate, Owner: olga, Person: model.CanonicalLogin(test.person),
			MemberKind: test.answer, Visible: test.sees,
		}
		if answer.Project != want.Project || answer.Visibility != want.Visibility || answer.Owner != want.Owner || answer.Person != want.Person ||
			answer.MemberKind != want.MemberKind || answer.Visible != want.Visible {
			t.Errorf("Answer(PRIV, %s) = %+v, want %+v", test.person, answer, want)
		}
	}
	// A person with no people row reads as the broker reads them, a full member, so a public
	// project is visible to them.
	if answer, err := Answer(ctx, database.Pool, "PUB", newbie); err != nil || !answer.Visible || answer.MemberKind != model.MemberAnswerNone {
		t.Errorf("Answer(PUB, %s) = %+v, %v, want visible with member_kind none", newbie, answer, err)
	}
	if _, err := Answer(ctx, database.Pool, "NOPE", alice); !errors.Is(err, ErrProjectNotFound) {
		t.Errorf("Answer(NOPE) = %v, want ErrProjectNotFound", err)
	}
}

func TestOwnerAllowedReadRunsInAReadOnlyTransaction(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	for _, test := range []struct {
		owner string
		login string
	}{
		{"Carol@Example.com", carol},
		{bob, ""},
		{newbie, ""},
	} {
		login, err := OwnerAllowedRead(ctx, tx, test.owner)
		if test.login == "" {
			if login != "" || !errors.Is(err, ErrOwnerNotAllowed) {
				t.Errorf("OwnerAllowedRead(%q) = %q, %v, want ErrOwnerNotAllowed", test.owner, login, err)
			}
		} else if err != nil || login != test.login {
			t.Errorf("OwnerAllowedRead(%q) = %q, %v, want %q", test.owner, login, err, test.login)
		}
	}
}
