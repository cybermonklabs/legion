//go:build basebuild

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	delegationBaseCommit         = "9e78cb990a2efe948a5a6f99921e11fcb0d1f243"
	delegationBaseDispatchOrigin = "https://dispatch-under-test.example"
	delegationBaseListenerOrigin = "https://listener-under-test.example"
)

func TestDelegationOlderBuildsRefuseIssuedToken(t *testing.T) {
	t.Parallel()
	if os.Getenv("BASELINE_SHA") != delegationBaseCommit {
		t.Fatalf("BASELINE_SHA must name the exact old executable source %s", delegationBaseCommit)
	}
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is required: an unrun old-executable proof must not skip")
	}
	if _, set, _ := testdb.Server(); !set {
		t.Fatalf("%s is required: an unrun old-executable proof must not skip", testdb.DatabaseURLEnv)
	}
	evidence := newDelegationBaseEvidence(t)
	f := ciphertest.NewDelegationRig(t)
	started := time.Now()
	evidence.secrets = []string{f.Response.AccessToken, f.Response.RefreshToken, f.Daemon.AccessToken, f.Broker.UIToken, f.Broker.ListenerToken, delegationBaseListenerBearer}
	caller := ciphertokentest.NewCallerWith(t, f.Daemon.Key)
	claims := requireDelegationBaseIssuance(t, f, caller.JKT(), started)
	evidence.json(t, "introspection.json", claims)
	token := f.Response.AccessToken
	digest := sha256.Sum256([]byte(token))
	tokenDigest := hex.EncodeToString(digest[:])

	base := &namedBuild{Role: "base-dispatch", Commit: delegationBaseCommit, Binary: baseRelease(t)}
	base.requireBuildStamp(t, delegationBaseCommit)
	var err error
	base.BinarySHA256, err = fileSHA256(base.Binary)
	if err != nil {
		t.Fatal(err)
	}
	listenerBinary, err := releaseBinary("base listener", "base-listener", "BASELINE_SHA")
	if err != nil {
		t.Fatal(err)
	}
	listenerIdentity := delegationBaseListenerIdentity(t, listenerBinary)
	evidence.json(t, "dispatch-identity.json", base)
	evidence.json(t, "listener-identity.json", listenerIdentity)

	databaseURL := storetest.Empty(t)
	evidence.secrets = append(evidence.secrets, databaseURL)
	previous := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary: base.Binary,
		Env: map[string]string{
			"DISPATCH_AGENT_SECRETS_URL":                f.Broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-account-token", f.Broker.UIToken),
			"DISPATCH_SERVER_URL":                       delegationBaseDispatchOrigin,
		},
	})
	evidence.process("dispatch", previous.Process)
	previous.waitHealthy(t)
	health := previous.send(t, http.MethodGet, "/healthz", "", nil)
	var served struct {
		Commit string `json:"commit"`
	}
	if err := json.Unmarshal(health.body, &served); err != nil || health.status != http.StatusOK || served.Commit != delegationBaseCommit {
		t.Fatalf("base Dispatch /healthz = %s (%v), want commit %s", health, err, delegationBaseCommit)
	}
	base.HealthCommit = &served.Commit
	evidence.json(t, "dispatch-identity.json", base)

	ctx := testwait.Context(t)
	database, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close(ctx) })
	if _, err := database.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full'), ($2, 'full') on conflict (email) do nothing`,
		ciphertest.DelegationPerson, ciphertest.DelegationDaemonPerson); err != nil {
		t.Fatalf("seed the local broker-token owners: %v", err)
	}
	previous.createProject(t, "ACME", "Old executable delegation refusal")
	// No spec document: a document's room settlement is unrelated to token refusal and would add
	// late events to the no-effect snapshots.
	issue, _ := previous.createIssueIn(t, "ACME", "The old build must refuse delegation", "")
	issuePath := "/api/v1/issues/" + issue
	commentsPath := issuePath + "/comments"
	daemonHeaders := func(method, path string) http.Header {
		return delegationBaseHeaders(t, caller, method, delegationBaseDispatchOrigin+path, f.Daemon.AccessToken)
	}
	read := previous.send(t, http.MethodGet, issuePath, "", daemonHeaders(http.MethodGet, issuePath))
	var readIssue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(read.body, &readIssue); err != nil || read.status != http.StatusOK || readIssue.Key != issue {
		t.Fatalf("ordinary daemon's base Dispatch read = %s (%v), want the seeded issue", read, err)
	}
	const controlComment = "The ordinary daemon can comment through the old executable."
	comment := previous.send(t, http.MethodPost, commentsPath,
		fmt.Sprintf(`{"body":%q,"actor":{"kind":"session","id":"legion-daemon:ACME"}}`, controlComment), daemonHeaders(http.MethodPost, commentsPath))
	if comment.status != http.StatusCreated {
		t.Fatalf("ordinary daemon's base Dispatch comment = %s, want 201", comment)
	}
	var controlRecords, controlEvents int64
	if err := database.QueryRow(ctx, `select (select count(*) from comments where issue_key = $1 and body = $2),
		(select count(*) from events where issue_key = $1 and type = 'comment.created' and payload->>'body' = $2)`,
		issue, controlComment).Scan(&controlRecords, &controlEvents); err != nil {
		t.Fatal(err)
	}
	if controlRecords != 1 || controlEvents != 1 {
		t.Fatalf("ordinary comment stored %d records and %d events, want one of each", controlRecords, controlEvents)
	}
	evidence.json(t, "dispatch-controls.json", map[string]any{"read_status": read.status, "comment_status": comment.status, "comment_records": controlRecords, "comment_events": controlEvents})

	const refusedComment = "The delegated token must leave no old-build comment or event."
	before := delegationBaseDispatchState(t, database, issue, refusedComment)
	for _, probe := range []struct {
		name, method, path, body string
	}{
		{"dispatch-read", http.MethodGet, issuePath, ""},
		{"dispatch-comment", http.MethodPost, commentsPath, fmt.Sprintf(`{"body":%q,"actor":{"kind":"session","id":%q}}`, refusedComment, f.Subject.Session)},
	} {
		answer := previous.send(t, probe.method, probe.path, probe.body,
			delegationBaseHeaders(t, caller, probe.method, delegationBaseDispatchOrigin+probe.path, token))
		evidence.refusal(t, probe.name, probe.method, probe.path, tokenDigest, answer)
		if answer.status != http.StatusUnauthorized || answer.code() != "BROKER_TOKEN_NOT_A_SESSION" {
			t.Errorf("%s with the issued delegated token = %s, want 401 BROKER_TOKEN_NOT_A_SESSION", probe.name, answer)
		}
	}
	after := delegationBaseDispatchState(t, database, issue, refusedComment)
	evidence.json(t, "dispatch-no-effects.json", map[string]any{"before": before, "after": after})
	if before != after || after.MarkerComments != 0 || after.MarkerEvents != 0 {
		t.Errorf("delegated requests changed base Dispatch: before=%+v after=%+v", before, after)
	}

	_, natsURL := multiprocessNATS(t)
	listener := startDelegationBaseListener(t, listenerBinary, natsURL, f.Broker.URL,
		writeFile(t, "listener-account-token", f.Broker.ListenerToken))
	evidence.process("listener", listener.Process)
	listener.waitHealthy(t)
	const recipient = "ses_base_delegation_recipient"
	receiver := newDelegationBaseReceiver(t, natsURL, recipient)
	registered := listener.call(t, http.MethodPost, "/v1/interests/subscribe",
		fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"topics":[],"delivery":{"consumer":true,"epoch":"base-delegation-proof"}}`, recipient),
		http.Header{"Authorization": {"Bearer " + delegationBaseListenerBearer}})
	var registration struct {
		Delivery *struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal(registered.body, &registration); err != nil || registered.status != http.StatusOK || registration.Delivery == nil || registration.Delivery.Mode != "consumer" {
		t.Fatalf("base listener recipient registration = %s (%v), want 200 consumer mode", registered, err)
	}
	const sendPath = "/v1/messages/send"
	const controlMessage = "The ordinary daemon reaches the old listener's real consumer."
	sent := listener.call(t, http.MethodPost, sendPath,
		fmt.Sprintf(`{"target_session":%q,"source_session":"legion-daemon:ACME","message":%q}`, recipient, controlMessage),
		delegationBaseHeaders(t, caller, http.MethodPost, delegationBaseListenerOrigin+sendPath, f.Daemon.AccessToken))
	receiver.requireControl(t, sent, recipient, controlMessage)
	natsBefore := receiver.state(t)
	evidence.json(t, "listener-controls.json", map[string]any{"registration_status": registered.status, "send_status": sent.status, "consumer": natsBefore})
	refused := listener.call(t, http.MethodPost, sendPath,
		fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"The delegated token must not deliver this message."}`, recipient, f.Subject.Session),
		delegationBaseHeaders(t, caller, http.MethodPost, delegationBaseListenerOrigin+sendPath, token))
	evidence.refusal(t, "listener-send", http.MethodPost, sendPath, tokenDigest, refused)
	var listenerError struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(refused.body, &listenerError); err != nil || refused.status != http.StatusUnauthorized || listenerError.Error != "unauthorized" {
		t.Errorf("base listener delegated direct send = %s (%v), want 401 unauthorized", refused, err)
	}
	listener.Process.WaitForOutput(t, `"reason":"not_a_session"`)
	if !listener.refusedShape(sendPath) {
		t.Error("base listener logged no not_a_session broker-token rejection for the direct send")
	}
	natsAfter := receiver.state(t)
	evidence.json(t, "listener-no-effects.json", map[string]any{"before": natsBefore, "after": natsAfter, "refusal_reason": "not_a_session"})
	if !reflect.DeepEqual(natsBefore, natsAfter) {
		t.Errorf("delegated direct send changed the base listener's stream or recipient consumer: before=%+v after=%+v", natsBefore, natsAfter)
	}
	receiver.requireNoFrame(t)
	evidence.json(t, "issued-token-identity.json", map[string]any{"sha256": tokenDigest, "subject": f.Subject.Session, "acting_session": "legion-daemon:ACME", "proof_key_thumbprint": caller.JKT()})
}

