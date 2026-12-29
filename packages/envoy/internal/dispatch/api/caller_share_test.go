package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var callerShareStartMinute = time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)

type databaseTimeFloor struct{}

func (databaseTimeFloor) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (databaseTimeFloor) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	accesslog.TimingOf(ctx).AddDatabase(time.Millisecond, 0)
}

func (databaseTimeFloor) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (databaseTimeFloor) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (databaseTimeFloor) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	accesslog.TimingOf(ctx).AddDatabase(time.Millisecond, 0)
}

func flooredStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, databaseTimeFloor{})
	})
}

func startShareLedger(t *testing.T, shares *accesslog.Shares, fake *clocktest.Fake) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		shares.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	fake.AwaitArmedAt(t, "the share loop to arm the first minute boundary", fake.Now().UTC().Truncate(time.Minute).Add(time.Minute))
}

func advanceShareMinute(t *testing.T, fake *clocktest.Fake) time.Time {
	t.Helper()
	next := fake.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	fake.Set(next)
	fake.AwaitArmedAt(t, "the share loop to arm the next minute boundary", next.Add(time.Minute))
	return next
}

func formatShareLine(minute time.Time, kind, caller string, spent, total time.Duration) string {
	return accesslogtest.ShareLine(minute, kind, caller, spent.Milliseconds(), fmt.Sprintf("%.3f", float64(spent)/float64(total)), total.Milliseconds())
}

type chargeLog struct {
	mu      sync.Mutex
	charges []accesslogtest.Charge
}

func newObservedShares(registry *metrics.Registry, clk clock.Clock) (*accesslog.Shares, *chargeLog) {
	shares := accesslog.NewShares(registry, clk)
	return shares, observeCharges(shares)
}

func observeCharges(shares *accesslog.Shares) *chargeLog {
	charged := &chargeLog{}
	shares.OnChargeForTest(func(kind, key string, spent time.Duration) {
		charged.mu.Lock()
		defer charged.mu.Unlock()
		charged.charges = append(charged.charges, accesslogtest.Charge{Kind: kind, Key: key, Spent: spent})
	})
	return charged
}

func (charged *chargeLog) all() []accesslogtest.Charge {
	charged.mu.Lock()
	defer charged.mu.Unlock()
	return slices.Clone(charged.charges)
}

type chargeMeasurement struct {
	handler    http.Handler
	logged     *logBuffer
	charged    *chargeLog
	kind       string
	wantStatus int
	seen       int
	before     time.Duration
	spent      map[string]time.Duration
	total      time.Duration
	linesMS    int64
	lines      int64
}

func measureCharges(handler http.Handler, logged *logBuffer, charged *chargeLog, kind string, wantStatus int) *chargeMeasurement {
	all := charged.all()
	var before time.Duration
	for _, charge := range all {
		if charge.Kind == kind {
			before += charge.Spent
		}
	}
	return &chargeMeasurement{
		handler: handler, logged: logged, charged: charged, kind: kind, wantStatus: wantStatus,
		seen: len(all), before: before, spent: map[string]time.Duration{},
	}
}

func (m *chargeMeasurement) send(t *testing.T, request *http.Request, key string) time.Duration {
	t.Helper()
	dbMS := serveAndReadDBms(t, m.handler, m.logged, request, m.wantStatus)
	all := m.charged.all()
	made := all[m.seen:]
	m.seen = len(all)
	if len(made) != 1 || made[0].Kind != m.kind || made[0].Key != key || made[0].Spent.Milliseconds() != dbMS {
		t.Fatalf("%s %s sent as %s %s made the charges %+v, want one charge to %s %s of the %d ms its access line writes as db_ms",
			request.Method, request.URL.Path, m.kind, key, made, m.kind, key, dbMS)
	}
	m.spent[key] += made[0].Spent
	m.total += made[0].Spent
	m.linesMS += dbMS
	m.lines++
	return made[0].Spent
}

func (m *chargeMeasurement) requireCounterRose(t *testing.T, registry *metrics.Registry, beforeCounter int64) {
	t.Helper()
	afterCounter := counterMilliseconds(t, registry, m.kind)
	want := (m.before + m.total).Milliseconds() - m.before.Milliseconds()
	if rise := afterCounter - beforeCounter; rise != want {
		t.Errorf("counter %s{caller_kind=%q} rose by %d ms (from %d to %d), want %d ms: the %v its %d requests were charged (db_ms %d on their lines) on top of the %v charged before",
			accesslog.CallerDatabaseSeconds, m.kind, rise, beforeCounter, afterCounter, want, m.total, m.lines, m.linesMS, m.before)
	}
}

