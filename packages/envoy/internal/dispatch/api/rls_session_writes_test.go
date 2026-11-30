package api

// rls_session_writes_test.go holds the write rows, W1-W8, of
// TestOutboxAndRoutesWithholdFromHiddenSessions: a write that gives a session work of an issue,
// or sends it an item, is refused 403 SESSION_OUTSIDE_PROJECT when the session does not see the
// issue's project, and 503 ENVOY_UNAVAILABLE when the verdict depends on a listener list that has
// expired and the listener does not answer the refresh. The outbox's rows of the same test name
// are package outbox's (rls_withhold_test.go).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The sessions the write rows name.
const (
	// writesOutside is a session tied to rlsMember, who sees rlsOpen and not rlsHush: it sees
	// rlsOpen alone, and holds the role reviewer.
	writesOutside = "ses_writes_outside"
	// writesListed is a session tied to nobody whose listener list names rlsHush: it sees rlsHush
	// while the stored listener answer that lists it has not expired.
	writesListed = "ses_writes_listed"
	// writesRole is the role writesOutside holds.
	writesRole = "reviewer"
	// writesTied is the session a broker-issued token of rlsListed's names: nothing but that
	// token's requests ties it to anybody.
	writesTied = "ses_writes_tied"
	// writesTokenListed is the session of W8's broker-issued tokens, which act for rlsMember and
	// which no listener lists: the list of its latest-expiring token decides which private
	// projects it sees.
	writesTokenListed = "ses_writes_token_listed"
)

// writesSessions is the stand-in listener's record of the two sessions, live and taking btw.
const writesSessions = `[` +
	`{"session_id":"` + writesOutside + `","title":"Bob's agent","capabilities":["btw","steer"],"roles":["` + writesRole + `"]},` +
	`{"session_id":"` + writesListed + `","title":"An agent of nobody's","capabilities":["btw","steer"],"projects":["` + rlsHush + `"]}]`

// writesListener is a stand-in Envoy listener: it serves the two sessions' records, their list
// (GET /v1/sessions, 503 while silent, as a listener that does not answer), the role's holder,
// and records every send it is asked to make.
type writesListener struct {
	mu     sync.Mutex
	silent bool
	sends  []string
}

func newWritesListener(t *testing.T) (*httptest.Server, *writesListener) {
	t.Helper()
	state := &writesListener{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, writesSessions, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			state.mu.Lock()
			silent := state.silent
			state.mu.Unlock()
			if silent {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(writesSessions))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/"+writesRole:
			_, _ = w.Write([]byte(`{"role":"` + writesRole + `","holder":"` + writesOutside + `","title":"Bob's agent","capabilities":["btw","steer"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode a send: %v", err)
			}
			state.mu.Lock()
			state.sends = append(state.sends, request.TargetSession)
			state.mu.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"envelope-` + request.TargetSession + `","recipient":"` + request.TargetSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, state
}

// silence makes the listener's session list answer 503 from now on.
func (l *writesListener) silence() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.silent = true
}

// sent is how many sends the listener was asked to make.
func (l *writesListener) sent() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.sends)
}

// writesWorld is the write rows' server, its listener, and each project's first issue.
type writesWorld struct {
	*rlsServer
	listener *writesListener
	issue    map[string]string
}

// newWritesWorld builds the write rows' world: with public, the deployment with no private
// project and no limited member (rlsOwner and rlsMember, rlsOpen), and otherwise the people of
// rls_world_test.go with rlsOpen and rlsHush, rlsHush private. writesOutside is tied to rlsMember.
func newWritesWorld(t *testing.T, public bool) *writesWorld {
	t.Helper()
	database := storetest.Open(t)
	projects := []string{rlsOpen}
	if public {
		seedPeople(t, database, rlsOwner, rlsMember)
	} else {
		seedRLSPeople(t, database)
		projects = append(projects, rlsHush)
	}
	if _, err := database.Pool.Exec(context.Background(), `insert into session_owners (session_id, login) values ($1, $2)`, writesOutside, rlsMember); err != nil {
		t.Fatalf("tie %s to %s: %v", writesOutside, rlsMember, err)
	}
	world := newWritesServer(t, database, rlsServerConfig{}, projects...)
	if !public {
		makeRLSPrivate(t, database, world.deps.Events, rlsHush)
	}
	world.awaitWork(t)
	return world
}

