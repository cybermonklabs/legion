package oauth_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/idtoken"
)

// boundedTokenEndpoint serves provider's token endpoint as the broker's API port serves POST
// /v1/oauth/token: each request's context ends wire.OAuthDeadline after its handler starts, the
// route's bound (api's server.handle), and the fixture it answers posts to it.
func boundedTokenEndpoint(t *testing.T, provider *oauth.Provider) *fixture {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		bound, cancel := context.WithTimeout(r.Context(), wire.OAuthDeadline)
		defer cancel()
		provider.Token(w, r.WithContext(bound), oauth.TokenHooks{})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &fixture{url: server.URL, provider: provider}
}

// silentDispatch is the broker's Dispatch client and hold gate as cmd/cipherd builds them where
// BROKER_PROJECT_ACCESS_URL is set, over a Dispatch that takes every call and answers none until
// the test ends (projectaccesstest.NewSilent). The client keeps its answers in a broker database of
// its own, which holds person as Dispatch last answered them, a minute ago: a full member, not
// held. It is an outage that hangs, with the person's kept answers younger than
// projectaccess.KeptAnswerTTL.
type silentDispatch struct {
	access *projectaccess.Client
	gate   *hold.Gate
}

func newSilentDispatch(t *testing.T) *silentDispatch {
	t.Helper()
	access := projectaccess.New(projectaccesstest.NewSilent(t), projectaccesstest.StaticAccount("token"), nil)
	st, err := store.Open(context.Background(), storetest.URL(t))
	if err != nil {
		t.Fatalf("open the kept answers' store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.KeepPersonAnswer(context.Background(), person, projectaccess.MemberFull, new(false), time.Now().Add(-time.Minute), nil); err != nil {
		t.Fatalf("keep %s as a full member who is not held: %v", person, err)
	}
	access.Keep(st, nil, nil)
	return &silentDispatch{access: access, gate: hold.New(hold.Config{Access: access})}
}

// configure gives the exchange the client and the gate.
func (d *silentDispatch) configure(c *oauth.Config) {
	c.Exchange.Projects, c.Exchange.Hold = d.access, d.gate
}

// expectMintedInBound fails t unless the trade what, which took took, was answered 200 with an
// access token within the token route's bound, and wrote no "broker: OAuth request failed" line.
func expectMintedInBound(t *testing.T, what string, status int, body map[string]any, took time.Duration, capture *logtest.Recorder) {
	t.Helper()
	if status != http.StatusOK || body["access_token"] == nil {
		t.Errorf("%s = %d %v %v after %v, want 200 and an access token", what, status, body["error"], body["error_description"], took)
	}
	if took >= wire.OAuthDeadline {
		t.Errorf("%s took %v, want less than the token route's bound, %v", what, took, wire.OAuthDeadline)
	}
	if lines := linesAtError(capture, oauthFailedLine); lines != 0 {
		t.Errorf("%s wrote %d %q lines, want none", what, lines, oauthFailedLine)
	}
}

// TestAMachineTradeMintsFromAKeptAnswerWhileDispatchHangs: a dev box session's trade of its
// machine login's token, on the token route's bound (wire.OAuthDeadline), while Dispatch takes the
// broker's calls and answers none, is answered 200 from the approver's kept full member kind
// within the bound, writing no failure line. The approver's member-kind read ends at its own limit
// (exchangeReadLimit), so the hold check, the holder check and the transaction have their time;
// the hold's ask finds the person's call to Dispatch already running past failureTTL and reads the
// kept row at once. The machine login is made on a broker with no Dispatch, so the trade's read is
// the first of the person, as on a broker that has not asked about them within the hour.
//
// Control: approverKind's read on the request's context, and the trade is 500 server_error.
func TestAMachineTradeMintsFromAKeptAnswerWhileDispatchHangs(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newExchangeFixture(t, func(*oauth.Config) {})
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	d := newSilentDispatch(t)
	silent := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = f.config
		d.configure(c)
	})
	traded := boundedTokenEndpoint(t, silent.provider)
	start := time.Now()
	status, _, body := traded.post(t, "/token", exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	expectMintedInBound(t, "the machine login's trade while Dispatch hangs", status, body, time.Since(start), capture)
}

