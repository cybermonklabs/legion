package secrets

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const slackSeedFixture = `{"client_id":"1601185624273.8899143856786","token_url":"https://slack.com/api/oauth.v2.user.access","resource":"https://mcp.slack.com","refresh_token":"xoxe-1-test"}`

func TestParseValueSlackLoginAcceptsTheSeedDocument(t *testing.T) {
	got, err := ParseValue("slack-login", slackSeedFixture)
	if err != nil {
		t.Fatal(err)
	}
	want := SlackLoginValue{ClientID: "1601185624273.8899143856786", TokenURL: "https://slack.com/api/oauth.v2.user.access", Resource: "https://mcp.slack.com", RefreshToken: "xoxe-1-test"}
	if got.SlackLogin != want {
		t.Fatal("decoded seed differs from its input")
	}
}

func TestParseValueSlackLoginRefuses(t *testing.T) {
	for _, tc := range []struct{ name, seed string }{
		{"missing refresh token", strings.ReplaceAll(slackSeedFixture, `,"refresh_token":"xoxe-1-test"`, "")},
		{"bad refresh token", strings.ReplaceAll(slackSeedFixture, "xoxe-1-test", "abc")},
		{"foreign endpoint", strings.ReplaceAll(slackSeedFixture, "https://slack.com/api/oauth.v2.user.access", "https://evil.example/token")},
		{"access token", `{"access_token":"abc",` + slackSeedFixture[1:]},
		{"duplicate key", `{"client_id":"abc",` + slackSeedFixture[1:]},
		{"array", `[]`},
		{"null client secret", `{"client_secret":null,` + slackSeedFixture[1:]},
		{"null resource", `{"resource":null,` + strings.ReplaceAll(slackSeedFixture[1:], `,"resource":"https://mcp.slack.com"`, "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseValue("slack-login", tc.seed)
			if !errors.Is(err, ErrMintStoredValue) {
				t.Fatal("seed did not return ErrMintStoredValue")
			}
			for _, secret := range []string{"xoxe-1-test", "evil.example", "abc"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatal("error contains a stored value")
				}
			}
		})
	}
}

const (
	slackAccess1  = "xoxe.xoxp-A1"
	slackAccess2  = "xoxe.xoxp-A2"
	slackAccess3  = "xoxe.xoxp-A3"
	slackRefresh1 = "xoxe-1-R1"
	slackRefresh2 = "xoxe-1-R2"
	slackRefresh3 = "xoxe-1-R3"
)

type slackTransport func(*http.Request) (*http.Response, error)

func (fn slackTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

type slackTestSealer struct {
	cipher.AEAD
	wantAAD  string
	failSeal atomic.Int32
	failOpen atomic.Bool
}

func (s *slackTestSealer) Seal(_ context.Context, data, aad []byte) ([]byte, error) {
	if string(aad) != s.wantAAD || s.failSeal.Load() == -1 || s.failSeal.CompareAndSwap(1, 0) {
		return nil, errors.New("fixture seal failure")
	}
	return s.AEAD.Seal(nil, nil, data, aad), nil
}

func (s *slackTestSealer) Open(_ context.Context, data, aad []byte) ([]byte, error) {
	if string(aad) != s.wantAAD || s.failOpen.Load() {
		return nil, errors.New("fixture open failure")
	}
	return s.AEAD.Open(nil, nil, data, aad)
}

type slackFixture struct {
	t            *testing.T
	db           secretstore.Database
	minter       *SlackLogin
	now          time.Time
	req          MintRequest
	sealer       *slackTestSealer
	serveRefresh func(int, http.ResponseWriter)
	authCode     atomic.Int32
	authCalls    atomic.Int32
	formsMu      sync.Mutex
	forms        []url.Values
	logs         *slackLog
}

func newSlackFixture(t *testing.T) *slackFixture {
	t.Helper()
	block, err := aes.NewCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	f := &slackFixture{
		t: t, db: storetest.Open(t).SecretStoreDatabase(), now: time.Now().UTC().Truncate(time.Millisecond),
		req:    MintRequest{Name: "SLACK_MCP", Source: "fixture/slack", Type: "slack-login", Value: slackSeedFixture},
		sealer: &slackTestSealer{AEAD: aead, wantAAD: "slack-login-chain\x00fixture/slack\x00" + fixtureSlackDigest("xoxe-1-test")},
		logs:   &slackLog{},
	}
	f.serveRefresh = func(n int, w http.ResponseWriter) { writeSlackPair(w, n) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/oauth.v2.user.access":
			if r.ParseForm() != nil {
				t.Error("invalid Slack form")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			f.formsMu.Lock()
			f.forms = append(f.forms, r.PostForm)
			n := len(f.forms)
			f.formsMu.Unlock()
			f.serveRefresh(n, w)
		case r.Method == http.MethodPost && r.URL.Path == "/api/auth.test":
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer xoxe.xoxp-") {
				t.Error("auth.test received no bearer token")
			}
			f.authCalls.Add(1)
			switch f.authCode.Load() {
			case 500:
				w.WriteHeader(http.StatusInternalServerError)
			case 1:
				_, _ = io.WriteString(w, `{"ok":false,"error":"token_revoked"}`)
			default:
				_, _ = io.WriteString(w, `{"ok":true,"team_id":"T0TEST","user_id":"U0TEST"}`)
			}
		default:
			t.Error("unexpected Slack test endpoint")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	addr, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	httpClient := &http.Client{Transport: slackTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "slack.com" && r.URL.Host != addr.Host {
			return nil, errors.New("unexpected fixture host")
		}
		clone := r.Clone(r.Context())
		clone.URL.Scheme, clone.URL.Host = addr.Scheme, addr.Host
		return server.Client().Transport.RoundTrip(clone)
	})}
	f.minter = &SlackLogin{Chains: f.db, Sealer: f.sealer, Now: func() time.Time { return f.now }, HTTP: httpClient,
		AuthTestURL: server.URL + "/api/auth.test", Retry: NewRetry(metrics.New()), WaitArm: slackFixtureArm(t), Log: slog.New(slog.NewJSONHandler(f.logs, nil))}
	f.minter.Retry.Draw = func(time.Duration) time.Duration { return 0 }
	return f
}

func slackFixtureArm(t *testing.T) WaitArm {
	return func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		end, bounded := testwait.GiveUpAt(t)
		if !bounded {
			return context.WithCancel(ctx)
		}
		if own := time.Now().Add(bound); own.After(end) {
			end = own
		}
		return context.WithDeadline(ctx, end)
	}
}

func (f *slackFixture) recordBounds() func() []time.Duration {
	arm := f.minter.WaitArm
	var mu sync.Mutex
	var bounds []time.Duration
	f.minter.WaitArm = func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		mu.Lock()
		bounds = append(bounds, bound)
		mu.Unlock()
		return arm(ctx, bound)
	}
	return func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bounds)
	}
}