var callerCounterPattern = regexp.MustCompile(`^` + regexp.QuoteMeta(accesslog.CallerDatabaseSeconds) + `\{caller_kind="([^"]+)"\} (\d+)\.(\d{3})$`)

func counterMilliseconds(t *testing.T, registry *metrics.Registry, kind string) int64 {
	t.Helper()
	text := string(registry.Text(accesslog.CallerDatabaseSeconds))
	for _, line := range strings.Split(text, "\n") {
		match := callerCounterPattern.FindStringSubmatch(line)
		if match == nil || match[1] != kind {
			continue
		}
		seconds, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			t.Fatalf("parse seconds in %q: %v", line, err)
		}
		millis, err := strconv.ParseInt(match[3], 10, 64)
		if err != nil {
			t.Fatalf("parse milliseconds in %q: %v", line, err)
		}
		return seconds*1000 + millis
	}
	t.Fatalf("counter %s for caller_kind=%q not found in:\n%s", accesslog.CallerDatabaseSeconds, kind, text)
	return 0
}

func serveAndReadDBms(t *testing.T, handler http.Handler, logged *logBuffer, request *http.Request, wantStatus int) int64 {
	t.Helper()
	before := len(accessLines(t, logged))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code == http.StatusTooManyRequests {
		t.Fatalf("%s %s answered 429 Too Many Requests; a caller's share never refuses a request: %s",
			request.Method, request.URL.Path, response.Body.String())
	}
	if response.Code != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", request.Method, request.URL.Path, response.Code, wantStatus, response.Body.String())
	}
	lines := accessLines(t, logged)
	if len(lines) != before+1 {
		t.Fatalf("%s %s wrote %d access-log lines, want 1", request.Method, request.URL.Path, len(lines)-before)
	}
	return accesslogtest.Timings(t, lines[before])[0]
}