type delegationBaseClaims struct {
	Active       bool              `json:"active"`
	Subject      string            `json:"sub"`
	Session      string            `json:"session"`
	Actor        map[string]string `json:"act"`
	ProjectScope string            `json:"project_scope"`
	Projects     []string          `json:"projects"`
	Person       string            `json:"person"`
	Service      string            `json:"service,omitempty"`
	Thumbprint   string            `json:"jkt"`
	ClientID     string            `json:"client_id"`
	ExpiresAt    int64             `json:"exp"`
	Scope        string            `json:"scope"`
}

func requireDelegationBaseIssuance(t *testing.T, f *ciphertest.DelegationRig, thumbprint string, started time.Time) delegationBaseClaims {
	t.Helper()
	response := f.Response
	if response.Status != http.StatusOK || response.AccessToken == "" || response.TokenType != "DPoP" {
		var refusal struct {
			Code        string `json:"code"`
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(response.Body, &refusal)
		t.Fatalf("real registered-session issuance = HTTP %d, code=%q error=%q description=%q; want 200 and an actual DPoP access token before probing old executables",
			response.Status, refusal.Code, refusal.Error, refusal.Description)
	}
	if response.RefreshToken != "" || response.ExpiresIn <= 0 || response.ExpiresIn > 900 {
		t.Fatalf("issued delegation lifetime=%d refresh_present=%t, want 1..900 seconds and no refresh", response.ExpiresIn, response.RefreshToken != "")
	}
	var issued map[string]json.RawMessage
	if err := json.Unmarshal(response.Body, &issued); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"refresh_token", "credential_id", "launcher_credential", "proxy"} {
		if _, exists := issued[field]; exists {
			t.Fatalf("real delegation issuance contains forbidden %s", field)
		}
	}
	var claims delegationBaseClaims
	raw := f.Broker.RawIntrospect(t, response.AccessToken)
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	var authority map[string]json.RawMessage
	if err := json.Unmarshal(raw, &authority); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"ci", "sign_in", "as_of", "machine", "credential_id"} {
		if _, exists := authority[field]; exists {
			t.Fatalf("real delegation introspection contains forbidden %s", field)
		}
	}
	if !claims.Active || claims.Subject != f.Subject.Session || claims.Session != f.Subject.Session ||
		!reflect.DeepEqual(claims.Actor, map[string]string{"sub": "legion-daemon:ACME"}) ||
		claims.ProjectScope != "delegated" || !reflect.DeepEqual(claims.Projects, []string{"ACME"}) ||
		claims.Person != f.Subject.Person || claims.Service != f.Subject.Service || claims.Scope != "" ||
		claims.Thumbprint != thumbprint || claims.ClientID != "dispatch-token-exchange" ||
		claims.ExpiresAt <= time.Now().Unix() || claims.ExpiresAt > started.Add(15*time.Minute).Unix() {
		t.Fatalf("real authenticated delegation introspection = %+v; want the registered subject, ACME daemon act, delegated project scope, subject identity, live bounded expiry and daemon-key binding", claims)
	}
	return claims
}

type delegationBaseDispatchEffects struct {
	Comments       int64 `json:"comments"`
	Events         int64 `json:"events"`
	MarkerComments int64 `json:"marker_comments"`
	MarkerEvents   int64 `json:"marker_events"`
}

func delegationBaseDispatchState(t *testing.T, database *pgx.Conn, issue, marker string) delegationBaseDispatchEffects {
	t.Helper()
	var state delegationBaseDispatchEffects
	if err := database.QueryRow(testwait.Context(t), `select
		(select count(*) from comments where issue_key = $1),
		(select count(*) from events where issue_key = $1),
		(select count(*) from comments where body = $2),
		(select count(*) from events where strpos(payload::text, $2) > 0)`, issue, marker).
		Scan(&state.Comments, &state.Events, &state.MarkerComments, &state.MarkerEvents); err != nil {
		t.Fatal(err)
	}
	return state
}
