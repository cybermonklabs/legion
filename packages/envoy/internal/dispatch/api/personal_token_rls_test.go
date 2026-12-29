package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var personalTokenPatterns = []string{
	"/api/v1/me/agent-tokens", "/api/v1/me/agent-tokens/{id}",
	"/api/v2/me/agent-tokens", "/api/v2/me/agent-tokens/{id}",
	"/api/v1/me/answers", "/api/v2/me/answers",
	"/api/v1/me/agreements", "/api/v1/asks/{id}/agreement",
}

type personalTokenRig struct {
	accessFixture
	served *server
}

func newPersonalTokenRig(t *testing.T) personalTokenRig {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	for _, person := range []string{accessOwner, accessFull} {
		seedMember(t, database, deps, person, "full", "")
	}
	seedExec(t, database, "close the token tables to requests",
		`revoke all on agent_tokens, agent_read_tokens from dispatch_app`)
	return personalTokenRig{accessFixture: accessFixture{handler: handler, database: database, deps: deps}, served: served}
}

func (rig personalTokenRig) on(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	deps := rig.deps
	deps.Store = database
	requests := map[string]apiRoute{}
	for _, route := range directServer(deps).routes() {
		requests[route.Method+" "+route.Pattern] = route
	}
	seeing := func(name string, r *http.Request) *http.Request {
		viewer, err := rig.served.callerViewer(r)
		if err != nil {
			t.Errorf("read what the caller of %s sees: %v", name, err)
			return r
		}
		return r.WithContext(store.WithViewer(r.Context(), store.Viewer{
			Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
		}))
	}
	mux := http.NewServeMux()
	mux.Handle("/", rig.handler)
	for _, route := range rig.served.routes() {
		if !slices.Contains(personalTokenPatterns, route.Pattern) {
			continue
		}
		name := route.Method + " " + route.Pattern
		request := requests[name]
		route.Handler = func(w http.ResponseWriter, r *http.Request) { request.Handler(w, seeing(name, r)) }
		if authorize := request.AuthorizeStoredSuccess; authorize != nil {
			route.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) bool {
				return authorize(w, seeing(name, r), stored)
			}
		}
		mux.HandleFunc(name, rig.served.routeHandler(route))
	}
	return mux
}

func (rig personalTokenRig) onRequests(t *testing.T) http.Handler {
	t.Helper()
	return rig.on(t, storetest.Request(t, rig.database))
}

func (rig personalTokenRig) hideContentOfUnseenIssues(t *testing.T) {
	t.Helper()
	seedExec(t, rig.database, "hide the asks of unseen issues, and the marks and answers on them", `
		alter table asks enable row level security;
		create policy asks_of_seen_issues on asks to dispatch_app
			using (issue_key is null or exists (select from issues where issues.key = asks.issue_key));
		alter table answer_agreements enable row level security;
		create policy marks_on_seen_asks on answer_agreements to dispatch_app
			using (exists (select from asks where asks.id = answer_agreements.ask_id));
		alter table person_answers enable row level security;
		create policy answers_to_seen_asks on person_answers to dispatch_app
			using (exists (select from asks where asks.id = person_answers.ask_id));
	`)
}

func (rig personalTokenRig) askOf(t *testing.T, issue, person string) string {
	t.Helper()
	ask := openAskAs(t, rig.handler, issue, "session-asking", "Which transport?")
	handAskOn(t, rig.handler, ask, person, accessOwner)
	return ask
}

func (rig personalTokenRig) admit(t *testing.T, project, person string) {
	t.Helper()
	accessWrite(t, rig.database, "name "+person+" on "+project+"'s access list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.deps.Events, project, access.PrincipalPerson, person, model.Actor{Kind: "user", ID: accessOwner})
		return err
	})
}

func missingTokenCode(version string) string {
	if version == "/api/v2" {
		return "AGENT_TOKEN_NOT_FOUND"
	}
	return "NOT_FOUND"
}