// newWritesServer is a write rows' server on database, built with config and the stand-in
// listener, with each of projects made by rlsOwner with its first issue.
func newWritesServer(t *testing.T, database *store.Store, config rlsServerConfig, projects ...string) *writesWorld {
	t.Helper()
	server, listener := newWritesListener(t)
	config.envoyURL = server.URL
	world := &writesWorld{rlsServer: newRLSServer(t, database, config), listener: listener, issue: map[string]string{}}
	for _, project := range projects {
		world.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
		world.issue[project] = createdIssue(t, "file "+project+"'s issue", world.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The " + rlsWord[project] + " issue",
		})).Key
	}
	return world
}

// tiedWritesWorld is W7's world: the people of rls_world_test.go, and the public projects rlsOpen,
// which lists nobody, and rlsList, which lists rlsListed, a limited member; the stand-in broker
// answers token as a token of rlsListed's own naming writesTied, bound to caller's key. No row ties
// writesTied to anybody. statements is every statement of the server's system store.
type tiedWritesWorld struct {
	*writesWorld
	caller     *brokerCaller
	token      string
	statements *storetest.StatementRecorder
}

func newTiedWritesWorld(t *testing.T) *tiedWritesWorld {
	t.Helper()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	broker, statements := ciphertokentest.NewStubBroker(t), &storetest.StatementRecorder{}
	world := newWritesServer(t, database, rlsServerConfig{broker: broker, system: storetest.TracedStore(t, database, statements)}, rlsOpen, rlsList)
	listOnProject(t, database, rlsList, "person", rlsListed)
	world.awaitWork(t)
	caller := newBrokerCaller(t)
	answer := personScopedTokenAnswer(caller.jkt)
	answer.Session, answer.Person = writesTied, rlsListed
	const token = "a-broker-token-of-liams-session"
	broker.Says(token, answer)
	return &tiedWritesWorld{writesWorld: world, caller: caller, token: token, statements: statements}
}

// tieWrites is how many statements of the system store wrote a session's tie (access.TieSession).
func (w *tiedWritesWorld) tieWrites() int {
	count := 0
	for _, statement := range w.statements.Statements() {
		if strings.Contains(statement, "insert into session_owners") {
			count++
		}
	}
	return count
}

// tokenListWritesWorld is W8's world: the people of rls_world_test.go, rlsOpen, public, and
// rlsHush, private, whose list names rlsMember, a full member, so he sees both. The stand-in broker
// answers two tokens of rlsMember's own naming writesTokenListed, bound to caller's key:
// listingOpen, whose list is [rlsOpen] and which expires in an hour, and listingHush, whose list
// is [rlsHush] and which expires an hour later. The listener's answer does not list
// writesTokenListed.
type tokenListWritesWorld struct {
	*writesWorld
	caller                   *brokerCaller
	listingOpen, listingHush string
}

func newTokenListWritesWorld(t *testing.T) *tokenListWritesWorld {
	t.Helper()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	broker := ciphertokentest.NewStubBroker(t)
	world := newWritesServer(t, database, rlsServerConfig{broker: broker}, rlsOpen, rlsHush)
	makeRLSPrivate(t, database, world.deps.Events, rlsHush)
	listOnProject(t, database, rlsHush, "person", rlsMember)
	world.awaitWork(t)
	caller := newBrokerCaller(t)
	listing := func(token string, life time.Duration, projects ...string) string {
		answer := personScopedTokenAnswer(caller.jkt)
		answer.Session, answer.Person, answer.Projects = writesTokenListed, rlsMember, projects
		answer.ExpiresAt = time.Now().Add(life).Unix()
		broker.Says(token, answer)
		return token
	}
	return &tokenListWritesWorld{
		writesWorld: world, caller: caller,
		listingOpen: listing("a-broker-token-of-bobs-listing-open", time.Hour, rlsOpen),
		listingHush: listing("a-broker-token-of-bobs-listing-hush", 2*time.Hour, rlsHush),
	}
}