// TestAnEntryNamingNoProjectMintsFromAKeptAnswerWhileDispatchHangs: a pod whose operator's entry
// names a person and no project (the shared public-session account's) trades, on the token
// route's bound, while Dispatch takes the broker's calls and answers none, and is answered 200 from
// the person's kept full member kind within the bound, writing no failure line. The hold's ask
// takes its own 3 seconds; the empty list's member-kind read (projectaccess.ListAllowed) then ends
// at the route's bound less exchangeReadReserve, so the transaction has its time.
//
// Control: ListAllowed's read on the request's context, and the trade is 500 server_error.
func TestAnEntryNamingNoProjectMintsFromAKeptAnswerWhileDispatchHangs(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	d := newSilentDispatch(t)
	f := newExchangeFixture(t, d.configure, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
	f.registers(t, account, "pod-uid-1", "public-session-1")
	before := f.count(t, "oauth_access_tokens")
	traded := boundedTokenEndpoint(t, f.provider)
	start := time.Now()
	status, _, body := traded.post(t, "/token", exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), newKey(t))
	expectMintedInBound(t, "the no-project entry's trade while Dispatch hangs", status, body, time.Since(start), capture)
	if after := f.count(t, "oauth_access_tokens"); after != before+1 {
		t.Errorf("the trade left %d access tokens, want the %d before it and the one it minted", after, before)
	}
}

// hangingKeySet serves an issuer's key set at a URL of its own until hang is set, and from then on
// takes every read and answers none until the test ends, counting them in hung: an issuer whose
// key endpoint hangs while its discovery document and its tokens are as they were.
type hangingKeySet struct {
	url  string
	hang atomic.Bool
	hung atomic.Int32
}

func newHangingKeySet(t *testing.T, issuer string) *hangingKeySet {
	t.Helper()
	set := &hangingKeySet{}
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if set.hang.Load() {
			set.hung.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		answer, err := http.Get(issuer + "/keys")
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer answer.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.StatusCode)
		_, _ = io.Copy(w, answer.Body)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	set.url = server.URL
	return set
}

// TestAStaleKeySetAnswersAnExchangeWhileItsIssuerHangs: a pod's trade, on the token route's bound,
// whose issuer's key set the broker read last longer ago than its Lifetime and MinRefresh, while the
// issuer's key endpoint takes the read and answers none, is answered 200 within the bound from the
// set the broker cached, writing no failure line: the key lookup runs on the request's context with
// a keys deadline inside the bound (exchangeKeysContext), not on a context of its own that only the
// key source's ten-second FetchTimeout ends.
//
// Control: the key lookup on context.Background(), and the trade waits FetchTimeout, past the bound.
func TestAStaleKeySetAnswersAnExchangeWhileItsIssuerHangs(t *testing.T) {
	// Not parallel: it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	var set *hangingKeySet
	var keys *idtoken.Keys
	f := newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) {
		set = newHangingKeySet(t, id.cluster.URL)
		keys = idtoken.NewKeysAt(set.url)
		keys.Lifetime, keys.MinRefresh = 100*time.Millisecond, 100*time.Millisecond
		id.cluster.Keys = keys
	})
	if _, err := keys.Key(context.Background(), f.clusterKey.KeyID(), "RS256"); err != nil {
		t.Fatalf("read the cluster's key set while it answers: %v", err)
	}
	set.hang.Store(true)
	// Past Lifetime + MinRefresh, the age at which a stale set no longer answers before it is read
	// again (idtoken.Keys.Key).
	time.Sleep(keys.Lifetime + keys.MinRefresh + 100*time.Millisecond)
	f.registers(t, account, "pod-uid-1", "implementer-g1")
	traded := boundedTokenEndpoint(t, f.provider)
	start := time.Now()
	status, _, body := traded.post(t, "/token", exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), newKey(t))
	expectMintedInBound(t, "the pod's trade while its issuer's key endpoint hangs", status, body, time.Since(start), capture)
	if set.hung.Load() == 0 {
		t.Errorf("the trade did not read the key set again, want one read the issuer did not answer: the cached set was not stale")
	}
}
