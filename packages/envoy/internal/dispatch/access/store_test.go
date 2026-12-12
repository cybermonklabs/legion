package access

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// inTx runs write in one transaction of database, committed when it answers no error.
func inTx(t *testing.T, database *store.Store, write func(tx pgx.Tx) error) error {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return nil
}

// TestEveryAccessWriteAppendsItsEvent: each write of a project's owner, visibility or access list
// appends one project.access_changed on that project, carrying the project and the change alone,
// with the server's own record of the event (project_access_changes) naming the person or group the
// change named - for an owner change, the person the project was taken from - and the owner and
// visibility as the write left them. Each group write appends one access_group.changed, and a
// membership change or delete also appends a project event on every list that named the group.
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
	projectChange := func(project, change, principal string, holds func(model.ProjectAccess) bool) func(*testing.T, []model.Event) {
		return func(t *testing.T, appended []model.Event) {
			t.Helper()
			if len(appended) != 1 {
				t.Fatalf("%d events appended, want one project.access_changed", len(appended))
			}
			event := appended[0]
			payload, ok := event.Payload.(model.ProjectAccessEventPayload)
			want := model.ProjectAccessEventPayload{Project: project, Change: change}
			if event.Type != "project.access_changed" || event.ProjectKey == nil || *event.ProjectKey != project || !ok || payload != want {
				t.Fatalf("appended %s on %v payload %+v, want project.access_changed on %s carrying %+v alone", event.Type, event.ProjectKey, event.Payload, project, want)
			}
			access, err := ReadProject(ctx, database.Pool, project, viewerArg(t, *model.ServerViewer))
			if err != nil || !holds(access) {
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
			_, event, err := SetOwner(ctx, tx, noBucket(), broker, "PUB", carol, olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessOwnerChanged, olga, func(a model.ProjectAccess) bool { return a.Owner == carol })},
		{"PUB is made private", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := SetVisibility(ctx, tx, noBucket(), broker, "PUB", model.ProjectPrivate, olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessVisibilityChanged, "", func(a model.ProjectAccess) bool { return a.Visibility == model.ProjectPrivate })},
		{"alice is added to PUB", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := AddPrincipal(ctx, tx, noBucket(), broker, "PUB", PrincipalPerson, " Alice@Example.com ", olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessPersonAdded, alice, func(a model.ProjectAccess) bool { return slices.Equal(a.People, []string{alice}) })},
		{"the group crew is added to PUB", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := AddPrincipal(ctx, tx, noBucket(), broker, "PUB", PrincipalGroup, "crew", olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessGroupAdded, "crew", func(a model.ProjectAccess) bool { return slices.Equal(a.Groups, []string{"crew"}) })},
		{"alice is removed from PUB", func(tx pgx.Tx) ([]model.Event, error) {
			_, event, err := RemovePrincipal(ctx, tx, noBucket(), broker, "PUB", PrincipalPerson, alice, olgaActor)
			return []model.Event{event}, err
		}, projectChange("PUB", model.AccessPersonRemoved, alice, func(a model.ProjectAccess) bool { return len(a.People) == 0 && a.People != nil })},
		{"the group reviewers is made", func(tx pgx.Tx) ([]model.Event, error) {
			_, appended, err := PutGroup(ctx, tx, noBucket(), broker, "reviewers", alice, []string{carol, dave, carol}, model.Actor{Kind: "user", ID: alice})
			return appended, err
		}, func(t *testing.T, appended []model.Event) {
			groupChange(t, appended, "reviewers", model.AccessGroupCreated)
			group, err := ReadGroup(ctx, database.Pool, "reviewers")
			if err != nil || group.Owner != alice || !slices.Equal(group.Members, []string{carol, dave}) {
				t.Fatalf("reviewers = %+v, %v, want owner alice and members carol, dave", group, err)
			}
		}},
		{"the group reviewers is written again", func(tx pgx.Tx) ([]model.Event, error) {
			_, appended, err := PutGroup(ctx, tx, noBucket(), broker, "reviewers", alice, []string{dave}, model.Actor{Kind: "user", ID: alice})
			return appended, err
		}, func(t *testing.T, appended []model.Event) {
			groupChange(t, appended, "reviewers", model.AccessGroupUpdated)
			group, err := ReadGroup(ctx, database.Pool, "reviewers")
			if err != nil || !slices.Equal(group.Members, []string{dave}) {
				t.Fatalf("reviewers = %+v, %v, want the one member dave", group, err)
			}
		}},
		{"a member is removed from crew, which PUB and OTHER list", func(tx pgx.Tx) ([]model.Event, error) {
			_, appended, err := PutGroup(ctx, tx, noBucket(), broker, "crew", olga, []string{dave}, olgaActor)
			return appended, err
		}, func(t *testing.T, appended []model.Event) {
			if len(appended) != 3 {
				t.Fatalf("%d events appended, want one per list that names crew and the group's own", len(appended))
			}
			if appended[0].ID >= appended[1].ID || appended[1].ID >= appended[2].ID {
				t.Fatalf("events %d, %d, %d were not appended in project key order followed by the group", appended[0].ID, appended[1].ID, appended[2].ID)
			}
			for index, project := range []string{"OTHER", "PUB"} {
				projectChange(project, model.AccessGroupMembersChanged, "crew", func(a model.ProjectAccess) bool {
					return slices.Equal(a.Groups, []string{"crew"})
				})(t, appended[index:index+1])
			}
			groupChange(t, appended[2:], "crew", model.AccessGroupUpdated)
		}},
		{"only the owner of crew changes", func(tx pgx.Tx) ([]model.Event, error) {
			_, appended, err := PutGroup(ctx, tx, noBucket(), broker, "crew", alice, []string{dave}, olgaActor)
			return appended, err
		}, func(t *testing.T, appended []model.Event) {
			groupChange(t, appended, "crew", model.AccessGroupUpdated)
		}},
		{"the group crew, which PUB and OTHER list, is deleted", func(tx pgx.Tx) ([]model.Event, error) {
			return DeleteGroup(ctx, tx, noBucket(), broker, "crew", model.Actor{Kind: "user", ID: alice})
		}, func(t *testing.T, appended []model.Event) {
			if len(appended) != 3 {
				t.Fatalf("%d events appended, want one per list that named crew and the group's own", len(appended))
			}
			for index, project := range []string{"OTHER", "PUB"} {
				projectChange(project, model.AccessGroupRemoved, "crew", func(a model.ProjectAccess) bool { return len(a.Groups) == 0 })(t, appended[index:index+1])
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
				if err := database.Pool.QueryRow(ctx, `select type from events where id = $1`, event.ID).Scan(&stored); err != nil || stored != event.Type {
					t.Fatalf("event %d stored as %q, %v, want %s committed with the write", event.ID, stored, err, event.Type)
				}
			}
		})
	}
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

// Each write refuses what the rule cannot hold, and writes nothing when it does: an owner who is
// not a full member, a group no row holds, a project no row holds, and a principal that is no
// email or no group name. A group takes a limited member as any other
// (TestAGroupWriteTakesALimitedMember).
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
			_, _, err := SetOwner(ctx, tx, noBucket(), broker, "PRIV", bob, by)
			return err
		}, ErrOwnerNotAllowed, bob},
		{"an owner nobody has signed in as", func(tx pgx.Tx) error {
			_, _, err := SetOwner(ctx, tx, noBucket(), broker, "PRIV", newbie, by)
			return err
		}, ErrOwnerNotAllowed, newbie},
		{"an unknown project", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, noBucket(), broker, "NOPE", PrincipalPerson, alice, by)
			return err
		}, ErrProjectNotFound, "NOPE"},
		{"an unknown group on a list", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, noBucket(), broker, "PUB", PrincipalGroup, "ghosts", by)
			return err
		}, ErrGroupNotFound, "ghosts"},
		{"a person who is no email", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, noBucket(), broker, "PUB", PrincipalPerson, "not an email", by)
			return err
		}, ErrPrincipalInput, "not an email"},
		{"an email holding a bidi override", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, noBucket(), broker, "PUB", PrincipalPerson, "alice\u202e@example.com", by)
			return err
		}, ErrPrincipalInput, "bidi"},
		{"an email holding a control character", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, noBucket(), broker, "PUB", PrincipalPerson, "alice\x07@example.com", by)
			return err
		}, ErrPrincipalInput, "control"},
		// fold.ASCII lowers A-Z alone, and the people table holds only lower(email), so a capital
		// beyond A-Z names nobody who could sign in: it is refused as input, not left to the
		// column's check, which would answer 500.
		{"an email with a capital letter beyond A-Z", func(tx pgx.Tx) error {
			_, _, err := AddPrincipal(ctx, tx, noBucket(), broker, "PUB", PrincipalPerson, "\u00c4@example.com", by)
			return err
		}, ErrPrincipalInput, "lowercase"},
		{"a group member with a capital letter beyond A-Z", func(tx pgx.Tx) error {
			_, _, err := PutGroup(ctx, tx, noBucket(), broker, "accents", olga, []string{dave, "\u00c4@example.com"}, by)
			return err
		}, ErrPrincipalInput, "lowercase"},
		{"a visibility that is neither", func(tx pgx.Tx) error {
			_, _, err := SetVisibility(ctx, tx, noBucket(), broker, "PUB", "secret", by)
			return err
		}, ErrVisibilityInput, "secret"},
		{"a group no row holds, deleted", func(tx pgx.Tx) error {
			_, err := DeleteGroup(ctx, tx, noBucket(), broker, "ghosts", by)
			return err
		}, ErrGroupNotFound, "ghosts"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			before := countEvents(t, database)
			err := inTx(t, database, refused.write)
			if !errors.Is(err, refused.want) || !strings.Contains(err.Error(), refused.names) {
				t.Fatalf("write = %v, want %v naming %q", err, refused.want, refused.names)
			}
			if after := countEvents(t, database); after != before {
				t.Fatalf("events moved from %d to %d under a refused write", before, after)
			}
		})
	}
	if group, err := ReadGroup(ctx, database.Pool, "accents"); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("the refused group was stored: %+v, %v", group, err)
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

