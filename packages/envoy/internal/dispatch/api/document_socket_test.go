package api

// document_socket_test.go holds the document socket's admission by the api package
// (document_socket.go): a broker-issued token opens a socket as the session it names, recorded as
// an API write with the same token records it, and that socket is read-only, since a program
// writes a document through the edits route; a cookie that resolves opens one whatever bearer
// rides beside it, and that bearer is never read. Each row runs on newDocumentSocketTokenRig, the
// one server where a request carries a cookie and a token side by side. Every credential the
// socket refuses is document_socket_door_test.go's.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

type countedServiceVerifier struct {
	ServiceTokenVerifier
	calls atomic.Int64
}

func (v *countedServiceVerifier) Verify(ctx context.Context, raw string) (string, oidc.Claims, error) {
	v.calls.Add(1)
	return v.ServiceTokenVerifier.Verify(ctx, raw)
}

// serve carries one request through the rig's own server in process: the server its sockets are
// opened on, whose document service holds their rooms.
func (rig *documentSocketTokenRig) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	rig.server.Config.Handler.ServeHTTP(response, request)
	return response
}

// asPerson sends method and path, with body as JSON, to the rig's server, signed in as the rig's
// person by her cookie.
func (rig *documentSocketTokenRig) asPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := brokerRequest(t, method, path, body, "", "")
	request.AddCookie(rig.cookie)
	return rig.serve(request)
}

// issueSpec files an issue of project, titled title, with spec as its spec, as the rig's person on
// the rig's own server, and answers the spec's id.
func (rig *documentSocketTokenRig) issueSpec(t *testing.T, project, title, spec string) string {
	t.Helper()
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": title, "spec": spec})
	if created.Code != http.StatusCreated {
		t.Fatalf("file %q in %s: status=%d body=%s", title, project, created.Code, created.Body.String())
	}
	return decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
}

// presentingAt is what caller sends to open room's socket with token under the DPoP scheme: the
// token and a fresh proof of caller's key for the socket's own target.
func presentingAt(t *testing.T, caller *brokerCaller, room, token string) http.Header {
	t.Helper()
	return presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/doc/"+room, token, nil))
}

// tokenMessageScope sends peer's room the token message the dashboard's editor sends once its
// socket opens, and answers the scope the room grants it: read-write or readonly. docstest's
// Authenticate waits under a bound of its own, so it is handed one no run reaches, and the answer
// is waited for here instead, whose one bound is the test binary's deadline (testwait.Returns).
func tokenMessageScope(t *testing.T, peer *syncedPeer) string {
	t.Helper()
	var scope string
	var err error
	testwait.Returns(t, "the room's answer to the socket's token message", func() {
		scope, err = peer.connection().Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), math.MaxInt64)
	})
	if err != nil {
		t.Fatalf("the socket's token message: %v", err)
	}
	return scope
}

// requireEditStored types text into peer's document, as a keystroke does, and waits until the
// store holds it in room's stored updates. Its one bound is the test binary's deadline
// (testwait.UntilPolling).
func requireEditStored(t *testing.T, database *store.Store, peer *syncedPeer, room, text string) {
	t.Helper()
	peer.appendParagraph(t, text)
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("the edit %q to be stored (the stored document)", text), func() (string, bool) {
		stored := storedDocumentText(t, database, room)
		return stored, strings.Contains(stored, text)
	})
}

// requireEditDropped types text into peer's document, as a keystroke does, and fails t unless the
// room dropped it: the room answers one connection's frames in order, so its whole document, asked
// for on the same connection after the edit, is answered once the room has handled that edit, and
// the document that answer leaves a client holding (docspeer.AnswerDoc) must not hold the text.
// Nor may room's stored updates.
func requireEditDropped(t *testing.T, database *store.Store, peer *syncedPeer, room, text string) {
	t.Helper()
	connection := peer.connection()
	for len(connection.Answers) > 0 {
		<-connection.Answers
	}
	peer.appendParagraph(t, text)
	if err := connection.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document after the edit: %v", err)
	}
	answer := testwait.Receive(t, "the room's answer to a request for its document sent after the edit", connection.Answers)
	answered, err := docspeer.AnswerDoc(answer)
	if err != nil {
		t.Fatalf("decode the room's document: %v", err)
	}
	if held := renderDocument(t, answered); strings.Contains(held, text) {
		t.Fatalf("the room took the edit %q from a read-only socket: it holds %q", text, held)
	}
	if stored := storedDocumentText(t, database, room); strings.Contains(stored, text) {
		t.Fatalf("the edit %q from a read-only socket was stored: %q", text, stored)
	}
}

