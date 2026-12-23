//go:build multiprocess

// Revocation on a socket across two real envoy-dispatch processes built from this tree. The two
// serve one Postgres and one NATS, sign people in with the dev sign-in under one shared key, and
// check broker tokens at a
// real broker, the broker's own handlers on Postgres (ciphertest.NewRig), which skips without
// BROKER_TEST_DATABASE_URL. Each credential opens its sockets on B and is revoked through A, the
// database or the broker, and the row measures, on the wall clock, the time from the revocation's
// answer (GroupRule.End's, for the Membership row), or from the token's expiry for its row, to the
// socket's close on B and to the first request B refuses.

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

// revokeBound is the revocation bound: within 10 seconds of a revocation each process refuses the
// credential and closes each socket it opened.
const revokeBound = 10 * time.Second

// revokeOpenBound is how soon after its socket's open each revocation is answered: within 3
// seconds. The negative control's check of 15 seconds first falls 15 seconds after the open, so at
// least 12 seconds after a revocation answered within 3 seconds, more than the 10 seconds of
// revokeBound, and the control still fails.
const revokeOpenBound = 3 * time.Second

// revokeWriterEvery is how often the writer on A commits an event, so frames flow to B's sockets
// while they are open.
const revokeWriterEvery = 200 * time.Millisecond

// revokeClient sends the row's requests: it follows no redirect, since the dev sign-in answers its
// cookie on a 302 the row reads itself.
var revokeClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// revokeSend sends method to path on process with body as JSON and the headers of header, naming
// revokeHost, and answers what the process answered. It never fails the test, so a row's
// goroutine may call it.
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

// revokeCall is revokeSend on the test's goroutine, requiring status.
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

// signInOn signs login in on process with the dev sign-in, and answers the headers a page of that
// sign-in sends: its session cookie, and the dashboard origin, which a cookie's write must name
// (the router's cookie-origin guard).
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

// revokeSocket is one socket a row opened on B, read until it ends: when it opened, and when and
// how it ended, with the data frames it was sent before. dropped is a document socket's alone:
// whether it ended with no close frame on a dropped connection.
type revokeSocket struct {
	opened  time.Time
	ended   chan struct{}
	at      time.Time
	err     error
	frames  int
	dropped bool
}

// openLiveOn opens GET /ws/live on process with header, subscribes it to the event feed and reads
// it until it ends. The socket is closed when the test ends.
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

// openDocumentOn opens the document socket of artifactID on process with header, as the
// dashboard's editor does, and records its end: when the connection ended, whether it dropped
// with no close frame (docspeer's DroppedWithoutCloseFrame), and the close frame and read error
// it ended with. The socket is closed when the test ends.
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
		var readErr error
		socket.dropped, readErr = peer.DroppedWithoutCloseFrame()
		socket.at = peer.EndedAt()
		socket.err = fmt.Errorf("close frame %d (0 for none) and read error %v", peer.CloseFrame(), readErr)
	}()
	return socket
}

// firstRefusal asks process for GET /api/v1/whoami with the headers header answers, a fresh set
// for each request, at the wait's own pace, until it answers 401, and answers when that was and
// the refusal's code.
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

// revokeRow is what one row measured, for the table the test logs: the time of its revocation (its
// answer, or the token's expiry), the close of each socket it opened, and B's first refusal.
type revokeRow struct {
	name    string
	revoked time.Time
	sockets map[string]*revokeSocket
	refused time.Time
	code    string
	// bound is the row's bound from the revocation; hold, for the broker token's row alone, how
	// long the verifier kept the broker's answer.
	bound time.Duration
	hold  time.Duration
}