func seedShareProject(t *testing.T, handler http.Handler) string {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "SHARE", "name": "Share",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project SHARE: status=%d body=%s", response.Code, response.Body.String())
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "SHARE", "title": "An issue for caller share",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue in SHARE: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

// TestEachCallersShareOfDatabaseTimeIsChargedCountedAndLoggedAndNoneIsRefused checks every caller
// kind (person, session named in the actor, session a broker token proves, session a personal token
// names in its session parameter or its body actor on a person route, with its line naming the token
// as its credential, personal token by its id with two tokens of one owner, service-account token by
// its jti, and address for the shared
// token with no session and for a request with no credential): caller A holds more than 10% of the
// minute's database time and caller B holds less;
// each request makes one charge, to the caller it was sent as, of the time its access line cuts to
// its db_ms; after the clock passes the minute, one share line names A's kind, key, database time
// and share, summed over the requests sent as A (two lines carrying two keys for two tokens of one
// owner), no share line names B, the /metrics counter of A's kind rose by the time its requests
// were charged, and every answer keeps the route's own status with no 429.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEachCallersShareOfDatabaseTimeIsChargedCountedAndLoggedAndNoneIsRefused(t *testing.T) {
	type singleRig struct {
		handler    http.Handler
		logged     *logBuffer
		fake       *clocktest.Fake
		registry   *metrics.Registry
		charged    *chargeLog
		kind       string
		keyA       string
		keyB       string
		wantStatus int
		requestA   func() *http.Request
		requestB   func() *http.Request
		forbidKey  string
	}

	runSingle := func(t *testing.T, rig singleRig) {
		t.Helper()
		measureMinute := advanceShareMinute(t, rig.fake)
		beforeCounter := counterMilliseconds(t, rig.registry, rig.kind)
		beforeShares := len(accesslogtest.ShareLines(rig.logged.String()))
		measured := measureCharges(rig.handler, rig.logged, rig.charged, rig.kind, rig.wantStatus)

		measured.send(t, rig.requestB(), rig.keyB)
		driveCtx := testwait.Context(t)
		for {
			aSpent, bSpent := measured.spent[rig.keyA], measured.spent[rig.keyB]
			if measured.lines > 3 && aSpent > 10*bSpent {
				break
			}
			if measured.lines > 10*int64(bSpent/time.Millisecond+1)+4 {
				t.Fatalf("%s caller A's %d requests were charged %v in all, not past 10 times caller B's %v, though databaseTimeFloor charges each of them at least 1 ms",
					rig.kind, measured.lines-1, aSpent, bSpent)
			}
			if err := driveCtx.Err(); err != nil {
				t.Fatalf("%s caller A did not reach >90%% of the minute's database time (a=%v in %d reqs, b=%v): %v",
					rig.kind, aSpent, measured.lines-1, bSpent, err)
			}
			measured.send(t, rig.requestA(), rig.keyA)
		}

		advanceShareMinute(t, rig.fake)

		gotShares := accesslogtest.ShareLines(rig.logged.String())[beforeShares:]
		wantLine := formatShareLine(measureMinute, rig.kind, rig.keyA, measured.spent[rig.keyA], measured.total)
		if len(gotShares) != 1 || !strings.HasSuffix(gotShares[0], wantLine) {
			t.Errorf("share lines for %s:\n%s\nwant one line ending with:\n%s",
				rig.kind, strings.Join(gotShares, "\n"), wantLine)
		}
		for _, line := range gotShares {
			if strings.Contains(line, "caller="+rig.keyB+" ") {
				t.Errorf("share line %q names caller B (%s), whose share was %v/%v", line, rig.keyB, measured.spent[rig.keyB], measured.total)
			}
			if rig.forbidKey != "" && strings.Contains(line, "caller="+rig.forbidKey+" ") {
				t.Errorf("share line %q names %q instead of the token's own id %q", line, rig.forbidKey, rig.keyA)
			}
		}

		measured.requireCounterRose(t, rig.registry, beforeCounter)
	}

	t.Run("a person", func(t *testing.T) {
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares})
		startShareLedger(t, shares, fake)
		seedShareProject(t, handler)
		personReq := func(login string) func() *http.Request {
			return func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("X-Dispatch-User", login)
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry, charged: charged,
			kind: "person", keyA: "alice", keyB: "bob", wantStatus: http.StatusOK,
			requestA: personReq("alice"), requestB: personReq("bob"),
		})
	})

	t.Run("a session named in the actor", func(t *testing.T) {
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares})
		startShareLedger(t, shares, fake)
		key := seedShareProject(t, handler)
		commentReq := func(session string) func() *http.Request {
			return func() *http.Request {
				body, err := json.Marshal(map[string]any{
					"body":  "comment from " + session,
					"actor": map[string]string{"kind": "session", "id": session},
				})
				if err != nil {
					t.Fatalf("encode comment: %v", err)
				}
				req := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+key+"/comments", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer agent-token")
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry, charged: charged,
			kind: "session", keyA: "session-alpha", keyB: "session-beta", wantStatus: http.StatusCreated,
			requestA: commentReq("session-alpha"), requestB: commentReq("session-beta"),
		})
	})

	t.Run("a session a broker token proves", func(t *testing.T) {
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		rig := newBrokerTokenRigOn(t, testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares})
		startShareLedger(t, shares, fake)
		seedProject(t, rig, brokerTestProject, "Broker")
		if created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": "Broker read target",
		}); created.Code != http.StatusCreated {
			t.Fatalf("seed broker issue: status=%d body=%s", created.Code, created.Body.String())
		}
		callerA, callerB := newBrokerCaller(t), newBrokerCaller(t)
		const tokenA, tokenB = "broker-token-a", "broker-token-b"
		const sessionA, sessionB = "ses_broker_alpha", "ses_broker_beta"
		ansA := liveNamedToken(callerA.jkt)
		ansA.Session = sessionA
		ansB := liveNamedToken(callerB.jkt)
		ansB.Session = sessionB
		rig.broker.Says(tokenA, ansA)
		rig.broker.Says(tokenB, ansB)

		runSingle(t, singleRig{
			handler: rig.handler, logged: logged, fake: fake, registry: registry, charged: charged,
			kind: "session", keyA: sessionA, keyB: sessionB, wantStatus: http.StatusOK,
			requestA: func() *http.Request {
				return callerA.presenting(t, http.MethodGet, "/api/v1/issues?project="+brokerTestProject, tokenA, nil)
			},
			requestB: func() *http.Request {
				return callerB.presenting(t, http.MethodGet, "/api/v1/issues?project="+brokerTestProject, tokenB, nil)
			},
		})
	})

	for _, named := range []struct {
		name    string
		request func(t *testing.T, key, token, session string) *http.Request
	}{
		{"a session a personal token names in its session parameter", func(t *testing.T, _, token, session string) *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/me/reviews?session="+session, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			return req
		}},
		{"a session a personal token names in its body actor", func(t *testing.T, key, token, session string) *http.Request {
			body, err := json.Marshal(map[string]any{"pinned": true, "actor": map[string]string{"kind": "session", "id": session}})
			if err != nil {
				t.Fatalf("encode the pin: %v", err)
			}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/me/issues/"+key+"/state", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+token)
			return req
		}},
	} {
		t.Run(named.name, func(t *testing.T) {
			logged := captureLog(t)
			fake := clocktest.New(callerShareStartMinute)
			registry := metrics.New()
			shares, charged := newObservedShares(registry, fake)
			handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares})
			startShareLedger(t, shares, fake)
			key := seedShareProject(t, handler)
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			const sessionA, sessionB = "session-token-alpha", "session-token-beta"
			runSingle(t, singleRig{
				handler: handler, logged: logged, fake: fake, registry: registry, charged: charged,
				kind: "session", keyA: sessionA, keyB: sessionB, wantStatus: http.StatusOK,
				requestA: func() *http.Request { return named.request(t, key, token.Token, sessionA) },
				requestB: func() *http.Request { return named.request(t, key, token.Token, sessionB) },
			})
			lines := accessLines(t, logged)
			last := lines[len(lines)-1]
			carries(t, last, "caller_kind=session", "caller="+sessionA, "credential=token:alice")
		})
	}

	t.Run("a personal token by its id and two tokens of one owner", func(t *testing.T) {
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares})
		startShareLedger(t, shares, fake)
		seedShareProject(t, handler)
		tokA1 := mintPersonalToken(t, handler, "alice", "token-a1", nil)
		tokA2 := mintPersonalToken(t, handler, "alice", "token-a2", nil)
		tokB := mintPersonalToken(t, handler, "alice", "token-b", nil)
		if tokA1.ID == tokA2.ID {
			t.Fatalf("two minted tokens share an id %q", tokA1.ID)
		}
		tokenReq := func(plaintext string) *http.Request {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
			req.Header.Set("Authorization", "Bearer "+plaintext)
			return req
		}

		measureMinute := advanceShareMinute(t, fake)
		beforeCounter := counterMilliseconds(t, registry, "token")
		beforeShares := len(accesslogtest.ShareLines(logged.String()))
		measured := measureCharges(handler, logged, charged, "token", http.StatusOK)

		largest := measured.send(t, tokenReq(tokB.Token), tokB.ID)
		driveCtx := testwait.Context(t)
		for {
			a1, a2, b, total := measured.spent[tokA1.ID], measured.spent[tokA2.ID], measured.spent[tokB.ID], measured.total
			if a1 > 0 && a2 > 0 && a1*10 > total && a2*10 > total && b*10 <= total {
				break
			}
			if measured.lines > 20*int64((b+largest)/time.Millisecond+1)+5 {
				t.Fatalf("alice's two tokens did not both pass 10%% in %d requests (a1=%v a2=%v b=%v, largest request %v), though databaseTimeFloor charges each request at least 1 ms",
					measured.lines-1, a1, a2, b, largest)
			}
			if err := driveCtx.Err(); err != nil {
				t.Fatalf("alice's two tokens did not both pass 10%% (a1=%v a2=%v b=%v): %v", a1, a2, b, err)
			}
			token, id := tokA2.Token, tokA2.ID
			if a1 <= a2 {
				token, id = tokA1.Token, tokA1.ID
			}
			largest = max(largest, measured.send(t, tokenReq(token), id))
		}
		a1, a2, b, total := measured.spent[tokA1.ID], measured.spent[tokA2.ID], measured.spent[tokB.ID], measured.total

		advanceShareMinute(t, fake)

		gotShares := accesslogtest.ShareLines(logged.String())[beforeShares:]
		firstID, firstSpent, secondID, secondSpent := tokA1.ID, a1, tokA2.ID, a2
		if secondSpent > firstSpent || (secondSpent == firstSpent && secondID < firstID) {
			firstID, firstSpent, secondID, secondSpent = secondID, secondSpent, firstID, firstSpent
		}
		wantFirst := formatShareLine(measureMinute, "token", firstID, firstSpent, total)
		wantSecond := formatShareLine(measureMinute, "token", secondID, secondSpent, total)
		if len(gotShares) != 2 || !strings.HasSuffix(gotShares[0], wantFirst) || !strings.HasSuffix(gotShares[1], wantSecond) {
			t.Errorf("share lines for two tokens of alice:\n%s\nwant:\n%s\n%s",
				strings.Join(gotShares, "\n"), wantFirst, wantSecond)
		}
		for _, line := range gotShares {
			if strings.Contains(line, "caller=alice ") {
				t.Errorf("share line %q names owner alice instead of the token id", line)
			}
			if strings.Contains(line, "caller="+tokB.ID+" ") {
				t.Errorf("share line %q names token B (%s), whose share was %v/%v", line, tokB.ID, b, total)
			}
		}

		measured.requireCounterRose(t, registry, beforeCounter)
	})

	t.Run("a service-account token by its jti", func(t *testing.T) {
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		issuer := newServiceTokenIssuer(t)
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{
			store: flooredStore(t), clock: fake, metrics: registry, shares: shares,
			oidc: issuer.discoveredVerifier(t),
		})
		startShareLedger(t, shares, fake)
		seedShareProject(t, handler)
		const jtiA, jtiB = "11111111-aaaa-4333-8444-555555555555", "22222222-bbbb-4333-8444-555555555555"
		mintWithJTI := func(jti string) string {
			claims := issuer.Claims(serviceTokenSubject, serviceTokenAudience)
			claims["jti"] = jti
			return issuer.Mint(t, issuer.signing, claims)
		}
		tokA, tokB := mintWithJTI(jtiA), mintWithJTI(jtiB)
		svcReq := func(jwt string) func() *http.Request {
			return func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer "+jwt)
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry, charged: charged,
			kind: "token", keyA: jtiA, keyB: jtiB, wantStatus: http.StatusOK,
			requestA: svcReq(tokA), requestB: svcReq(tokB),
			forbidKey: serviceTokenSubject,
		})
	})

	t.Run("an address for the shared token with no session", func(t *testing.T) {
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares})
		startShareLedger(t, shares, fake)
		seedShareProject(t, handler)
		const addrA, addrB = "198.51.100.10", "198.51.100.20"
		sharedReq := func(addr string) func() *http.Request {
			return func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.RemoteAddr = addr + ":40001"
				req.Header.Set("Authorization", "Bearer agent-token")
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry, charged: charged,
			kind: "address", keyA: addrA, keyB: addrB, wantStatus: http.StatusOK,
			requestA: sharedReq(addrA), requestB: sharedReq(addrB),
		})
	})

	t.Run("an address for a request with no credential", func(t *testing.T) {
		logged := captureLog(t)
		fake := clocktest.New(callerShareStartMinute)
		registry := metrics.New()
		shares, charged := newObservedShares(registry, fake)
		database := flooredStore(t)
		cookieIdentity := identity.CookieIdentity{
			SigningKey: testSigningKey,
			Sessions:   peoplestore.NewPgSessionStore(database.Pool),
		}
		handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{
			store: database, identity: cookieIdentity,
			clock: fake, metrics: registry, shares: shares,
		})
		startShareLedger(t, shares, fake)
		staleCookie := strings.SplitN(auth.IssueSessionCookie("ended@d.example", 1, testSigningKey, false), ";", 2)[0]
		const addrA, addrB = "198.51.100.30", "198.51.100.40"
		anonReq := func(addr string) func() *http.Request {
			return func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
				req.RemoteAddr = addr + ":40001"
				req.Header.Set("Cookie", staleCookie)
				return req
			}
		}
		runSingle(t, singleRig{
			handler: handler, logged: logged, fake: fake, registry: registry, charged: charged,
			kind: "address", keyA: addrA, keyB: addrB, wantStatus: http.StatusUnauthorized,
			requestA: anonReq(addrA), requestB: anonReq(addrB),
		})
	})
}