// pendingAuthorsOf is the author the document service recorded for each edit of room no version
// holds yet (doc_pending_authors), in the order the edits were stored: who it credits with what its
// connections sent.
func pendingAuthorsOf(t *testing.T, database *store.Store, room string) []model.Actor {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select actor from doc_pending_authors where artifact_id = $1 order by written_through
	`, room)
	if err != nil {
		t.Fatalf("read the pending authors of %s: %v", room, err)
	}
	encoded, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the pending authors of %s: %v", room, err)
	}
	authors := make([]model.Actor, 0, len(encoded))
	for _, actor := range encoded {
		var author model.Actor
		if err := json.Unmarshal(actor, &author); err != nil {
			t.Fatalf("decode a pending author of %s: %v", room, err)
		}
		authors = append(authors, author)
	}
	return authors
}

// asStored is actor as a row stores it, encoded as JSON and decoded again, so it compares with an
// actor read from the store: a field JSON leaves out, an empty list among them, reads alike on
// both sides.
func asStored(t *testing.T, actor model.Actor) model.Actor {
	t.Helper()
	encoded, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode %+v: %v", actor, err)
	}
	var stored model.Actor
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return stored
}

// A broker-issued token opens a document socket with no cookie, as the session it names, and the
// room registers the connection as an API write with the same token records its writer. Three
// tokens may write a document of project BRK: one an operator's entry scopes to BRK
// (liveNamedToken), a dev box session's acting as its person (personScopedTokenAnswer), and an
// account entry's naming its person and no project. Each writes the document first through POST
// /api/v1/artifacts/{id}/edits on the same server, and the version that write stores names its
// author: the session, its owner, Proven, and the act naming the session the broker proved. Then
// the socket opens with the same token and a proof of its own: 101, its token message is answered
// readonly, since a token's connection writes nothing, and the actor the room registered for the
// connection (docs.Service.ConnectedActors) is that very author, as a row records it, which
// graphstore reads as the token's person (ActingCredential).
//
// Controls: the mount with no decideBrokerToken layer, the document service asking identity.Login
// alone, refuses the socket 401 and the row fails at its open; the connection's actor handed as a
// bare session with no owner, Proven or act fails on the registered actor; authorize admitting
// every caller writable answers the token read-write and fails on the scope.
func TestADocumentSocketAdmitsABrokerTokenAsItsSession(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil, withBrokerTokenServer)
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": brokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", brokerTestProject, created.Code, created.Body.String())
	}
	// Each case's issue is written in words no other case's shares, so the near-copy gate on
	// POST /api/v1/issues reads no case's issue as a copy of an earlier one's.
	for index, token := range []struct {
		name                 string
		title, first, second string
		answer               func(jkt string) ciphertoken.Introspection
	}{
		{"a token of the document's project", "Harbor buoy maintenance", "Buoys bob near the jetty.", "Lanterns glow at dusk.", liveNamedToken},
		{"a token acting as its person", "Alpine trail markers", "Cairns guide hikers upward.", "Snowfields glare at noon.", personScopedTokenAnswer},
		{"a named token naming its person and no project", "Desert cactus census", "Saguaros store rainwater.", "Coyotes howl past midnight.",
			func(jkt string) ciphertoken.Introspection {
				answer := liveNamedToken(jkt)
				answer.Projects = nil
				return answer
			}},
	} {
		t.Run(token.name, func(t *testing.T) {
			room := rig.issueSpec(t, brokerTestProject, token.title, token.first)
			caller := newBrokerCaller(t)
			value := fmt.Sprintf("a-token-that-opens-its-own-document-%d", index)
			rig.broker.Says(value, token.answer(caller.jkt))

			edited := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/artifacts/"+room+"/edits", value, map[string]any{
				"ops": []map[string]string{{"op": "replace", "find": token.first, "with": token.second}},
			}))
			if edited.Code != http.StatusOK {
				t.Fatalf("the API write with the token: status=%d body=%s", edited.Code, edited.Body.String())
			}
			waitForArtifactVersion(t, rig.tokens.handler, room, 2)
			var encoded []byte
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select authors from artifact_versions where artifact_id = $1 and number = 2
			`, room).Scan(&encoded); err != nil {
				t.Fatalf("read the API write's version: %v", err)
			}
			var written []model.Actor
			if err := json.Unmarshal(encoded, &written); err != nil || len(written) != 1 {
				t.Fatalf("the API write's version lists the authors %s (%v), want its writer alone", encoded, err)
			}
			requireSessionProven(t, "the API write's author", written[0], true)

			peer := rig.openDocument(t, room, false, presentingAt(t, caller, room, value))
			if scope := tokenMessageScope(t, peer); scope != "readonly" {
				t.Fatalf("the token's socket is answered %q, want readonly: a token's connection writes nothing", scope)
			}
			registered := rig.documents.ConnectedActors(room)
			if len(registered) != 1 {
				t.Fatalf("the room registered %+v, want the token's session alone", registered)
			}
			connection := asStored(t, registered[0])
			if !reflect.DeepEqual(connection, written[0]) {
				t.Fatalf("the room registered the socket as %+v, want the author %+v the API write with the same token recorded", connection, written[0])
			}
			encoded, _ = graphstore.ActingCredential(connection).([]byte)
			var credential struct {
				Author struct{ Kind, ID string } `json:"author"`
			}
			if err := json.Unmarshal(encoded, &credential); err != nil || credential.Author.Kind != "person" || credential.Author.ID != brokerTestPerson {
				t.Fatalf("graphstore reads the socket's connection as %s (%v), want the token's person %s", encoded, err, brokerTestPerson)
			}
		})
	}
}