// revokeAtTheBroker ends token at the rig's broker as a relayed revocation does (POST
// /v1/oauth/revoke, RFC 7009), presenting the account Dispatch's own server calls the broker as,
// and confirms that the broker then reads the token as revoked. It answers when the broker
// answered the revoke 200, taken before that confirming introspection, so a slow read back does
// not move the row's revocation time.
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
// also reaches its expiry. For each, the row measures the time from the revocation's answer, or
// the expiry, to each socket's close on B and to B's first refused request: at most 10 seconds for
// the sign-ins and the personal tokens, and for a broker token at most a second more than the
// verifier kept the broker's answer (ciphertoken.AffirmativeCacheTTL, or less where the token's
// own expiry comes sooner, read from the broker's introspection of it). Each live socket ends on a
// close frame of 1008, after which gorilla delivers no frame; each document socket ends with none,
// its connection dropped, as a revocation drops it. The test logs the times as one table. The
// sign-out, token-revoke and broker rows hold their revocation within 3 seconds of the open
// (revokeOpenBound). The Membership row logs that time instead, since Postgres answers End's writes
// as late as the runner's load makes it, and the expiry row's revocation is the token's expiry.
//
// Its negative control is DISPATCH_REVOKE_TEST_CHECK=15s in the test's environment, given to both
// processes as DISPATCH_TEST_CREDENTIAL_CHECK: the first check then falls 15 seconds after each
// open, and the cookie's socket on B outlives the sign-out by more than 10 seconds. The broker
// token's document-socket row has a control of its own, a build of the processes whose document
// socket asks after a broker token only each roomReadInterval (15 s), as a check on the heartbeat
// would: that row alone fails, its socket outliving the hold and a second. The document-socket
// rows have one more, a build whose document socket check (documentSocketStillResolves) answers
// a refusal as a check past its bound (errCheckPastBound), so the room closes the socket with a
// close frame of 4412 for a reopen: both rows fail, their sockets ending on that frame.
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

	// The writer on A: a person of its own, an issue of project EXAMPLE, the one project the
	// broker token names, and a rename every revokeWriterEvery until the test ends.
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
	// Registered after the processes started, so it runs after every row and before their stop.
	t.Cleanup(func() {
		close(stop)
		<-written
		logRevokeTable(t, rows)
	})

	// check reads what a row measured against its bound.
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
			if what == "document socket" {
				if !socket.dropped {
					t.Errorf("%s: the document socket on B ended with %v, want no close frame and its connection dropped, as a revocation drops it", row.name, socket.err)
				}
			} else {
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
	// await waits for each socket of row to end.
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
		stall, err := pair.database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stall.Exec(context.Background(), `insert into user_sessions (login, generation) values ($1, 1) on conflict (login) do nothing`, login); err != nil {
			t.Fatal(err)
		}
		if _, err := stall.Exec(context.Background(), `select 1 from user_sessions where login = $1 for update`, login); err != nil {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(11 * time.Second)
			_ = stall.Commit(context.Background())
		}()
		if err := (identity.GroupRule{}).End(context.Background(), people, peoplestore.NewPgSessionStore(pair.database.Pool), login, "", "the row ends the sign-in"); !errors.Is(err, identity.ErrNoIdentity) {
			t.Fatalf("end the sign-in as Membership does: %v, want the sign-in ended", err)
		}
		row.revoked = time.Now()
		// End's two writes, the session generation's advance and the sign-in's removal, wait on
		// Postgres, which a loaded runner stretches past revokeOpenBound, so the row logs the time
		// from the open to End's answer and holds no run to it: it is the 15 s control's
		// precondition, which that control's record shows.
		t.Logf("a sign-in Membership ends: End answered %s after the live socket opened", row.revoked.Sub(row.sockets["live socket"].opened))
		row.refused, row.code = firstRefusal(t, b, func() http.Header { return person })
		await(t, row)
		check(t, row, false)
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
		expiry := expiryDatabaseNow(t, pair.database).Add(personalTokenTestLifetime)
		var minted expiringToken
		if err := json.Unmarshal(revokeCall(t, a, http.MethodPost, "/api/v1/me/agent-tokens", encodedBody(t, map[string]any{"name": "expires", "scopes": []string{model.ScopePerson}, "expires_at": expiry.Format(time.RFC3339Nano)}), person, http.StatusCreated), &minted); err != nil || minted.Token == "" {
			t.Fatalf("mint the token: %v", err)
		}
		bearer := http.Header{"Authorization": {"Bearer " + minted.Token}}
		row := &revokeRow{name: "a personal token's expiry", bound: revokeBound, sockets: map[string]*revokeSocket{}}
		row.sockets["live socket"] = openLiveOn(t, b, bearer)
		// The database's clock is the one the server judges the expiry by, and it is this
		// machine's: the row measures from the expiry itself.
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
	// brokerRow opens, with a broker token of its own, the socket open answers for that token and
	// key, revokes the token at the broker, and checks the row.
	brokerRow := func(t *testing.T, name, what string, open func(token string, key *ecdsa.PrivateKey) *revokeSocket) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		token := brokerToken(t, rig, key)
		row := &revokeRow{name: name, sockets: map[string]*revokeSocket{what: open(token, key)}}
		// The verifier keeps the answer its upgrade's introspection read AffirmativeCacheTTL, or
		// until the token's own expiry where that comes first (ciphertoken's answerCache).
		row.hold = ciphertoken.AffirmativeCacheTTL
		if expires := time.Unix(rig.Introspect(t, token).ExpiresAt, 0); time.Until(expires) < row.hold {
			row.hold = time.Until(expires)
		}
		row.bound = row.hold + time.Second
		// The revoke goes at once, and the row's revocation time is when the broker answered it
		// 200, before revokeAtTheBroker's confirming introspection, which a loaded runner can
		// stretch past revokeOpenBound. The verifier's kept answer began at the upgrade's
		// introspection, before the open and so before the revoke. B's check wakes at the kept
		// answer's end (whileCallerResolves) and waits for the broker at most CredentialCheck, so
		// the socket closes within the hold and that second of the kept answer's start: inside the
		// row's bound from the revoke by the time from that introspection to the broker's 200.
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

// logRevokeTable logs what each row measured as one table, the broker token's hold beside its
// times.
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
	t.Logf("c-c-revoke, the time from each revocation to its socket's close on B and to B's first refused request, each row timed from its revocation's answer (A's to the sign-out and to the personal token's revoke, GroupRule.End's for the Membership row, the broker's to a broker token's revoke), or from the token's expiry for that row:\n%s", table.String())
}