func writeSlackPair(w http.ResponseWriter, n int) {
	_, _ = fmt.Fprintf(w, `{"ok":true,"access_token":"xoxe.xoxp-A%d","refresh_token":"xoxe-1-R%d","expires_in":43200}`, n, n)
}

func fixtureSlackDigest(token string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(token))) }

func (f *slackFixture) replica() *SlackLogin {
	return &SlackLogin{Chains: f.db, Sealer: f.sealer, Now: f.minter.Now, HTTP: f.minter.HTTP, AuthTestURL: f.minter.AuthTestURL, Retry: f.minter.Retry, WaitArm: f.minter.WaitArm, Log: f.minter.Log}
}

func (f *slackFixture) expectMint(want string) Minted {
	f.t.Helper()
	got, err := f.minter.Mint(f.t.Context(), f.req)
	if err != nil || got.Value != want {
		f.t.Fatalf("mint did not return the expected token: %v", err)
	}
	return got
}

func (f *slackFixture) expectForms(want ...string) {
	f.t.Helper()
	f.formsMu.Lock()
	defer f.formsMu.Unlock()
	if len(f.forms) != len(want) {
		f.t.Fatalf("refresh call count = %d, want %d", len(f.forms), len(want))
	}
	for i, token := range want {
		form := f.forms[i]
		if form.Get("refresh_token") != token || form.Get("grant_type") != "refresh_token" ||
			form.Get("client_id") != "1601185624273.8899143856786" || form.Get("resource") != "https://mcp.slack.com" || form.Has("client_secret") {
			f.t.Fatalf("refresh form %d did not match the seed and chain", i+1)
		}
	}
}

type slackFixtureRow struct {
	digest, team, user, refused string
	sealed                      []byte
	count                       int64
	marker                      bool
}