// whoamiUnder makes one request under token, presented by caller, failing t unless it answers 200:
// a request that records what the token says of its session (recordSessionToken).
func (w *writesWorld) whoamiUnder(t *testing.T, caller *brokerCaller, token string) {
	t.Helper()
	if whoami := w.serve(t, caller.presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)); whoami.Code != http.StatusOK {
		t.Fatalf("whoami under %s: %d %s, want 200", token, whoami.Code, cutBody(whoami.Body.String()))
	}
}

// text is the one text a statement answers.
func (w *writesWorld) text(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var text string
	if err := w.database.Pool.QueryRow(context.Background(), sql, args...).Scan(&text); err != nil {
		t.Fatalf("read %q: %v", sql, err)
	}
	return text
}

// ask is a new ask of rlsOwner's on project's issue.
func (w *writesWorld) ask(t *testing.T, project string) string {
	t.Helper()
	return decodeBody[model.Ask](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/asks", map[string]any{
		"question": "Who works this?", "options": []map[string]string{{"label": "Me"}, {"label": "Not me"}},
	}, http.StatusCreated)).ID
}

// ownerToken is a personal token of rlsOwner's holding the person scope whose list names
// projects (agent_tokens.projects): an agent of hers, which names in a body the session it writes
// as.
func (w *writesWorld) ownerToken(t *testing.T, projects ...string) string {
	t.Helper()
	token := personalTokenOwnedBy(t, w.database, rlsOwner, model.ScopePerson)
	if projects == nil {
		projects = []string{}
	}
	if _, err := w.database.Pool.Exec(context.Background(), `update agent_tokens set projects = $2 where id = $1::uuid`,
		personalTokenID(t, w.database, token), projects); err != nil {
		t.Fatalf("write the token's list %v: %v", projects, err)
	}
	return token
}

// sessionWrite is one write that gives a session work of project's issue or sends it an item.
type sessionWrite struct {
	what string
	// send makes the write on project's issue, naming session.
	send func(t *testing.T, project, session string) *httptest.ResponseRecorder
	// ok is the status the write answers when the session sees the project.
	ok int
	// written reads whether the write left the session's work or item on project's issue.
	written func(t *testing.T, project, session string) bool
}

// sessionWriteKind names one write the rows make.
type sessionWriteKind int

const (
	// writeRoute routes the issue to the session.
	writeRoute sessionWriteKind = iota
	// writeFollower adds the session to the followers of an ask on the issue.
	writeFollower
	// writeClaim claims the issue in the session's name.
	writeClaim
	// writeSessionMention mentions the session in a comment on the issue.
	writeSessionMention
	// writeRoleMention mentions a role the session holds in a comment on the issue.
	writeRoleMention
	// writeMessage sends the session a targeted message on the issue.
	writeMessage
	// sessionWriteKinds is how many kinds of write there are.
	sessionWriteKinds
)