func mintTokenListing(t *testing.T, handler http.Handler, path, name string, projects ...string) agentTokenResponse {
	t.Helper()
	minted := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
		"name": name, "projects": projects, "scopes": []string{model.ScopePerson, model.ScopeApprove},
	}, accessFull)
	requireTaken(t, "mint "+name, minted, http.StatusCreated)
	return decodeBody[agentTokenResponse](t, minted)
}

func requireSameAnswer(t *testing.T, owner, requests http.Handler, path, login string) {
	t.Helper()
	want := dispatchRequest(t, owner, http.MethodGet, path, nil, login)
	got := dispatchRequest(t, requests, http.MethodGet, path, nil, login)
	if want.Code != http.StatusOK || got.Code != want.Code || got.Body.String() != want.Body.String() {
		t.Fatalf("with every project public, %s answers a request %d %s, want the owner's %d %s", path, got.Code, got.Body, want.Code, want.Body)
	}
}

func TestAPersonManagesTheirOwnTokensAlone(t *testing.T) {
	t.Parallel()
	for _, version := range tokenRouteVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newPersonalTokenRig(t)
			handler, path := rig.onRequests(t), version+"/me/agent-tokens"
			missing := missingTokenCode(version)
			mint := func() (int, string, agentTokenResponse) {
				response := keyedRequest(t, handler, http.MethodPost, path, map[string]any{"name": "writer"}, accessFull, "mint-the-writer")
				return response.Code, response.Body.String(), decodeBody[agentTokenResponse](t, response)
			}
			status, body, writer := mint()
			if status != http.StatusCreated || !slices.Equal(writer.Scopes, []string{model.ScopePerson, model.ScopeApprove}) {
				t.Fatalf("mint the writer: %d %s", status, body)
			}
			if status, body, _ := mint(); status != http.StatusConflict || strings.Contains(body, writer.Token) {
				t.Fatalf("repeat the keyed mint: %d %s, want 409 without the token", status, body)
			}
			expires := databaseNow(t, rig.database.Pool).Add(24 * time.Hour)
			reader := mintTokenAt(t, handler, path, accessFull, "reader", []string{model.ScopeRead}, &expires)
			other := mintTokenAt(t, handler, path, accessOwner, "other", []string{model.ScopePerson}, nil)

			listed := listedTokens(t, handler, version, accessFull)
			if len(listed) != 2 || listed[0].ID != reader.ID || !listed[0].ExpiresAt.Equal(expires) || listed[1].ID != writer.ID {
				t.Fatalf("listed tokens = %+v, want the person's reader and writer alone", listed)
			}

			patch := func(id string, scopes ...string) (int, string) {
				response := dispatchRequest(t, handler, http.MethodPatch, path+"/"+id, map[string]any{"scopes": scopes}, accessFull)
				return response.Code, response.Body.String()
			}
			if status, body := patch(writer.ID, model.ScopePerson); status != http.StatusOK {
				t.Fatalf("narrow the writer: %d %s", status, body)
			}
			if got := listedToken(t, handler, version, accessFull, writer.ID); !slices.Equal(got.Scopes, []string{model.ScopePerson}) {
				t.Fatalf("the narrowed writer holds %v, want person", got.Scopes)
			}
			requireAgreementRefusal(t, "change a read-only token", dispatchRequest(t, handler, http.MethodPatch, path+"/"+reader.ID,
				map[string]any{"scopes": []string{model.ScopePerson}}, accessFull), http.StatusBadRequest, "TOKEN_SCOPES_INPUT")
			for what, id := range map[string]string{"another person's token": other.ID, "no token": missingResult} {
				requireAgreementRefusal(t, "change "+what, dispatchRequest(t, handler, http.MethodPatch, path+"/"+id,
					map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}, accessFull), http.StatusNotFound, missing)
				requireAgreementRefusal(t, "revoke "+what, dispatchRequest(t, handler, http.MethodDelete, path+"/"+id, nil, accessFull),
					http.StatusNotFound, missing)
			}

			for _, token := range []agentTokenResponse{writer, reader} {
				requireTaken(t, "revoke "+token.Name, dispatchRequest(t, handler, http.MethodDelete, path+"/"+token.ID, nil, accessFull), http.StatusNoContent)
				requireAgreementRefusal(t, "act through the revoked "+token.Name,
					agentRequest(t, handler, http.MethodGet, path, nil, token.Token), http.StatusUnauthorized, "TOKEN_REVOKED")
			}
			kept := listedToken(t, handler, version, accessOwner, other.ID)
			if kept.RevokedAt != nil || !slices.Equal(kept.Scopes, other.Scopes) {
				t.Fatalf("the other person's token = %+v, want it as it was minted", kept)
			}
		})
	}
}

