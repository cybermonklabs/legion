package oauth_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testwait"
)

type wholeBound struct {
	context.Context
	bound time.Duration
}

func (c wholeBound) Deadline() (time.Time, bool) { return time.Now().Add(c.bound), true }

func boundedTokenEndpoint(t *testing.T, provider *oauth.Provider, bound time.Duration) *fixture {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := testwait.BoundArm(t)(r.Context(), bound)
		defer cancel()
		provider.Token(w, r.WithContext(wholeBound{ctx, bound}), oauth.TokenHooks{})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &fixture{url: server.URL, provider: provider}
}

type silentDispatch struct {
	*projectaccess.Client
	gate *hold.Gate

	mu     sync.Mutex
	limits []time.Duration
}

func (d *silentDispatch) MemberKind(ctx context.Context, person string) (string, error) {
	limit := time.Duration(math.MaxInt64)
	if end, ok := ctx.Deadline(); ok {
		limit = time.Until(end)
	}
	d.note(limit)
	return d.Client.MemberKind(ctx, person)
}

func (d *silentDispatch) note(limit time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.limits = append(d.limits, limit)
}

type notingClock struct {
	clock.Clock
	note func(time.Duration)
}

func (c notingClock) WithTimeout(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	c.note(limit)
	return c.Clock.WithTimeout(ctx, limit)
}

func (d *silentDispatch) expectLimits(t *testing.T, most ...time.Duration) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.limits) != len(most) {
		t.Fatalf("the trade asked Dispatch with the limits %v, want %d reads", d.limits, len(most))
	}
	for i, limit := range most {
		if d.limits[i] > limit {
			t.Errorf("read %d of Dispatch was given %v, want at most %v", i+1, d.limits[i], limit)
		}
	}
}

func newSilentDispatch(t *testing.T) *silentDispatch {
	t.Helper()
	d := &silentDispatch{}
	d.Client = projectaccess.New(projectaccesstest.NewSilent(t), projectaccesstest.StaticAccount("token"), nil)
	st, err := store.Open(context.Background(), storetest.URL(t))
	if err != nil {
		t.Fatalf("open the kept answers' store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.KeepPersonAnswer(context.Background(), person, projectaccess.MemberFull, new(false), time.Now().Add(-time.Minute), nil); err != nil {
		t.Fatalf("keep %s as a full member who is not held: %v", person, err)
	}
	d.Keep(st, nil, nil)
	d.gate = hold.New(hold.Config{Access: d.Client, Clock: notingClock{clock.Real(), d.note}})
	return d
}

func (d *silentDispatch) configure(c *oauth.Config) {
	c.Exchange.Projects, c.Exchange.Hold = d, d.gate
}

func expectMinted(t *testing.T, what string, status int, body map[string]any, capture *logtest.Recorder) {
	t.Helper()
	if status != http.StatusOK || body["access_token"] == nil {
		t.Errorf("%s = %d %v %v, want 200 and an access token", what, status, body["error"], body["error_description"])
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
	d.FailureTTL = 100 * time.Millisecond
	silent := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
		c.Exchange = f.config
		c.Exchange.KeysWaitArm = nil
		c.Exchange.DispatchReadLimit = 200 * time.Millisecond
		d.configure(c)
	})
	traded := boundedTokenEndpoint(t, silent.provider, wire.OAuthDeadline)
	status, _, body := traded.post(t, "/token", exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key)
	expectMinted(t, "the machine login's trade while Dispatch hangs", status, body, capture)
	d.expectLimits(t, 200*time.Millisecond, 3*time.Second)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestAnEntryNamingNoProjectMintsFromAKeptAnswerWhileDispatchHangs(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	d := newSilentDispatch(t)
	d.gate = hold.New(hold.Config{Access: d.Client, Clock: notingClock{clock.Real(), d.note}, AskTimeout: 100 * time.Millisecond})
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.Exchange.KeysWaitArm = nil
		d.configure(c)
	}, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil))
	f.registers(t, account, "pod-uid-1", "public-session-1")
	before := f.count(t, "oauth_access_tokens")
	const bound = 2600 * time.Millisecond
	traded := boundedTokenEndpoint(t, f.provider, bound)
	status, _, body := traded.post(t, "/token", exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "public-session-1"), newKey(t))
	expectMinted(t, "the no-project entry's trade while Dispatch hangs", status, body, capture)
	d.expectLimits(t, 100*time.Millisecond, bound-2*time.Second)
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
		keys.Lifetime, keys.MinRefresh, keys.FetchTimeout = 100*time.Millisecond, 100*time.Millisecond, time.Hour
		id.githubIssuer.Keys = keys
	})
	if _, err := keys.Key(context.Background(), f.githubKey.KeyID(), "RS256"); err != nil {
		t.Fatalf("read GitHub's key set while it answers: %v", err)
	}
	set.hang.Store(true)
	cacheClock.Advance(300 * time.Millisecond)
	traded := boundedTokenEndpoint(t, f.provider, wire.OAuthDeadline)
	status, _, body := traded.post(t, "/token", exchangeForm(f.workflowToken(t, "stale-1", nil), oauthwire.SubjectTokenTypeGitHub, "release-run-1"), newKey(t))
	expectMinted(t, "the workflow run's trade while its issuer's key endpoint hangs", status, body, capture)
	testwait.Until(t, "the trade's read of the stale key set to reach the issuer", func() (int32, bool) {
		n := set.hung.Load()
		return n, n != 0
	})
}
