package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// revokedWithin is R2's bound: how long a revoked credential may go on working.
const revokedWithin = 10 * time.Second

// lateBody is a request's body whose end is late: it gives head, runs meanwhile, which is what
// happens while the rest is on its way, and gives tail.
type lateBody struct {
	head, tail *bytes.Reader
	meanwhile  func()
}

func (b *lateBody) Read(p []byte) (int, error) {
	if b.head.Len() > 0 {
		return b.head.Read(p)
	}
	if meanwhile := b.meanwhile; meanwhile != nil {
		b.meanwhile = nil
		meanwhile()
	}
	return b.tail.Read(p)
}

// endLate makes the last tail bytes of request's body arrive once meanwhile has returned.
func endLate(t *testing.T, request *http.Request, tail int, meanwhile func()) *http.Request {
	t.Helper()
	sent, err := io.ReadAll(request.Body)
	if err != nil || len(sent) < tail {
		t.Fatalf("read the %d bytes to send, %d of them late: %v", len(sent), tail, err)
	}
	at := len(sent) - tail
	request.Body = io.NopCloser(&lateBody{head: bytes.NewReader(sent[:at]), tail: bytes.NewReader(sent[at:]), meanwhile: meanwhile})
	return request
}

func servedBy(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// requireAnsweredAsANewRequest holds late, the answer to a write whose credential ended before its
// body did, to the answer the same credential's next request gets, header and body.
func requireAnsweredAsANewRequest(t *testing.T, late, next *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if late.Code != status || responseCode(t, late) != code {
		t.Errorf("the write whose body ended late was answered %d %s, want %d %s", late.Code, late.Body, status, code)
	}
	if next.Code != late.Code || next.Body.String() != late.Body.String() || !maps.EqualFunc(next.Header(), late.Header(), func(a, b []string) bool { return strings.Join(a, "\n") == strings.Join(b, "\n") }) {
		t.Errorf("the write whose body ended late was answered\n%d %v %s\nwant what the credential's next request is\n%d %v %s",
			late.Code, late.Header(), late.Body, next.Code, next.Header(), next.Body)
	}
}

func rowsCounted(t *testing.T, database *store.Store, query string) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(), query).Scan(&rows); err != nil {
		t.Fatalf("count the rows of %q: %v", query, err)
	}
	return rows
}

