package access

import "testing"

func TestEachPlacementOfASessionInBothRules(t *testing.T) {
	ctx := t.Context()
	database := seedAccess(t)
	const tie = `insert into session_owners (session_id, login) values ($1, $2)`
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("fill session_projects: %v", err)
	}
	type answers struct{ alice, carol bool }
	for _, test := range []struct {
		session, person string
		placed          []string
		hidden, content answers
	}{
		{
			session: "acted", person: alice,
			placed: []string{`insert into session_projects (session_id, project_key) values ('acted', 'PRIV')`},
			hidden: answers{alice: true}, content: answers{carol: true},
		},
		{
			session: "reached", person: alice,
			placed: []string{`insert into session_reached_projects (session_id, project_key) values ('reached', 'PRIV')`},
			hidden: answers{alice: true}, content: answers{carol: true},
		},
		{
			session: "listed", person: alice,
			placed: []string{
				`insert into route_roster (answered, sessions, sent_at, expires_at)
					values (true, '[{"session_id":"listed","projects":["PRIV"]}]', now(), now() + interval '1 hour')`,
				`delete from session_reached_projects where session_id = 'listed'`,
			},
			hidden: answers{alice: true}, content: answers{carol: true},
		},
		{
			session: "credential-of-a-member", person: carol,
			placed: []string{`insert into agent_sessions (id, target_project_keys) values ('credential-of-a-member', '{PRIV}')`},
			hidden: answers{alice: true}, content: answers{carol: true},
		},
		{
			session: "first-use-by-a-member", person: carol,
			placed: []string{`insert into agent_sessions (id, project_key, placed_by_broker) values ('first-use-by-a-member', 'PRIV', true)`},
			hidden: answers{alice: true}, content: answers{carol: true},
		},
		{
			session: "credential-of-an-outsider", person: alice,
			placed: []string{`insert into agent_sessions (id, target_project_keys) values ('credential-of-an-outsider', '{PRIV}')`},
			hidden: answers{alice: true}, content: answers{alice: true, carol: true},
		},
		{
			session: "public", person: alice,
			placed:  []string{`insert into session_projects (session_id, project_key) values ('public', 'PUB')`},
			content: answers{alice: true, carol: true},
		},
		{session: "placed-nowhere", person: alice, content: answers{alice: true, carol: true}},
		{session: "nothing-recorded"},
	} {
		t.Run(test.session, func(t *testing.T) {
			if test.person != "" {
				if _, err := database.Pool.Exec(ctx, tie, test.session, test.person); err != nil {
					t.Fatalf("tie the session to %s: %v", test.person, err)
				}
			}
			for _, statement := range test.placed {
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("place the session: %s: %v", statement, err)
				}
			}
			for person, want := range map[string][2]bool{
				alice: {test.hidden.alice, test.content.alice}, carol: {test.hidden.carol, test.content.carol},
			} {
				viewer, err := Resolve(ctx, database.Pool, cookie(person))
				if err != nil {
					t.Fatalf("%s: Resolve: %v", person, err)
				}
				var got [2]bool
				if err := database.Pool.QueryRow(ctx, `select `+HiddenSessionClause("$2::text", "$1")+`, `+SessionContentClause("$2::text", "$1"),
					viewerArg(t, viewer), test.session).Scan(&got[0], &got[1]); err != nil {
					t.Fatalf("%s: read both rules: %v", person, err)
				}
				if got != want {
					t.Errorf("%s: HiddenSessionClause = %t and SessionContentClause = %t, want %t and %t", person, got[0], got[1], want[0], want[1])
				}
			}
		})
	}
}