func TestOnlyTheLastGrantOwesALimitedMemberARevocation(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, test := range []struct {
		project, kind, grant string
		owes                 []string
	}{
		{"PRIV", PrincipalPerson, bob, []string{bob}},
		{"OTHER", PrincipalGroup, "crew", []string{bob}},
		{"OTHER", PrincipalPerson, bob, nil},
		{"PUB", PrincipalPerson, bob, nil},
		{"PRIV", PrincipalPerson, carol, nil},
	} {
		if owes, err := removalPeople(ctx, database.Pool, test.project, test.kind, test.grant, nil, false); err != nil || !slices.Equal(owes, test.owes) {
			t.Errorf("removalPeople(%s, %s, %s) = %v, %v, want %v", test.project, test.kind, test.grant, owes, err, test.owes)
		}
	}
}

// The membership answer reads the kind stored in people, or none if no row holds that email.
// The project answer also says whether that person sees the project.
func TestTheMembershipAnswerReadsTheRule(t *testing.T) {
	ctx := context.Background()
	database := seedAccess(t)
	for _, test := range []struct {
		person string
		answer string
		sees   bool
	}{
		{bob, model.MemberAnswerRestricted, true},
		{alice, model.MemberAnswerFull, false},
		{"Carol@Example.com", model.MemberAnswerFull, true},
		{newbie, model.MemberAnswerNone, false},
	} {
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
