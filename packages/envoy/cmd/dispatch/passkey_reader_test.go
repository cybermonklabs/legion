package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reader matrix below comes from INFRA-9221's signed-in check
// (fix/infra-9221-passkey-reader-956ba7a6 at b42dae853a4), carried to this branch's layout.
const (
	invitationPrivate  = "PRIV"
	invitationInvited  = "OTHER"
	invitationPublic   = "PUB"
	invitationAdmin    = "reader-admin@example.com"
	invitationMember   = "reader-member@example.com"
	invitationOutsider = "outsider@outside.example"
)

type invitationRequest func(t *testing.T, method, path, body, key string) httpAnswer

type invitationSubject struct {
	project, issue, title, cited, document string
}

func (s invitationSubject) markers() []string {
	return []string{s.issue, s.title, s.cited, s.document}
}

func invitationBrowser(h *passkeyHarness, session *http.Cookie) invitationRequest {
	return func(t *testing.T, method, path, body, key string) httpAnswer {
		t.Helper()
		return passkeyRequest(t, h.process, passkeyOrigin, method, path, body, session, "", key)
	}
}

func invitationBearer(h *passkeyHarness, token string) invitationRequest {
	return func(t *testing.T, method, path, body, key string) httpAnswer {
		t.Helper()
		return passkeyRequest(t, h.process, passkeyOrigin, method, path, body, nil, token, key)
	}
}

func invitationBroker(t *testing.T, h *passkeyHarness, broker *ciphertokentest.StubBroker, token string, answer ciphertoken.Introspection) invitationRequest {
	t.Helper()
	caller := ciphertokentest.NewCaller(t)
	answer.Thumbprint = caller.JKT()
	broker.Says(token, answer)
	return func(t *testing.T, method, path, body, key string) httpAnswer {
		t.Helper()
		headers := openAPILiveProof(t, caller, method, passkeyOrigin+path, token)
		if key != "" {
			headers.Set("Idempotency-Key", key)
		}
		return passkeyRequestWith(t, h.process, passkeyOrigin, method, path, body, nil, headers)
	}
}

func invitationBrokerAnswer(person, project, session string) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active: true, Session: session, Person: person, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{project}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ClientID: ciphertoken.ExchangeClientID, ValidFor: new(int64(8)),
	}
}

func seedInvitationSubject(t *testing.T, h *passkeyHarness, project string) invitationSubject {
	t.Helper()
	const issuePath = "/api/v1/issues"
	issue := func(title string) (string, string) {
		t.Helper()
		created := h.write(t, http.MethodPost, issuePath, map[string]any{
			"project": project, "title": title, "spec": "The spec of " + title + ".", "force": true,
		}, http.StatusCreated)
		var row struct {
			Key      string `json:"key"`
			Document string `json:"primary_artifact_id"`
		}
		if err := json.Unmarshal(created.body, &row); err != nil || !strings.HasPrefix(row.Key, project+"-") || row.Document == "" {
			t.Fatalf("issue in %s: %s (%v)", project, created, err)
		}
		return row.Key, row.Document
	}
	title := "A fixture only readers of " + project + " should see"
	key, document := issue(title)
	cited, _ := issue("The fixture's reference in " + project)
	subject := invitationSubject{project: project, issue: key, title: title, cited: cited, document: document}
	h.write(t, http.MethodPost, issuePath+"/"+subject.issue+"/comments",
		map[string]string{"body": "This cites dispatch://" + subject.cited + " here."}, http.StatusCreated)
	return subject
}

func requireInvitationProjects(t *testing.T, read invitationRequest, want ...string) {
	t.Helper()
	type project struct {
		Key string `json:"key"`
	}
	keys := func(rows []project) []string {
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.Key)
		}
		return out
	}
	v1 := read(t, http.MethodGet, "/api/v1/projects", "", "")
	requirePasskeyStatus(t, v1, http.StatusOK, "")
	var rows []project
	if err := json.Unmarshal(v1.body, &rows); err != nil || rows == nil || !slices.Equal(keys(rows), want) {
		t.Fatalf("v1 projects: keys=%v, want %v, error=%v, answer=%s", keys(rows), want, err, v1)
	}
	for offset := 0; offset <= len(want); offset++ {
		v2 := read(t, http.MethodGet, fmt.Sprintf("/api/v2/projects?limit=1&offset=%d", offset), "", "")
		requirePasskeyStatus(t, v2, http.StatusOK, "")
		var page struct {
			Items  []project `json:"items"`
			Total  *int      `json:"total"`
			Limit  int       `json:"limit"`
			Offset int       `json:"offset"`
		}
		expected := want[offset:min(offset+1, len(want))]
		if err := json.Unmarshal(v2.body, &page); err != nil || page.Total == nil || *page.Total != len(want) ||
			page.Items == nil || page.Limit != 1 || page.Offset != offset || !slices.Equal(keys(page.Items), expected) {
			t.Fatalf("v2 projects page %d: %s, want keys %v and total %d, error=%v", offset, v2, expected, len(want), err)
		}
	}
}