// A request that presents a broker-issued token is decided by the token, and a cookie beside it is
// not read, as on the API. A sound token acting as its person, beside the cookie of another person
// (the rig's alice@d.example, where the token names alice), opens the socket as the token's
// session: its token message is answered readonly, as every token's is, and the room registers
// the connection as that session, its owner the token's person, and not as the cookie's person. A
// token the broker does not hold live, beside a cookie that opens the same room alone
// (openedDoor), is refused 401 BROKER_TOKEN_NOT_ACTIVE, as JSON, and no socket opens.
//
// Control: the cookie read before the presented token opens the first socket as the cookie's
// person, read-write, and the row fails on the scope and on the registered actor.
func TestADocumentSocketTakesAPresentedTokenOverACookie(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil)
	rig.createSpec(t)
	caller := newBrokerCaller(t)

	t.Run("a sound token beside the cookie of another person", func(t *testing.T) {
		const token = "a-sound-token-beside-a-cookie"
		rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
		peer := rig.openDocument(t, rig.artifactID, true, presentingAt(t, caller, rig.artifactID, token))
		if scope := tokenMessageScope(t, peer); scope != "readonly" {
			t.Fatalf("the socket is answered %q, want readonly: the token decides, and a token's connection writes nothing", scope)
		}
		registered := rig.documents.ConnectedActors(rig.artifactID)
		if len(registered) != 1 {
			t.Fatalf("the room registered %+v, want one connection", registered)
		}
		requireSessionProven(t, "the actor the room registered for the socket", registered[0], true)
		if registered[0].Owner == nil || *registered[0].Owner != brokerTestPerson {
			t.Fatalf("the room registered the socket for the owner %v, want the token's person %s", registered[0].Owner, brokerTestPerson)
		}
	})

	t.Run("a token the broker does not hold live beside a sound cookie", func(t *testing.T) {
		door := openedDoor(t, rig.server, rig.artifactID, rig.cookie)
		headers := door.presenting(t, caller, "a-token-the-broker-never-issued")
		headers.Set("Cookie", rig.cookie.Name+"="+rig.cookie.Value)
		answer := door.knock(t, headers)
		if answer.opened {
			t.Fatalf("the socket opened (%d) on the cookie beside a token the broker does not hold live, want 401 BROKER_TOKEN_NOT_ACTIVE", answer.status)
		}
		var refusal refusalAnswer
		if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || answer.status != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("answered %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE as JSON: the token decides", answer.status, strings.TrimSpace(answer.body))
		}
	})
}

