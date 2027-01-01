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

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const revokeBound = 10 * time.Second

const revokeOpenBound = 3 * time.Second

const revokeAdmin = "token.admin@d.example"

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
	opened  time.Time
	ended   chan struct{}
	at      time.Time
	err     error
	frames  int
	dropped bool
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

func specBy(t *testing.T, process *dispatchProcess, person http.Header) string {
	t.Helper()
	var issue struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	created := revokeCall(t, process, http.MethodPost, "/api/v1/issues", `{"project":"EXAMPLE","title":"Their spec","spec":"Their spec.","force":true}`, person, http.StatusCreated)
	if err := json.Unmarshal(created, &issue); err != nil || issue.PrimaryArtifactID == "" {
		t.Fatalf("create the person's spec: %v", err)
	}
	return issue.PrimaryArtifactID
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
		var readErr error
		socket.dropped, readErr = peer.DroppedWithoutCloseFrame()
		socket.at = peer.EndedAt()
		socket.err = fmt.Errorf("close frame %d (0 for none) and read error %v", peer.CloseFrame(), readErr)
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
	began   time.Time
	revoked time.Time
	sockets map[string]*revokeSocket
	refused time.Time
	code    string
	bound   time.Duration
	hold    time.Duration
}

func revokeAtTheBroker(t *testing.T, rig *ciphertest.Rig, token string) time.Time {
	t.Helper()
	form := url.Values{"token": {token}, "token_type_hint": {"access_token"}, "client_id": {cipheroauth.ExchangeClientID}}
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

func TestARevokedCredentialClosesItsSocketsOnTheOtherProcessWithinTenSeconds(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	rig := ciphertest.NewRig(t)
	pair := newPair(t)
	accountToken := writeFile(t, "dispatch-account-token", rig.UIToken)
	env := map[string]string{
		"DISPATCH_ADMINS":                           revokeAdmin,
		"DISPATCH_DEV_SIGNIN":                       "1",
		"DISPATCH_DEV_SIGNIN_SHARED_KEY":            "credential-revoke-harness",
		"DISPATCH_IDENTITY":                         "cookie",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":          "",
		"DISPATCH_INSECURE_COOKIE":                  "1",
		"DISPATCH_SERVER_URL":                       revokeOrigin,
		"DISPATCH_AGENT_SECRETS_URL":                rig.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": accountToken,
		"DISPATCH_TEST_BROKER_TOKEN_GIVE_UP":        clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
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
		if row.began.IsZero() {
			t.Errorf("%s: the ending action has no lower bound", row.name)
		}
		for what, socket := range row.sockets {
			if openBound && row.revoked.Sub(socket.opened) > revokeOpenBound {
				t.Errorf("%s: the revocation was answered %s after the %s opened, want within %s", row.name, row.revoked.Sub(socket.opened), what, revokeOpenBound)
			}
			if socket.at.Before(row.began) {
				t.Errorf("%s: the %s on B closed %s before its ending lower bound, want at or after %s (%v)", row.name, what, row.began.Sub(socket.at), row.began.Format(time.RFC3339Nano), socket.err)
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
	await := func(t *testing.T, row *revokeRow) {
		t.Helper()
		for what, socket := range row.sockets {
			testwait.Receive(t, row.name+": the "+what+" on B to close", socket.ended)
		}
	}

	t.Run("a sign-out through A", func(t *testing.T) {
		t.Parallel()
		person := signInOn(t, a, "signed.out@d.example")
		row := &revokeRow{name: "a sign-out", bound: revokeBound, sockets: map[string]*revokeSocket{}}
		row.sockets["document socket"] = openDocumentOn(t, b, specBy(t, a, person), person)
		row.sockets["live socket"] = openLiveOn(t, b, person)
		row.began = time.Now()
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
		row.sockets["document socket"] = openDocumentOn(t, b, specBy(t, a, person), person)
		row.sockets["live socket"] = openLiveOn(t, b, person)
		people := peoplestore.NewPgPeopleStore(pair.database.Pool, auth.SingleSigningKey("credential-revoke"), nil)
		if err := people.SignIn(context.Background(), login, "refresh-token", ""); err != nil {
			t.Fatalf("give the sign-in the refresh token Membership judges: %v", err)
		}
		judged, _, err := people.Membership(context.Background(), login)
		if err != nil {
			t.Fatalf("read the sign-in as Membership does: %v", err)
		}
		row.began = time.Now()
		if ended, err := people.EndJudged(context.Background(), login, judged); err != nil || !ended {
			t.Fatalf("end the sign-in as Membership does: ended %t, %v; want true", ended, err)
		}
		row.revoked = time.Now()
		t.Logf("a sign-in Membership ends: EndJudged answered %s after the live socket opened", row.revoked.Sub(row.sockets["live socket"].opened))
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
		row.began = time.Now()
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
		row := &revokeRow{name: "a personal token's expiry", began: expiry, bound: revokeBound, sockets: map[string]*revokeSocket{}}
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
	mintOn := func(t *testing.T, person http.Header, scopes ...string) (string, http.Header) {
		t.Helper()
		var minted expiringToken
		if err := json.Unmarshal(revokeCall(t, a, http.MethodPost, "/api/v2/me/agent-tokens", encodedBody(t, map[string]any{"name": "a token", "scopes": scopes}), person, http.StatusCreated), &minted); err != nil || minted.ID == "" || minted.Token == "" {
			t.Fatalf("mint the token: %v", err)
		}
		return minted.ID, http.Header{"Authorization": {"Bearer " + minted.Token}}
	}
	admin := signInOn(t, a, revokeAdmin)
	for n, how := range []struct {
		name    string
		browser bool
		scopes  []string
	}{
		{"browser, writing", true, []string{model.ScopePerson}},
		{"browser, read-only", true, []string{model.ScopeRead, model.ScopePerson}},
		{"token, writing", false, []string{model.ScopePerson}},
		{"token, read-only", false, []string{model.ScopeRead, model.ScopePerson}},
	} {
		t.Run("an administrator's revoke through A: "+how.name, func(t *testing.T) {
			t.Parallel()
			owner := signInOn(t, a, fmt.Sprintf("admin.revoked.%d@d.example", n))
			id, bearer := mintOn(t, owner, how.scopes...)
			revoker := admin
			if !how.browser {
				_, revoker = mintOn(t, admin, model.ScopePerson, model.ScopeApprove)
			}
			row := &revokeRow{name: "admin's " + how.name, bound: revokeBound, sockets: map[string]*revokeSocket{}}
			row.sockets["document socket"] = openDocumentOn(t, b, specBy(t, a, owner), bearer)
			if !slices.Contains(how.scopes, model.ScopeRead) {
				row.sockets["live socket"] = openLiveOn(t, b, bearer)
			}
			revokeCall(t, b, http.MethodGet, "/api/v1/whoami", "", bearer, http.StatusOK)
			row.began = time.Now()
			answer, err := revokeSend(a, http.MethodDelete, "/api/v2/agent-tokens/"+id, "", revoker)
			row.revoked = time.Now()
			if err != nil {
				t.Fatalf("the administrator's revoke on A: %v", err)
			}
			if answer.status != http.StatusNoContent {
				still, err := revokeSend(b, http.MethodGet, "/api/v1/whoami", "", bearer)
				t.Fatalf("the administrator's revoke on A: %s, want 204; the token's next request on B: %s (%v)", answer, still, err)
			}
			row.refused, row.code = firstRefusal(t, b, func() http.Header { return bearer })
			await(t, row)
			check(t, row, true)
			if row.code != "TOKEN_REVOKED" {
				t.Errorf("B refused the revoked token with %q, want TOKEN_REVOKED", row.code)
			}
			var listed struct {
				Items []struct {
					ID        string     `json:"id"`
					RevokedAt *time.Time `json:"revoked_at"`
					RevokedBy *string    `json:"revoked_by"`
				} `json:"items"`
			}
			list := revokeCall(t, b, http.MethodGet, "/api/v2/me/agent-tokens", "", owner, http.StatusOK)
			if err := json.Unmarshal(list, &listed); err != nil || len(listed.Items) != 1 || listed.Items[0].ID != id ||
				listed.Items[0].RevokedAt == nil || listed.Items[0].RevokedBy == nil || *listed.Items[0].RevokedBy != revokeAdmin {
				t.Errorf("the owner's list on B: %s (%v), want token %s alone, with the time of its revoke by %s", list, err, id, revokeAdmin)
			}
		})
	}
	t.Run("a person who is no administrator revokes nobody's token through A", func(t *testing.T) {
		t.Parallel()
		const missing = "00000000-0000-0000-0000-000000000000"
		owner, other := signInOn(t, a, "still.live@d.example"), signInOn(t, a, "no.admin@d.example")
		_, otherToken := mintOn(t, other, model.ScopePerson, model.ScopeApprove)
		for how, revoker := range map[string]http.Header{"browser": other, "token": otherToken} {
			for _, scopes := range [][]string{{model.ScopePerson}, {model.ScopeRead, model.ScopePerson}} {
				id, bearer := mintOn(t, owner, scopes...)
				held, err := revokeSend(a, http.MethodDelete, "/api/v2/agent-tokens/"+id, "", revoker)
				if err != nil {
					t.Fatalf("the revoke of a token that holds %v, from their %s: %v", scopes, how, err)
				}
				absent, err := revokeSend(a, http.MethodDelete, "/api/v2/agent-tokens/"+missing, "", revoker)
				if err != nil {
					t.Fatalf("the revoke of a missing token, from their %s: %v", how, err)
				}
				if held.status != http.StatusNotFound || held.code() != "AGENT_TOKEN_NOT_FOUND" || absent.status != held.status ||
					string(held.body) != strings.ReplaceAll(string(absent.body), missing, id) {
					t.Errorf("the revoke of a token that holds %v, from their %s: %s; of a missing one: %s; want one 404 AGENT_TOKEN_NOT_FOUND", scopes, how, held, absent)
				}
				for _, process := range []*dispatchProcess{a, b} {
					revokeCall(t, process, http.MethodGet, "/api/v1/whoami", "", bearer, http.StatusOK)
				}
			}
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

		hold, err := ciphertoken.ValidFor(rig.Introspect(t, token))
		if err != nil {
			t.Fatalf("the broker's introspection of the token states no validity: %v", err)
		}
		row.hold = hold
		row.bound = row.hold + time.Second
		row.began = time.Now()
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
		if len(sockets) == 0 {
			fmt.Fprintf(&table, "%-28s %-16s %-10s %-12s %-12s %-8s %s\n", row.name, "-", "-", "-",
				row.refused.Sub(row.revoked).Round(time.Millisecond), row.bound, hold)
		}
		for _, what := range sockets {
			socket := row.sockets[what]
			fmt.Fprintf(&table, "%-28s %-16s %-10d %-12s %-12s %-8s %s\n", row.name, what, socket.frames,
				socket.at.Sub(row.revoked).Round(time.Millisecond), row.refused.Sub(row.revoked).Round(time.Millisecond), row.bound, hold)
		}
	}
	t.Logf("c-c-revoke, the time from each revocation to its socket's close on B and to B's first refused request, each row timed from its revocation's answer (A's to the sign-out and to each personal token's revoke, EndJudged's for the Membership row, the broker's to a broker token's revoke), or from the token's expiry for that row:\n%s", table.String())
}