// TestAuthenticationsStatementsAreCharged: a personal token's request to a route that sends no
// statement of its own (GET /api/v1/whoami) is charged its lookup's time under kind token and its
// token id, and a refused token's request (401) is charged its lookup's time under kind address and
// its client address.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestAuthenticationsStatementsAreCharged(t *testing.T) {
	logged := captureLog(t)
	fake := clocktest.New(callerShareStartMinute)
	registry := metrics.New()
	shares, charged := newObservedShares(registry, fake)
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: flooredStore(t), clock: fake, metrics: registry, shares: shares})
	tok := mintPersonalToken(t, handler, "alice", "whoami-token", nil)

	t.Run("personal token on whoami", func(t *testing.T) {
		beforeCounter := counterMilliseconds(t, registry, "token")
		beforeLines := len(accessLines(t, logged))
		beforeCharges := len(charged.all())

		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.Header.Set("Authorization", "Bearer "+tok.Token)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/whoami = %d, want 200: %s", resp.Code, resp.Body.String())
		}
		line := accessLines(t, logged)[beforeLines]
		timings := accesslogtest.Timings(t, line)
		if timings[1] == 0 {
			t.Fatalf("GET /api/v1/whoami with a personal token wrote db_calls=0, want the lookup statement: %s", line)
		}
		if timings[0] == 0 {
			t.Fatalf("GET /api/v1/whoami with a personal token wrote db_ms=0, though databaseTimeFloor charges its lookup at least 1 ms: %s", line)
		}
		got := charged.all()[beforeCharges:]
		if len(got) != 1 || got[0].Kind != "token" || got[0].Key != tok.ID || got[0].Spent.Milliseconds() != timings[0] {
			t.Fatalf("charges = %+v, want one charge to token %s of the %d ms its line writes as db_ms", got, tok.ID, timings[0])
		}
		if rise := counterMilliseconds(t, registry, "token") - beforeCounter; rise != timings[0] {
			t.Errorf("token counter rose by %d ms, want %d ms", rise, timings[0])
		}
	})

	t.Run("refused personal token charged to address", func(t *testing.T) {
		const clientAddr = "198.51.100.77"
		beforeCounter := counterMilliseconds(t, registry, "address")
		beforeLines := len(accessLines(t, logged))
		beforeCharges := len(charged.all())

		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.RemoteAddr = clientAddr + ":40001"
		req.Header.Set("Authorization", "Bearer not-a-token")
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/v1/whoami with unknown bearer = %d, want 401: %s", resp.Code, resp.Body.String())
		}
		line := accessLines(t, logged)[beforeLines]
		timings := accesslogtest.Timings(t, line)
		if timings[1] == 0 {
			t.Fatalf("refused token wrote db_calls=0, want the lookup statement: %s", line)
		}
		if timings[0] == 0 {
			t.Fatalf("refused token wrote db_ms=0, though databaseTimeFloor charges its lookup at least 1 ms: %s", line)
		}
		got := charged.all()[beforeCharges:]
		if len(got) != 1 || got[0].Kind != "address" || got[0].Key != clientAddr || got[0].Spent.Milliseconds() != timings[0] {
			t.Fatalf("charges = %+v, want one charge to address %s of the %d ms its line writes as db_ms", got, clientAddr, timings[0])
		}
		if rise := counterMilliseconds(t, registry, "address") - beforeCounter; rise != timings[0] {
			t.Errorf("address counter rose by %d ms, want %d ms", rise, timings[0])
		}
	})
}

