package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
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

func (v *countedServiceVerifier) VerifyClaims(ctx context.Context, raw string, into ...any) (string, oidc.Claims, error) {
	v.calls.Add(1)
	return v.ServiceTokenVerifier.VerifyClaims(ctx, raw, into...)
}

func (rig *documentSocketTokenRig) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	rig.server.Config.Handler.ServeHTTP(response, request)
	return response
}

func (rig *documentSocketTokenRig) asPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := brokerRequest(t, method, path, body, "", "")
	request.AddCookie(rig.cookie)
	return rig.serve(request)
}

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

func presentingAt(t *testing.T, caller *brokerCaller, room, token string) http.Header {
	t.Helper()
	return presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/doc/"+room, token, nil))
}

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

func requireEditStored(t *testing.T, database *store.Store, peer *syncedPeer, room, text string) {
	t.Helper()
	peer.appendParagraph(t, text)
	testwait.UntilPolling(t, 20*time.Millisecond, fmt.Sprintf("the edit %q to be stored (the stored document)", text), func() (string, bool) {
		stored := storedDocumentText(t, database, room)
		return stored, strings.Contains(stored, text)
	})
}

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
		writer string
	}{
		{"a token that names a person", liveNamedToken, brokerTestPerson},
		{"a service's token", serviceOnlyToken, "service:" + brokerTestService},
		{"an account entry's token naming no person", personlessAccountToken, "service:" + brokerTestAccount},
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
			for _, want := range []string{"caller_kind=session", "caller=" + brokerTestSession + " ", "credential=broker-token:" + token.writer} {
				if !strings.Contains(line, want) {
					t.Errorf("the socket's access-log line %q does not carry %q", line, want)
				}
			}
		})
	}
}

// A nonblank bearer decides the upgrade without reading a cookie beside it. A personal
// token is looked up once and keeps its own write or read-only authority. The socket rejects
// the shared bearer and service-account token without asking the service account's verifier.
func TestADocumentSocketResolvesOnlyItsSupportedBearer(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil, verifyingServiceAccounts, withBrokerTokenServer)
	rig.createSpec(t)
	writer := mintPersonalToken(t, rig.tokens.handler, brokerTestPerson, "a writer", []string{model.ScopePerson}).Token
	reader := mintPersonalToken(t, rig.tokens.handler, brokerTestPerson, "read-only socket", []string{model.ScopeRead, model.ScopePerson}).Token
	serviceAccount := rig.serviceTokens.mint(t, serviceTokenAudience)
	door := openedDoor(t, rig.server, rig.artifactID, rig.cookie)
	header := func(token string) http.Header {
		return http.Header{"Cookie": {rig.cookie.Name + "=" + rig.cookie.Value}, "Authorization": {"Bearer " + token}}
	}
	lookups := rig.logins.looked.Load()
	for _, token := range []string{"agent-token", serviceAccount} {
		answer := door.knock(t, header(token))
		if answer.opened || answer.status != http.StatusUnauthorized || refusalCode([]byte(answer.body)) != "DOC_SOCKET_CREDENTIAL_REFUSED" {
			t.Fatalf("unsupported bearer with a cookie answered %d %s, want 401 DOC_SOCKET_CREDENTIAL_REFUSED", answer.status, answer.body)
		}
	}
	for _, row := range []struct{ token, scope string }{{writer, "read-write"}, {reader, "readonly"}} {
		start := rig.statements.count()
		peer := rig.openDocument(t, rig.artifactID, true, header(row.token))
		if scope := tokenMessageScope(t, peer); scope != row.scope {
			t.Fatalf("the personal bearer's socket was granted %q, want %q", scope, row.scope)
		}
		var reads int
		for _, statement := range rig.statements.since(start) {
			if agentTokenLookup.MatchString(statement.sql) {
				reads++
			}
		}
		if reads != 1 {
			t.Errorf("resolving the %s personal bearer read its token row %d times, want once", row.scope, reads)
		}
		if row.scope == "read-write" {
			requireEditStored(t, rig.database, peer, rig.artifactID, "Typed by the personal bearer.")
			authors := pendingAuthorsOf(t, rig.database, rig.artifactID)
			if len(authors) != 1 || authors[0].ID != brokerTestPerson || authors[0].Act == nil {
				t.Fatalf("the edit records %+v, want the personal bearer and its recorded act", authors)
			}
		}
		peer.closeAndWait(t)
	}
	if got := rig.logins.looked.Load() - lookups; got != 0 {
		t.Errorf("the document sockets read the cookie %d times, want none", got)
	}
	if verified := rig.serviceVerifies.calls.Load(); verified != 0 {
		t.Errorf("the document sockets asked the service-account verifier %d times, want none", verified)
	}

	for _, authorization := range []string{"Bearer " + writer, "Bearer " + serviceAccount} {
		if whoami := rig.serve(brokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, authorization, "")); whoami.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/whoami on the same server: status=%d body=%s", whoami.Code, whoami.Body.String())
		}
	}
	if rig.serviceVerifies.calls.Load() == 0 {
		t.Fatalf("the API on the same server read the service-account bearer with %d verifications, want at least one: the records do not see this server's reads",
			rig.serviceVerifies.calls.Load())
	}
}

func TestATokensDocumentSocketTakesNoEdit(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, nil)
	rig.createSpec(t)
	caller := newBrokerCaller(t)
	const token = "a-person-scoped-token-whose-socket-writes-nothing"
	answer := personScopedTokenAnswer(caller.jkt)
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