func TestATokenListsOnlyProjectsItsMakerSees(t *testing.T) {
	t.Parallel()
	rig := newPersonalTokenRig(t)
	rig.project(t, "OPEN")
	rig.project(t, "PRIV")
	rig.makePrivate(t, "PRIV")
	seedMember(t, rig.database, rig.deps, accessRestricted, "restricted", "OPEN")
	handler := rig.onRequests(t)
	for _, row := range []struct {
		maker    string
		projects []string
		refusal  string
	}{
		{accessOwner, []string{"PRIV"}, ""},
		{accessFull, []string{"OPEN"}, ""},
		{accessFull, []string{"PRIV"}, "TOKEN_PROJECTS_INPUT"},
		{accessRestricted, []string{"OPEN"}, ""},
		{accessRestricted, []string{"PRIV"}, "TOKEN_PROJECTS_INPUT"},
		{accessRestricted, nil, "PROJECTS_REQUIRED"},
	} {
		for _, version := range tokenRouteVersions {
			what := row.maker + " mints a token that lists " + strings.Join(row.projects, ",") + " on " + version
			response := dispatchRequest(t, handler, http.MethodPost, version+"/me/agent-tokens",
				map[string]any{"name": what, "projects": row.projects, "scopes": []string{model.ScopePerson}}, row.maker)
			if row.refusal != "" {
				requireAgreementRefusal(t, what, response, http.StatusBadRequest, row.refusal)
				continue
			}
			requireTaken(t, what, response, http.StatusCreated)
			if got := decodeBody[createAgentTokenResponse](t, response).Projects; !slices.Equal(got, row.projects) {
				t.Errorf("%s: it lists %v", what, got)
			}
		}
	}
}