func (f *slackFixture) row() slackFixtureRow {
	f.t.Helper()
	var row slackFixtureRow
	ctx := f.t.Context()
	err := f.db.InTx(ctx, func(tx secretstore.Tx) error {
		return tx.QueryRow(ctx, `select refresh_digest, sealed_pair, refresh_count, coalesce(team_id,''), coalesce(user_id,''),
    refresh_sent_at is not null or refresh_sent_from is not null, coalesce(refused_code,'')
    from slack_login_chains where source=$1`, f.req.Source).
			Scan(&row.digest, &row.sealed, &row.count, &row.team, &row.user, &row.marker, &row.refused)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return row
}

func (f *slackFixture) setMarker(stale bool) {
	f.t.Helper()
	ctx := f.t.Context()
	err := f.db.InTx(ctx, func(tx secretstore.Tx) error {
		return tx.Exec(ctx, `update slack_login_chains set refresh_sent_at=now()-($2 * interval '3 minutes'),
     refresh_sent_from=refresh_digest, refresh_claim_id=coalesce(refresh_claim_id, gen_random_uuid())
     where source=$1`, f.req.Source, map[bool]int{true: 1, false: 0}[stale])
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *slackFixture) replaceClaim() (slackChainKey, string) {
	f.t.Helper()
	key := slackChainKey{f.req.Source, fixtureSlackDigest("xoxe-1-test")}
	ctx := f.t.Context()
	var claimID string
	if err := f.db.InTx(ctx, func(tx secretstore.Tx) error {
		return tx.QueryRow(ctx, `update slack_login_chains
			set refresh_claim_id=gen_random_uuid(), refresh_sent_at=clock_timestamp()
			where source=$1 and seed_digest=$2 returning refresh_claim_id::text`,
			key.source, key.seed).Scan(&claimID)
	}); err != nil {
		f.t.Fatal(err)
	}
	return key, claimID
}

func (f *slackFixture) commitReplacement(key slackChainKey, claimID, refresh string) {
	f.t.Helper()
	pair := slackPair{tokens: slackTokens{Access: slackAccess3, Refresh: refresh}, expires: f.now.Add(12 * time.Hour)}
	if stored, err := f.replica().store(f.t.Context(), key, claimID, &pair); err != nil || !stored {
		f.t.Fatalf("could not commit the replacement pair: %v", err)
	}
}

type slackLog struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *slackLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (b *slackLog) lines(msg string) []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var records []map[string]any
	for line := range bytes.Lines(b.Bytes()) {
		var fields map[string]any
		if json.Unmarshal(line, &fields) == nil && fields["msg"] == msg {
			records = append(records, fields)
		}
	}
	return records
}

func waitSlack(t *testing.T, check func() bool) {
	t.Helper()
	testwait.Until(t, "the Slack fixture condition to hold", func() (struct{}, bool) { return struct{}{}, check() })
}

func expectSlackError(t *testing.T, got Minted, err, kind error) {
	t.Helper()
	if got.Value != "" || !errors.Is(err, kind) {
		t.Fatalf("expected empty mint and %v; error was %v", kind, err)
	}
}

func TestSlackLoginFirstMintRefreshesFromTheSeed(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	got := f.expectMint(slackAccess1)
	if !got.Expires.Equal(f.now.Add(12 * time.Hour)) {
		t.Fatal("mint expiry is not the exchange start plus expires_in")
	}
	f.expectForms("xoxe-1-test")
	row := f.row()
	if row.digest != fixtureSlackDigest(slackRefresh1) || row.count != 1 || row.team != "T0TEST" || row.user != "U0TEST" ||
		row.marker || len(row.sealed) == 0 || bytes.Contains(row.sealed, []byte("xoxe")) {
		t.Fatal("first refresh did not write the sealed chain and its metadata")
	}
	lines := f.logs.lines(SlackLoginRefreshedMessage)
	if len(lines) != 1 {
		t.Fatal("expected one refreshed log line")
	}
	for _, key := range []string{"time", "level", "msg"} {
		delete(lines[0], key)
	}
	want := map[string]any{"name": f.req.Name, "source": f.req.Source, "seed": fixtureSlackDigest("xoxe-1-test")[:12],
		"refresh_count": float64(1), "team_id": "T0TEST", "user_id": "U0TEST", "access_expires_at": got.Expires.Format(time.RFC3339Nano), "late": false}
	if !reflect.DeepEqual(lines[0], want) {
		t.Fatal("refreshed line does not match the logging contract")
	}
}

func TestSlackLoginServesTheStoredTokenWithMoreThanAnHourLeft(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(10 * time.Hour)
	f.authCalls.Store(0)
	f.expectMint(slackAccess1)
	f.expectForms("xoxe-1-test")
	if f.authCalls.Load() != 1 {
		t.Fatal("cached token was not checked exactly once")
	}
}

func TestSlackLoginRefreshesWithTheStoredTokenUnderAnHour(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	f.expectMint(slackAccess2)
	f.expectForms("xoxe-1-test", slackRefresh1)
}

func TestSlackLoginConcurrentMintsRefreshOnce(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	var waiters atomic.Int32
	allWaiting := make(chan struct{})
	onWait := func() {
		if waiters.Add(1) == 7 {
			close(allWaiting)
		}
	}
	a, b := f.minter, f.replica()
	a.onWait, b.onWait = onWait, onWait
	giveUp := testwait.Context(t)
	f.serveRefresh = func(n int, w http.ResponseWriter) {
		if n == 2 {
			select {
			case <-allWaiting:
			case <-giveUp.Done():
				t.Error("not all seven mints observed the marker")
			}
		}
		writeSlackPair(w, n)
	}
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	var wg sync.WaitGroup
	for i := range 8 {
		m := []*SlackLogin{a, b}[i%2]
		wg.Go(func() {
			got, err := m.Mint(t.Context(), f.req)
			if err != nil || got.Value != slackAccess2 {
				t.Errorf("concurrent mint missed the new stored token: %v", err)
			}
		})
	}
	wg.Wait()
	f.expectForms("xoxe-1-test", slackRefresh1)
}

func TestSlackLoginOkFalseIsNotATokenAnswer(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.serveRefresh = func(_ int, w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_refresh_token"}`)
	}
	bounds := f.recordBounds()
	for mint := range 2 {
		got, err := f.minter.Mint(t.Context(), f.req)
		expectSlackError(t, got, err, ErrMintRefused)
		if !strings.Contains(err.Error(), "needs a new sign-in: invalid_refresh_token") {
			t.Fatal(err)
		}
		if want := []time.Duration{20 * time.Second, 25 * time.Second, 5 * time.Second, 5 * time.Second}; mint == 0 && !slices.Equal(bounds(), want) {
			t.Fatalf("the refused refresh bounded its source lock, its refresh, its call and its settle by %v, want %v", bounds(), want)
		}
	}
	row := f.row()
	if row.marker || row.refused != "invalid_refresh_token" {
		t.Fatal("did not settle the refused chain")
	}
	f.expectForms("xoxe-1-test")
}

func TestSlackLoginStoresBeforeAnswering(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.sealer.failSeal.Store(1)
	bounds := f.recordBounds()
	got, err := f.minter.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintUpstream)
	waitSlack(t, func() bool {
		lines := f.logs.lines(SlackLoginRefreshedMessage)
		return len(lines) == 1 && lines[0]["late"] == true
	})
	if row := f.row(); row.marker || row.count != 1 || row.digest != fixtureSlackDigest(slackRefresh1) {
		t.Fatal("late store did not commit the pair")
	}
	late := 0
	for _, bound := range bounds() {
		if bound == 10*time.Second {
			late++
		}
	}
	if late != 1 {
		t.Fatalf("the mint and its late store took the bounds %v, want the late store's 10 s once", bounds())
	}
	f.expectMint(slackAccess1)
	f.expectForms("xoxe-1-test")
}

func TestSlackSourceLockWaitsUnderTheShippedLimitWithNoGiveUpSet(t *testing.T) {
	t.Parallel()
	const source = "fixture/slack"
	ctx := testwait.Context(t)
	st := storetest.Open(t)
	db := st.SecretStoreDatabase()
	lockTimedOut := func(err error) bool { return err != nil && strings.Contains(err.Error(), "SQLSTATE 55P03") }
	second := make(chan error, 1)
	if err := db.InTx(ctx, func(holder secretstore.Tx) error {
		if err := lockSlackSource(ctx, holder, source, nil); err != nil {
			return err
		}
		var limit string
		var holderPID int32
		if err := holder.QueryRow(ctx, `select current_setting('lock_timeout'), pg_backend_pid()`).Scan(&limit, &holderPID); err != nil {
			return err
		}
		if limit != "20s" {
			t.Errorf("the source's lock waits under lock_timeout %s, want 20s", limit)
		}
		asked := time.Now()
		go func() {
			second <- db.InTx(ctx, func(tx secretstore.Tx) error { return lockSlackSource(ctx, tx, source, nil) })
		}()
		testwait.Until(t, "a second caller to wait for the source's lock", func() ([]int32, bool) {
			select {
			case err := <-second:
				second <- err
				if waited := time.Since(asked); !lockTimedOut(err) || waited < 20*time.Second {
					t.Fatalf("a second caller ended with %v after %s while the first held the source's lock, want it to wait until its 20s lock_timeout (SQLSTATE 55P03)", err, waited)
				}
				return nil, true
			default:
			}
			waiting := storetest.LockWaitersBehind(t, st.Pool, uint32(holderPID))
			return waiting, len(waiting) == 1
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second caller to end once the first let the lock go", second); err != nil && !lockTimedOut(err) {
		t.Fatalf("the second caller ended with %v once the first let the source's lock go, want the lock or SQLSTATE 55P03", err)
	}
}

func TestSlackLoginStoreFailureOnOneBrokerKeepsOneChain(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	a, b := f.minter, f.replica()
	f.sealer.failSeal.Store(1)
	got, err := a.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintUpstream)
	got, err = b.Mint(t.Context(), f.req)
	if got.Value != slackAccess2 {
		expectSlackError(t, got, err, ErrMintUpstream)
	}
	waitSlack(t, func() bool { return f.row().digest == fixtureSlackDigest(slackRefresh2) })
	f.minter = b
	f.expectMint(slackAccess2)
	f.expectForms("xoxe-1-test", slackRefresh1)
}

func TestSlackLoginInFlightElsewhereAnswersWithoutACall(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	f.setMarker(false)
	var waitRead atomic.Bool
	fixtureArm := f.minter.WaitArm
	f.minter.WaitArm = func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
		if bound != 15*time.Second {
			return fixtureArm(ctx, bound)
		}
		ended, cancel := context.WithCancel(ctx)
		cancel()
		return readContext{Context: ended, read: &waitRead}, cancel
	}
	calls := f.slackCalls()
	result := testwait.Receive(t, "the mint to answer while another broker's refresh is in flight", startSlackMint(t, f.minter, f.req))
	expectSlackError(t, result.value, result.err, ErrMintUpstream)
	if !strings.Contains(result.err.Error(), "in flight on another broker") {
		t.Fatalf("the mint answered %v; want that a refresh is in flight on another broker", result.err)
	}
	if !waitRead.Load() {
		t.Fatal("the mint answered without reading the ended context its arm gave the wait for the other broker's refresh")
	}
	if made := f.slackCalls() - calls; made != 0 {
		t.Fatalf("the mint called Slack %d times while another broker's refresh was in flight; want none", made)
	}
	f.expectForms("xoxe-1-test")
}

type readContext struct {
	context.Context
	read *atomic.Bool
}

func (c readContext) Done() <-chan struct{} {
	c.read.Store(true)
	return c.Context.Done()
}

func (c readContext) Err() error {
	c.read.Store(true)
	return c.Context.Err()
}

func TestSlackLoginExpiredClaimDoesNotRetryDuringAStoreOutage(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	a, b := f.minter, f.replica()
	aSeal := &slackTestSealer{AEAD: f.sealer.AEAD, wantAAD: f.sealer.wantAAD}
	aSeal.failSeal.Store(-1)
	a.Sealer = aSeal
	got, err := a.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintUpstream)
	defer aSeal.failSeal.Store(0)
	f.setMarker(true)
	got, err = b.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintRefused)
	aSeal.failSeal.Store(0)
	waitSlack(t, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(a.storing) == 0
	})
	if row := f.row(); row.digest != fixtureSlackDigest(slackRefresh1) || row.count != 1 || row.refused != "claim_expired" {
		t.Fatal("late store changed the stopped chain")
	}
	lines := f.logs.lines(SlackLoginUnsavedMessage)
	if len(lines) != 2 || lines[1]["reason"] != "superseded" {
		t.Fatal("late store did not report that the pair was superseded")
	}
	f.expectForms("xoxe-1-test", slackRefresh1)
}