func invitationReadPaths(version, issue string) [2]string {
	path := version + "/issues/" + issue
	references := path + "/references"
	if version == "/api/v2" {
		references += "?relation=links"
	}
	return [2]string{path, references}
}

func requireInvitationSubject(t *testing.T, read invitationRequest, subject invitationSubject) {
	t.Helper()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for index, path := range invitationReadPaths(version, subject.issue) {
			marker := [2]string{subject.title, subject.cited}[index]
			answer := read(t, http.MethodGet, path, "", "")
			if answer.status != http.StatusOK || !strings.Contains(string(answer.body), marker) {
				t.Errorf("GET %s: %s, want 200 and %q", path, answer, marker)
			}
		}
	}
}

// requireInvitationRefusal holds each read of subject's issue to the answer the same read of an
// issue that does not exist gets, byte for byte, and to no marker of the subject.
func requireInvitationRefusal(t *testing.T, read invitationRequest, subject invitationSubject, status int, code string) {
	t.Helper()
	missing := subject.project + "-1999999999"
	for _, version := range []string{"/api/v1", "/api/v2"} {
		paths := invitationReadPaths(version, missing)
		for index, path := range invitationReadPaths(version, subject.issue) {
			answer := read(t, http.MethodGet, path, "", "")
			absent := read(t, http.MethodGet, paths[index], "", "")
			if answer.status != status || answer.code() != code || absent.status != status || absent.code() != code ||
				string(answer.body) != string(absent.body) {
				t.Errorf("GET %s: held %s, missing %s, want the same %d %s answer", path, answer, absent, status, code)
			} else {
				t.Logf("GET %s held and missing: %d %s", path, status, code)
			}
			requireNoInvitationMarker(t, "GET "+path, answer.body, subject)
		}
	}
}

// requireInvitationWriteRefusal holds a comment on subject's issue to the answer the same comment on
// an issue that does not exist gets, with each issue's own key read as one placeholder.
func requireInvitationWriteRefusal(t *testing.T, write invitationRequest, subject invitationSubject) {
	t.Helper()
	missing := subject.project + "-1999999999"
	body := `{"body":"A comment that must not land."}`
	held := write(t, http.MethodPost, "/api/v1/issues/"+subject.issue+"/comments", body, uuid.NewString())
	absent := write(t, http.MethodPost, "/api/v1/issues/"+missing+"/comments", body, uuid.NewString())
	heldText := strings.ReplaceAll(string(held.body), subject.issue, "{key}")
	absentText := strings.ReplaceAll(string(absent.body), missing, "{key}")
	if held.status < 400 || held.status != absent.status || held.code() != absent.code() || heldText != absentText {
		t.Errorf("POST a comment on %s: held %s, missing %s, want the same refusal", subject.issue, held, absent)
	} else {
		t.Logf("POST a comment on %s held and missing: %d %s", subject.issue, held.status, held.code())
	}
	requireNoInvitationMarker(t, "POST a comment on "+subject.issue, held.body, subject)
}

// requireInvitationComment comments on subject's issue as write, which sees its project.
func requireInvitationComment(t *testing.T, write invitationRequest, subject invitationSubject, body string) {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		t.Fatal(err)
	}
	requirePasskeyStatus(t, write(t, http.MethodPost, "/api/v1/issues/"+subject.issue+"/comments", string(encoded), uuid.NewString()),
		http.StatusCreated, "")
}

func requireNoInvitationMarker(t *testing.T, what string, body []byte, hidden ...invitationSubject) {
	t.Helper()
	for _, subject := range hidden {
		for _, marker := range subject.markers() {
			if strings.Contains(string(body), marker) {
				t.Errorf("%s exposed %q", what, marker)
			}
		}
	}
}