// A token's socket is named on its access-log line as an API request with the same token is
// named. A person's token's line names the session it acts as and the token's person beside it:
// caller_kind=session, caller=<session>, credential=broker-token:<person>, as an API write logs. A
// service's token and an account entry's token naming no person open a read-only socket, and
// their line names the service, as an API read with the token logs: caller_kind=broker-token,
// caller=service:<service>, and no credential field. Each socket opens with the token alone and
// closes, and its line is the one access-log line its path gains.
//
// Controls: the token's caller noted as a person (accesslog.KindUser) fails the first case; the
// no-person line written as a session's (bearerSessionActor's note left standing) fails the other
// two.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestADocumentSocketsAccessLogNamesItsTokenCaller(t *testing.T) {
	rig := newDocumentSocketTokenRig(t, time.Hour, nil)
	rig.createSpec(t)
	logged := captureLog(t)
	caller := newBrokerCaller(t)
	path := "path=/ws/doc/" + rig.artifactID
	socketLines := func(t *testing.T) []string {
		t.Helper()
		var lines []string
		for _, line := range accessLines(t, logged) {
			if strings.Contains(line, path) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	for index, token := range []struct {
		name   string
		answer func(jkt string) ciphertoken.Introspection
		want   []string
		person bool
	}{
		{"a token that names a person", liveNamedToken,
			[]string{"caller_kind=session", "caller=" + brokerTestSession + " ", "credential=broker-token:" + brokerTestPerson}, true},
		{"a service's token", serviceOnlyToken,
			[]string{"caller_kind=broker-token", "caller=service:" + brokerTestService + " "}, false},
		{"an account entry's token naming no person", personlessAccountToken,
			[]string{"caller_kind=broker-token", "caller=service:" + brokerTestAccount + " "}, false},
	} {
		t.Run(token.name, func(t *testing.T) {
			value := fmt.Sprintf("a-token-the-access-log-names-%d", index)
			rig.broker.Says(value, token.answer(caller.jkt))
			before := len(socketLines(t))
			peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, value))
			peer.closeAndWait(t)
			lines := socketLines(t)
			if len(lines) != before+1 {
				t.Fatalf("the socket's request wrote %d access-log lines, want one:\n%s", len(lines)-before, strings.Join(lines[before:], "\n"))
			}
			line := lines[before]
			for _, want := range token.want {
				if !strings.Contains(line, want) {
					t.Errorf("the socket's access-log line %q does not carry %q", line, want)
				}
			}
			if !token.person && strings.Contains(line, "credential=") {
				t.Errorf("the socket's access-log line %q names a credential, want the service the token names as its caller and nothing else", line)
			}
		})
	}
}

// A cookie that resolves opens the document socket as its person, read-write, whatever bearer that
// is no DPoP presentation rides beside it, and the bearer is never read. Beside the cookie in turn:
// the shared bearer, a personal token that writes, a read-only personal token, and a service-account
// token, a JWT on a server that verifies them. Each socket's token message is answered read-write,
// and its edit is stored and recorded as the cookie's person. Across all four no statement the
// server's pool runs looks a personal token up (agentTokenLookup among rig.statements), and the
// service-account verifier is asked nothing. The records are this server's own: the API on the
// same server, sent the personal token and the service-account token, looks the one up and
// verifies the other, and both records show it.
//
// Control: the mount resolving a non-DPoP bearer, through optionalActor or through
// refuseLimitedToken mounted on every request as on GET /ws/live, makes a statement that reads
// agent_tokens and agent_read_tokens, and the row fails on that lookup (the read-only personal
// token's socket is refused 403 READ_ONLY_TOKEN there too).
func TestADocumentSocketNeverReadsABearerThatIsNotDPoP(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil, verifyingServiceAccounts, withBrokerTokenServer)
	rig.createSpec(t)
	writer := mintPersonalToken(t, rig.tokens.handler, brokerTestPerson, "a writer", []string{model.ScopePerson}).Token
	reader := readOnlyPersonalTokens(t, rig.tokens)[0].token
	serviceAccount := rig.serviceTokens.mint(t, serviceTokenAudience)
	person := model.Actor{Kind: "user", ID: documentSocketPerson, Proven: true}

	sockets := rig.statements.count()
	for index, bearer := range []struct{ name, authorization string }{
		{"the shared bearer", "Bearer agent-token"},
		{"a personal token that writes", "Bearer " + writer},
		{"a read-only personal token", "Bearer " + reader},
		{"a service-account token on a server that verifies them", "Bearer " + serviceAccount},
	} {
		t.Run(bearer.name, func(t *testing.T) {
			peer := rig.openDocument(t, rig.artifactID, true, http.Header{"Authorization": {bearer.authorization}})
			if scope := tokenMessageScope(t, peer); scope != "read-write" {
				t.Fatalf("the cookie's socket is answered %q, want read-write", scope)
			}
			requireEditStored(t, rig.database, peer, rig.artifactID, fmt.Sprintf("Typed by the cookie's person beside bearer %d.", index))
			for _, author := range pendingAuthorsOf(t, rig.database, rig.artifactID) {
				if !reflect.DeepEqual(author, person) {
					t.Fatalf("an edit is recorded as %+v, want the cookie's person %+v", author, person)
				}
			}
			peer.closeAndWait(t)
		})
	}
	if holdsStatement(rig.statements.since(sockets), agentTokenLookup) {
		t.Errorf("the document sockets looked a personal token up, want no lookup: no bearer beside a cookie is read")
	}
	if verified := rig.serviceVerifies.calls.Load(); verified != 0 {
		t.Errorf("the document sockets asked the service-account verifier %d times, want none", verified)
	}

	api := rig.statements.count()
	if whoami := rig.serve(brokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+writer, "")); whoami.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/whoami on the same server: status=%d body=%s", whoami.Code, whoami.Body.String())
	}
	if person := rig.serve(brokerRequest(t, http.MethodGet, "/api/v1/access/person?person="+documentSocketPerson, nil, "Bearer "+serviceAccount, "")); person.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/access/person by the listed service account on the same server: status=%d body=%s", person.Code, person.Body.String())
	}
	if looked := holdsStatement(rig.statements.since(api), agentTokenLookup); !looked || rig.serviceVerifies.calls.Load() == 0 {
		t.Fatalf("the API on the same server read the two bearers with a personal-token lookup %t and %d verifications, want a lookup and at least one verification: the records do not see this server's reads",
			looked, rig.serviceVerifies.calls.Load())
	}
}