// writeOf is the write of kind, on w.
func (w *writesWorld) writeOf(t *testing.T, kind sessionWriteKind) sessionWrite {
	t.Helper()
	mention := func(target string) func(t *testing.T, project, session string) *httptest.ResponseRecorder {
		return func(t *testing.T, project, _ string) *httptest.ResponseRecorder {
			return w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/comments", map[string]any{
				"body": "Over to " + target + ".", "mentions": []map[string]string{{"target": target}}, "delivery": "btw",
			})
		}
	}
	mentioned := func(target string) func(t *testing.T, project, _ string) bool {
		return func(t *testing.T, project, _ string) bool {
			return w.text(t, `select exists (select 1 from comments where issue_key = $1 and body = $2)::text`, w.issue[project], "Over to "+target+".") == "true"
		}
	}
	switch kind {
	case writeRoute:
		return sessionWrite{
			what: "a session route on the issue", ok: http.StatusOK,
			send: func(t *testing.T, project, session string) *httptest.ResponseRecorder {
				return w.as(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+w.issue[project], map[string]any{"route": "session:" + session})
			},
			written: func(t *testing.T, project, session string) bool {
				return w.text(t, `select (coalesce(route, '') = $2)::text from issues where key = $1`, w.issue[project], "session:"+session) == "true"
			},
		}
	case writeFollower:
		asks := map[string]string{}
		for project := range w.issue {
			asks[project] = w.ask(t, project)
		}
		return sessionWrite{
			what: "a follower added on the issue's ask", ok: http.StatusNoContent,
			send: func(t *testing.T, project, session string) *httptest.ResponseRecorder {
				return w.as(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+asks[project]+"/followers/"+session, nil)
			},
			written: func(t *testing.T, project, session string) bool {
				return w.text(t, `select exists (select 1 from ask_followers where ask_id = $1 and session_id = $2)::text`, asks[project], session) == "true"
			},
		}
	case writeClaim:
		// The claim's writer is an agent of rlsOwner's whose list names every private project, so
		// it sees the issue it claims on either side of the session's sight.
		var listed []string
		if _, private := w.issue[rlsHush]; private {
			listed = append(listed, rlsHush)
		}
		token := w.ownerToken(t, listed...)
		return sessionWrite{
			what: "a claim made in the session's name", ok: http.StatusOK,
			send: func(t *testing.T, project, session string) *httptest.ResponseRecorder {
				return w.bearer(t, token, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/claim", map[string]any{
					"actor": map[string]any{"kind": "session", "id": session},
				})
			},
			written: func(t *testing.T, project, session string) bool {
				return w.text(t, `select (coalesce(claimed_by ->> 'id', '') = $2)::text from issues where key = $1`, w.issue[project], session) == "true"
			},
		}
	case writeSessionMention:
		return sessionWrite{
			what: "a comment's mention of the session", ok: http.StatusCreated,
			send: func(t *testing.T, project, session string) *httptest.ResponseRecorder {
				return mention("session:"+session)(t, project, session)
			},
			written: func(t *testing.T, project, session string) bool {
				return mentioned("session:"+session)(t, project, session)
			},
		}
	case writeRoleMention:
		return sessionWrite{
			what: "a comment's mention of a role the session holds", ok: http.StatusCreated,
			send: mention("role:" + writesRole), written: mentioned("role:" + writesRole),
		}
	case writeMessage:
		return sessionWrite{
			what: "a targeted message to the session", ok: http.StatusCreated,
			send: func(t *testing.T, project, session string) *httptest.ResponseRecorder {
				return w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+w.issue[project]+"/messages", map[string]any{
					"body": "A note for " + session + ".", "target": "session:" + session, "delivery": "btw",
				})
			},
			written: func(t *testing.T, project, session string) bool {
				return w.text(t, `select exists (select 1 from messages where issue_key = $1 and target = $2)::text`, w.issue[project], "session:"+session) == "true"
			},
		}
	}
	t.Fatalf("no write is of kind %d", kind)
	return sessionWrite{}
}

// requireRefusedOutside is requireRefusedFrom for writesOutside, which does not see rlsHush and
// sees rlsOpen.
func (w *writesWorld) requireRefusedOutside(t *testing.T, write sessionWrite) {
	t.Helper()
	w.requireRefusedFrom(t, write, writesOutside, rlsHush, rlsOpen)
}

// requireRefusedFrom fails t unless write, on hidden's issue and naming session, is refused 403
// SESSION_OUTSIDE_PROJECT with nothing written and nothing sent (requireRefused), and the same
// write on seen's issue, which the session sees, is made (requireMade): the control in the same
// run.
func (w *writesWorld) requireRefusedFrom(t *testing.T, write sessionWrite, session, hidden, seen string) {
	t.Helper()
	w.requireRefused(t, write, session, hidden)
	w.requireMade(t, write, session, seen)
}