func requireInvitationEventLogs(t *testing.T, read invitationRequest, visible invitationSubject, hidden ...invitationSubject) {
	t.Helper()
	for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
		answer := read(t, http.MethodGet, path, "", "")
		if answer.status != http.StatusOK || !strings.Contains(string(answer.body), visible.issue) {
			t.Errorf("GET %s: %s, want an event for visible issue %s", path, answer, visible.issue)
		}
		requireNoInvitationMarker(t, "GET "+path, answer.body, hidden...)
	}
}

func invitationResultDigest(t *testing.T, h *passkeyHarness) string {
	t.Helper()
	var digest string
	err := h.database.Pool.QueryRow(testwait.Context(t), `select md5(jsonb_build_array(
		(select jsonb_agg(to_jsonb(p) order by key) from projects p),
		(select jsonb_agg(to_jsonb(i) order by key) from issues i),
		(select jsonb_agg(to_jsonb(e) order by id) from events e where issue_key is not null),
		(select jsonb_agg(to_jsonb(r) order by id) from spec_check_results r)
	)::text)`).Scan(&digest)
	if err != nil || digest == "" {
		t.Fatalf("read the project write digest: %q, %v", digest, err)
	}
	return digest
}

// requireResultsWriteRefusal holds a results token's write to project, which the token lists and
// its person does not see, to the answer the same token gets for a project that does not exist.
func requireResultsWriteRefusal(t *testing.T, write invitationRequest, project string) {
	t.Helper()
	path := "/api/v1/projects/" + project + "/results"
	for _, body := range []string{"{}", "{", `{"commit":"0000000000000000000000000000000000000000","check":"fixture","verdict":"pass"}`} {
		held := write(t, http.MethodPost, path, body, uuid.NewString())
		missing := write(t, http.MethodPost, "/api/v1/projects/NOPE/results", body, uuid.NewString())
		if held.status != http.StatusForbidden || held.code() != "PROJECT_SCOPE" ||
			held.status != missing.status || string(held.body) != string(missing.body) {
			t.Errorf("POST %s with %q: held %s, missing %s, want the same 403 PROJECT_SCOPE answer", path, body, held, missing)
		} else {
			t.Logf("POST %s with %q held and missing: 403 PROJECT_SCOPE", path, body)
		}
	}
}

// invitationRestrictedHeldPaths answer from every project their caller sees and so, in this
// release, refuse a restricted member whatever they would answer.
var invitationRestrictedHeldPaths = []string{
	"/api/v1/projects", "/api/v2/projects?limit=1&offset=0", "/api/v1/events/log", "/api/v2/events",
}

// requireRestrictedHold holds each path to the refusal this release gives a restricted member on a
// route that answers from every project its caller sees: 403 RESTRICTED_MEMBER and no marker.
func requireRestrictedHold(t *testing.T, read invitationRequest, hidden []invitationSubject, paths ...string) {
	t.Helper()
	for _, path := range paths {
		answer := read(t, http.MethodGet, path, "", "")
		if answer.status != http.StatusForbidden || answer.code() != "RESTRICTED_MEMBER" {
			t.Errorf("GET %s: %s, want 403 RESTRICTED_MEMBER", path, answer)
		} else {
			t.Logf("GET %s: 403 RESTRICTED_MEMBER", path)
		}
		requireNoInvitationMarker(t, "GET "+path, answer.body, hidden...)
	}
}

// requireSameSocketRefusal holds a socket handshake for room to the refusal the same handshake for
// a room that does not exist gets, with each room read as one placeholder.
func requireSameSocketRefusal(t *testing.T, what string, held, absent invitationHandshake, room, missing string) {
	t.Helper()
	if held.status == http.StatusSwitchingProtocols || held.status != absent.status ||
		strings.ReplaceAll(held.body, room, "{room}") != strings.ReplaceAll(absent.body, missing, "{room}") {
		t.Errorf("%s: held %d %s, missing %d %s, want the same refusal", what, held.status, held.body, absent.status, absent.body)
	} else {
		t.Logf("%s held and missing: %d", what, held.status)
	}
}