// A write whose body ends after its credential did is refused as that credential's next request is,
// and writes nothing, whichever credential it is, whatever ended it, and wherever in the body the
// late bytes fall. Each credential ends on another server process, whose end reaches this one's
// identity cache by its entries' age alone, and the body ends revokedWithin later. The same write
// under the same credential, as late but not ended, is written.
//
// Controls: a body that asks nothing writes every row's write; one that asks at its end alone
// writes the uploads, whose last boundary precedes it; and a drain that leaves the answer as the
// body's reader made it answers 400 INVALID_JSON.
func TestAWriteWhoseBodyEndsAfterItsCredentialIsRefusedAsANewRequest(t *testing.T) {
	t.Parallel()
	pair := newCheckPair(t, 0)
	pair.createSpec(t)
	type credential struct {
		header http.Header
		end    func(t *testing.T)
	}
	signIn := func(t *testing.T) credential {
		t.Helper()
		pair.cookie = seedCheckCookie(t, pair.database)
		return credential{header: pair.cookie, end: pair.a.signOut}
	}
	revokedToken := func(t *testing.T) credential {
		t.Helper()
		pair.cookie = seedCheckCookie(t, pair.database)
		id, secret := pair.mint(t, map[string]any{"name": "revoked"})
		return credential{header: withBearer(secret), end: func(t *testing.T) {
			t.Helper()
			if revoked := pair.a.serve(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+id, nil, pair.cookie); revoked.Code != http.StatusNoContent {
				t.Fatalf("revoke the token on A: %d %s", revoked.Code, revoked.Body)
			}
		}}
	}
	expiredToken := func(t *testing.T) credential {
		t.Helper()
		pair.cookie = seedCheckCookie(t, pair.database)
		id, secret := pair.mint(t, map[string]any{"name": "expired"})
		return credential{header: withBearer(secret), end: func(t *testing.T) {
			t.Helper()
			if _, err := pair.database.Pool.Exec(t.Context(), `update agent_tokens set expires_at = created_at + interval '1 microsecond' where id = $1`, id); err != nil {
				t.Fatalf("let the token expire: %v", err)
			}
		}}
	}

	const comments, tokens, files = `select count(*) from comments`, `select count(*) from agent_tokens`, `select count(*) from artifact_versions`
	actor := map[string]string{"kind": "session", "id": "session-writing-late"}
	encoded := func(body any) func(*testing.T) (string, []byte) {
		return func(t *testing.T) (string, []byte) {
			t.Helper()
			sent, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			return "application/json", sent
		}
	}
	comment := encoded(map[string]any{"body": "Sent late.", "actor": actor})
	ownComment := encoded(map[string]any{"body": "Sent late."})
	mint := encoded(map[string]any{"name": "made late"})
	upload := func(t *testing.T) (string, []byte) {
		t.Helper()
		named, err := json.Marshal(actor)
		if err != nil {
			t.Fatal(err)
		}
		body, contentType, err := apitest.MultipartUpload(map[string]string{"name": "Sent late", "actor": string(named)}, "late.txt", "text/plain", bytes.Repeat([]byte("late "), 200))
		if err != nil {
			t.Fatal(err)
		}
		return contentType, body.Bytes()
	}

	for _, row := range []struct {
		name    string
		as      func(*testing.T) credential
		path    string
		body    func(*testing.T) (string, []byte)
		trailer string
		tail    int
		written string
		code    string
	}{
		{name: "a token's create after a sign-out", as: signIn, path: "/me/agent-tokens", body: mint, tail: 1, written: tokens, code: "NO_IDENTITY"},
		{name: "a comment whose one byte after the JSON is late", as: signIn, path: "/issues/TEST-1/comments", body: ownComment, trailer: "\n", tail: 1, written: comments, code: "NO_IDENTITY"},
		{name: "a comment after its token's revoke", as: revokedToken, path: "/issues/TEST-1/comments", body: comment, tail: 1, written: comments, code: "TOKEN_REVOKED"},
		{name: "a comment after its token's expiry", as: expiredToken, path: "/issues/TEST-1/comments", body: comment, tail: 1, written: comments, code: "TOKEN_EXPIRED"},
		{name: "an upload after its token's revoke", as: revokedToken, path: "/issues/TEST-1/artifacts", body: upload, tail: 600, written: files, code: "TOKEN_REVOKED"},
	} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			t.Run(row.name+" on "+version, func(t *testing.T) {
				contentType, sent := row.body(t)
				caller := row.as(t)
				write := func() *http.Request {
					request := httptest.NewRequest(http.MethodPost, version+row.path, io.MultiReader(bytes.NewReader(sent), strings.NewReader(row.trailer)))
					request.Header = caller.header.Clone()
					request.Header.Set("Content-Type", contentType)
					return request
				}
				before := rowsCounted(t, pair.database, row.written)
				live := servedBy(pair.b.handler, endLate(t, write(), row.tail, func() { pair.b.clock.Advance(revokedWithin) }))
				if live.Code != http.StatusCreated || rowsCounted(t, pair.database, row.written) != before+1 {
					t.Fatalf("the write as late, its credential live: %d %s, want 201 and one more row", live.Code, live.Body)
				}

				late := servedBy(pair.b.handler, endLate(t, write(), row.tail, func() {
					caller.end(t)
					pair.b.clock.Advance(revokedWithin)
				}))
				if rows := rowsCounted(t, pair.database, row.written); rows != before+1 {
					t.Errorf("the write whose credential ended before its body did wrote %d rows, want none", rows-before-1)
				}
				requireAnsweredAsANewRequest(t, late, servedBy(pair.b.handler, write()), http.StatusUnauthorized, row.code)
			})
		}
	}
}

// A keyed write whose body ends after its sign-in did claims no key, and a repeat of a finished one
// is not given the answer that its key holds. The key of the refused write is free for the person's
// next sign-in.
//
// Control: the keyed layer's own answer, 400 REQUEST_BODY_UNREADABLE, is what a drain that keeps no
// refusal sends.
func TestAKeyedWriteWhoseBodyEndsAfterItsSignInClaimsNoKey(t *testing.T) {
	t.Parallel()
	pair := newCheckPair(t, 0)
	pair.createSpec(t)
	const keys = `select count(*) from request_keys`
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			write := func(key string) *http.Request {
				request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/issues/TEST-1/comments", strings.NewReader(`{"body":"Sent under `+key+`."}`))
				request.Header = pair.cookie.Clone()
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return request
			}
			finished, refused := "finished-"+version, "refused-"+version
			pair.cookie = seedCheckCookie(t, pair.database)
			if first := servedBy(pair.b.handler, write(finished)); first.Code != http.StatusCreated {
				t.Fatalf("the keyed write: %d %s, want 201", first.Code, first.Body)
			}
			before := rowsCounted(t, pair.database, keys)
			for _, key := range []string{finished, refused} {
				pair.cookie = seedCheckCookie(t, pair.database)
				late := servedBy(pair.b.handler, endLate(t, write(key), 1, func() {
					pair.a.signOut(t)
					pair.b.clock.Advance(revokedWithin)
				}))
				if late.Code != http.StatusUnauthorized || responseCode(t, late) != "NO_IDENTITY" {
					t.Errorf("the write under %q whose body ended after its sign-in: %d %s, want 401 NO_IDENTITY", key, late.Code, late.Body)
				}
			}
			if claimed := rowsCounted(t, pair.database, keys); claimed != before {
				t.Errorf("the refused writes left %d keys claimed, want none", claimed-before)
			}
			pair.cookie = seedCheckCookie(t, pair.database)
			if again := servedBy(pair.b.handler, write(refused)); again.Code != http.StatusCreated {
				t.Errorf("the refused write sent again under its key and a new sign-in: %d %s, want 201", again.Code, again.Body)
			}
		})
	}
}