func TestAnAnswerCarriesTheScopesOfItsReadersOwnTokenAlone(t *testing.T) {
	t.Parallel()
	rig := newPersonalTokenRig(t)
	open, private := rig.project(t, "OPEN"), rig.project(t, "PRIV")
	scopes := []string{model.ScopePerson, model.ScopeApprove}
	own := mintPersonalToken(t, rig.handler, accessFull, "own", scopes)
	other := mintPersonalToken(t, rig.handler, accessOwner, "other", scopes)
	answered := func(issue string) string {
		ask := rig.askOf(t, issue, accessFull)
		tokenAnswer(t, rig.handler, ask, own.Token, "session-answering", "Yes")
		return ask
	}
	openAsk, privateAsk, foreignAsk := answered(open), answered(private), answered(open)
	seedExec(t, rig.database, "record the answers without scopes",
		`update events set actor = actor #- '{act,scopes}' where type = 'ask.answered'`)
	seedExec(t, rig.database, "record another person's token on an answer",
		`update events set actor = jsonb_set(actor, '{act,token_id}', to_jsonb($2::text)) where type = 'ask.answered' and payload->>'id' = $1`,
		foreignAsk, other.ID)
	owner, requests := rig.on(t, rig.database), rig.onRequests(t)
	const named, unnamed = "/api/v1/me/answers", "/api/v2/me/answers"
	paths := []string{named, unnamed}
	for _, path := range paths {
		requireSameAnswer(t, owner, requests, path, accessFull)
	}
	rig.hideContentOfUnseenIssues(t)
	requireAnswers := func(what string, want map[string][]string) {
		t.Helper()
		for _, path := range paths {
			response := dispatchRequest(t, requests, http.MethodGet, path, nil, accessFull)
			requireTaken(t, what+", "+path, response, http.StatusOK)
			page := decodeBody[struct {
				Rows, Items []doneRow
				Total       int
			}](t, response)
			rows := slices.Concat(page.Rows, page.Items)
			if page.Total != len(want) || len(rows) != len(want) {
				t.Fatalf("%s, %s: %d rows and a total of %d, want %d: %+v", what, path, len(rows), page.Total, len(want), rows)
			}
			for _, row := range rows {
				held, listed := want[row.AskID]
				if !listed {
					t.Fatalf("%s, %s lists ask %s, want %v", what, path, row.AskID, want)
				}
				if path == named {
					requireThroughToken(t, what, row, "session-answering", "own", held)
				}
			}
		}
	}
	every := map[string][]string{openAsk: scopes, privateAsk: scopes, foreignAsk: {}}
	requireAnswers("with every project public", every)
	rig.makePrivate(t, "PRIV")
	requireAnswers("to a reader who does not see the private project", map[string][]string{openAsk: scopes, foreignAsk: {}})
	rig.admit(t, "PRIV", accessFull)
	requireAnswers("to a reader who sees the private project", every)
	rig.makeRestricted(t, accessFull)
	for _, path := range paths {
		requireAgreementRefusal(t, "a limited member reads "+path, dispatchRequest(t, requests, http.MethodGet, path, nil, accessFull),
			http.StatusForbidden, "RESTRICTED_MEMBER")
	}
}

func TestAnAgreementNamesItsReadersOwnTokenAlone(t *testing.T) {
	t.Parallel()
	rig := newPersonalTokenRig(t)
	open, private := rig.project(t, "OPEN"), rig.project(t, "PRIV")
	scopes := []string{model.ScopePerson, model.ScopeApprove}
	own := mintPersonalToken(t, rig.handler, accessFull, "own", scopes)
	other := mintPersonalToken(t, rig.handler, accessOwner, "other", scopes)
	owner, requests := rig.on(t, rig.database), rig.onRequests(t)
	rig.hideContentOfUnseenIssues(t)
	const session = "session-agreeing"
	asks := map[int64]string{}
	marked := func(issue string) int64 {
		ask := rig.askOf(t, issue, accessFull)
		browserAnswer(t, rig.handler, ask, accessFull, "Yes", nil)
		event := answerEventIDsOf(t, rig.database, ask)[0]
		asks[event] = ask
		mark := tokenMarks(t, requests, own.Token, session, ask, event, true)
		requireMadeThrough(t, "the mark as the route answers it", mark.ThroughToken, session, "own")
		return event
	}
	openMark, privateMark, foreignMark := marked(open), marked(private), marked(open)
	seedExec(t, rig.database, "record another person's token on a mark",
		`update answer_agreements set token_id = $2 where answer_event_id = $1`, foreignMark, other.ID)
	requireSameAnswer(t, owner, requests, "/api/v1/me/agreements", accessFull)
	requireMarks := func(what string, want map[int64]string) {
		t.Helper()
		page := agreementsOf(t, requests, accessFull, "")
		if page.Total != len(want) || len(page.Rows) != len(want) {
			t.Fatalf("%s: %d marks and a total of %d, want %d: %+v", what, len(page.Rows), page.Total, len(want), page.Rows)
		}
		for event, name := range want {
			requireMadeThrough(t, what, markOf(t, page, event).ThroughToken, session, name)
		}
	}
	every := map[int64]string{openMark: "own", privateMark: "own", foreignMark: ""}
	requireMarks("with every project public", every)
	rig.makePrivate(t, "PRIV")
	requireMarks("to a reader who does not see the private project", map[int64]string{openMark: "own", foreignMark: ""})
	requireAgreementRefusal(t, "a mark on an unseen ask", putAgreement(t, requests, accessFull, asks[privateMark], privateMark, true),
		http.StatusNotFound, "NOT_FOUND")
	rig.admit(t, "PRIV", accessFull)
	requireMarks("to a reader who sees the private project", every)
	requireTaken(t, "revoke the token", dispatchRequest(t, requests, http.MethodDelete, "/api/v1/me/agent-tokens/"+own.ID, nil, accessFull), http.StatusNoContent)
	requireMarks("after the token is revoked", every)
	rig.makeRestricted(t, accessFull)
	requireAgreementRefusal(t, "a limited member reads their agreements",
		dispatchRequest(t, requests, http.MethodGet, "/api/v1/me/agreements", nil, accessFull), http.StatusForbidden, "RESTRICTED_MEMBER")
}