func TestSlackLoginCallerCancelDoesNotAbortARefresh(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	arrived, answer := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(answer) })
	defer release()
	f.serveRefresh = func(_ int, w http.ResponseWriter) { close(arrived); <-answer; writeSlackPair(w, 1) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _, _ = f.minter.Mint(ctx, f.req) }()
	testwait.Receive(t, "the refresh to reach Slack", arrived)
	cancel()
	release()
	testwait.Receive(t, "the mint to finish after Slack answered", done)
	if f.row().digest != fixtureSlackDigest(slackRefresh1) {
		t.Fatal("caller cancellation lost the pair")
	}
}

func TestSlackLoginRevokedCachedTokenRefreshesNow(t *testing.T) {
	t.Parallel()
	for _, code := range []int32{1, 500} {
		t.Run(map[int32]string{1: "revoked", 500: "upstream unavailable"}[code], func(t *testing.T) {
			t.Parallel()
			f := newSlackFixture(t)
			f.expectMint(slackAccess1)
			f.now = f.now.Add(5 * time.Hour)
			f.authCode.Store(code)
			f.expectMint(map[int32]string{1: slackAccess2, 500: slackAccess1}[code])
			lines := f.logs.lines(SlackLoginRevokedMessage)
			if code == 1 {
				f.expectForms("xoxe-1-test", slackRefresh1)
				if len(lines) != 1 || lines[0]["code"] != "token_revoked" {
					t.Fatal("revocation warning missing")
				}
			} else {
				f.expectForms("xoxe-1-test")
				if len(lines) != 0 {
					t.Fatal("unavailable endpoint was treated as revocation")
				}
			}
		})
	}
}

func TestSlackLoginSameSeedKeepsTheChainNewSeedStartsOne(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(time.Hour)
	f.expectMint(slackAccess1)
	f.req.Value = strings.ReplaceAll(f.req.Value, "xoxe-1-test", "xoxe-1-other")
	f.sealer.wantAAD = "slack-login-chain\x00fixture/slack\x00" + fixtureSlackDigest("xoxe-1-other")
	f.expectMint(slackAccess2)
	f.expectForms("xoxe-1-test", "xoxe-1-other")
	var count int
	if err := f.db.InTx(t.Context(), func(tx secretstore.Tx) error {
		return tx.QueryRow(t.Context(), `select count(*) from slack_login_chains where source=$1`, f.req.Source).Scan(&count)
	}); err != nil || count != 1 || f.row().digest != fixtureSlackDigest(slackRefresh2) || f.row().count != 1 {
		t.Fatal("new seed did not replace the prior chain")
	}
}

type slackUnreadable struct{ secretstore.Database }

func (slackUnreadable) InTx(context.Context, func(secretstore.Tx) error) error {
	return errors.New("fixture store down")
}

func (f *slackFixture) slackChainState() string {
	f.t.Helper()
	var state string
	ctx := f.t.Context()
	if err := f.db.InTx(ctx, func(tx secretstore.Tx) error {
		return tx.QueryRow(ctx, `select coalesce((select json_agg(c order by c.created_at)::text from slack_login_chains c where c.source=$1), '')
			|| coalesce((select json_agg(r order by r.seed_digest)::text from slack_login_retired_seeds r where r.source=$1), '')`,
			f.req.Source).Scan(&state)
	}); err != nil {
		f.t.Fatal(err)
	}
	return state
}