// TestTheChargeSendsNoStatement: the same request with and without a Shares writes the same
// db_calls.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheChargeSendsNoStatement(t *testing.T) {
	logged := captureLog(t)
	withoutShares, _, _, _ := newRegisteredTestServer(t, testServerOptions{})
	shares := accesslog.NewShares(metrics.New(), clocktest.New(callerShareStartMinute))
	withShares, _, _, _ := newRegisteredTestServer(t, testServerOptions{shares: shares})

	seedShareProject(t, withoutShares)
	seedShareProject(t, withShares)
	tokWithout := mintPersonalToken(t, withoutShares, "alice", "no-shares", nil)
	tokWith := mintPersonalToken(t, withShares, "alice", "with-shares", nil)

	callsOf := func(handler http.Handler, req *http.Request) int64 {
		before := len(accessLines(t, logged))
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s %s = %d, want 200: %s", req.Method, req.URL.Path, resp.Code, resp.Body.String())
		}
		lines := accessLines(t, logged)
		if len(lines) != before+1 {
			t.Fatalf("expected 1 access-log line, got %d", len(lines)-before)
		}
		return accesslogtest.Timings(t, lines[before])[1]
	}

	for _, pair := range []struct {
		handler http.Handler
		token   string
	}{
		{withoutShares, tokWithout.Token},
		{withShares, tokWith.Token},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		req.Header.Set("Authorization", "Bearer "+pair.token)
		callsOf(pair.handler, req)
	}

	for _, row := range []struct {
		name    string
		without func() *http.Request
		with    func() *http.Request
	}{
		{
			name: "a person",
			without: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("X-Dispatch-User", "alice")
				return req
			},
			with: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("X-Dispatch-User", "alice")
				return req
			},
		},
		{
			name: "a personal token",
			without: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer "+tokWithout.Token)
				return req
			},
			with: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer "+tokWith.Token)
				return req
			},
		},
		{
			name: "the shared token",
			without: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer agent-token")
				return req
			},
			with: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=SHARE", nil)
				req.Header.Set("Authorization", "Bearer agent-token")
				return req
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			noSharesCalls := callsOf(withoutShares, row.without())
			withSharesCalls := callsOf(withShares, row.with())
			if noSharesCalls == 0 || withSharesCalls != noSharesCalls {
				t.Fatalf("%s: db_calls with Shares = %d, without Shares = %d (want equal and > 0)",
					row.name, withSharesCalls, noSharesCalls)
			}
		})
	}
}

