//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/metrics"
)

func TestASessionThatTakesOrAnswersALaterBuildsPostIsSentToThatBuild(t *testing.T) {
	t.Parallel()
	statements := &storetest.StatementArgsRecorder{}
	logged, logger := apitest.ServerLog()
	shares, charged := apitest.NewObservedShares(metrics.New(), nil)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Tracer: multitracer.New(statements, apitest.DatabaseTimeFloor{}), Shares: shares, Logger: logger, Register: apptest.RegisterModules,
	})
	issue := rig.Issue(t, apitest.BrokerTestProject, "The issue of a comment", nil)
	apitest.LaterBuildComments(t, rig.Database)
	const (
		words   = "A post of a later build."
		answers = `select count(*) from messages where in_reply_to = $1`
		takes   = `select count(*) from events where type = 'message.accepted' and payload ->> 'message_id' = $1::uuid::text`
	)

	type write struct {
		method, pattern string
		body            map[string]any
		taken           int
		stored          string
	}
	reply := map[string]any{"attempt": 1, "body": "An answer."}
	writes := []write{
		{http.MethodPost, "/api/v1/messages/{id}/reply", reply, http.StatusCreated, answers},
		{http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", map[string]any{}, http.StatusOK, takes},
		{http.MethodPost, "/api/v2/messages/{id}/replies", reply, http.StatusCreated, answers},
		{http.MethodPut, "/api/v2/messages/{id}/deliveries/{attempt}/state", map[string]any{"state": "accepted"}, http.StatusOK, takes},
	}
	type caller struct {
		name    string
		session bool
		shared  bool
		actor   map[string]any
		present func(*http.Request)
	}
	session := map[string]any{"kind": "session", "id": apitest.BrokerTestSession}
	shared := func(r *http.Request) { r.Header.Set("Authorization", "Bearer agent-token") }
	bob := apitest.MintPersonalToken(t, rig.Handler, apitest.SessionPersonOther, "bobs token", nil)
	alice := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "alices other machine", nil)
	personal := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+alice.Token) }
	callers := []caller{
		{name: "a session by its own credential", session: true},
		{name: "a session by its own credential that names itself", session: true, actor: session},
		{name: "a session that the shared token names", session: true, shared: true, actor: session, present: shared},
		{name: "the shared token naming a person", actor: map[string]any{"kind": "user", "id": apitest.BrokerTestPerson}, present: shared},
		{name: "the shared token naming nobody", present: shared},
		{name: "a person at a browser", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.BrokerTestPerson) }},
		{name: "a caller without a credential", present: func(*http.Request) {}},
		{name: "another person's token naming the session", actor: session, present: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+bob.Token) }},
	}
	requestFor := func(who caller, method, pattern, id string, fields map[string]any, key string) *http.Request {
		t.Helper()
		path := strings.NewReplacer("{id}", id, "{attempt}", "1", "{block_id}", "b-1").Replace(pattern)
		var body any
		if fields != nil {
			sent := map[string]any{}
			for name, value := range fields {
				sent[name] = value
			}
			if who.actor != nil {
				sent["actor"] = who.actor
			}
			body = sent
		}
		var request *http.Request
		if who.present == nil {
			request = rig.Caller.Presenting(t, method, path, apitest.ScopedToken, body)
		} else {
			request = apitest.BrokerRequest(t, method, path, body, "", "")
			who.present(request)
		}
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return request
	}
	send := func(who caller, method, pattern, id string, fields map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(requestFor(who, method, pattern, id, fields, key))
	}
	requireSentOn := func(what, version, post string, answer *httptest.ResponseRecorder) {
		t.Helper()
		_, unreadable := apitest.CodeAnsweredOn("/api/"+version, apicode.RecoveryUnreadable)
		body := answer.Body.String()
		if answer.Code != http.StatusServiceUnavailable || apitest.RefusalCode(answer.Body.Bytes()) != unreadable {
			t.Errorf("%s: status=%d body=%s, want 503 %s", what, answer.Code, body, unreadable)
		}
		if connection := answer.Header().Get("Connection"); connection != "close" {
			t.Errorf("%s: answered Connection %q, want close", what, connection)
		}
		if strings.Contains(strings.ToLower(body), post) || strings.Contains(body, words) {
			t.Errorf("%s: the answer names the post: %s", what, body)
		}
	}
	requireSame := func(what string, answer, want *httptest.ResponseRecorder, id, wantID string) {
		t.Helper()
		said := func(of *httptest.ResponseRecorder, id string) string {
			return strings.ReplaceAll(strings.ToLower(fmt.Sprintf("status=%d header=%v body=%s", of.Code, of.Header(), of.Body.String())), id, "{id}")
		}
		if got, unheld := said(answer, id), said(want, wantID); got != unheld {
			t.Errorf("%s: %s, want what an id no row has gets: %s", what, got, unheld)
		}
	}
	rule := []string{"exists (select 1 from public.comments c where c.id = $1", "not exists (select 1 from public.messages m where m.id = $1)"}

	post, absent, onIssue := apitest.SeedRelease1Comment(t, rig.Database, nil, nil), uuid.NewString(), apitest.SeedRelease1Comment(t, rig.Database, &issue, nil)
	onDocument := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a comment on a project's document", `
		with document as (
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ($2, 'commented', 'commented.md', 'doc', '{"kind":"user","id":"alice"}') returning id
		)
		insert into comments (id, artifact_id, author, body) select $1, id, '{"kind":"user","id":"alice"}', 'A comment on a document.' from document
	`, onDocument, apitest.BrokerTestProject)
	otherMessageRoute := func(route core.ApiRouteForTest) bool {
		return route.IDs != nil && route.IDs.Kind == "message" && !slices.ContainsFunc(writes, func(w write) bool {
			return w.method == route.Method && w.pattern == route.Pattern
		})
	}
	walk := func(phase string, private bool) {
		for _, w := range writes {
			version := strings.Split(w.pattern, "/")[2]
			for _, who := range callers {
				what := phase + ": " + who.name + ", " + w.method + " " + w.pattern
				missing := send(who, w.method, w.pattern, absent, w.body, "")
				if missing.Code < 400 || missing.Code >= 500 {
					t.Errorf("%s of an id no row has: status=%d body=%s, want a refusal", what, missing.Code, missing.Body.String())
				}
				for _, id := range []string{post, strings.ToUpper(post)} {
					answer := send(who, w.method, w.pattern, id, w.body, "")
					if who.session && !(private && who.shared) {
						requireSentOn(what+" of "+id, version, post, answer)
					} else {
						requireSame(what+" of "+id, answer, missing, post, absent)
					}
				}
				requireSame(what+" of a comment on an issue", send(who, w.method, w.pattern, onIssue, w.body, ""), missing, onIssue, absent)
				requireSame(what+" of a comment on a document", send(who, w.method, w.pattern, onDocument, w.body, ""), missing, onDocument, absent)
				requireSame(what+" of the post's short id", send(who, w.method, w.pattern, post[:8], w.body, ""),
					send(who, w.method, w.pattern, absent[:8], w.body, ""), post[:8], absent[:8])
			}
		}
		visits := apptest.VisitsOfEntries(t, api.ServerDepsForTest(rig.Served).TestHooks.Enabled, otherMessageRoute)
		table := testserver.ServedRoutes(rig.Served)
		for _, route := range core.RoutesAndEntries(table) {
			if !otherMessageRoute(route) {
				continue
			}
			var body map[string]any
			if route.Method != http.MethodGet {
				body = map[string]any{}
			}
			answer := func(who caller, id string) *httptest.ResponseRecorder {
				asked := testserver.AtPublicAddress(t, table, route, strings.NewReplacer("{id}", id, "{attempt}", "1", "{block_id}", "b-1").Replace(route.Pattern), body)
				fields, _ := asked.Body.(map[string]any)
				return send(who, asked.Method, asked.Target, id, fields, "")
			}
			for _, who := range callers {
				requireSame(phase+": "+who.name+", "+route.Method+" "+route.Pattern, answer(who, post), answer(who, absent), post, absent)
			}
			visits.Add(route)
		}
	}
	keyed := func(phase string, who caller) {
		for _, w := range writes {
			what := phase + ": " + who.name + ", " + w.method + " " + w.pattern
			version := strings.Split(w.pattern, "/")[2]
			id, key := apitest.SeedRelease1Comment(t, rig.Database, nil, nil), uuid.NewString()
			for range 2 {
				read := len(statements.Matching(rule...))
				answer := send(who, w.method, w.pattern, id, w.body, key)
				requireSentOn(what+" under a key", version, id, answer)
				if header := answer.Header().Get(contracts.IdempotencyReplayedHeader); header != "" {
					t.Errorf("%s: answered %s %q, though it replays nothing", what, contracts.IdempotencyReplayedHeader, header)
				}
				if read = len(statements.Matching(rule...)) - read; read != 1 {
					t.Errorf("%s: a refused request read the rule %d times, want once", what, read)
				}
			}
			apitest.SeedExec(t, rig.Database, "the message, its node and its attempt that a server which holds the post has beside the comment", `
				with message as (
					insert into messages (id, author, body, target) values ($1, '{"kind":"user","id":"alice"}', $2, 'session:' || $3::text) returning id
				), node as (
					insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
					select 'message', id::text, 'message', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, array['person:alice', 'session:' || $3::text]
					from message
				)
				insert into message_deliveries (message_id, attempt, session_id, delivery, state, requested_by)
				select id, 1, $3, 'steer', 'sent', '{"kind":"user","id":"alice"}' from message
			`, id, words, apitest.BrokerTestSession)
			read := len(statements.Matching(rule...))
			taken := send(who, w.method, w.pattern, id, w.body, key)
			if taken.Code != w.taken || apitest.Replayed(taken) || taken.Header().Get("Connection") != "" {
				t.Errorf("%s under the same key, once the message is here: status=%d header=%v body=%s, want %d, run anew",
					what, taken.Code, taken.Header(), taken.Body.String(), w.taken)
			}
			if again := send(who, w.method, w.pattern, id, w.body, key); again.Code != w.taken || !apitest.Replayed(again) {
				t.Errorf("%s: a repeat after that answered status=%d header=%v body=%s, want %d replayed",
					what, again.Code, again.Header(), again.Body.String(), w.taken)
			}
			if after := len(statements.Matching(rule...)); after != read {
				t.Errorf("%s: a request that found its message read the rule %d times, want none", what, after-read)
			}
			var stored int
			if err := rig.Database.Pool.QueryRow(context.Background(), w.stored, id).Scan(&stored); err != nil {
				t.Fatalf("%s: count what the write stored: %v", what, err)
			}
			if stored != 1 {
				t.Errorf("%s: the write is stored %d times, want once", what, stored)
			}
		}
		var kept int
		if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from request_keys where status = 503`).Scan(&kept); err != nil {
			t.Fatalf("count the kept refusals: %v", err)
		}
		if kept != 0 {
			t.Errorf("%s: request_keys keeps %d answers of 503, want none", phase, kept)
		}
	}
	heldRefused := func(phase string) {
		for _, w := range writes {
			what := phase + ": " + callers[len(callers)-1].name + ", " + w.method + " " + w.pattern + " of a message this build holds"
			id := uuid.NewString()
			apitest.SeedExec(t, rig.Database, "a message this build holds, sent to the session", `
				with message as (
					insert into messages (id, author, body, target) values ($1, '{"kind":"user","id":"alice"}', $2, 'session:' || $3::text) returning id
				), node as (
					insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
					select 'message', id::text, 'message', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0, array['person:alice', 'session:' || $3::text]
					from message
				)
				insert into message_deliveries (message_id, attempt, session_id, delivery, state, requested_by)
				select id, 1, $3, 'steer', 'sent', '{"kind":"user","id":"alice"}' from message
			`, id, words, apitest.BrokerTestSession)
			apitest.RequireSessionOfAnotherPersonRefused(t, what, send(callers[len(callers)-1], w.method, w.pattern, id, w.body, ""))
			var stored int
			if err := rig.Database.Pool.QueryRow(context.Background(), w.stored, id).Scan(&stored); err != nil {
				t.Fatalf("%s: count what the write stored: %v", what, err)
			}
			if stored != 0 {
				t.Errorf("%s: the refused write is stored %d times, want none", what, stored)
			}
		}
	}
	keyedByTheLaterBuild := func() {
		for _, w := range writes {
			what := "the later build stored its answer of " + w.method + " " + w.pattern
			id, reply, key := apitest.SeedRelease1Comment(t, rig.Database, nil, nil), apitest.SeedRelease1Comment(t, rig.Database, nil, nil), uuid.NewString()
			testserver.HoldRequestKey(t, rig.Database, apitest.HeldKey{
				Login: apitest.BrokerTestPerson, Key: key, Pattern: w.pattern, Status: &w.taken,
				Request: apitest.JsonRequest(t, w.method, strings.NewReplacer("{id}", id, "{attempt}", "1").Replace(w.pattern), w.body,
					map[string]string{"id": id, "attempt": "1"}),
			})
			kept := `{"id": "` + reply + `", "body": "An answer."}`
			apitest.SeedExec(t, rig.Database, "the later build's stored answer", `
				update request_keys set response = $2, committed_at = now() where idempotency_key = $1
			`, key, []byte(kept))
			keyRow := func() string {
				t.Helper()
				var row string
				if err := rig.Database.Pool.QueryRow(context.Background(), `
					select to_jsonb(k)::text from request_keys k where idempotency_key = $1
				`, key).Scan(&row); err != nil {
					t.Fatalf("%s: read the key: %v", what, err)
				}
				return row
			}
			before := keyRow()
			repeat := send(callers[0], w.method, w.pattern, id, w.body, key)
			if w.stored == takes {
				if repeat.Code != w.taken || !apitest.Replayed(repeat) || repeat.Body.String() != kept {
					t.Errorf("%s: a repeat answered status=%d header=%v body=%s, want the stored answer replayed",
						what, repeat.Code, repeat.Header(), repeat.Body.String())
				}
			} else {
				requireSentOn(what, strings.Split(w.pattern, "/")[2], reply, repeat)
				if header := repeat.Header().Get(contracts.IdempotencyReplayedHeader); header != "" {
					t.Errorf("%s: answered %s %q, though it replays nothing", what, contracts.IdempotencyReplayedHeader, header)
				}
			}
			if after := keyRow(); after != before {
				t.Errorf("%s: a repeat changed the key from %s to %s", what, before, after)
			}
			if w.stored == takes {
				continue
			}
			apitest.SeedExec(t, rig.Database, "the two messages that a server which holds the post has", `
				with post as (
					insert into messages (id, author, body, target) values ($1, '{"kind":"user","id":"alice"}', $3, 'session:' || $4::text) returning id, target
				)
				insert into messages (id, author, body, target, in_reply_to)
				select $2, jsonb_build_object('kind', 'session', 'id', $4::text), 'An answer.', target, id from post
			`, id, reply, words, apitest.BrokerTestSession)
			if again := send(callers[0], w.method, w.pattern, id, w.body, key); again.Code != w.taken || !apitest.Replayed(again) || !strings.Contains(again.Body.String(), reply) {
				t.Errorf("%s: a repeat once the messages are here answered status=%d header=%v body=%s, want %d with the reply, replayed",
					what, again.Code, again.Header(), again.Body.String(), w.taken)
			}
		}
	}
	apitest.WantStatus(t, "the session's broker token proves it for its person",
		rig.Serve(rig.Caller.Presenting(t, http.MethodGet, "/api/v1/whoami", apitest.ScopedToken, nil)), http.StatusOK)
	for _, who := range []struct {
		name, kind, key, loggedCaller string
		caller                        caller
		postStatus                    int
	}{
		{"a personal token naming its own session", "session", apitest.BrokerTestSession, apitest.BrokerTestSession,
			caller{actor: session, present: personal}, http.StatusServiceUnavailable},
		{"a personal token naming an unclaimed session", "session", apitest.SessionPersonUnprovedID, apitest.SessionPersonUnprovedID,
			caller{actor: apitest.NamedSession(apitest.SessionPersonUnprovedID), present: personal}, http.StatusServiceUnavailable},
		{"the shared token naming a session", "session", apitest.BrokerTestSession, apitest.BrokerTestSession,
			callers[2], http.StatusServiceUnavailable},
		{"another person's token naming the session", "token", bob.ID, apitest.SessionPersonOther,
			callers[len(callers)-1], http.StatusNotFound},
	} {
		t.Run("database time/"+who.name, func(t *testing.T) {
			for _, w := range writes {
				if !strings.HasPrefix(w.pattern, "/api/v2/") {
					continue
				}
				for _, target := range []struct {
					name, id string
					status   int
				}{
					{"a later build's post", post, who.postStatus},
					{"a missing message", absent, http.StatusNotFound},
				} {
					t.Run(w.method+" "+w.pattern+"/"+target.name, func(t *testing.T) {
						measured := apitest.MeasureCharges(rig.Handler, logged, charged, who.kind, target.status)
						beforeLines := len(apitest.AccessLines(t, logged))
						request := requestFor(who.caller, w.method, w.pattern, target.id, w.body, "")
						if spent := measured.Send(t, request, who.key); spent.Milliseconds() <= 0 {
							t.Errorf("the request was charged %v, want positive database time", spent)
						}
						apitest.Carries(t, apitest.AccessLines(t, logged)[beforeLines],
							"caller_kind="+who.kind, "caller="+who.loggedCaller)
					})
				}
			}
		})
	}
	walk("no project is private", false)
	heldRefused("no project is private")
	keyed("no project is private", callers[0])
	keyed("no project is private", callers[2])
	keyedByTheLaterBuild()
	unread := rig.Issue(t, apitest.PrivateTestProject, "The issue of a message the session does not read", nil)
	rig.MakePrivate(t)
	walk("a project is private", true)
	hidden := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a message on an issue the session does not read", `
		insert into messages (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)
	`, hidden, unread, words)
	naming := func(id string) (count int) {
		for _, statement := range statements.Matching() {
			if slices.Contains(statement.Args, any(id)) {
				count++
			}
		}
		return count
	}
	for _, w := range writes {
		what := callers[0].name + ", " + w.method + " " + w.pattern + " of a message that it does not read"
		hiddenBefore, absentBefore := naming(hidden), naming(absent)
		requireSame(what, send(callers[0], w.method, w.pattern, hidden, w.body, ""), send(callers[0], w.method, w.pattern, absent, w.body, ""), hidden, absent)
		if ofHidden, ofAbsent := naming(hidden)-hiddenBefore, naming(absent)-absentBefore; ofHidden != ofAbsent || ofAbsent == 0 {
			t.Errorf("%s: %d statements name it and %d name an id no row has, want one count above 0", what, ofHidden, ofAbsent)
		}
	}
	renamed := 0
	for _, route := range core.RoutesAndEntries(testserver.ServedRoutes(rig.Served)) {
		if !route.SendsOnLaterPost {
			continue
		}
		renamed++
		what := route.Method + " " + route.Pattern + " under another name"
		route.Pattern = core.VersionPrefixForTest(route.Version) + "/renamed/{id}"
		request := rig.Caller.Presenting(t, route.Method, core.VersionPrefixForTest(route.Version)+"/renamed/"+post, apitest.ScopedToken, nil)
		request.SetPathValue("id", post)
		actor, human, err := api.ServerOptionalActorForTest(rig.Served, request)
		if err != nil {
			t.Fatalf("%s: read the caller: %v", what, err)
		}
		response := httptest.NewRecorder()
		held := api.ServerHoldToSightForTest(rig.Served, route, func(http.ResponseWriter, *http.Request) { t.Errorf("%s: its handler ran", what) })
		api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, held)(response, core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: human})))
		requireSentOn(what, strings.TrimPrefix(core.VersionPrefixForTest(route.Version), "/api/"), post, response)
	}
	if renamed != len(writes) {
		t.Errorf("%d routes state SendsOnLaterPost, want the %d that take or answer a message", renamed, len(writes))
	}
	keyed("a project is private", callers[0])
}