func (f *slackFixture) retireSeed() {
	f.t.Helper()
	ctx := f.t.Context()
	if err := f.db.InTx(ctx, func(tx secretstore.Tx) error {
		return tx.Exec(ctx, `insert into slack_login_retired_seeds (source, seed_digest) values ($1, $2)`,
			f.req.Source, fixtureSlackDigest("xoxe-1-test"))
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *slackFixture) slackCalls() int {
	f.formsMu.Lock()
	defer f.formsMu.Unlock()
	return len(f.forms) + int(f.authCalls.Load())
}

func TestSlackLoginMetadataRefusesAsMintDoesAndAsksSlackNothing(t *testing.T) {
	refused := newSlackFixture(t)
	refused.serveRefresh = func(_ int, w http.ResponseWriter) {
		_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_refresh_token"}`)
	}
	if _, err := refused.minter.Mint(t.Context(), refused.req); !errors.Is(err, ErrMintRefused) {
		t.Fatalf("the mint that settles the refused chain = %v, want ErrMintRefused", err)
	}
	expired := newSlackFixture(t)
	expired.expectMint(slackAccess1)
	expired.setMarker(true)
	retired := newSlackFixture(t)
	retired.retireSeed()
	sealed := newSlackFixture(t)
	sealed.expectMint(slackAccess1)
	unopened := newSlackFixture(t)
	unopened.expectMint(slackAccess1)
	unopened.sealer.failOpen.Store(true)
	staleUnopened := newSlackFixture(t)
	staleUnopened.expectMint(slackAccess1)
	staleUnopened.now = staleUnopened.now.Add(11*time.Hour + time.Minute)
	staleUnopened.sealer.failOpen.Store(true)
	refreshing := newSlackFixture(t)
	refreshing.expectMint(slackAccess1)
	refreshing.now = refreshing.now.Add(11*time.Hour + time.Minute)
	refreshing.setMarker(false)
	refreshing.sealer.failOpen.Store(true)
	f := newSlackFixture(t)
	malformed := f.req
	malformed.Value = strings.ReplaceAll(slackSeedFixture, "xoxe-1-test", "abc")
	unbound := f.replica()
	unbound.Sealer = nil
	storeless := f.replica()
	storeless.Chains = nil
	unreadable := f.replica()
	unreadable.Chains = slackUnreadable{f.db}
	fixtures := []*slackFixture{refused, expired, retired, sealed, unopened, staleUnopened, refreshing, f}
	calls := make([]int, len(fixtures))
	for i, fixture := range fixtures {
		calls[i] = fixture.slackCalls()
	}
	for _, tc := range []struct {
		name    string
		fixture *slackFixture
		minter  *SlackLogin
		request MintRequest
		want    error
	}{
		{"a stored value it cannot read", f, f.minter, malformed, ErrMintStoredValue},
		{"no key bound to Slack login chains", f, unbound, f.req, ErrMintNotBound},
		{"no store of Slack login chains", f, storeless, f.req, ErrMintNotBound},
		{"a chain it cannot read", f, unreadable, f.req, ErrMintUpstream},
		{"a seed a newer seed's chain retired", retired, retired.minter, retired.req, ErrMintUpstream},
		{"a chain whose sign-in Slack refused", refused, refused.minter, refused.req, ErrMintRefused},
		{"a chain whose refresh a broker claimed and never finished", expired, expired.minter, expired.req, ErrMintRefused},
		{"a fresh stored pair that does not open", unopened, unopened.minter, unopened.req, ErrMintUpstream},
		{"a stale stored pair that does not open", staleUnopened, staleUnopened.minter, staleUnopened.req, ErrMintUpstream},
	} {
		state := tc.fixture.slackChainState()
		got, err := tc.minter.Metadata(t.Context(), tc.request)
		if !errors.Is(err, tc.want) || !reflect.DeepEqual(got, Metadata{}) {
			t.Fatalf("Metadata of %s = %+v, %v; want nothing and %v", tc.name, got, err, tc.want)
		}
		if tc.fixture.slackChainState() != state {
			t.Fatalf("Metadata of %s changed what the store holds of the chain; want nothing written", tc.name)
		}
		if _, mintErr := tc.minter.Mint(t.Context(), tc.request); mintErr == nil || mintErr.Error() != err.Error() {
			t.Fatalf("Metadata of %s refused with %v, but Mint with %v; want the one refusal", tc.name, err, mintErr)
		}
	}
	for _, tc := range []struct {
		name    string
		fixture *slackFixture
	}{
		{"a request Mint mints from its seed", f},
		{"a request Mint serves from its stored pair", sealed},
		{"a request whose stale pair another broker is refreshing, which Mint waits for and opens no pair of", refreshing},
	} {
		got, err := tc.fixture.minter.Metadata(t.Context(), tc.fixture.req)
		if err != nil || !reflect.DeepEqual(got, Metadata{}) {
			t.Fatalf("Metadata of %s = %+v, %v; want metadata that names nothing", tc.name, got, err)
		}
	}
	for i, fixture := range fixtures {
		if got := fixture.slackCalls(); got != calls[i] {
			t.Fatalf("Metadata and the refused mints made %d calls to Slack; want none", got-calls[i])
		}
	}
}

func TestSlackLoginRefusesWithoutAKey(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.minter.Sealer = nil
	got, err := f.minter.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintNotBound)
	f.expectForms()
}

func TestSlackLoginOpenFailureDoesNotClaimTheRefresh(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	f.sealer.failOpen.Store(true)
	got, err := f.minter.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintUpstream)
	if f.row().marker {
		t.Fatal("failed Open left a live marker")
	}
	f.expectForms("xoxe-1-test")
	f.sealer.failOpen.Store(false)
	f.expectMint(slackAccess2)
}

type slackLostCommit struct {
	secretstore.Database
	lost atomic.Bool
}

func (d *slackLostCommit) InTx(ctx context.Context, fn func(secretstore.Tx) error) error {
	wrapped := &slackCommitTx{}
	err := d.Database.InTx(ctx, func(tx secretstore.Tx) error { wrapped.Tx = tx; return fn(wrapped) })
	if err == nil && wrapped.stored && d.lost.CompareAndSwap(false, true) {
		return errors.New("fixture lost the commit reply")
	}
	return err
}

type slackCommitTx struct {
	secretstore.Tx
	stored bool
}

func (s *slackCommitTx) Exec(ctx context.Context, q string, args ...any) error {
	err := s.Tx.Exec(ctx, q, args...)
	if err == nil && strings.Contains(q, "refresh_count=refresh_count+1") {
		s.stored = true
	}
	return err
}

func TestSlackLoginLostCommitReplyStillLogsRefreshed(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.minter.Chains = &slackLostCommit{Database: f.db}
	got, err := f.minter.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintUpstream)
	if row := f.row(); row.count != 1 || row.digest != fixtureSlackDigest(slackRefresh1) {
		t.Fatal("fault did not lose the reply to a committed pair")
	}
	waitSlack(t, func() bool {
		f.minter.mu.Lock()
		defer f.minter.mu.Unlock()
		return len(f.minter.storing) == 0
	})
	lines := f.logs.lines(SlackLoginRefreshedMessage)
	if len(lines) != 1 || lines[0]["late"] != true {
		t.Fatal("landed pair was not logged as refreshed by the retry")
	}
	if lines := f.logs.lines(SlackLoginUnsavedMessage); len(lines) != 1 || lines[0]["reason"] != "store_failed" {
		t.Fatal("landed pair was reported as superseded")
	}
	if f.row().count != 1 {
		t.Fatal("retry counted the refresh twice")
	}
}

func TestSlackLoginDoesNotForwardTheRefreshTokenOnRedirect(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	var reached atomic.Bool
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		writeSlackPair(w, 1)
	}))
	defer foreign.Close()
	f.serveRefresh = func(_ int, w http.ResponseWriter) {
		w.Header().Set("Location", foreign.URL)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}
	original := f.minter.HTTP.Transport
	f.minter.HTTP.Transport = slackTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "slack.com" {
			return original.RoundTrip(r)
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	got, err := f.minter.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintRefused)
	if reached.Load() {
		t.Fatal("Slack refresh followed a redirect to a foreign origin")
	}
	f.expectForms("xoxe-1-test")
}

type slackMintResult struct {
	value Minted
	err   error
}

func startSlackMint(t *testing.T, minter *SlackLogin, req MintRequest) <-chan slackMintResult {
	t.Helper()
	result := make(chan slackMintResult, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		value, err := minter.Mint(t.Context(), req)
		result <- slackMintResult{value, err}
	}()
	t.Cleanup(func() { testwait.ReceiveInCleanup(t, "the fixture mint to stop", done) })
	return result
}

