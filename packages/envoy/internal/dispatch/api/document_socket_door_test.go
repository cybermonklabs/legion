package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type socketDoor struct {
	room, path, url string
	process         string
}

type socketAnswer struct {
	opened bool
	status int
	header http.Header
	body   string
}

func (door socketDoor) knock(t *testing.T, headers http.Header) socketAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, door.url, nil)
	if err != nil {
		t.Fatalf("build the upgrade at %s: %v", door.path, err)
	}
	for name, values := range headers {
		request.Header[name] = values
	}
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Sec-WebSocket-Version", "13")
	request.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	transport := &http.Transport{DisableKeepAlives: true, DisableCompression: true}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("the upgrade at %s got no answer: %v", door.path, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusSwitchingProtocols {
		return socketAnswer{opened: true, status: response.StatusCode, header: response.Header}
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to the upgrade at %s: %v", door.path, err)
	}
	return socketAnswer{status: response.StatusCode, header: response.Header, body: string(body)}
}

func openedDoor(t *testing.T, server *httptest.Server, artifactID string, cookie *http.Cookie) socketDoor {
	t.Helper()
	door := socketDoor{room: artifactID, path: "/ws/doc/" + artifactID}
	door.url = server.URL + door.path
	signedIn := door.knock(t, http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}})
	if !signedIn.opened {
		t.Fatalf("the signed-in person's cookie at %s answered %d %s, want 101", door.path, signedIn.status, strings.TrimSpace(signedIn.body))
	}
	if door.process = signedIn.header.Get(docs.ProcessHeader); door.process == "" {
		t.Fatalf("the 101 at %s names no process (%s), so a refusal that names none could not be told from one that names it", door.path, docs.ProcessHeader)
	}
	return door
}

func (door socketDoor) presenting(t *testing.T, caller *brokerCaller, token string) http.Header {
	t.Helper()
	return presentingAt(t, caller, door.room, token)
}

func credentialsIn(headers http.Header) []string {
	var credentials []string
	for _, authorization := range headers.Values("Authorization") {
		if _, token, _ := strings.Cut(authorization, " "); token != "" {
			credentials = append(credentials, token)
		}
	}
	for _, proof := range headers.Values("DPoP") {
		if proof != "" {
			credentials = append(credentials, proof)
		}
	}
	for _, cookie := range (&http.Request{Header: headers}).Cookies() {
		credentials = append(credentials, cookie.Value)
	}
	return credentials
}
<<<<<<< ours
||||||| base