// The delete of a Legion setting ignores the body an old daemon sends, but not a body that it could
// not read: one whose end came after the caller's sign-in had ended leaves the setting.
//
// Control: the delete that takes a failed read for an old daemon's body answers 401 and deletes.
func TestALegionSettingsDeleteWhoseBodyEndsAfterItsSignInDeletesNothing(t *testing.T) {
	t.Parallel()
	pair := newCheckPair(t, 0)
	pair.createSpec(t)
	const settings = `select count(*) from legion_settings`
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			pair.cookie = seedCheckCookie(t, pair.database)
			path := version + "/projects/TEST/legion/daemon"
			if set := pair.b.serve(t, http.MethodPut, path, map[string]string{"state_url": "https://daemon.internal.example"}, pair.cookie); set.Code != http.StatusOK {
				t.Fatalf("set the daemon: %d %s", set.Code, set.Body)
			}
			request := httptest.NewRequest(http.MethodDelete, path, strings.NewReader("legacy"))
			request.Header = pair.cookie.Clone()
			request.ContentLength = -1
			late := servedBy(pair.b.handler, endLate(t, request, len("legacy"), func() {
				pair.a.signOut(t)
				pair.b.clock.Advance(revokedWithin)
			}))
			if late.Code != http.StatusUnauthorized || responseCode(t, late) != "NO_IDENTITY" {
				t.Errorf("the delete whose body ended after its sign-in: %d %s, want 401 NO_IDENTITY", late.Code, late.Body)
			}
			if kept := rowsCounted(t, pair.database, settings); kept != 1 {
				t.Errorf("%d settings after the refused delete, want the one", kept)
			}
		})
	}
}

// A broker token's write whose body ends late asks the broker again, without the proof it has spent
// and for as long as a new request would wait: a token no longer live is refused, a broker that does
// not answer is an outage and no revocation, and a live token's write is written although the broker
// takes twice a socket check's bound to answer.
//
// Controls: the sockets' check in the question's place answers the slow broker's write 500, and
// VerifyHeld there answers it 401, its proof used already.
func TestABrokerTokensWriteWhoseBodyEndsLateAsksTheBrokerAgain(t *testing.T) {
	t.Parallel()
	const token = "a-token-writing-late"
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			name   string
			upload bool
			late   func(rig *brokerTokenRig, transport *lateBroker)
			status int
			code   string
		}{
			{name: "a comment after the revoke", late: func(rig *brokerTokenRig, _ *lateBroker) {
				rig.broker.Says(token, ciphertoken.Introspection{Active: false})
			}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
			{name: "an upload after the revoke", upload: true, late: func(rig *brokerTokenRig, _ *lateBroker) {
				rig.broker.Says(token, ciphertoken.Introspection{Active: false})
			}, status: http.StatusUnauthorized, code: "BROKER_TOKEN_NOT_ACTIVE"},
			{name: "a comment while the broker is down", late: func(_ *brokerTokenRig, transport *lateBroker) { transport.down = true }, status: http.StatusServiceUnavailable, code: "BROKER_UNAVAILABLE"},
			{name: "an upload while the broker is slow", upload: true, late: func(_ *brokerTokenRig, transport *lateBroker) { transport.takes = 2 * defaultCredentialCheck }, status: http.StatusCreated},
		} {
			t.Run(row.name+" on "+version, func(t *testing.T) {
				t.Parallel()
				fake := clocktest.New(time.Now())
				transport := &lateBroker{clock: fake}
				rig := newBrokerTokenRigOn(t, testServerOptions{clock: fake}, func(options *ciphertoken.Options) {
					options.Now, options.HTTP = fake.Now, &http.Client{Transport: transport}
				})
				caller := newBrokerCaller(t)
				rig.broker.Says(token, liveNamedToken(caller.jkt))
				issue := seedProject(t, rig, brokerTestProject, "Late").issue
				write := func() *http.Request {
					return caller.presenting(t, http.MethodPost, version+"/issues/"+issue+"/comments", token, map[string]any{"body": "Sent late."})
				}
				tail, written := 1, `select count(*) from comments`
				if row.upload {
					write = func() *http.Request {
						return caller.presentingUpload(t, version+"/issues/"+issue+"/artifacts", token, "late.txt", "text/plain", bytes.Repeat([]byte("late "), 200))
					}
					tail, written = 600, `select count(*) from artifacts`
				}
				before := rowsCounted(t, rig.database, written)

				late := rig.serve(endLate(t, write(), tail, func() {
					row.late(rig, transport)
					fake.Advance(revokedWithin)
				}))
				rows := rowsCounted(t, rig.database, written) - before
				if row.status == http.StatusCreated {
					if late.Code != http.StatusCreated || rows != 1 {
						t.Fatalf("the live token's write: %d %s and %d rows, want 201 and one", late.Code, late.Body, rows)
					}
					return
				}
				if rows != 0 {
					t.Errorf("the refused write wrote %d rows, want none", rows)
				}
				requireAnsweredAsANewRequest(t, late, rig.serve(write()), row.status, row.code)
			})
		}
	}
}

