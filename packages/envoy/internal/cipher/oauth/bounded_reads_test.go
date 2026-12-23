package oauth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
)

func boundedTokenEndpoint(t *testing.T, provider *oauth.Provider, bound time.Duration) *fixture {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), bound)
		defer cancel()
		provider.Token(w, r.WithContext(ctx), oauth.TokenHooks{})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &fixture{url: server.URL, provider: provider}
}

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

func (d *silentDispatch) configure(c *oauth.Config) {
	c.Exchange.Projects, c.Exchange.Hold = d.access, d.gate
}

func expectMintedInBound(t *testing.T, what string, status int, body map[string]any, took, bound time.Duration, capture *logtest.Recorder) {
	t.Helper()
	if status != http.StatusOK || body["access_token"] == nil {
		t.Errorf("%s = %d %v %v after %v, want 200 and an access token", what, status, body["error"], body["error_description"], took)
	}
	if took >= bound {
		t.Errorf("%s took %v, want less than the token route's bound, %v", what, took, bound)
	}
	if lines := linesAtError(capture, oauthFailedLine); lines != 0 {
		t.Errorf("%s wrote %d %q lines, want none", what, lines, oauthFailedLine)
	}
}

const holdServedOnKeptLine = "broker: Dispatch could not be asked whether a person is held; serving on its last answer"

func endedAtDeadline(capture *logtest.Recorder, message string) bool {
	for _, record := range capture.Records() {
		if record.Message != message {
			continue
		}
		ended := false
		record.Attrs(func(a slog.Attr) bool {
			err, isErr := a.Value.Any().(error)
			ended = a.Key == "error" && isErr && errors.Is(err, context.DeadlineExceeded)
			return !ended
		})
		if ended {
			return true
		}
	}
	return false
}

// TestAMachineTradeMintsFromAKeptAnswerWhileDispatchHangs: a dev box session's trade of its
// machine login's token, on the token route's bound (wire.OAuthDeadline), while Dispatch takes the
// broker's calls and answers none, is answered 200 from the approver's kept full member kind
// within the bound, writing no failure line. The approver's member-kind read ends at its own limit
// (exchangeReadLimit, which the test cuts to 200 ms through DispatchReadLimit), so the hold check,
// the holder check and the transaction have their time; the hold's ask finds the person's call to
// Dispatch already running past the client's FailureTTL, which the test sets below that limit, and
// reads the kept row at once. The machine login is made on a broker with no Dispatch, so the
// trade's read is the first of the person, as on a broker that has not asked about them within the
// hour.
//
// Control: approverKind's read on the request's context, and the trade is 500 server_error.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAMachineTradeMintsFromAKeptAnswerWhileDispatchHangs(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := newExchangeFixture(t, func(c *oauth.Config) { c.Exchange.KeysWaitArm = nil })
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	d := newSilentDispatch(t)
	d.access.FailureTTL = 100 * time.Millisecond
	silent := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = f.config
		c.Exchange.KeysWaitArm = nil
		c.Exchange.DispatchReadLimit = 200 * time.Millisecond
		d.configure(c)
	})
	traded := boundedTokenEndpoint(t, silent.provider, wire.OAuthDeadline)
	start := time.Now()
	status, _, body := traded.post(t, "/token", exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	expectMintedInBound(t, "the machine login's trade while Dispatch hangs", status, body, time.Since(start), wire.OAuthDeadline, capture)
}