// requireRefused fails t unless write, on hidden's issue and naming session, is refused 403
// SESSION_OUTSIDE_PROJECT with nothing written and nothing sent.
func (w *writesWorld) requireRefused(t *testing.T, write sessionWrite, session, hidden string) {
	t.Helper()
	before := w.listener.sent()
	refused := write.send(t, hidden, session)
	w.awaitWork(t)
	if code, _ := answerCode(refused); refused.Code != http.StatusForbidden || code != "SESSION_OUTSIDE_PROJECT" {
		t.Errorf("%s on %s, which %s does not see: %d %s, want 403 SESSION_OUTSIDE_PROJECT",
			write.what, w.issue[hidden], session, refused.Code, cutBody(refused.Body.String()))
	}
	if write.written(t, hidden, session) {
		t.Errorf("%s on %s was refused and left it written", write.what, w.issue[hidden])
	}
	if sent := w.listener.sent(); sent != before {
		t.Errorf("%s on %s was refused and the listener was asked for %d sends", write.what, w.issue[hidden], sent-before)
	}
}

// requireMade fails t unless write, on seen's issue and naming session, which sees that issue's
// project, answers its success code and is written.
func (w *writesWorld) requireMade(t *testing.T, write sessionWrite, session, seen string) {
	t.Helper()
	accepted := write.send(t, seen, session)
	if accepted.Code != write.ok || !write.written(t, seen, session) {
		t.Errorf("%s on %s, which %s sees: %d %s, want %d and the write made", write.what, w.issue[seen], session,
			accepted.Code, cutBody(accepted.Body.String()), write.ok)
	}
	w.awaitWork(t)
}