// requireGoingRefusal holds a going request that names project, which the token lists and its person
// does not see, to the answer the same token gets for a project that does not exist.
func requireGoingRefusal(t *testing.T, write invitationRequest, project string) {
	t.Helper()
	const missing = "NOPE"
	body := func(key string) string { return `{"words":"Which way does this project go?","project":"` + key + `"}` }
	held := write(t, http.MethodPost, "/api/v2/going-requests", body(project), uuid.NewString())
	absent := write(t, http.MethodPost, "/api/v2/going-requests", body(missing), uuid.NewString())
	heldText := strings.ReplaceAll(string(held.body), project, "{key}")
	absentText := strings.ReplaceAll(string(absent.body), missing, "{key}")
	if held.status < 400 || held.status != absent.status || held.code() != absent.code() || heldText != absentText {
		t.Errorf("POST /api/v2/going-requests naming %s: held %s, missing %s, want the same refusal", project, held, absent)
	} else {
		t.Logf("POST /api/v2/going-requests naming %s held and missing: %d %s", project, held.status, held.code())
	}
}

func invitationSocketHeader(session *http.Cookie) http.Header {
	header := http.Header{"Origin": {passkeyOrigin}, "Host": {passkeyHost(passkeyOrigin)}}
	if session != nil {
		header.Set("Cookie", session.Name+"="+session.Value)
	}
	return header
}

type invitationHandshake struct {
	status int
	body   string
}

