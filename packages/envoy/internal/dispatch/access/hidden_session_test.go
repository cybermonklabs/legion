package access

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestEachPlacementOfASessionInBothRules(t *testing.T) {
	ctx := t.Context()
	database := seedAccess(t)
	const tie = `insert into session_owners (session_id, login) values ($1, $2)`
	if _, err := database.Pool.Exec(ctx, `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("fill session_projects: %v", err)
	}
	type answers struct{ alice, carol bool }
	const gone = `insert into agent_sessions (id, person, target_project_keys) values `
	for _, test := range []struct {
		session, person          string
		placed                   []string
		hidden, content, unfound answers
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
			hidden: answers{alice: true}, content: answers{carol: true},
		},
		{
			session: "public", person: alice,
			placed:  []string{`insert into session_projects (session_id, project_key) values ('public', 'PUB')`},
			content: answers{alice: true, carol: true},
		},
		{session: "placed-nowhere", person: alice, content: answers{alice: true, carol: true}},
		{
			session: "own-by-its-tie", person: alice,
			placed:  []string{gone + `('own-by-its-tie', null, '{GONE}')`},
			unfound: answers{carol: true},
		},
		{
			session: "own-by-its-use",
			placed:  []string{gone + `('own-by-its-use', '` + alice + `', '{GONE}')`},
			unfound: answers{carol: true},
		},
		{session: "nothing-recorded", unfound: answers{alice: true, carol: true}},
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
			for person, want := range map[string][3]bool{
				alice: {test.hidden.alice, test.content.alice, test.hidden.alice || test.unfound.alice},
				carol: {test.hidden.carol, test.content.carol, test.hidden.carol || test.unfound.carol},
			} {
				viewer, err := Resolve(ctx, database.Pool, cookie(person))
				if err != nil {
					t.Fatalf("%s: Resolve: %v", person, err)
				}
				var got [3]bool
				if err := database.Pool.QueryRow(ctx, `select `+HiddenSessionClause("$2::text", "$1")+`, `+SessionContentClause("$2::text", "$1")+`, `+
					UnfoundSessionClause("$2::text", "$1"), viewerArg(t, viewer), test.session).Scan(&got[0], &got[1], &got[2]); err != nil {
					t.Fatalf("%s: read the three rules: %v", person, err)
				}
				if got != want {
					t.Errorf("%s: the session is hidden, readable, unfound = %t, want %t", person, got, want)
				}
			}
			nameless, err := Resolve(ctx, database.Pool, model.Actor{Credential: &model.Credential{}})
			if err != nil {
				t.Fatalf("the shared token: Resolve: %v", err)
			}
			var got bool
			if err := database.Pool.QueryRow(ctx, `select `+UnfoundSessionClause("$2::text", "$1"), viewerArg(t, nameless), test.session).Scan(&got); err != nil {
				t.Fatalf("the shared token: read whether the session is unfound: %v", err)
			}
			if want := test.hidden.alice || test.unfound.carol; got != want {
				t.Errorf("the shared token: the session is unfound = %t, want %t", got, want)
			}
		})
	}
}

func TestNoticesDoNotWaitForAQuestionThatHangs(t *testing.T) {
	database := seedAccess(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*outboxQuestionWait)
	defer cancel()
	stall, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the table: %v", err)
	}
	defer func() { _ = stall.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := stall.Exec(ctx, `lock table session_projects in access exclusive mode`); err != nil {
		t.Fatalf("hold session_projects: %v", err)
	}
	agents, err := contracts.FindDispatchAgents([]byte(`{"actor":{"kind":"session","id":"stalled","origin":{"session_title":"a title"}}}`))
	if err != nil {
		t.Fatalf("find the agents of the notice: %v", err)
	}
	texts, err := NoticesWithoutHiddenOrigins(ctx, database.Pool, []Notice{{Agents: agents}})
	if err == nil || ctx.Err() != nil {
		t.Fatalf("the question ended with %v and the caller's own time with %v, want a failure while the caller has time left", err, ctx.Err())
	}
	if text := string(texts[0]); strings.Contains(text, "a title") || !strings.Contains(text, `"id":"stalled"`) {
		t.Errorf("the notice went out as %s, want the agent by its id alone", text)
	}
}