// lateBroker is the way to the broker: down answers nothing, and takes is how long an answer is, on
// the server's clock and the verifier's.
type lateBroker struct {
	clock *clocktest.Fake
	takes time.Duration
	down  bool
}

func (l *lateBroker) RoundTrip(r *http.Request) (*http.Response, error) {
	if l.down {
		return nil, errors.New("the broker is down")
	}
	if l.takes > 0 {
		l.clock.Advance(l.takes)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// The second question of a write whose body ends late is in the request's one observation, and the
// wait for the client's body is not.
//
// Control: a broker's second answer awaited with no span is observed under the time it took.
func TestALateBodysQuestionIsObservedAndItsWaitIsNot(t *testing.T) {
	t.Parallel()
	const token = "a-token-timed-late"
	registry := metrics.New()
	fake := clocktest.New(time.Now())
	asked := false
	rig := newBrokerTokenRigOn(t, testServerOptions{clock: fake, metrics: registry}, func(options *ciphertoken.Options) {
		options.Now, options.HTTP = fake.Now, &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if asked {
				testwait.Span(t, accessHeld, whyAccessIsHeld)
			}
			return http.DefaultTransport.RoundTrip(r)
		})}
	})
	caller := newBrokerCaller(t)
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	issue := seedProject(t, rig, brokerTestProject, "Late").issue
	request := caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{"body": "Sent late."})
	before, spent := authCounts(t, registry), authSum(t, registry, authBrokerToken)

	began := time.Now()
	written := rig.serve(endLate(t, request, 1, func() {
		asked = true
		testwait.Span(t, 2*accessHeld, whyAccessIsHeld)
		fake.Advance(revokedWithin)
	}))
	took := time.Since(began)
	if written.Code != http.StatusCreated {
		t.Fatalf("the write: %d %s, want 201", written.Code, written.Body)
	}
	requireAuthMoved(t, "the write", before, authCounts(t, registry), map[authCredential]int64{authBrokerToken: 1})
	if observed := authSum(t, registry, authBrokerToken) - spent; observed < accessHeld.Seconds() || observed > (took-2*accessHeld).Seconds() {
		t.Errorf("the write was observed with %.3f s of the %s it took, want the %s the broker took to answer again in it and the %s its body did not",
			observed, took, accessHeld, 2*accessHeld)
	}
}

// An approved change of the command bar writes through the write routes with no credential of its
// own: its transaction checks the person's grant. So a change whose gates take longer than a
// credential may go unasked is written all the same.
//
// Control: a body that asks for this request's credential too finds none, and the change is refused.
func TestAnApprovedCommandChangeWhoseGateIsHeldIsWritten(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	held := newHeldStatement(t, "")
	moved := false
	held.when = func(ctx context.Context, _ *pgx.Conn) bool {
		if goingMutation(ctx) != nil && !moved {
			moved = true
			fake.Advance(2 * defaultCredentialCheck)
		}
		return false
	}
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{clock: fake, tracer: held})
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, client := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the row", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	applyCommandRows(t, client, plan.Run, []int{0})
	if !moved {
		t.Fatal("the change sent no statement before it was written, so its gates were not held")
	}
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
}