// TestADocumentSocketRefusesEachCredentialItDoesNotAdmit sends GET /ws/doc/{room} each credential
// the socket does not admit, alone, as a websocket upgrade: no credential; a cookie whose session
// ended, alone and with the shared bearer beside it; a cookie whose lapsed confirmation the
// sign-in issuer cannot renew, alone and with the shared bearer beside it; the shared bearer, with
// and without X-Dispatch-Actor; a personal token that writes and one that only reads; a
// service-account token on a server that verifies them; each limited token the broker issued,
// which the socket answers as GET /ws/live does: a read-only one, a read-only one that carries a
// cut, a results token and an approve-only token; each broker-issued token the API refuses, and a
// broker-issued token on a server with no broker. Each is refused before the upgrade: no socket
// opens, the answer is the row's status with the row's code as JSON, it names the process that
// server's document service named on the 101 it answered a signed-in person's cookie with
// (openedDoor), and it repeats nothing of the credential. The empty bucket's refusal carries
// Retry-After too.
func TestADocumentSocketRefusesEachCredentialItDoesNotAdmit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const sharedBearer = "Bearer agent-token"

	served := newDocumentSocketTokenRig(t, time.Hour, nil, verifyingServiceAccounts, withBrokerTokenServer)
	served.createSpec(t)
	door := openedDoor(t, served.server, served.artifactID, served.cookie)
	broker := served.broker
	caller := newBrokerCaller(t)
	writer := mintPersonalToken(t, served.tokens.handler, brokerTestPerson, "a writer", []string{model.ScopePerson}).Token
	reader := readOnlyPersonalTokens(t, served.tokens)[0].token
	serviceAccount := served.serviceTokens.mint(t, serviceTokenAudience)
	if err := served.sessions.RevokeSessions(ctx, documentSocketPerson); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	ended := http.Header{"Cookie": {served.cookie.Name + "=" + served.cookie.Value}}

	limited := newDocumentSocketTokenRig(t, time.Hour, nil, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Minute, Burst: 1}
	}))
	limited.createSpec(t)
	limitedDoor := openedDoor(t, limited.server, limited.artifactID, limited.cookie)

	refused := "http://" + testport.Refused(t)
	unanswered := newDocumentSocketTokenRig(t, time.Hour, nil, brokerTokenOptions(func(o *ciphertoken.Options) { o.BrokerURL = refused }))
	unanswered.createSpec(t)
	unansweredDoor := openedDoor(t, unanswered.server, unanswered.artifactID, unanswered.cookie)

	pooled := newDocumentSocketRig(t, time.Hour, clocktest.New(time.Now()))
	pooledDoor := openedDoor(t, pooled.server, pooled.artifactID, pooled.cookie)
	if _, err := pooled.database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, pooled.email); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	pooled.pool.FailToken(http.StatusServiceUnavailable, "")
	lapsed := http.Header{"Cookie": {pooled.cookie.Name + "=" + pooled.cookie.Value}}

	beside := func(cookie http.Header, authorization string) http.Header {
		headers := cookie.Clone()
		headers.Set("Authorization", authorization)
		return headers
	}
	alone := func(headers http.Header) func(*testing.T) http.Header {
		return func(*testing.T) http.Header { return headers }
	}
	live := func(token string) string {
		broker.Says(token, liveNamedToken(caller.jkt))
		return token
	}

	for _, row := range []struct {
		name       string
		door       socketDoor
		headers    func(t *testing.T) http.Header
		status     int
		code       string
		retryAfter string
	}{
		{name: "no credential", door: door, headers: alone(http.Header{}),
			status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "a cookie whose session ended", door: door, headers: alone(ended),
			status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "a cookie whose lapsed confirmation the issuer cannot renew", door: pooledDoor, headers: alone(lapsed),
			status: http.StatusServiceUnavailable, code: "SIGNIN_UNAVAILABLE"},
		{name: "the same lapsed cookie with the shared bearer beside it", door: pooledDoor, headers: alone(beside(lapsed, sharedBearer)),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a cookie whose session ended, with the shared bearer beside it", door: door, headers: alone(beside(ended, sharedBearer)),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "the shared bearer", door: door, headers: alone(http.Header{"Authorization": {sharedBearer}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "the shared bearer with X-Dispatch-Actor", door: door, headers: alone(http.Header{
			"Authorization":    {sharedBearer},
			"X-Dispatch-Actor": {`{"kind":"session","id":"ses_the_shared_bearer_names"}`},
		}), status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a personal agent token that writes", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + writer}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a read-only personal token", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + reader}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a service-account token on a server that verifies them", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + serviceAccount}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a read-only broker token", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-read-only-token-at-the-door"
			broker.Says(token, readOnlyToken(caller.jkt))
			return door.presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "READ_ONLY_TOKEN"},
		{name: "a read-only broker token that carries a cut", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-cut-token-at-the-door"
			broker.Says(token, cutTokenAnswer(t, caller.jkt, asof.CutAt(time.Now().Add(-time.Hour))))
			return door.presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "AS_OF_TOKEN_NOT_SERVED"},
		{name: "a results token", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-results-token-at-the-door"
			broker.Says(token, resultsOnlyToken(caller.jkt, "TEST"))
			return door.presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "RESULTS_ONLY_TOKEN"},
		{name: "an approve-only token", door: door, headers: func(t *testing.T) http.Header {
			const token = "an-approve-only-token-at-the-door"
			broker.Says(token, approveOnlyAnswer(caller.jkt))
			return door.presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "APPROVE_ONLY_TOKEN"},
		{name: "a broker token that names no session", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-machine-logins-own-token-at-the-door"
			broker.Says(token, machineLoginToken(caller.jkt))
			return door.presenting(t, caller, token)
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_A_SESSION"},
		{name: "a DPoP token with no proof", door: door, headers: func(*testing.T) http.Header {
			return http.Header{"Authorization": {"DPoP " + live("a-live-token-with-no-proof")}}
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a spent proof", door: door, headers: func(t *testing.T) http.Header {
			spent := door.presenting(t, caller, live("a-token-whose-upgrade-spent-its-proof"))
			if admitted := door.knock(t, spent); !admitted.opened {
				t.Errorf("the upgrade whose proof the row presents again answered %d %s, want 101: only an admitted upgrade spends its proof",
					admitted.status, strings.TrimSpace(admitted.body))
			}
			return spent
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a proof naming another target", door: door, headers: func(t *testing.T) http.Header {
			return presentedHeaders(caller.presenting(t, http.MethodGet, liveSocketPattern, live("a-token-proved-for-another-target"), nil))
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a proof signed by another key", door: door, headers: func(t *testing.T) http.Header {
			return door.presenting(t, newBrokerCaller(t), live("a-token-bound-to-another-key"))
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_KEY_MISMATCH"},
		{name: "a token the broker does not hold live", door: door, headers: func(t *testing.T) http.Header {
			return door.presenting(t, caller, "a-token-the-broker-never-issued")
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "a source whose bucket is empty", door: limitedDoor, headers: func(t *testing.T) http.Header {
			spend, err := http.NewRequestWithContext(t.Context(), http.MethodGet, limited.server.URL+"/api/v1/whoami", nil)
			if err != nil {
				t.Fatalf("build the request that empties the bucket: %v", err)
			}
			spend.Header = presentedHeaders(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "a-token-that-empties-the-bucket", nil))
			response, err := limited.server.Client().Do(spend)
			if err != nil {
				t.Fatalf("GET /api/v1/whoami to empty the bucket: %v", err)
			}
			defer response.Body.Close()
			var refusal refusalAnswer
			if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil || response.StatusCode != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
				t.Fatalf("the request that empties the bucket answered %d %+v (%v), want 401 BROKER_TOKEN_NOT_ACTIVE", response.StatusCode, refusal, err)
			}
			return limitedDoor.presenting(t, caller, "a-token-the-empty-bucket-turns-away")
		}, status: http.StatusTooManyRequests, code: "BROKER_TOKEN_RATE_LIMITED", retryAfter: "60"},
		{name: "a broker that does not answer", door: unansweredDoor, headers: func(t *testing.T) http.Header {
			return unansweredDoor.presenting(t, caller, "a-token-no-broker-answers-for")
		}, status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
		{name: "a DPoP token on a server with no broker configured", door: pooledDoor, headers: func(t *testing.T) http.Header {
			return pooledDoor.presenting(t, caller, "a-token-nobody-here-decides")
		}, status: http.StatusUnauthorized, code: "UNAUTHORIZED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			headers := row.headers(t)
			answer := row.door.knock(t, headers)
			if answer.opened {
				t.Fatalf("the socket opened (%d), want the upgrade refused %d %s", answer.status, row.status, row.code)
			}
			var refusal refusalAnswer
			if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || answer.status != row.status || refusal.Code != row.code {
				t.Errorf("answered %d %s, want %d %s as JSON", answer.status, strings.TrimSpace(answer.body), row.status, row.code)
			}
			if named := answer.header.Get(docs.ProcessHeader); named != row.door.process {
				t.Errorf("the refusal names the process %q in %s, want %q, the one this server's document service named on its 101", named, docs.ProcessHeader, row.door.process)
			}
			for _, credential := range credentialsIn(headers) {
				if strings.Contains(answer.body, credential) {
					t.Errorf("the refusal repeats the credential %q the upgrade carried: %s", credential, answer.body)
				}
			}
			if row.retryAfter != "" && answer.header.Get("Retry-After") != row.retryAfter {
				t.Errorf("Retry-After = %q, want %q, the bucket's refill in whole seconds", answer.header.Get("Retry-After"), row.retryAfter)
			}
		})
	}
}
=======

func TestADocumentSocketRefusesEachCredentialItDoesNotAdmit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const sharedBearer = "Bearer agent-token"

	served := newDocumentSocketTokenRig(t, time.Hour, nil, verifyingServiceAccounts, withBrokerTokenServer)
	served.createSpec(t)
	door := openedDoor(t, served.server, served.artifactID, served.cookie)
	broker := served.broker
	caller := newBrokerCaller(t)
	writer := mintPersonalToken(t, served.tokens.handler, brokerTestPerson, "a writer", []string{model.ScopePerson}).Token
	reader := readOnlyPersonalTokens(t, served.tokens)[0].token
	serviceAccount := served.serviceTokens.mint(t, serviceTokenAudience)
	if err := served.sessions.RevokeSessions(ctx, documentSocketPerson); err != nil {
		t.Fatalf("sign out: %v", err)
	}
	ended := http.Header{"Cookie": {served.cookie.Name + "=" + served.cookie.Value}}

	limited := newDocumentSocketTokenRig(t, time.Hour, nil, brokerTokenOptions(func(o *ciphertoken.Options) {
		o.AddressLimit = ratelimit.Limit{Every: time.Minute, Burst: 1}
	}))
	limited.createSpec(t)
	limitedDoor := openedDoor(t, limited.server, limited.artifactID, limited.cookie)

	refused := "http://" + testport.Refused(t)
	unanswered := newDocumentSocketTokenRig(t, time.Hour, nil, brokerTokenOptions(func(o *ciphertoken.Options) { o.BrokerURL = refused }))
	unanswered.createSpec(t)
	unansweredDoor := openedDoor(t, unanswered.server, unanswered.artifactID, unanswered.cookie)

	pooled := newDocumentSocketRig(t, time.Hour, clocktest.New(time.Now()))
	pooledDoor := openedDoor(t, pooled.server, pooled.artifactID, pooled.cookie)
	if _, err := pooled.database.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, pooled.email); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
	pooled.pool.FailToken(http.StatusServiceUnavailable, "")
	lapsed := http.Header{"Cookie": {pooled.cookie.Name + "=" + pooled.cookie.Value}}

	beside := func(cookie http.Header, authorization string) http.Header {
		headers := cookie.Clone()
		headers.Set("Authorization", authorization)
		return headers
	}
	alone := func(headers http.Header) func(*testing.T) http.Header {
		return func(*testing.T) http.Header { return headers }
	}
	live := func(token string) string {
		broker.Says(token, liveNamedToken(caller.jkt))
		return token
	}

	for _, row := range []struct {
		name       string
		door       socketDoor
		headers    func(t *testing.T) http.Header
		status     int
		code       string
		retryAfter string
	}{
		{name: "no credential", door: door, headers: alone(http.Header{}),
			status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "a cookie whose session ended", door: door, headers: alone(ended),
			status: http.StatusUnauthorized, code: "NO_IDENTITY"},
		{name: "a cookie whose lapsed confirmation the issuer cannot renew", door: pooledDoor, headers: alone(lapsed),
			status: http.StatusServiceUnavailable, code: "SIGNIN_UNAVAILABLE"},
		{name: "the same lapsed cookie with the shared bearer beside it", door: pooledDoor, headers: alone(beside(lapsed, sharedBearer)),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a cookie whose session ended, with the shared bearer beside it", door: door, headers: alone(beside(ended, sharedBearer)),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "the shared bearer", door: door, headers: alone(http.Header{"Authorization": {sharedBearer}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "the shared bearer with X-Dispatch-Actor", door: door, headers: alone(http.Header{
			"Authorization":    {sharedBearer},
			"X-Dispatch-Actor": {`{"kind":"session","id":"ses_the_shared_bearer_names"}`},
		}), status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a personal agent token that writes", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + writer}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a read-only personal token", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + reader}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a service-account token on a server that verifies them", door: door, headers: alone(http.Header{"Authorization": {"Bearer " + serviceAccount}}),
			status: http.StatusUnauthorized, code: "DOC_SOCKET_CREDENTIAL_REFUSED"},
		{name: "a read-only broker token", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-read-only-token-at-the-door"
			broker.Says(token, readOnlyToken(caller.jkt))
			return door.presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "READ_ONLY_TOKEN"},
		{name: "a read-only broker token that carries a cut", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-cut-token-at-the-door"
			broker.Says(token, cutTokenAnswer(t, caller.jkt, asof.CutAt(time.Now().Add(-time.Hour))))
			return door.presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "AS_OF_TOKEN_NOT_SERVED"},
		{name: "a results token", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-results-token-at-the-door"
			broker.Says(token, resultsOnlyToken(caller.jkt, "TEST"))
			return door.presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "RESULTS_ONLY_TOKEN"},
		{name: "an approve-only token", door: door, headers: func(t *testing.T) http.Header {
			const token = "an-approve-only-token-at-the-door"
			broker.Says(token, approveOnlyAnswer(caller.jkt))
			return door.presenting(t, caller, token)
		}, status: http.StatusForbidden, code: "APPROVE_ONLY_TOKEN"},
		{name: "a broker token that names no session", door: door, headers: func(t *testing.T) http.Header {
			const token = "a-machine-logins-own-token-at-the-door"
			broker.Says(token, machineLoginToken(caller.jkt))
			return door.presenting(t, caller, token)
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_A_SESSION"},
		{name: "a DPoP token with no proof", door: door, headers: func(*testing.T) http.Header {
			return http.Header{"Authorization": {"DPoP " + live("a-live-token-with-no-proof")}}
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a spent proof", door: door, headers: func(t *testing.T) http.Header {
			spent := door.presenting(t, caller, live("a-token-whose-upgrade-spent-its-proof"))
			if admitted := door.knock(t, spent); !admitted.opened {
				t.Errorf("the upgrade whose proof the row presents again answered %d %s, want 101: only an admitted upgrade spends its proof",
					admitted.status, strings.TrimSpace(admitted.body))
			}
			return spent
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a proof naming another target", door: door, headers: func(t *testing.T) http.Header {
			return presentedHeaders(caller.presenting(t, http.MethodGet, liveSocketPattern, live("a-token-proved-for-another-target"), nil))
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_PROOF_INVALID"},
		{name: "a proof signed by another key", door: door, headers: func(t *testing.T) http.Header {
			return door.presenting(t, newBrokerCaller(t), live("a-token-bound-to-another-key"))
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_KEY_MISMATCH"},
		{name: "a token the broker does not hold live", door: door, headers: func(t *testing.T) http.Header {
			return door.presenting(t, caller, "a-token-the-broker-never-issued")
		}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "a source whose bucket is empty", door: limitedDoor, headers: func(t *testing.T) http.Header {
			spend, err := http.NewRequestWithContext(t.Context(), http.MethodGet, limited.server.URL+"/api/v1/whoami", nil)
			if err != nil {
				t.Fatalf("build the request that empties the bucket: %v", err)
			}
			spend.Header = presentedHeaders(caller.presenting(t, http.MethodGet, "/api/v1/whoami", "a-token-that-empties-the-bucket", nil))
			response, err := limited.server.Client().Do(spend)
			if err != nil {
				t.Fatalf("GET /api/v1/whoami to empty the bucket: %v", err)
			}
			defer response.Body.Close()
			var refusal refusalAnswer
			if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil || response.StatusCode != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
				t.Fatalf("the request that empties the bucket answered %d %+v (%v), want 401 BROKER_TOKEN_NOT_ACTIVE", response.StatusCode, refusal, err)
			}
			return limitedDoor.presenting(t, caller, "a-token-the-empty-bucket-turns-away")
		}, status: http.StatusTooManyRequests, code: "BROKER_TOKEN_RATE_LIMITED", retryAfter: "60"},
		{name: "a broker that does not answer", door: unansweredDoor, headers: func(t *testing.T) http.Header {
			return unansweredDoor.presenting(t, caller, "a-token-no-broker-answers-for")
		}, status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
		{name: "a DPoP token on a server with no broker configured", door: pooledDoor, headers: func(t *testing.T) http.Header {
			return pooledDoor.presenting(t, caller, "a-token-nobody-here-decides")
		}, status: http.StatusUnauthorized, code: "UNAUTHORIZED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			headers := row.headers(t)
			answer := row.door.knock(t, headers)
			if answer.opened {
				t.Fatalf("the socket opened (%d), want the upgrade refused %d %s", answer.status, row.status, row.code)
			}
			var refusal refusalAnswer
			if err := json.Unmarshal([]byte(answer.body), &refusal); err != nil || answer.status != row.status || refusal.Code != row.code {
				t.Errorf("answered %d %s, want %d %s as JSON", answer.status, strings.TrimSpace(answer.body), row.status, row.code)
			}
			if named := answer.header.Get(docs.ProcessHeader); named != row.door.process {
				t.Errorf("the refusal names the process %q in %s, want %q, the one this server's document service named on its 101", named, docs.ProcessHeader, row.door.process)
			}
			for _, credential := range credentialsIn(headers) {
				if strings.Contains(answer.body, credential) {
					t.Errorf("the refusal repeats the credential %q the upgrade carried: %s", credential, answer.body)
				}
			}
			if row.retryAfter != "" && answer.header.Get("Retry-After") != row.retryAfter {
				t.Errorf("Retry-After = %q, want %q, the bucket's refill in whole seconds", answer.header.Get("Retry-After"), row.retryAfter)
			}
		})
	}
}
>>>>>>> theirs