// TestAnEntryNamingNoProjectMintsFromAKeptAnswerWhileDispatchHangs: a pod whose operator's entry
// names a person and no project (the shared public-session account's) trades, on the token
// route's bound, while Dispatch takes the broker's calls and answers none, and is answered 200 from
// the person's kept full member kind within the bound, writing no failure line. The hold's ask
// runs out its AskTimeout, which the test cuts to 100 ms; the empty list's member-kind read
// (projectaccess.ListAllowed) then ends at the route's bound less exchangeReadReserve, so the
// transaction has its time. The test's route bound is 2.6 s, so that read ends 600 ms after the
// trade starts.
//
// Control: ListAllowed's read on the request's context, and the trade is 500 server_error.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAnEntryNamingNoProjectMintsFromAKeptAnswerWhileDispatchHangs(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	d := newSilentDispatch(t)
	d.gate = hold.New(hold.Config{Access: d.access, AskTimeout: 100 * time.Millisecond})
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.Exchange.KeysWaitArm = nil
		d.configure(c)
	}, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
	f.registers(t, account, "pod-uid-1", "public-session-1")
	before := f.count(t, "oauth_access_tokens")
	const bound = 2600 * time.Millisecond
	traded := boundedTokenEndpoint(t, f.provider, bound)
	start := time.Now()
	status, _, body := traded.post(t, "/token", exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), newKey(t))
	expectMintedInBound(t, "the no-project entry's trade while Dispatch hangs", status, body, time.Since(start), bound, capture)
	if !endedAtDeadline(capture, holdServedOnKeptLine) {
		t.Errorf("no %q line names a passed deadline, want the hold's ask to run out its AskTimeout", holdServedOnKeptLine)
	}
	if !endedAtDeadline(capture, projectaccess.KeptFullMessage) {
		t.Errorf("no %q line names a passed deadline, want the member-kind read to end at the route's bound less the reserve", projectaccess.KeptFullMessage)
	}
	if after := f.count(t, "oauth_access_tokens"); after != before+1 {
		t.Errorf("the trade left %d access tokens, want the %d before it and the one it minted", after, before)
	}
}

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

// TestAStaleKeySetAnswersAnExchangeWhileItsIssuerHangs: a GitHub workflow run's trade, on the
// token route's bound, whose issuer's key set the broker read last longer ago than its Lifetime and
// MinRefresh, while the issuer's key endpoint takes the read and answers none, is answered 200
// within the bound from the set the broker cached, writing no failure line: the key lookup runs on
// the request's context with a keys deadline inside the bound (exchangeKeysContext, which the test
// cuts to 200 ms through KeysReadLimit), not on a context of its own that only the key source's
// ten-second FetchTimeout ends.
//
// Control: the key lookup on context.Background(), and the trade waits FetchTimeout, past the bound.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAStaleKeySetAnswersAnExchangeWhileItsIssuerHangs(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	var set *hangingKeySet
	var keys *oidc.Keys
	cacheClock := clocktest.New(time.Unix(1, 0))
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.Exchange.KeysWaitArm = nil
		c.Exchange.KeysReadLimit = 200 * time.Millisecond
	}, func(id *identities) {
		set = newHangingKeySet(t, id.githubIssuer.URL)
		keys = oidc.NewKeysAt(set.url)
		keys.Now = cacheClock.Now
		keys.Lifetime, keys.MinRefresh = 100*time.Millisecond, 100*time.Millisecond
		id.githubIssuer.Keys = keys
	})
	if _, err := keys.Key(context.Background(), f.githubKey.KeyID(), "RS256"); err != nil {
		t.Fatalf("read GitHub's key set while it answers: %v", err)
	}
	set.hang.Store(true)
	cacheClock.Advance(300 * time.Millisecond)
	traded := boundedTokenEndpoint(t, f.provider, wire.OAuthDeadline)
	start := time.Now()
	status, _, body := traded.post(t, "/token", exchangeForm(f.workflowToken(t, "stale-1", nil), oauthwire.SubjectTokenTypeGitHub, "release-run-1"), newKey(t))
	expectMintedInBound(t, "the workflow run's trade while its issuer's key endpoint hangs", status, body, time.Since(start), wire.OAuthDeadline, capture)
	if set.hung.Load() == 0 {
		t.Errorf("the trade did not read the key set again, want one read the issuer did not answer: the cached set was not stale")
	}
}