// TestOutboxAndRoutesWithholdFromHiddenSessions: a write that routes an issue to a session, adds
// it to an ask's followers, claims in its name, mentions it or a role it holds, or sends it a
// targeted message, is refused 403 SESSION_OUTSIDE_PROJECT when the session does not see the
// issue's project, and 503 ENVOY_UNAVAILABLE when that depends on a listener list the listener
// does not renew; with no private project and no limited member every such write is made as on
// main (W6). A broker-issued token's requests tie its session to the person the token names,
// which bounds what the session sees by that person's sight (W7), and record the token's project
// list for its session, a token that expires later replacing an earlier one's, which decides the
// private projects a session the listener does not list sees (W8). The outbox's rows of this name
// are package outbox's.
func TestOutboxAndRoutesWithholdFromHiddenSessions(t *testing.T) {
	t.Parallel()
	t.Run("W1_route_to_a_session_outside_priv_is_refused", func(t *testing.T) {
		w := newWritesWorld(t, false)
		w.requireRefusedOutside(t, w.writeOf(t, writeRoute))
	})
	t.Run("W2_ask_follower_outside_priv_is_refused", func(t *testing.T) {
		w := newWritesWorld(t, false)
		w.requireRefusedOutside(t, w.writeOf(t, writeFollower))
	})
	t.Run("W3_claim_in_the_name_of_a_session_outside_priv_is_refused", func(t *testing.T) {
		w := newWritesWorld(t, false)
		w.requireRefusedOutside(t, w.writeOf(t, writeClaim))
	})
	t.Run("W4_mention_of_the_session_or_its_role_is_refused", func(t *testing.T) {
		w := newWritesWorld(t, false)
		w.requireRefusedOutside(t, w.writeOf(t, writeSessionMention))
		w.requireRefusedOutside(t, w.writeOf(t, writeRoleMention))
	})
	t.Run("W5_targeted_message_is_refused_and_an_unrenewed_list_is_503", func(t *testing.T) {
		w := newWritesWorld(t, false)
		message := w.writeOf(t, writeMessage)
		w.requireRefusedOutside(t, message)
		// writesListed sees rlsHush through its listener list alone: while the stored listener
		// answer is fresh the message is made (the control), and once that answer has expired and
		// the listener does not answer the refresh, the verdict cannot be read and the message is
		// refused 503 ENVOY_UNAVAILABLE with nothing written.
		w.asOK(t, rlsOwner, http.MethodGet, "/api/v1/agents", nil, http.StatusOK)
		if listed := message.send(t, rlsHush, writesListed); listed.Code != message.ok {
			t.Fatalf("a message to %s, whose fresh listener list names %s: %d %s, want %d: the row proves nothing",
				writesListed, rlsHush, listed.Code, cutBody(listed.Body.String()), message.ok)
		}
		w.awaitWork(t)
		messages := func() string {
			return w.text(t, `select count(*)::text from messages where issue_key = $1 and target = $2`, w.issue[rlsHush], "session:"+writesListed)
		}
		before := messages()
		if _, err := w.database.Pool.Exec(context.Background(), `update route_roster set expires_at = now() - interval '1 minute'`); err != nil {
			t.Fatalf("expire the stored listener answer: %v", err)
		}
		w.listener.silence()
		unrenewed := message.send(t, rlsHush, writesListed)
		if code, _ := answerCode(unrenewed); unrenewed.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" {
			t.Errorf("a message to %s with its listener list expired and the listener silent: %d %s, want 503 ENVOY_UNAVAILABLE",
				writesListed, unrenewed.Code, cutBody(unrenewed.Body.String()))
		}
		if after := messages(); after != before {
			t.Errorf("the message refused for an unrenewed list was written: %s messages to %s, %s before it", after, writesListed, before)
		}
	})
	t.Run("W6_all_public_every_write_as_on_main", func(t *testing.T) {
		w := newWritesWorld(t, true)
		for kind := range sessionWriteKinds {
			write := w.writeOf(t, kind)
			made := write.send(t, rlsOpen, writesOutside)
			if made.Code != write.ok || !write.written(t, rlsOpen, writesOutside) {
				t.Errorf("%s with no private project: %d %s, want %d and the write made", write.what, made.Code, cutBody(made.Body.String()), write.ok)
			}
			w.awaitWork(t)
		}
	})
	t.Run("W7_a_broker_token_ties_its_session_to_its_person", func(t *testing.T) {
		w := newTiedWritesWorld(t)
		ties := func() string {
			return w.text(t, `select count(*)::text from session_owners where session_id = $1 and login = $2`, writesTied, rlsListed)
		}
		for range 2 {
			w.whoamiUnder(t, w.caller, w.token)
		}
		if tied := ties(); tied != "1" {
			t.Errorf("after two requests under %s's token, session_owners ties it to %s %s times, want once", writesTied, rlsListed, tied)
		}
		// The first request writes the tie, and the process remembers the session's person and
		// its token's expiry, so the second sends the system store no write of it.
		if writes := w.tieWrites(); writes != 1 {
			t.Errorf("two requests under %s's token wrote its tie %d times, want once", writesTied, writes)
		}
		// rlsListed sees rlsList and not rlsOpen, though both are public, and so does the session
		// tied to him: a route of rlsOpen's issue to it is refused, and of rlsList's is made, the
		// control. A session tied to nobody would be shown both.
		w.requireRefusedFrom(t, w.writeOf(t, writeRoute), writesTied, rlsOpen, rlsList)
	})
	t.Run("W8_a_tie_keeps_its_token_list_for_a_session_the_listener_does_not_list", func(t *testing.T) {
		w := newTokenListWritesWorld(t)
		route := w.writeOf(t, writeRoute)
		// rlsMember sees rlsHush, and the listener's answer does not list writesTokenListed, so the
		// list of its latest-expiring token decides which private projects it sees. After a
		// request under the token listing rlsOpen alone, a route of rlsHush's issue to it is
		// refused with nothing written; after one under the token listing rlsHush, which expires
		// later and whose list replaces the first, the same route is made, the control.
		w.whoamiUnder(t, w.caller, w.listingOpen)
		w.requireRefused(t, route, writesTokenListed, rlsHush)
		w.whoamiUnder(t, w.caller, w.listingHush)
		w.requireMade(t, route, writesTokenListed, rlsHush)
	})
}