func TestSlackLoginSupersededClaimCannotSettleOrStoreOverItsSuccessor(t *testing.T) {
	t.Parallel()
	for _, refuses := range []bool{false, true} {
		t.Run(map[bool]string{false: "store", true: "settle"}[refuses], func(t *testing.T) {
			f := newSlackFixture(t)
			arrived, oldReply := make(chan struct{}), make(chan struct{})
			releaseOld := sync.OnceFunc(func() { close(oldReply) })
			defer releaseOld()
			f.serveRefresh = func(n int, w http.ResponseWriter) {
				if n == 2 {
					close(arrived)
					<-oldReply
					if refuses {
						_, _ = io.WriteString(w, `{"ok":false,"error":"invalid_refresh_token"}`)
						return
					}
				}
				writeSlackPair(w, n)
			}
			f.expectMint(slackAccess1)
			f.now = f.now.Add(11*time.Hour + time.Minute)
			old := startSlackMint(t, f.minter, f.req)
			testwait.Receive(t, "Slack to receive the old claim's refresh", arrived)
			key, claimID := f.replaceClaim()
			releaseOld()
			result := testwait.Receive(t, "the old claim's mint to answer once its successor holds the claim", old)
			expectSlackError(t, result.value, result.err, ErrMintUpstream)
			if row := f.row(); !row.marker || row.refused != "" || row.digest != fixtureSlackDigest(slackRefresh1) {
				t.Fatal("expired claim changed the live successor's state")
			}
			f.commitReplacement(key, claimID, slackRefresh3)
			f.expectMint(slackAccess3)
			f.expectForms("xoxe-1-test", slackRefresh1)
		})
	}
}

func TestSlackLoginSupersededBackgroundStoreCannotOverwriteAnUnchangedDigest(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	old, current := f.minter, f.replica()
	oldSealer := &slackTestSealer{AEAD: f.sealer.AEAD, wantAAD: f.sealer.wantAAD}
	oldSealer.failSeal.Store(-1)
	defer oldSealer.failSeal.Store(0)
	old.Sealer = oldSealer
	got, err := old.Mint(t.Context(), f.req)
	expectSlackError(t, got, err, ErrMintUpstream)
	old.mu.Lock()
	pending := len(old.storing)
	old.mu.Unlock()
	if pending != 1 {
		t.Fatal("the older pair was not queued for background storage")
	}
	key, claimID := f.replaceClaim()
	f.commitReplacement(key, claimID, slackRefresh1)
	f.minter = current
	oldSealer.failSeal.Store(0)
	waitSlack(t, func() bool {
		old.mu.Lock()
		defer old.mu.Unlock()
		return len(old.storing) == 0
	})
	f.expectMint(slackAccess3)
	if row := f.row(); row.count != 2 || row.digest != fixtureSlackDigest(slackRefresh1) {
		t.Fatal("expired background store changed the committed pair")
	}
	f.expectForms("xoxe-1-test", slackRefresh1)
}

func TestSlackLoginOverlappingSeedsKeepTheNewerChain(t *testing.T) {
	t.Parallel()
	for _, oldFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "old answer first", false: "old answer last"}[oldFirst], func(t *testing.T) {
			f := newSlackFixture(t)
			arrived := make(chan int, 2)
			oldReply, newReply := make(chan struct{}), make(chan struct{})
			releaseOld := sync.OnceFunc(func() { close(oldReply) })
			releaseNew := sync.OnceFunc(func() { close(newReply) })
			defer releaseOld()
			defer releaseNew()
			f.serveRefresh = func(n int, w http.ResponseWriter) {
				arrived <- n
				switch n {
				case 1:
					<-oldReply
				case 2:
					<-newReply
				}
				writeSlackPair(w, n)
			}
			old := startSlackMint(t, f.minter, f.req)
			if testwait.Receive(t, "Slack to receive the old seed's refresh", arrived) != 1 {
				t.Fatal("old seed did not refresh")
			}
			current := f.replica()
			current.Sealer = &slackTestSealer{AEAD: f.sealer.AEAD, wantAAD: "slack-login-chain\x00fixture/slack\x00" + fixtureSlackDigest("xoxe-1-other")}
			newReq := f.req
			newReq.Value = strings.ReplaceAll(newReq.Value, "xoxe-1-test", "xoxe-1-other")
			newer := startSlackMint(t, current, newReq)
			if testwait.Receive(t, "Slack to receive the new seed's refresh", arrived) != 2 {
				t.Fatal("new seed did not refresh")
			}
			if oldFirst {
				releaseOld()
				_ = testwait.Receive(t, "the old seed's mint to answer before the new seed's", old)
			}
			releaseNew()
			result := testwait.Receive(t, "the new seed's mint to answer", newer)
			if result.err != nil || result.value.Value != slackAccess2 {
				t.Fatalf("new seed could not save its first pair: %v", result.err)
			}
			if !oldFirst {
				releaseOld()
				result := testwait.Receive(t, "the old seed's mint to answer after the new seed's", old)
				expectSlackError(t, result.value, result.err, ErrMintUpstream)
			}
			if row := f.row(); row.count != 1 || row.digest != fixtureSlackDigest(slackRefresh2) {
				t.Fatal("new seed did not keep the committed chain")
			}
			f.expectForms("xoxe-1-test", "xoxe-1-other")
		})
	}
}

func TestSlackLoginWaiterChecksTheTokenStoredByAnotherReplica(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	arrived, waiting, reply := make(chan struct{}), make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(reply) })
	defer release()
	f.serveRefresh = func(n int, w http.ResponseWriter) {
		if n == 2 {
			close(arrived)
			<-reply
		}
		writeSlackPair(w, n)
	}
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	b := f.replica()
	b.onWait = sync.OnceFunc(func() { close(waiting) })
	original := b.HTTP.Transport
	b.HTTP = &http.Client{Transport: slackTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/api/auth.test" && r.Header.Get("Authorization") == "Bearer "+slackAccess2 {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"ok":false,"error":"token_revoked"}`))}, nil
		}
		return original.RoundTrip(r)
	})}
	aResult := startSlackMint(t, f.minter, f.req)
	testwait.Receive(t, "Slack to receive the first replica's refresh", arrived)
	bResult := startSlackMint(t, b, f.req)
	testwait.Receive(t, "the second replica's mint to wait for the first replica's refresh", waiting)
	release()
	if got := testwait.Receive(t, "the first replica's mint to answer", aResult); got.err != nil || got.value.Value != slackAccess2 {
		t.Fatalf("first replica failed to store its pair: %v", got.err)
	}
	if got := testwait.Receive(t, "the second replica's mint to answer after its wait", bResult); got.err != nil || got.value.Value != slackAccess3 {
		t.Fatalf("waiter did not replace the revoked token: %v", got.err)
	}
	f.expectForms("xoxe-1-test", slackRefresh1, slackRefresh2)
}

func TestSlackLoginWaiterDoesNotRecreateADeletedSeed(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	f.setMarker(false)
	waiting, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	f.minter.onWait = func() { close(waiting); <-resume }
	old := startSlackMint(t, f.minter, f.req)
	testwait.Receive(t, "the old seed's mint to wait for the live marker", waiting)
	current := f.replica()
	current.Sealer = &slackTestSealer{AEAD: f.sealer.AEAD, wantAAD: "slack-login-chain\x00fixture/slack\x00" + fixtureSlackDigest("xoxe-1-other")}
	newReq := f.req
	newReq.Value = strings.ReplaceAll(newReq.Value, "xoxe-1-test", "xoxe-1-other")
	if got, err := current.Mint(t.Context(), newReq); err != nil || got.Value != slackAccess2 {
		t.Fatalf("replacement did not commit: %v", err)
	}
	release()
	result := testwait.Receive(t, "the waiting mint to answer once the new seed replaced its chain", old)
	expectSlackError(t, result.value, result.err, ErrMintUpstream)
	f.expectForms("xoxe-1-test", "xoxe-1-other")
	if row := f.row(); row.digest != fixtureSlackDigest(slackRefresh2) {
		t.Fatal("the waiter replaced the new seed's chain")
	}
}