// dialInvitationDocument opens the document socket of document as session and answers the
// handshake's status and, for a refusal, its body.
func dialInvitationDocument(t *testing.T, h *passkeyHarness, session *http.Cookie, document string) invitationHandshake {
	t.Helper()
	target := "ws://127.0.0.1:" + strconv.Itoa(h.process.port) + "/ws/doc/" + document +
		"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	dialer := gws.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, response, err := dialer.DialContext(testwait.Context(t), target, invitationSocketHeader(session))
	if conn != nil {
		_ = conn.Close()
	}
	if response == nil {
		t.Fatalf("dial the document socket of %s: %v", document, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	return invitationHandshake{status: response.StatusCode, body: string(body)}
}

// invitationLiveSocket is a live socket subscribed to the event feed from since, holding every
// text frame it reads.
type invitationLiveSocket struct {
	mu     sync.Mutex
	frames []string
	ended  error
}

// dialInvitationLive opens the live socket as session and answers the connection, nil when the
// handshake is refused, with the handshake's status and, for a refusal, its body.
func dialInvitationLive(t *testing.T, h *passkeyHarness, session *http.Cookie) (*gws.Conn, invitationHandshake) {
	t.Helper()
	target := "ws://127.0.0.1:" + strconv.Itoa(h.process.port) + "/ws/live?" + contracts.LiveSocketWebBuildParam + "=dev"
	dialer := gws.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, response, err := dialer.DialContext(testwait.Context(t), target, invitationSocketHeader(session))
	if response == nil {
		t.Fatalf("dial the live socket: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(response.Body)
	return conn, invitationHandshake{status: response.StatusCode, body: string(body)}
}

func openInvitationLiveSocket(t *testing.T, h *passkeyHarness, session *http.Cookie, since string) *invitationLiveSocket {
	t.Helper()
	conn, handshake := dialInvitationLive(t, h, session)
	if conn == nil {
		t.Fatalf("open the live socket: %d %s", handshake.status, handshake.body)
	}
	t.Cleanup(func() { _ = conn.Close() })
	subscribe := map[string]any{"type": "subscribe", "sub": "events", "view": map[string]string{"kind": "events"}}
	if since != "" {
		subscribe["resume"] = map[string]string{"since": since}
	}
	if err := conn.WriteJSON(subscribe); err != nil {
		t.Fatalf("subscribe the live socket to the event feed: %v", err)
	}
	socket := &invitationLiveSocket{}
	go func() {
		for {
			kind, frame, err := conn.ReadMessage()
			socket.mu.Lock()
			if err != nil {
				socket.ended = err
				socket.mu.Unlock()
				return
			}
			if kind == gws.TextMessage {
				socket.frames = append(socket.frames, string(frame))
			}
			socket.mu.Unlock()
		}
	}()
	return socket
}

func (s *invitationLiveSocket) read() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.frames), s.ended
}

// awaitEvent waits for an event frame at or past event id through and answers every frame read so
// far. The feed sends its events in id order, so a frame it held back from before through would
// already be among them.
func (s *invitationLiveSocket) awaitEvent(t *testing.T, name string, through int64) []string {
	t.Helper()
	return testwait.Until(t, "the "+name+" socket's event "+strconv.FormatInt(through, 10), func() ([]string, bool) {
		frames, ended := s.read()
		if ended != nil {
			t.Fatalf("the %s socket ended before event %d: %v; frames %v", name, through, ended, frames)
		}
		return frames, slices.ContainsFunc(frames, func(frame string) bool {
			var event struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			}
			if json.Unmarshal([]byte(frame), &event) != nil || event.Type != "event" {
				return false
			}
			id, err := strconv.ParseInt(event.ID, 10, 64)
			return err == nil && id >= through
		})
	})
}

// lastIssueEvent answers the id of the newest event of issue.
func lastIssueEvent(t *testing.T, h *passkeyHarness, issue string) int64 {
	t.Helper()
	var id int64
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select coalesce(max(id), 0) from events where issue_key = $1`, issue).Scan(&id); err != nil || id == 0 {
		t.Fatalf("read %s's newest event: %d, %v", issue, id, err)
	}
	return id
}

// TestPasskeyInvitationProjectReaders signs in a person an administrator invited to one project
// with a passkey from a single-use link, and holds every way they read, write and listen to that
// project alone: a private or public project they are not invited to answers as one that does not
// exist, and the routes and sockets that answer from every project a caller sees refuse them in
// this release. A full member not listed on a private project gets the same answers for its issues
// and its document socket as for missing ones. The passkey person's results token that lists a
// private project they cannot see is refused as for a missing project, and the same token of a
// person who sees the project reaches the handler.
func TestPasskeyInvitationProjectReaders(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	settings := sweepEvery(passkeyRecheckOnlySweepInterval)
	settings["DISPATCH_ADMINS"] = passkeyAdmin + "," + invitationAdmin
	settings["DISPATCH_AGENT_SECRETS_URL"] = broker.Server.URL
	settings["DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"] = writeFile(t, "broker-account-token", "dispatch-account-token\n")
	h := newPasskeyHarnessWith(t, settings)
	adminSession := signInWithGoogle(t, h.process, h.issuer, invitationAdmin, "example.com")
	admin := invitationBrowser(h, adminSession)
	memberSession := signInWithGoogle(t, h.process, h.issuer, invitationMember, "example.com")
	member := invitationBrowser(h, memberSession)
	for _, project := range []string{invitationPrivate, invitationInvited, invitationPublic} {
		h.createProject(t, project, invitationAdmin)
	}
	h.invite(t, invitationInvited, invitationOutsider)
	invited := seedInvitationSubject(t, h, invitationInvited)
	private := seedInvitationSubject(t, h, invitationPrivate)
	public := seedInvitationSubject(t, h, invitationPublic)
	// This release refuses a switch to private (409 PRIVATE_SWITCH_UNAVAILABLE), so the fixture
	// writes the column, as the other tests of private projects do.
	h.exec(t, `update projects set visibility = 'private' where key in ($1, $2)`, invitationPrivate, invitationInvited)

	link := h.makeLink(t, invitationOutsider, passkeyOrigin)
	device, session := h.enroll(t, invitationOutsider, link, passkeyOrigin)
	h.requireMember(t, session, invitationOutsider, "restricted")
	outsider := invitationBrowser(h, session)
	personal := h.mintToken(t, session, "invited reader", []string{"person"}, []string{invitationInvited})
	named := invitationBroker(t, h, broker, "outsider-invited", invitationBrokerAnswer(invitationOutsider, invitationInvited, "ses_c1d2e3f4a5b6"))
	unnamed := invitationBroker(t, h, broker, "outsider-private", invitationBrokerAnswer(invitationOutsider, invitationPrivate, "ses_c1d2e3f4a5b7"))
	results := openAPIResultsToken("")
	results.Person, results.Projects = invitationOutsider, []string{invitationPrivate}
	outsiderResults := invitationBroker(t, h, broker, "outsider-private-results", results)
	results.Person = invitationMember
	memberResults := invitationBroker(t, h, broker, "member-private-results", results)
	results.Person = invitationAdmin
	adminResults := invitationBroker(t, h, broker, "admin-private-results", results)

	t.Run("administrator", func(t *testing.T) {
		requireInvitationProjects(t, admin, invitationInvited, invitationPrivate, invitationPublic)
		for _, subject := range []invitationSubject{invited, private, public} {
			requireInvitationSubject(t, admin, subject)
		}
	})
	before := invitationResultDigest(t, h)
	for _, reader := range []struct {
		name string
		read invitationRequest
	}{
		{"passkey-session", outsider},
		{"personal-token", invitationBearer(h, personal.Token)},
		{"broker-token", named},
	} {
		t.Run(reader.name, func(t *testing.T) {
			requireRestrictedHold(t, reader.read, []invitationSubject{invited, private, public}, invitationRestrictedHeldPaths...)
			requireInvitationSubject(t, reader.read, invited)
			for _, hidden := range []invitationSubject{private, public} {
				requireInvitationRefusal(t, reader.read, hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
				requireInvitationWriteRefusal(t, reader.read, hidden)
			}
		})
	}
	t.Run("broker-token-naming-an-uninvited-project", func(t *testing.T) {
		requirePasskeyStatus(t, unnamed(t, http.MethodGet, "/api/v1/whoami", "", ""), http.StatusOK, "")
		requireRestrictedHold(t, unnamed, []invitationSubject{invited, private, public}, invitationRestrictedHeldPaths...)
		requireInvitationRefusal(t, unnamed, private, http.StatusNotFound, "ISSUE_NOT_FOUND")
		requireInvitationWriteRefusal(t, unnamed, private)
		requireGoingRefusal(t, unnamed, invitationPrivate)
	})
	t.Run("full-member-not-listed-on-the-private-projects", func(t *testing.T) {
		requireInvitationSubject(t, member, public)
		for _, hidden := range []invitationSubject{private, invited} {
			requireInvitationRefusal(t, member, hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
			requireInvitationWriteRefusal(t, member, hidden)
		}
	})
	t.Run("results-token-of-a-person-who-cannot-see-the-project", func(t *testing.T) {
		path := "/api/v1/projects/" + invitationPrivate + "/results"
		requirePasskeyStatus(t, adminResults(t, http.MethodPost, path, "{}", uuid.NewString()), http.StatusBadRequest, "RESULT_INPUT")
		for _, reader := range []struct {
			name, gap string
			write     invitationRequest
		}{
			{"passkey-person", "", outsiderResults},
			// A known design gap: main's rule R3 lets a full member's token write by its list
			// (TestAResultsTokenOfAPrivateProjectWritesItsResultsByItsList) until the row rules hold
			// each row to its reader. Whoever turns those rules on removes the skip.
			{"full-member-known-gap", "INFRA-7181's row rules (INFRA-10018..INFRA-10022): a full member's token " +
				"writes to a private project by its list (R3) until the database holds each row to its reader", memberResults},
		} {
			t.Run(reader.name, func(t *testing.T) {
				if reader.gap != "" {
					t.Skip(reader.gap)
				}
				requirePasskeyStatus(t, reader.write(t, http.MethodGet, "/api/v2/openapi", "", ""), http.StatusOK, "")
				requireInvitationRefusal(t, reader.write, private, http.StatusForbidden, "RESULTS_ONLY_TOKEN")
				requireResultsWriteRefusal(t, reader.write, invitationPrivate)
			})
		}
	})
	t.Run("document-socket", func(t *testing.T) {
		missing := uuid.NewString()
		t.Run("passkey-session", func(t *testing.T) {
			absent := dialInvitationDocument(t, h, session, missing)
			for _, subject := range []invitationSubject{invited, private, public} {
				held := dialInvitationDocument(t, h, session, subject.document)
				requireSameSocketRefusal(t, "the document socket of "+subject.project, held, absent, subject.document, missing)
				if held.status != http.StatusForbidden || !strings.Contains(held.body, `"RESTRICTED_MEMBER"`) {
					t.Errorf("the document socket of %s answered %d %s, want 403 RESTRICTED_MEMBER", subject.project, held.status, held.body)
				}
				requireNoInvitationMarker(t, "the document socket of "+subject.project, []byte(held.body), invited, private, public)
			}
		})
		t.Run("full-member", func(t *testing.T) {
			if opened := dialInvitationDocument(t, h, memberSession, public.document); opened.status != http.StatusSwitchingProtocols {
				t.Fatalf("the public project's document socket answered %d %s, want 101", opened.status, opened.body)
			}
			absent := dialInvitationDocument(t, h, memberSession, missing)
			for _, hidden := range []invitationSubject{private, invited} {
				held := dialInvitationDocument(t, h, memberSession, hidden.document)
				requireSameSocketRefusal(t, "the document socket of "+hidden.project, held, absent, hidden.document, missing)
				requireNoInvitationMarker(t, "the document socket of "+hidden.project, []byte(held.body), private, invited)
			}
		})
		t.Run("administrator", func(t *testing.T) {
			if opened := dialInvitationDocument(t, h, adminSession, private.document); opened.status != http.StatusSwitchingProtocols {
				t.Fatalf("the private project's document socket answered its administrator %d %s, want 101", opened.status, opened.body)
			}
		})
	})
	if after := invitationResultDigest(t, h); after != before {
		t.Fatalf("the reader probes changed the project write digest from %s to %s", before, after)
	}
	t.Run("event-socket-and-replay", func(t *testing.T) {
		control := openInvitationLiveSocket(t, h, adminSession, "0")
		control.awaitEvent(t, "administrator's replay", lastIssueEvent(t, h, private.issue))
		conn, refused := dialInvitationLive(t, h, session)
		if conn != nil {
			_ = conn.Close()
			t.Errorf("the live socket opened for the passkey person, whom this release holds from it")
		} else if refused.status != http.StatusForbidden || !strings.Contains(refused.body, `"RESTRICTED_MEMBER"`) {
			t.Errorf("the passkey person's live socket answered %d %s, want 403 RESTRICTED_MEMBER", refused.status, refused.body)
		} else {
			t.Logf("the passkey person's live socket: 403 RESTRICTED_MEMBER; the administrator's replays %s", private.issue)
		}
		requireNoInvitationMarker(t, "the passkey person's live socket", []byte(refused.body), invited, private, public)
	})
	// A known design gap: a full member not listed on a private project still reads it on the
	// sightUntilPrivate routes (project lists, the events log, /api/v2/events, live replay), and the
	// switch to private stays refused until the row rules hold each row to its reader. Whoever turns
	// those rules on removes the skip, and these checks are the proof.
	t.Run("full-member-project-lists-events-and-replay-known-gap", func(t *testing.T) {
		t.Skip("INFRA-7181's row rules (INFRA-10018..INFRA-10022): sightUntilPrivate admits full members until the " +
			"database holds each row to its reader")
		requireInvitationProjects(t, member, invitationPublic)
		requireInvitationEventLogs(t, member, public, private, invited)
		replay := openInvitationLiveSocket(t, h, memberSession, "0")
		live := openInvitationLiveSocket(t, h, memberSession, "")
		replay.awaitEvent(t, "replay", lastIssueEvent(t, h, public.issue))
		for _, subject := range []invitationSubject{private, invited, public} {
			requireInvitationComment(t, admin, subject, "A live comment in "+subject.project+".")
		}
		sentinel := lastIssueEvent(t, h, public.issue)
		for name, socket := range map[string]*invitationLiveSocket{"replay": replay, "live": live} {
			for _, frame := range socket.awaitEvent(t, name, sentinel) {
				requireNoInvitationMarker(t, "a "+name+" event frame", []byte(frame), private, invited)
			}
		}
	})

	t.Run("removed", func(t *testing.T) {
		h.uninvite(t, invitationInvited, invitationOutsider)
		requireRestrictedHold(t, outsider, []invitationSubject{invited, private, public}, invitationRestrictedHeldPaths...)
		requireInvitationRefusal(t, outsider, invited, http.StatusNotFound, "ISSUE_NOT_FOUND")
		requireInvitationRefusal(t, invitationBearer(h, personal.Token), invited, http.StatusNotFound, "ISSUE_NOT_FOUND")
		if held := dialInvitationDocument(t, h, session, invited.document); held.status == http.StatusSwitchingProtocols {
			t.Errorf("the withdrawn project's document socket opened")
		}
		generation := h.generation(t, invitationOutsider)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusForbidden, "NOT_LISTED")
		h.requireEnded(t, invitationOutsider, generation)
		h.requireSessionEnded(t, session)
		requireInvitationRefusal(t, outsider, invited, http.StatusUnauthorized, "NO_IDENTITY")
		requireInvitationProjects(t, admin, invitationInvited, invitationPrivate, invitationPublic)
		requireInvitationSubject(t, admin, invited)
	})
}