func TestATokenReachesNoTokenThatListsAProjectItDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, version := range tokenRouteVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newPersonalTokenRig(t)
			for _, project := range []string{"OPEN", "PRIV", "GONE"} {
				rig.project(t, project)
			}
			handler, path := rig.onRequests(t), version+"/me/agent-tokens"
			missing := missingTokenCode(version)
			mint := func(name string, projects ...string) agentTokenResponse {
				t.Helper()
				return mintTokenListing(t, handler, path, name, projects...)
			}
			narrow, public, wide := mint("narrow"), mint("public", "OPEN"), mint("wide", "OPEN", "PRIV")
			spare, stale := mint("spare", "PRIV"), mint("stale", "GONE")
			seedExec(t, rig.database, "name a project that is no more on a token", `update agent_tokens set projects = '{NOWHERE}' where id = $1`, stale.ID)
			call := func(token, method, id string) *httptest.ResponseRecorder {
				var body any
				target := path
				if id != "" {
					target += "/" + id
				}
				if method == http.MethodPatch {
					body = map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}
				}
				if token == "" {
					return dispatchRequest(t, handler, method, target, body, accessFull)
				}
				return agentRequest(t, handler, method, target, body, token)
			}
			lists := func(when, token string, want ...agentTokenResponse) {
				t.Helper()
				answer := call(token, http.MethodGet, "")
				requireTaken(t, when, answer, http.StatusOK)
				var got, names []string
				for _, row := range tokenRowsOf(t, version, answer) {
					got = append(got, row.Name)
				}
				for _, token := range want {
					names = append(names, token.Name)
				}
				slices.Sort(got)
				slices.Sort(names)
				if !slices.Equal(got, names) {
					t.Errorf("%s: it lists %v, want %v", when, got, names)
				}
			}
			refused := func(when, token string, target agentTokenResponse) {
				t.Helper()
				for _, method := range []string{http.MethodPatch, http.MethodDelete} {
					requireAgreementRefusal(t, when+": "+method+" "+target.Name, call(token, method, target.ID), http.StatusNotFound, missing)
				}
			}
			changes := func(when, token string, target agentTokenResponse) {
				t.Helper()
				requireTaken(t, when+": PATCH "+target.Name, call(token, http.MethodPatch, target.ID), http.StatusOK)
			}

			lists("the narrow token with every project public", narrow.Token, narrow, public, wide, spare, stale)
			changes("with every project public", narrow.Token, stale)

			rig.makePrivate(t, "PRIV")
			rig.admit(t, "PRIV", accessFull)
			lists("the narrow token beside a private project", narrow.Token, narrow, public)
			refused("the narrow token beside a private project", narrow.Token, wide)
			refused("the narrow token beside a private project", narrow.Token, stale)
			changes("the narrow token beside a private project", narrow.Token, public)
			lists("the wide token beside a private project", wide.Token, narrow, public, wide, spare)
			changes("the wide token beside a private project", wide.Token, spare)
			requireTaken(t, "the wide token revokes the spare one", call(wide.Token, http.MethodDelete, spare.ID), http.StatusNoContent)

			accessWrite(t, rig.database, "take PRIV from its reader", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, "PRIV", access.PrincipalPerson, accessFull, model.Actor{Kind: "user", ID: accessOwner})
				return err
			})
			lists("the wide token after its person lost the project", wide.Token, narrow, public, wide)
			lists("the person after they lost the project", "", narrow, public, wide, spare, stale)
			requireTaken(t, "the wide token revokes itself", call(wide.Token, http.MethodDelete, wide.ID), http.StatusNoContent)
			requireTaken(t, "the person revokes a token whose project is no more", call("", http.MethodDelete, stale.ID), http.StatusNoContent)
			if row := listedToken(t, handler, version, accessFull, wide.ID); row.RevokedAt == nil {
				t.Errorf("the wide token revoked itself and stays live: %+v", row)
			}
		})
	}
}