// TestADelegatedBrokerTokensRequestIsChargedToItsActingSession: a delegated token's request is the
// work of the daemon session that acts for the token's subject, so its time is charged to that
// acting session, none of it to the subject session, and its access line names the acting session.
func TestADelegatedBrokerTokensRequestIsChargedToItsActingSession(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	shares := accesslog.NewShares(metrics.New(), nil)
	rig := newDelegationAPIRigOn(t, nil, testServerOptions{shares: shares, logger: logger})
	own := seedProject(t, rig.brokerTokenRig, "ACME", "Delegated charge")
	charged := observeCharges(shares)
	before := len(accessLines(t, logged))
	requireDelegationStatus(t, "the delegated read", rig.send(t, http.MethodGet, "/api/v1/issues/"+own.issue, nil, ""), http.StatusOK)
	requireChargedToTheActingSession(t, "the delegated read", rig, charged, accessLines(t, logged)[before:])
}

// TestADelegatedBrokerTokensWriteIsChargedToItsActingSession: a delegated token's write records the
// subject session as its author, with the daemon session as its act, and is charged to that acting
// session as a read is, none of it to the subject; its access line names the acting session. Its key
// stores no session, since the one that its request names, its subject, is not the one charged.
func TestADelegatedBrokerTokensWriteIsChargedToItsActingSession(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	shares := accesslog.NewShares(metrics.New(), nil)
	rig := newDelegationAPIRigOn(t, nil, testServerOptions{shares: shares, logger: logger})
	own := seedProject(t, rig.brokerTokenRig, "ACME", "Delegated write charge")
	charged := observeCharges(shares)
	before := len(accessLines(t, logged))
	const key = "a-delegated-comment-that-names-its-subject"
	written := rig.send(t, http.MethodPost, "/api/v1/issues/"+own.issue+"/comments", map[string]any{
		"body": "A delegated answer.", "actor": map[string]any{"kind": "session", "id": rig.subject},
	}, key)
	requireDelegationStatus(t, "the delegated comment", written, http.StatusCreated)
	rig.requireActor(t, "the delegated comment's author", decodeBody[struct {
		Author model.Actor `json:"author"`
	}](t, written).Author)
	requireChargedToTheActingSession(t, "the delegated comment", rig, charged, accessLines(t, logged)[before:])
	var stored string
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select coalesce(charged_session, '') from request_keys where idempotency_key = $1`, key).Scan(&stored); err != nil {
		t.Fatalf("read the session stored with the delegated comment's key: %v", err)
	}
	if stored != "" {
		t.Errorf("the delegated comment's key stores the session %q, want none: its request names its subject, %s", stored, rig.subject)
	}
}

func TestAPersonalTokenRefusedAnotherPersonsSessionKeepsItsCharge(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	shares, charged := newObservedShares(metrics.New(), nil)
	p := newSessionPersonRigOn(t, testServerOptions{store: flooredStore(t), shares: shares, logger: logger})
	bob, alice := p.tokens(t, []string{model.ScopePerson, model.ScopeApprove})
	bearer := mintPersonalToken(t, p.rig.handler, sessionPersonOther, "bob's session writer", []string{})
	asked := openAskAs(t, p.rig.handler, p.key, "session-asking", "Which session closes this ask?")
	answerID := openAskAs(t, p.rig.handler, p.key, "session-asking", "Which answer repeats?")
	answer := map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}
	wantStatus(t, "bob answers without naming a session",
		agentRequest(t, p.rig.handler, http.MethodPut, "/api/v2/asks/"+answerID+"/state", answer, bob.Token), http.StatusOK)
	declineID := openAskAs(t, p.rig.handler, p.key, "session-asking", "Which decline repeats?")
	decline := map[string]any{"state": "declined", "reason": "Not now."}
	wantStatus(t, "bob declines without naming a session",
		agentRequest(t, p.rig.handler, http.MethodPut, "/api/v2/asks/"+declineID+"/state", decline, bob.Token), http.StatusOK)
	for _, row := range []struct {
		name, method, path string
		body               map[string]any
		token              agentTokenResponse
	}{
		{"a bearer body", http.MethodPost, "/api/v1/issues/" + p.key + "/comments",
			map[string]any{"body": "A refused comment.", "actor": namedSession(brokerTestSession)}, bearer},
		{"a person query", http.MethodGet, "/api/v1/me/reviews?session=" + brokerTestSession, nil, bob},
		{"a person body", http.MethodPut, "/api/v1/me/issues/" + p.key + "/state",
			map[string]any{"pinned": true, "actor": namedSession(brokerTestSession)}, bob},
		{"a review body", http.MethodPost, "/api/v1/artifacts/" + p.artifact + "/reviews",
			map[string]any{"state": "approved", "actor": namedSession(brokerTestSession)}, bob},
		{"a fallback query", http.MethodPost, "/api/v1/asks/" + asked + "/resolve?session=" + brokerTestSession,
			map[string]any{"kind": "resolved", "reason": "Finished.", "actor": namedSession(sessionPersonUnprovedID)}, bob},
		{"an unchanged answer", http.MethodPut, "/api/v2/asks/" + answerID + "/state",
			map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil, "actor": namedSession(brokerTestSession)}, bob},
		{"an unchanged decline", http.MethodPut, "/api/v2/asks/" + declineID + "/state",
			map[string]any{"state": "declined", "reason": "Not now.", "actor": namedSession(brokerTestSession)}, bob},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := jsonRequest(t, row.method, row.path, row.body, nil)
			request.Header.Set("Authorization", "Bearer "+row.token.Token)
			beforeLines := len(accessLines(t, logged))
			beforeCharges := len(charged.all())
			response := httptest.NewRecorder()
			p.rig.handler.ServeHTTP(response, request)
			requireSessionOfAnotherPersonRefused(t, row.name, response)
			lines := accessLines(t, logged)[beforeLines:]
			made := charged.all()[beforeCharges:]
			if len(lines) != 1 || len(made) != 1 || made[0].Kind != "token" || made[0].Key != row.token.ID {
				t.Fatalf("the refusal wrote lines %v and charges %+v, want one charge to token %s", lines, made, row.token.ID)
			}
			if dbMS := accesslogtest.Timings(t, lines[0])[0]; dbMS == 0 || made[0].Spent.Milliseconds() != dbMS {
				t.Errorf("the refusal charged %+v, want its access line's positive database time: %s", made, lines[0])
			}
		})
	}
	measured := measureCharges(p.rig.handler, logged, charged, "session", http.StatusCreated)
	request := jsonRequest(t, http.MethodPost, "/api/v1/issues/"+p.key+"/comments", map[string]any{
		"body": "A comment from the session's own person.", "actor": namedSession(brokerTestSession),
	}, nil)
	request.Header.Set("Authorization", "Bearer "+alice.Token)
	measured.send(t, request, brokerTestSession)
	browser := measureCharges(p.rig.handler, logged, charged, "person", http.StatusOK)
	request = jsonRequest(t, http.MethodPost, "/api/v1/asks/"+asked+"/resolve?session="+brokerTestSession, map[string]any{
		"kind": "resolved", "reason": "The signed-in person closes the ask.",
	}, nil)
	request.Header.Set("X-Dispatch-User", sessionPersonOther)
	browser.send(t, request, sessionPersonOther)
	const foreignSession = "ses-another-persons-query-session"
	if err := access.TieSession(t.Context(), p.rig.database.Pool, foreignSession, sessionPersonOther); err != nil {
		t.Fatal(err)
	}
	authored := openAskAs(t, p.rig.handler, p.key, brokerTestSession, "Which session authored this ask?")
	asAuthor := measureCharges(p.rig.handler, logged, charged, "session", http.StatusOK)
	request = jsonRequest(t, http.MethodPost, "/api/v1/asks/"+authored+"/resolve?session="+foreignSession, map[string]any{
		"kind": "resolved", "reason": "The session that asked closes its ask.", "actor": namedSession(brokerTestSession),
	}, nil)
	request.Header.Set("Authorization", "Bearer "+alice.Token)
	asAuthor.send(t, request, brokerTestSession)
}

func requireChargedToTheActingSession(t *testing.T, what string, rig *delegationAPIRig, charged *chargeLog, lines []string) {
	t.Helper()
	const acting = "legion-daemon:ACME"
	if got := charged.all(); len(got) != 1 || got[0].Kind != "session" || got[0].Key != acting {
		t.Fatalf("%s charged %+v, want one charge to session %s and none to the subject session %s", what, got, acting, rig.subject)
	}
	if len(lines) != 1 {
		t.Fatalf("%s wrote the access lines\n%s\nwant one naming caller_kind=session caller=%s", what, strings.Join(lines, "\n"), acting)
	}
	carries(t, lines[0], "caller_kind=session", "caller="+acting)
}