// A broker-issued token's document socket takes no edit, though the same token writes the same
// document through the edits route. The token's credential holds the person scope
// (personScopedTokenAnswer), so POST /api/v1/artifacts/{id}/edits takes its write, and its socket
// opens on an open issue's spec in the public project TEST, which no project limit keeps it from.
// The socket sends its token message, the message that makes a page's socket writable, and the row
// accepts whatever scope the room answers: the readonly answer is for
// TestADocumentSocketAdmitsABrokerTokenAsItsSession and the docs package's
// TestADocumentSocketsReadOnlyMarkOutlivesItsTokenMessage to hold. This row holds two things alone:
//
//   - an edit the socket sends after its token message is neither taken by the room nor stored
//     (requireEditDropped): the room's answer to a request for its document, sent after the edit
//     on the same connection, does not hold the edit, and nor does the store. The room answers a
//     connection's frames in order, so a room that takes the edit fails the row as soon as that
//     answer arrives, not at the test binary's deadline;
//   - the same token's POST /api/v1/artifacts/{id}/edits is answered 200, and the store then holds
//     that edit's text: a program writes a document through the one write path that holds every
//     document rule.
//
// Control: authorize admitting every caller writable (no check that the caller is a person, kind
// "user") answers the token message read-write, which the row accepts, and the room takes the
// edit the socket sends: the row fails at requireEditDropped's check of the room's answer.
func TestATokensDocumentSocketTakesNoEdit(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil)
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-person-scoped-token-whose-socket-writes-nothing"
	answer := personScopedTokenAnswer(caller.jkt)
	// A session no other row's token names, so this row's negative control can be limited to it.
	answer.Session = "ses_takesnoedit"
	rig.broker.Says(token, answer)

	peer := rig.openDocument(t, rig.artifactID, false, presentingAt(t, caller, rig.artifactID, token))
	t.Logf("the room answered the token's socket %q", tokenMessageScope(t, peer))
	requireEditDropped(t, rig.database, peer, rig.artifactID, "Typed through the token's socket.")

	const written = "The spec, as the token wrote it through the edits route."
	edited := rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/artifacts/"+rig.artifactID+"/edits", token, map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "The spec.", "with": written}},
	}))
	if edited.Code != http.StatusOK {
		t.Fatalf("the same token's POST /api/v1/artifacts/%s/edits: status=%d body=%s, want 200", rig.artifactID, edited.Code, edited.Body.String())
	}
	testwait.Until(t, fmt.Sprintf("the edits route's write %q to be stored (the stored document)", written), func() (string, bool) {
		stored := storedDocumentText(t, rig.database, rig.artifactID)
		return stored, strings.Contains(stored, written)
	})
}
