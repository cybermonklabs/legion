//go:build multiprocess

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const revokeBound = 10 * time.Second

const revokeOpenBound = 3 * time.Second

const revokeWriterEvery = 200 * time.Millisecond

var revokeClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func revokeSend(process *dispatchProcess, method, path, body string, header http.Header) (httpAnswer, error) {
	request, err := http.NewRequest(method, process.url(path), strings.NewReader(body))
	if err != nil {
		return httpAnswer{}, err
	}
	request.Host = revokeHost
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, values := range header {
		request.Header[name] = values
	}
	response, err := revokeClient.Do(request)
	if err != nil {
		return httpAnswer{}, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return httpAnswer{}, err
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: answer}, nil
}

func revokeCall(t *testing.T, process *dispatchProcess, method, path, body string, header http.Header, status int) []byte {
	t.Helper()
	answer, err := revokeSend(process, method, path, body, header)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	if answer.status != status {
		t.Fatalf("%s %s: %s, want %d", method, path, answer, status)
	}
	return answer.body
}

func signInOn(t *testing.T, process *dispatchProcess, login string) http.Header {
	t.Helper()
	answer, err := revokeSend(process, http.MethodGet, "/auth/_dev/signin?login="+url.QueryEscape(login), "", nil)
	if err != nil || answer.status != http.StatusFound {
		t.Fatalf("dev sign-in of %s: %v %s, want 302 with its session cookie", login, err, answer)
	}
	for _, raw := range answer.header.Values("Set-Cookie") {
		cookie, err := http.ParseSetCookie(raw)
		if err == nil && cookie.Value != "" {
			return http.Header{"Cookie": {cookie.Name + "=" + cookie.Value}, "Origin": {revokeOrigin}}
		}
	}
	t.Fatalf("dev sign-in of %s set no session cookie: %s", login, answer)
	return nil
}

type revokeSocket struct {
	opened time.Time
	ended  chan struct{}
	at     time.Time
	err    error
	frames int
}

func openLiveOn(t *testing.T, process *dispatchProcess, header http.Header) *revokeSocket {
	t.Helper()
	dialed := header.Clone()
	dialed.Del("Origin")
	dialed.Set("Host", revokeHost)
	target := "ws://127.0.0.1:" + strconv.Itoa(process.port) + "/ws/live"
	if dialed.Get("Cookie") != "" {
		target += "?" + contracts.LiveSocketWebBuildParam + "=dev"
	}
	conn, response, err := gws.DefaultDialer.Dial(target, dialed)
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open the live socket: %v (%s)\n%s", err, status, process.Output.String())
	}
	socket := &revokeSocket{opened: time.Now(), ended: make(chan struct{})}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.WriteJSON(map[string]any{"type": "subscribe", "sub": "events", "view": map[string]string{"kind": "events"}}); err != nil {
		t.Fatalf("subscribe the live socket to the event feed: %v", err)
	}
	go func() {
		defer close(socket.ended)
		for {
			kind, _, err := conn.ReadMessage()
			if err != nil {
				socket.at, socket.err = time.Now(), err
				return
			}
			if kind == gws.TextMessage {
				socket.frames++
			}
		}
	}()
	return socket
}

func openDocumentOn(t *testing.T, process *dispatchProcess, artifactID string, header http.Header) *revokeSocket {
	t.Helper()
	dialed := header.Clone()
	dialed.Del("Origin")
	dialed.Set("Host", revokeHost)
	peer := docstest.Dial(t, "ws://127.0.0.1:"+strconv.Itoa(process.port)+"/ws/doc/"+artifactID+"?schema_version="+strconv.Itoa(pmdoc.SchemaVersion()), dialed, artifactID, crdt.New())
	t.Cleanup(peer.Close)
	socket := &revokeSocket{opened: time.Now(), ended: make(chan struct{})}
	go func() {
		defer close(socket.ended)
		<-peer.Ended
		socket.at = time.Now()
		socket.err = fmt.Errorf("the document socket ended with close frame %d (0 for none)", peer.CloseFrame())
	}()
	return socket
}

func firstRefusal(t *testing.T, process *dispatchProcess, header func() http.Header) (time.Time, string) {
	t.Helper()
	type refusal struct {
		at     time.Time
		answer httpAnswer
	}
	got := testwait.Until(t, "B to refuse the revoked credential", func() (refusal, bool) {
		answer, err := revokeSend(process, http.MethodGet, "/api/v1/whoami", "", header())
		if err != nil {
			t.Fatalf("GET /api/v1/whoami on B: %v", err)
		}
		return refusal{at: time.Now(), answer: answer}, answer.status == http.StatusUnauthorized
	})
	return got.at, got.answer.code()
}

