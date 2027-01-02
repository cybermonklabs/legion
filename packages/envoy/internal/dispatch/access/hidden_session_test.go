package access

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachPlacementOfASessionInBothRules judges each placement with row security on, and with it off and nobody limited. Both
// forms of the hidden rule answer alike, whoever asks. With it on, a request reads the title of a session exactly where the
// rule does not hide the session.
func TestEachPlacementOfASessionInBothRules(t *testing.T) {
	t.Run("row security on", func(t *testing.T) {
		database := seedAccess(t)
		judgeEachPlacement(t, database, storetest.Request(t, database), true)
	})
	t.Run("row security off and nobody limited", func(t *testing.T) {
		database := seedAccessAsReleased(t)
		if _, err := database.Pool.Exec(t.Context(), `update people set member_kind = 'full'`); err != nil {
			t.Fatalf("make bob a full member: %v", err)
		}
		judgeEachPlacement(t, database, storetest.RequestAsReleased(t, database), false)
	})
}

func judgeEachPlacement(t *testing.T, database, requests *store.Store, rowSecurity bool) {
	t.Helper()
	ctx := t.Context()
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
		{session: "of-a-limited-member", person: bob, content: answers{alice: true, carol: true}},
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
			if _, err := database.Pool.Exec(ctx, `insert into session_titles (session_id, title, titled_at) values ($1, 'A title', now())`, test.session); err != nil {
				t.Fatalf("title the session: %v", err)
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
			hidden := func(who string, q store.Queryer, clause func(sessionExpr, viewerParam string) string, viewer model.Viewer, want bool) {
				t.Helper()
				var got bool
				if err := q.QueryRow(store.WithViewer(ctx, requestViewer(viewer)), `select `+clause("$2::text", "$1"), viewerArg(t, viewer), test.session).Scan(&got); err != nil {
					t.Fatalf("%s: ask whether the session is hidden: %v", who, err)
				}
				if got != want {
					t.Errorf("%s: the session is hidden = %t, want %t", who, got, want)
				}
			}
			for _, reader := range []struct {
				name  string
				actor model.Actor
				sees  bool
			}{
				{"a full member outside the project", cookie(alice), false},
				{"a full member who sees it", cookie(carol), true},
				{"bob, who sees it", cookie(bob), true},
				{"bob's token that names another project", personalToken(bob, "OTHER"), false},
				{"carol's token that names no project", personalToken(carol), false},
				{"the shared agent token", model.Actor{Credential: &model.Credential{}}, false},
				{"the session itself", model.Actor{Kind: "session", ID: test.session, Owner: new(alice), Credential: &model.Credential{Scopes: model.Scopes, Session: test.session}}, true},
			} {
				viewer, err := Resolve(ctx, database.Pool, reader.actor)
				if err != nil {
					t.Fatalf("%s: Resolve: %v", reader.name, err)
				}
				want := test.hidden.alice && !reader.sees || test.person != bob && !viewer.Open
				hidden(reader.name+", asked as the owner", database.Pool, HiddenSessionClause, viewer, want)
				hidden(reader.name+", asked as the owner by the request's form", database.Pool, HiddenSessionOfRequestClause, viewer, want)
				hidden(reader.name+", asked in a request", requests.Pool, HiddenSessionOfRequestClause, viewer, want)
				var titled bool
				if err := requests.Pool.QueryRow(store.WithViewer(ctx, requestViewer(viewer)), `select exists (select from session_titles where session_id = $1)`, test.session).Scan(&titled); err != nil {
					t.Fatalf("%s: read the title in a request: %v", reader.name, err)
				}
				if titled == (rowSecurity && want) {
					t.Errorf("%s: a request reads the title = %t, and the session is hidden = %t", reader.name, titled, want)
				}
				if err := store.AsOwnerIn(ctx, requests.Pool, store.OwnerReadsAccess, func(q store.Queryer) error {
					hidden(reader.name+", asked as the owner for a request", q, HiddenSessionClause, viewer, want)
					return nil
				}); err != nil {
					t.Errorf("%s: ask as the owner for a request: %v", reader.name, err)
				}
			}
			hidden("the server", database.Pool, HiddenSessionClause, *model.ServerViewer, false)
			hidden("the server by the request's form", database.Pool, HiddenSessionOfRequestClause, *model.ServerViewer, false)
		})
	}
}

func TestTheHiddenSessionFunctionStoresTheRuleOfTheClause(t *testing.T) {
	rule := hiddenSessionSQL("$1", "reader.session", "reader.unseen", func(keyExpr string) string {
		return `public.dispatch_project_hidden_private(` + keyExpr + `, reader.sees)`
	})
	holdsTheRenderedBody(t, "dispatch_session_hidden", `select reader.blind or not reader.every_row and `+rule+`
		from (
			select
				viewer.*,
				not viewer.open and not public.session_clause_visible(
					$1, jsonb_build_object('session', viewer.session, 'person', viewer.person, 'sees', to_jsonb(viewer.sees), 'private', viewer.private),
					exists (select from public.session_projects_filled offset 0)
				) as unseen
			from (
				select
					role.request and nullif(current_setting('dispatch.viewer_open', true), '') is null as blind,
					not role.request and coalesce(($2->>'all')::boolean, false) as every_row,
					case when role.request then public.dispatch_viewer_open() else coalesce(($2->>'open')::boolean, false) end as open,
					case when role.request then public.dispatch_privacy_active() else coalesce(($2->>'private')::boolean, false) end as private,
					case when role.request then public.dispatch_viewer_session() else $2->>'session' end as session,
					case when role.request then public.dispatch_viewer_person() else $2->>'person' end as person,
					case when role.request then coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}')
						else array(select jsonb_array_elements_text($2->'sees')) end as sees
				from (select public.dispatch_request_role() as request offset 0) role
				offset 0
			) viewer
			offset 0
		) reader`)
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