type slackBeforeFirstTx struct {
	secretstore.Database
	before sync.Once
	wait   func()
}

func (d *slackBeforeFirstTx) InTx(ctx context.Context, fn func(secretstore.Tx) error) error {
	d.before.Do(d.wait)
	return d.Database.InTx(ctx, fn)
}

func TestSlackLoginFirstReadDoesNotRecreateARetiredSeed(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	waiting, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	stale := f.replica()
	stale.Chains = &slackBeforeFirstTx{Database: f.db, wait: func() { close(waiting); <-resume }}
	old := startSlackMint(t, stale, f.req)
	testwait.Receive(t, "the stale mint to reach its first transaction", waiting)

	current := f.replica()
	current.Sealer = &slackTestSealer{AEAD: f.sealer.AEAD, wantAAD: "slack-login-chain\x00fixture/slack\x00" + fixtureSlackDigest("xoxe-1-other")}
	newReq := f.req
	newReq.Value = strings.ReplaceAll(newReq.Value, "xoxe-1-test", "xoxe-1-other")
	if got, err := current.Mint(t.Context(), newReq); err != nil || got.Value != slackAccess2 {
		t.Fatalf("replacement did not commit: %v", err)
	}
	if row := f.row(); row.digest != fixtureSlackDigest(slackRefresh2) {
		t.Fatal("replacement chain was not stored")
	}

	release()
	result := testwait.Receive(t, "the stale mint to answer once the new seed replaced its chain", old)
	expectSlackError(t, result.value, result.err, ErrMintUpstream)
	f.expectForms("xoxe-1-test", "xoxe-1-other")
	if row := f.row(); row.digest != fixtureSlackDigest(slackRefresh2) {
		t.Fatal("the stale request replaced the new seed's chain")
	}
}

func TestSlackLoginSupersededWriterDoesNotReleaseARevokedToken(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	arrived, reply := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(reply) })
	defer release()
	f.serveRefresh = func(n int, w http.ResponseWriter) {
		if n == 2 {
			close(arrived)
			<-reply
		}
		writeSlackPair(w, n)
	}
	old := startSlackMint(t, f.minter, f.req)
	testwait.Receive(t, "Slack to receive the old claim's refresh", arrived)
	key, claimID := f.replaceClaim()
	f.commitReplacement(key, claimID, slackRefresh3)
	f.authCode.Store(1)
	release()
	result := testwait.Receive(t, "the old claim's mint to answer once its successor's pair is committed", old)
	expectSlackError(t, result.value, result.err, ErrMintUpstream)
	f.expectForms("xoxe-1-test", slackRefresh1)
}

func TestSlackLoginUncertainExchangeRequiresNewSignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		reply func(http.ResponseWriter)
	}{
		{"lost reply", func(w http.ResponseWriter) {
			h := w.(http.Hijacker)
			conn, _, err := h.Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}},
		{"HTTP error", func(w http.ResponseWriter) { w.WriteHeader(http.StatusServiceUnavailable) }},
		{"HTTP error with rate-limit body", func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"ok":false,"error":"ratelimited"}`)
		}},
		{"unreadable reply", func(w http.ResponseWriter) { _, _ = io.WriteString(w, "{") }},
		{"internal error", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, `{"ok":false,"error":"internal_error"}`)
		}},
		{"malformed success fields", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, `{"ok":true,"error":"ratelimited","access_token":"xoxe.xoxp-A1","refresh_token":"xoxe-1-R1","expires_in":"43200"}`)
		}},
		{"omitted successor", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"xoxe.xoxp-A1","expires_in":43200}`)
		}},
		{"null successor", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"xoxe.xoxp-A1","refresh_token":null,"expires_in":43200}`)
		}},
		{"unchanged successor", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, `{"ok":true,"access_token":"xoxe.xoxp-A1","refresh_token":"xoxe-1-test","expires_in":43200}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newSlackFixture(t)
			f.serveRefresh = func(n int, w http.ResponseWriter) {
				if n == 1 {
					tc.reply(w)
					return
				}
				writeSlackPair(w, n)
			}
			for _, replica := range []*SlackLogin{f.minter, f.replica()} {
				got, err := replica.Mint(t.Context(), f.req)
				expectSlackError(t, got, err, ErrMintRefused)
			}
			f.expectForms("xoxe-1-test")
			if row := f.row(); row.marker || row.refused == "" || row.count != 0 {
				t.Fatal("the uncertain exchange did not stop the chain")
			}
			if lines := f.logs.lines(SlackLoginSignInMessage); len(lines) != 1 || lines[0]["name"] != f.req.Name || lines[0]["code"] != "exchange_uncertain" {
				t.Fatal("the refusal did not log the secret name and reason")
			}
			f.req.Value = strings.ReplaceAll(f.req.Value, "xoxe-1-test", "xoxe-1-other")
			f.sealer.wantAAD = "slack-login-chain\x00fixture/slack\x00" + fixtureSlackDigest("xoxe-1-other")
			f.expectMint(slackAccess2)
			f.expectForms("xoxe-1-test", "xoxe-1-other")
		})
	}
}

func TestSlackLoginExpiredMarkerRequiresNewSignIn(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(11*time.Hour + time.Minute)
	f.setMarker(true)
	for _, replica := range []*SlackLogin{f.replica(), f.minter} {
		got, err := replica.Mint(t.Context(), f.req)
		expectSlackError(t, got, err, ErrMintRefused)
	}
	f.expectForms("xoxe-1-test")
	if row := f.row(); row.marker || row.refused == "" || row.count != 1 {
		t.Fatal("the expired marker did not stop the chain")
	}
	if lines := f.logs.lines(SlackLoginSignInMessage); len(lines) != 1 || lines[0]["name"] != f.req.Name || lines[0]["code"] != "claim_expired" {
		t.Fatal("the refusal did not log the secret name and reason")
	}
}

func TestSlackLoginRetriesOnlyExplicitRateLimitAfterNamedWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		statusCode int
		body       string
	}{
		{"JSON refusal", http.StatusOK, `{"ok":false,"error":"ratelimited"}`},
		{"HTTP 429 without body", http.StatusTooManyRequests, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSlackFixture(t)
			f.serveRefresh = func(n int, w http.ResponseWriter) {
				if n == 1 {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(tc.statusCode)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				writeSlackPair(w, n)
			}
			var waits []time.Duration
			f.minter.Retry.Sleep = func(_ context.Context, d time.Duration) error {
				waits = append(waits, d)
				return nil
			}
			f.expectMint(slackAccess2)
			f.expectForms("xoxe-1-test", "xoxe-1-test")
			if !reflect.DeepEqual(waits, []time.Duration{2 * time.Second}) {
				t.Fatalf("retry waits = %v, want [2s]", waits)
			}
		})
	}
}