func TestARepeatedTokenWriteGivesItsStoredAnswerOnlyWithinReach(t *testing.T) {
	t.Parallel()
	for _, version := range tokenRouteVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := newPersonalTokenRig(t)
			rig.project(t, "PRIV")
			handler, path := rig.onRequests(t), version+"/me/agent-tokens"
			missing := missingTokenCode(version)
			narrow, wide, spare := mintTokenListing(t, handler, path, "narrow"), mintTokenListing(t, handler, path, "wide", "PRIV"), mintTokenListing(t, handler, path, "spare", "PRIV")
			rig.makePrivate(t, "PRIV")
			rig.admit(t, "PRIV", accessFull)
			whole, narrowed := []string{model.ScopePerson, model.ScopeApprove}, []string{model.ScopePerson}
			send := func(token, method, key string, scopes []string) *httptest.ResponseRecorder {
				t.Helper()
				login := ""
				if token == "" {
					login = accessFull
				}
				var body any
				if scopes != nil {
					body = map[string]any{"scopes": scopes}
				}
				request := newDispatchRequest(t, method, path+"/"+spare.ID, body, login)
				if token != "" {
					request.Header.Set("Authorization", "Bearer "+token)
				}
				if key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			for _, writer := range []struct{ name, token string }{{"the wide token", wide.Token}, {"the person", ""}} {
				key := "narrow-the-spare-token-as-" + strings.ReplaceAll(writer.name, " ", "-")
				written := send(writer.token, http.MethodPatch, key, narrowed)
				requireTaken(t, writer.name+" changes the spare token", written, http.StatusOK)
				requireTaken(t, "change it once more without a key", send("", http.MethodPatch, "", whole), http.StatusOK)
				requireAgreementRefusal(t, "the narrow token repeats the write of "+writer.name, send(narrow.Token, http.MethodPatch, key, narrowed), http.StatusNotFound, missing)
				repeated := send(writer.token, http.MethodPatch, key, narrowed)
				if repeated.Code != http.StatusOK || repeated.Header().Get(contracts.IdempotencyReplayedHeader) == "" || repeated.Body.String() != written.Body.String() {
					t.Errorf("%s repeats its write: %d %s, want the stored %s", writer.name, repeated.Code, repeated.Body, written.Body)
				}
				if got := listedToken(t, handler, version, accessFull, spare.ID).Scopes; !slices.Equal(got, whole) {
					t.Errorf("after %s repeated its write the spare token holds %v, want %v", writer.name, got, whole)
				}
			}
			if version != "/api/v2" {
				return
			}
			const key = "revoke-the-spare-token"
			requireTaken(t, "the wide token revokes the spare one", send(wide.Token, http.MethodDelete, key, nil), http.StatusNoContent)
			requireAgreementRefusal(t, "the narrow token repeats the revoke", send(narrow.Token, http.MethodDelete, key, nil), http.StatusNotFound, missing)
			requireTaken(t, "the wide token repeats its revoke", send(wide.Token, http.MethodDelete, key, nil), http.StatusNoContent)
		})
	}
}