type revokeRow struct {
	name    string
	revoked time.Time
	sockets map[string]*revokeSocket
	refused time.Time
	code    string
	bound   time.Duration
	hold    time.Duration
}

func revokeAtTheBroker(t *testing.T, rig *ciphertest.Rig, token string) time.Time {
	t.Helper()
	form := url.Values{"token": {token}, "token_type_hint": {"access_token"}, "client_id": {oauthwire.ExchangeClientID}}
	request, err := http.NewRequest(http.MethodPost, rig.URL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+rig.UIToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("revoke the token at the broker: %v", err)
	}
	answered := time.Now()
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("revoke the token at the broker: %d %s, want 200", response.StatusCode, body)
	}
	if read := rig.Introspect(t, token); read.Active {
		t.Fatalf("the broker still reads the revoked token as live: %+v", read)
	}
	return answered
}

// Across two processes: on B, a cookie opens a live socket and a document socket, a personal
// token opens a live socket, and a broker token opens a live socket and, in a row of its own with
// a token of its own, a document socket, each live socket subscribed to the event feed, which a
// writer on A feeds an event every 200 ms; within 3 seconds of each open its credential is
// revoked: a sign-out through A, a sign-in ended as Membership ends one (the person's session
// generation advanced and their sign-in forgotten in the database, GroupRule.End; the dev sign-in
// confirms no membership, so no process ends one itself), a revoke of the personal token through
// A, and a revoke of each broker token at the broker. A personal token minted 30 seconds ahead
// also reaches its expiry. For each, the row measures the time from the revocation's commit, or
// the expiry, to each socket's close on B and to B's first refused request: at most 10 seconds for
// the sign-ins and the personal tokens, and for a broker token at most a second more than the
// verifier kept the broker's answer (ciphertoken.AffirmativeCacheTTL, or less where the token's
// own expiry comes sooner, read from the broker's introspection of it). Each live socket ends on a
// close frame of 1008, after which gorilla delivers no frame; each document socket ends with none.
// The test logs the times as one table.
//
// Its negative control is DISPATCH_REVOKE_TEST_CHECK=15s in the test's environment, given to both
// processes as DISPATCH_TEST_CREDENTIAL_CHECK: the first check then falls 15 seconds after each
// open, and the cookie's socket on B outlives the sign-out by more than 10 seconds. The broker
// token's document-socket row has a control of its own, a build of the processes whose document
// socket asks after a broker token only each roomReadInterval (15 s), as a check on the heartbeat
// would: that row alone fails, its socket outliving the hold and a second.
func TestARevokedCredentialClosesItsSocketsOnTheOtherProcessWithinTenSeconds(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	rig := ciphertest.NewRig(t)
	pair := newPair(t)
	accountToken := writeFile(t, "dispatch-account-token", rig.UIToken)
	env := map[string]string{
		"DISPATCH_DEV_SIGNIN":                       "1",
		"DISPATCH_DEV_SIGNIN_SHARED_KEY":            "credential-revoke-harness",
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":          "",
		"DISPATCH_INSECURE_COOKIE":                  "1",
		"DISPATCH_SERVER_URL":                       revokeOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                rig.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": accountToken,
	}
	if check := os.Getenv("DISPATCH_REVOKE_TEST_CHECK"); check != "" {
		t.Logf("DISPATCH_REVOKE_TEST_CHECK=%s: both processes check their sockets every %s (DISPATCH_TEST_CREDENTIAL_CHECK), so the rows' sockets outlive 10 seconds", check, check)
		env["DISPATCH_TEST_CREDENTIAL_CHECK"] = check
	}
	pair.a = startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, Env: env})
	pair.b = startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, Env: env})
	pair.a.waitHealthy(t)
	pair.b.waitHealthy(t)
	a, b := pair.a, pair.b

	writer := signInOn(t, a, "writer@d.example")
	revokeCall(t, a, http.MethodPost, "/api/v1/projects", `{"key":"EXAMPLE","name":"Example"}`, writer, http.StatusCreated)
	var issue struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(revokeCall(t, a, http.MethodPost, "/api/v1/issues", `{"project":"EXAMPLE","title":"Renamed every 200 ms","spec":"A spec.","force":true}`, writer, http.StatusCreated), &issue); err != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("create the writer's issue: %v", err)
	}
	stop, written := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(written)
		ticker := time.NewTicker(revokeWriterEvery)
		defer ticker.Stop()
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_, _ = revokeSend(a, http.MethodPatch, "/api/v1/issues/"+issue.Key, fmt.Sprintf(`{"title":"Renamed %d"}`, n), writer)
			}
		}
	}()

	var mu sync.Mutex
	var rows []*revokeRow
	record := func(row *revokeRow) {
		mu.Lock()
		defer mu.Unlock()
		rows = append(rows, row)
	}
	t.Cleanup(func() {
		close(stop)
		<-written
		logRevokeTable(t, rows)
	})

	check := func(t *testing.T, row *revokeRow, openBound bool) {
		t.Helper()
		record(row)
		for what, socket := range row.sockets {
			if openBound && row.revoked.Sub(socket.opened) > revokeOpenBound {
				t.Errorf("%s: the revocation was answered %s after the %s opened, want within %s", row.name, row.revoked.Sub(socket.opened), what, revokeOpenBound)
			}
			if took := socket.at.Sub(row.revoked); took > row.bound {
				t.Errorf("%s: the %s on B closed %s after the revocation, want within %s (%v)", row.name, what, took, row.bound, socket.err)
			}
			if what != "document socket" {
				var closed *gws.CloseError
				if !errors.As(socket.err, &closed) || closed.Code != gws.ClosePolicyViolation {
					t.Errorf("%s: the %s on B ended with %v, want a close frame of 1008, after which no frame is delivered", row.name, what, socket.err)
				}
			}
		}
		if took := row.refused.Sub(row.revoked); took > row.bound {
			t.Errorf("%s: B first refused the credential %s after the revocation, want within %s (%s)", row.name, took, row.bound, row.code)
		}
	}
	await := func(t *testing.T, row *revokeRow) {
		t.Helper()
		for what, socket := range row.sockets {
			testwait.Receive(t, row.name+": the "+what+" on B to close", socket.ended)
		}
	}

	t.Run("a sign-out through A", func(t *testing.T) {
		t.Parallel()
		person := signInOn(t, a, "signed.out@d.example")
		var spec struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}
		if err := json.Unmarshal(revokeCall(t, a, http.MethodPost, "/api/v1/issues", `{"project":"EXAMPLE","title":"Their spec","spec":"Their spec.","force":true}`, person, http.StatusCreated), &spec); err != nil || spec.PrimaryArtifactID == "" {
			t.Fatalf("create the person's spec: %v", err)
		}
		row := &revokeRow{name: "a sign-out", bound: revokeBound, sockets: map[string]*revokeSocket{}}
		row.sockets["document socket"] = openDocumentOn(t, b, spec.PrimaryArtifactID, person)
		row.sockets["live socket"] = openLiveOn(t, b, person)
		revokeCall(t, a, http.MethodPost, "/auth/logout", "", person, http.StatusOK)
		row.revoked = time.Now()
		row.refused, row.code = firstRefusal(t, b, func() http.Header { return person })
		await(t, row)
		check(t, row, true)
	})
	t.Run("a sign-in Membership ends", func(t *testing.T) {
		t.Parallel()
		const login = "membership.ended@d.example"
		person := signInOn(t, a, login)
		row := &revokeRow{name: "a sign-in Membership ends", bound: revokeBound, sockets: map[string]*revokeSocket{}}
		row.sockets["live socket"] = openLiveOn(t, b, person)
		people := peoplestore.NewPgPeopleStore(pair.database.Pool, auth.SingleSigningKey("credential-revoke"), nil)
		if err := (identity.GroupRule{}).End(context.Background(), people, peoplestore.NewPgSessionStore(pair.database.Pool), login, "", "the row ends the sign-in"); !errors.Is(err, identity.ErrNoIdentity) {
			t.Fatalf("end the sign-in as Membership does: %v, want the sign-in ended", err)
		}
		row.revoked = time.Now()
		row.refused, row.code = firstRefusal(t, b, func() http.Header { return person })
		await(t, row)
		check(t, row, true)
	})
	t.Run("a personal token's revoke through A", func(t *testing.T) {
		t.Parallel()
		person := signInOn(t, a, "token.owner@d.example")
		var minted expiringToken
		if err := json.Unmarshal(revokeCall(t, a, http.MethodPost, "/api/v1/me/agent-tokens", encodedBody(t, map[string]any{"name": "revoked", "scopes": []string{model.ScopePerson}}), person, http.StatusCreated), &minted); err != nil || minted.Token == "" {
			t.Fatalf("mint the token: %v", err)
		}
		bearer := http.Header{"Authorization": {"Bearer " + minted.Token}}
		row := &revokeRow{name: "a personal token's revoke", bound: revokeBound, sockets: map[string]*revokeSocket{}}
		row.sockets["live socket"] = openLiveOn(t, b, bearer)
		revokeCall(t, a, http.MethodDelete, "/api/v1/me/agent-tokens/"+minted.ID, "", person, http.StatusNoContent)
		row.revoked = time.Now()
		row.refused, row.code = firstRefusal(t, b, func() http.Header { return bearer })
		await(t, row)
		check(t, row, true)
		if row.code != "TOKEN_REVOKED" {
			t.Errorf("B refused the revoked token with %q, want TOKEN_REVOKED", row.code)
		}
	})
	t.Run("a personal token's expiry", func(t *testing.T) {
		t.Parallel()
		person := signInOn(t, a, "token.expiry@d.example")
		expiry := expiryDatabaseNow(t, pair.database).Add(30 * time.Second)
		var minted expiringToken
		if err := json.Unmarshal(revokeCall(t, a, http.MethodPost, "/api/v1/me/agent-tokens", encodedBody(t, map[string]any{"name": "expires", "scopes": []string{model.ScopePerson}, "expires_at": expiry.Format(time.RFC3339Nano)}), person, http.StatusCreated), &minted); err != nil || minted.Token == "" {
			t.Fatalf("mint the token: %v", err)
		}
		bearer := http.Header{"Authorization": {"Bearer " + minted.Token}}
		row := &revokeRow{name: "a personal token's expiry", bound: revokeBound, sockets: map[string]*revokeSocket{}}
		row.sockets["live socket"] = openLiveOn(t, b, bearer)
		testwait.Until(t, "the database's clock to pass the token's expiry "+expiry.Format(time.RFC3339Nano), func() (time.Time, bool) {
			now := expiryDatabaseNow(t, pair.database)
			return now, now.After(expiry)
		})
		row.revoked = expiry
		row.refused, row.code = firstRefusal(t, b, func() http.Header { return bearer })
		await(t, row)
		check(t, row, false)
		if row.code != "TOKEN_EXPIRED" {
			t.Errorf("B refused the expired token with %q, want TOKEN_EXPIRED", row.code)
		}
	})
	brokerRow := func(t *testing.T, name, what string, open func(token string, key *ecdsa.PrivateKey) *revokeSocket) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		token := brokerToken(t, rig, key)
		row := &revokeRow{name: name, sockets: map[string]*revokeSocket{what: open(token, key)}}
		row.hold = ciphertoken.AffirmativeCacheTTL
		if expires := time.Unix(rig.Introspect(t, token).ExpiresAt, 0); time.Until(expires) < row.hold {
			row.hold = time.Until(expires)
		}
		row.bound = row.hold + time.Second
		row.revoked = revokeAtTheBroker(t, rig, token)
		row.refused, row.code = firstRefusal(t, b, func() http.Header { return brokerHeaders(t, key, token, http.MethodGet, "/api/v1/whoami") })
		await(t, row)
		check(t, row, true)
		if row.code != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Errorf("B refused the revoked broker token with %q, want BROKER_TOKEN_NOT_ACTIVE", row.code)
		}
	}
	t.Run("a broker token's revoke at the broker", func(t *testing.T) {
		t.Parallel()
		brokerRow(t, "a broker token's revoke", "live socket", func(token string, key *ecdsa.PrivateKey) *revokeSocket {
			return openLiveOn(t, b, brokerHeaders(t, key, token, http.MethodGet, "/ws/live"))
		})
	})
	t.Run("a broker token's document socket, revoked at the broker", func(t *testing.T) {
		t.Parallel()
		document := "/ws/doc/" + issue.PrimaryArtifactID
		brokerRow(t, "a broker token's doc revoke", "document socket", func(token string, key *ecdsa.PrivateKey) *revokeSocket {
			return openDocumentOn(t, b, issue.PrimaryArtifactID, brokerHeaders(t, key, token, http.MethodGet, document))
		})
	})
}

func logRevokeTable(t *testing.T, rows []*revokeRow) {
	slices.SortFunc(rows, func(x, y *revokeRow) int { return strings.Compare(x.name, y.name) })
	var table strings.Builder
	fmt.Fprintf(&table, "%-28s %-16s %-10s %-12s %-12s %-8s %s\n", "revocation", "socket", "frames", "to close", "to refusal", "bound", "verifier hold")
	for _, row := range rows {
		hold := "-"
		if row.hold > 0 {
			hold = row.hold.Round(time.Millisecond).String()
		}
		sockets := make([]string, 0, len(row.sockets))
		for what := range row.sockets {
			sockets = append(sockets, what)
		}
		slices.Sort(sockets)
		for _, what := range sockets {
			socket := row.sockets[what]
			fmt.Fprintf(&table, "%-28s %-16s %-10d %-12s %-12s %-8s %s\n", row.name, what, socket.frames,
				socket.at.Sub(row.revoked).Round(time.Millisecond), row.refused.Sub(row.revoked).Round(time.Millisecond), row.bound, hold)
		}
	}
	t.Logf("c-c-revoke, the time from each revocation's commit (a token's expiry, for its row) to its socket's close on B and to B's first refused request:\n%s", table.String())
}