type fakeDeadline struct {
	context.Context
	deadline time.Time
}

func (c fakeDeadline) Deadline() (time.Time, bool) { return c.deadline, true }

func TestSlackLoginDoesNotRetryHTTP429WhenSourceLockUsesAttemptBudget(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	fake := clocktest.New(time.Now().Add(24 * time.Hour))
	start := fake.Now()
	fixtureArm := f.minter.WaitArm
	f.minter.WaitArm = func(ctx context.Context, span time.Duration) (context.Context, context.CancelFunc) {
		if span != 25*time.Second {
			return fixtureArm(ctx, span)
		}
		armed, cancel := fake.WithTimeout(ctx, span)
		return fakeDeadline{armed, fake.Now().Add(span)}, cancel
	}
	var budgetSpent, weighed atomic.Bool
	f.minter.Retry.Now = func() time.Time {
		if budgetSpent.Load() {
			weighed.Store(true)
		}
		return fake.Now()
	}
	f.serveRefresh = func(n int, w http.ResponseWriter) {
		if n == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if budgetSpent.Load() {
			panic(http.ErrAbortHandler)
		}
		writeSlackPair(w, n)
	}
	waiting, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	f.minter.Retry.Sleep = func(ctx context.Context, _ time.Duration) error {
		close(waiting)
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	mint := startSlackMint(t, f.minter, f.req)
	testwait.Receive(t, "the rate-limited refresh to wait out Slack's Retry-After", waiting)

	ctx := t.Context()
	var armed []time.Time
	if err := f.db.InTx(ctx, func(tx secretstore.Tx) error {
		if err := lockSlackSource(ctx, tx, f.req.Source, nil); err != nil {
			return err
		}
		release()
		waitSlack(t, func() bool {
			var blocked bool
			if err := tx.QueryRow(ctx, `select exists (
				select 1 from pg_locks where locktype='advisory' and not granted
					and pg_backend_pid() = any(pg_blocking_pids(pid))
			)`).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			return blocked
		})
		armed = fake.Armed()
		budgetSpent.Store(true)
		fake.Advance(23 * time.Second)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if want := start.Add(25 * time.Second); len(armed) != 1 || !armed[0].Equal(want) {
		t.Fatalf("the fake held %v while the retry waited for the source lock; want the refresh's bound alone, 25 s after it began, at %v", armed, want)
	}
	result := testwait.Receive(t, "the rate-limited mint to answer", mint)
	if !weighed.Load() {
		t.Fatal("the retry was not weighed against the time its bound left: its wait for the source lock ended before this test's commit, or its claim had lapsed")
	}
	expectSlackError(t, result.value, result.err, ErrMintUpstream)
	f.expectForms("xoxe-1-test")
	if row := f.row(); row.marker || row.refused != "" || row.count != 0 {
		t.Fatal("a retry skipped for lack of time did not leave an unclaimed chain")
	}
	budgetSpent.Store(false)
	f.minter = f.replica()
	f.expectMint(slackAccess2)
	f.expectForms("xoxe-1-test", "xoxe-1-test")
}

func TestSlackLoginRetiredSeedDoesNotRetryHTTP429(t *testing.T) {
	t.Parallel()
	f := newSlackFixture(t)
	f.expectMint(slackAccess1)
	f.now = f.now.Add(12 * time.Hour)
	waiting, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	f.minter.Retry.Sleep = func(ctx context.Context, _ time.Duration) error {
		close(waiting)
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.serveRefresh = func(n int, w http.ResponseWriter) {
		if n == 2 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		writeSlackPair(w, n)
	}
	old := startSlackMint(t, f.minter, f.req)
	testwait.Receive(t, "the old seed's rate-limited refresh to wait out Slack's Retry-After", waiting)

	current := f.replica()
	current.Sealer = &slackTestSealer{AEAD: f.sealer.AEAD, wantAAD: "slack-login-chain\x00fixture/slack\x00" + fixtureSlackDigest("xoxe-1-other")}
	newReq := f.req
	newReq.Value = strings.ReplaceAll(newReq.Value, "xoxe-1-test", "xoxe-1-other")
	if got, err := current.Mint(t.Context(), newReq); err != nil || got.Value != slackAccess3 {
		t.Fatalf("replacement did not commit: %v", err)
	}
	if row := f.row(); row.digest != fixtureSlackDigest(slackRefresh3) {
		t.Fatal("replacement chain was not stored")
	}

	release()
	result := testwait.Receive(t, "the old seed's mint to answer once the new seed replaced its chain", old)
	expectSlackError(t, result.value, result.err, ErrMintUpstream)
	f.expectForms("xoxe-1-test", slackRefresh1, "xoxe-1-other")
}

func TestSlackLoginUnspentRateLimitedTokenCanBeUsedByALaterMint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, retryAfter string
		body             string
		limited          int
		statusCode       int
	}{
		{"no named wait", "", `{"ok":false,"error":"ratelimited"}`, 1, http.StatusOK},
		{"JSON refusal with malformed success fields", "", `{"ok":false,"error":"ratelimited","expires_in":"not-applicable"}`, 1, http.StatusOK},
		{"wait exceeds budget", "60", `{"ok":false,"error":"ratelimited"}`, 1, http.StatusOK},
		{"second refusal", "1", `{"ok":false,"error":"ratelimited"}`, 2, http.StatusOK},
		{"HTTP 429 with JSON and no named wait", "", `{"ok":false,"error":"ratelimited"}`, 1, http.StatusTooManyRequests},
		{"HTTP 429 without body and wait exceeds budget", "60", "", 1, http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSlackFixture(t)
			f.minter.Retry.Sleep = func(context.Context, time.Duration) error { return nil }
			f.serveRefresh = func(n int, w http.ResponseWriter) {
				if n <= tc.limited {
					w.Header().Set("Retry-After", tc.retryAfter)
					w.WriteHeader(tc.statusCode)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				writeSlackPair(w, n)
			}
			got, err := f.minter.Mint(t.Context(), f.req)
			expectSlackError(t, got, err, ErrMintUpstream)
			if row := f.row(); row.marker || row.refused != "" || row.count != 0 {
				t.Fatal("a definitive rate limit did not leave an unclaimed chain")
			}
			f.minter = f.replica()
			f.expectMint(fmt.Sprintf("xoxe.xoxp-A%d", tc.limited+1))
			want := make([]string, tc.limited+1)
			for i := range want {
				want[i] = "xoxe-1-test"
			}
			f.expectForms(want...)
		})
	}
}
