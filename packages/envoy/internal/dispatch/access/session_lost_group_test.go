package access

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// lossesOfAGroupsProject is how dave, who sees OTHER through the group crew alone, stops seeing it.
var lossesOfAGroupsProject = map[string]func(ctx context.Context, tx pgx.Tx, ev *events.Broker, by model.Actor) error{
	"the group is taken off the project": func(ctx context.Context, tx pgx.Tx, ev *events.Broker, by model.Actor) error {
		_, _, err := RemovePrincipal(ctx, tx, ev, "OTHER", PrincipalGroup, "crew", by)
		return err
	},
	"the person leaves the group": func(ctx context.Context, tx pgx.Tx, ev *events.Broker, by model.Actor) error {
		_, _, err := PutGroup(ctx, tx, ev, "crew", olga, []string{bob}, by)
		return err
	},
	"the group is deleted": func(ctx context.Context, tx pgx.Tx, ev *events.Broker, by model.Actor) error {
		_, err := DeleteGroup(ctx, tx, ev, "crew", by)
		return err
	},
}

// daveLosesOther takes OTHER from dave and says who then asks for his sessions: he himself, a full member and a limited
// member of another project, neither of whom ever saw OTHER.
func daveLosesOther(t *testing.T, database *store.Store, lose func(context.Context, pgx.Tx, *events.Broker, model.Actor) error) {
	t.Helper()
	broker := events.NewBroker()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return lose(t.Context(), tx, broker, cookie(olga))
	}); err != nil {
		t.Fatal(err)
	}
	if viewer, err := Resolve(t.Context(), database.Pool, cookie(dave)); err != nil || slices.Contains(viewer.Sees, "OTHER") {
		t.Fatalf("dave sees %v, %v; want him to have lost OTHER", viewer.Sees, err)
	}
}

func seedLimitedOutsider(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ('erin@example.com', 'restricted');
		insert into project_access (project_key, principal_kind, principal, added_by) values ('PUB', 'person', 'erin@example.com', '{"kind":"user","id":"olga@example.com"}')`); err != nil {
		t.Fatal(err)
	}
}

// TestASessionAnswersAlikeOnceAGroupLosesTheProjectOfItsWork: what a session's credential was held to closes the session
// for good, whoever sees that project now. So a group's loss of the project opens no session of a member to anybody, and
// closes the member's own to them. A credential without a list was held to no project: every full member reads the
// transcript of a session that it alone used, also while its person sees the project.
func TestASessionAnswersAlikeOnceAGroupLosesTheProjectOfItsWork(t *testing.T) {
	type answer struct{ listed, transcript bool }
	asked := []struct {
		use                                   store.SessionUse
		outsider, limited, member, afterwards answer
	}{
		{use: store.SessionUse{Session: "held to OTHER", Person: dave, Project: "OTHER", Projects: []string{"OTHER"}, Broker: true}, member: answer{true, true}},
		{use: store.SessionUse{Session: "with OTHER on its list", Person: dave, Projects: []string{"OTHER", "PUB"}},
			outsider: answer{true, false}, member: answer{true, true}, afterwards: answer{true, false}},
		{use: store.SessionUse{Session: "without a list", Person: dave},
			outsider: answer{true, true}, member: answer{true, true}, afterwards: answer{true, true}},
	}
	for name, lose := range lossesOfAGroupsProject {
		t.Run(name, func(t *testing.T) {
			database := seedAccess(t)
			seedLimitedOutsider(t, database)
			for _, session := range asked {
				if _, err := store.RecordSessionUse(t.Context(), database.Pool, session.use); err != nil {
					t.Fatal(err)
				}
			}
			require := func(when string, lost bool) {
				t.Helper()
				for _, session := range asked {
					member := session.member
					if lost {
						member = session.afterwards
					}
					for _, reader := range []struct {
						login string
						want  answer
					}{{alice, session.outsider}, {"erin@example.com", session.limited}, {dave, member}} {
						viewer, err := Resolve(t.Context(), database.Pool, cookie(reader.login))
						if err != nil {
							t.Fatal(err)
						}
						var got answer
						if err := database.Pool.QueryRow(t.Context(), `select `+SessionClause("$1", "$2")+`, `+SessionContentClause("$1", "$2"),
							session.use.Session, VisibilityArgument(viewer)).Scan(&got.listed, &got.transcript); err != nil {
							t.Fatal(err)
						}
						if got != reader.want {
							t.Errorf("%s, the session %s answers %s listed=%t transcript=%t; want %t, %t", when, session.use.Session, reader.login,
								got.listed, got.transcript, reader.want.listed, reader.want.transcript)
						}
					}
				}
			}
			require("while dave sees OTHER", false)
			daveLosesOther(t, database, lose)
			require("once dave has lost OTHER", true)
		})
	}
}
