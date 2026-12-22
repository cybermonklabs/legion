package daemon

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProjectVisibilityExpiresFromTheGitHubRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		visibility string
		ttl        time.Duration
	}{
		{"private", 2 * time.Minute},
		{"internal", 2 * time.Minute},
		{"public", time.Hour},
	} {
		t.Run(tc.visibility, func(t *testing.T) {
			var reads atomic.Int32
			answer := tc.visibility
			url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets" || r.Header.Get("Authorization") != "Bearer implement-app-token-for-acme-read" {
					githubtest.Unexpected(t, w, r)
					return
				}
				reads.Add(1)
				_, _ = fmt.Fprintf(w, `{"visibility":%q}`, answer)
			}})
			now := time.Now()
			cache := newProjectVisibility(roleTokens{}, url, func() time.Time { return now })
			repo := ghrepo.MustParse("acme/widgets")
			for i := range 2 {
				got, _, err := cache.read(context.Background(), repo)
				if err != nil || got != tc.visibility {
					t.Fatalf("read = %q, %v; want %q", got, err, tc.visibility)
				}
				if i == 0 {
					now = now.Add(tc.ttl - time.Nanosecond)
				}
			}
			if got := reads.Load(); got != 1 {
				t.Fatalf("GitHub reads = %d, want 1", got)
			}
			now = now.Add(time.Nanosecond)
			answer = "private"
			got, _, err := cache.read(context.Background(), repo)
			if err != nil || got != "private" || reads.Load() != 2 {
				t.Fatalf("expired read = %q, %v, %d reads; want new private answer", got, err, reads.Load())
			}
		})
	}
}

// The read of a repository's visibility mints its token and reads GitHub on a context tagged
// project_visibility, whoever asked for it (a pod's leak check through the API, or the launch's
// guard), so its calls count under that kind and none under other.
func TestProjectVisibilityCountsUnderItsOwnKind(t *testing.T) {
	// Not parallel: githubrest.SetTransport changes the process's GitHub transport.
	var reads []string
	githubrest.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		reads = append(reads, githubrate.CallerOf(r.Context()))
		return http.DefaultTransport.RoundTrip(r)
	}))
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"visibility":"public"}`)
	}})
	contexts := make(chan context.Context, 1)
	cache := newProjectVisibility(observedVisibilityTokens{contexts: contexts}, url, time.Now)
	if _, _, err := cache.read(context.Background(), ghrepo.MustParse("acme/widgets")); err != nil {
		t.Fatalf("read the visibility: %v", err)
	}
	select {
	case ctx := <-contexts:
		if kind := githubrate.CallerOf(ctx); kind != "project_visibility" {
			t.Fatalf("the visibility mint ran under the caller kind %q, want project_visibility", kind)
		}
	default:
		t.Fatal("the visibility read did not mint a token")
	}
	if len(reads) != 1 || reads[0] != "project_visibility" {
		t.Fatalf("GitHub reads ran under the caller kinds %q, want one under project_visibility", reads)
	}
}

func TestProjectVisibilityRemembersFailuresBriefly(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, `{"visibility":"private"}`)
	}})
	now := time.Now()
	cache := newProjectVisibility(roleTokens{}, url, func() time.Time { return now })
	repo := ghrepo.MustParse("acme/widgets")
	if _, _, err := cache.read(context.Background(), repo); err == nil {
		t.Fatal("failed read was accepted")
	}
	now = now.Add(29 * time.Second)
	if _, _, err := cache.read(context.Background(), repo); err == nil || reads.Load() != 1 {
		t.Fatalf("repeated read: error %v, GitHub reads %d; want cached failure and one read", err, reads.Load())
	}
	now = now.Add(time.Second)
	if got, _, err := cache.read(context.Background(), repo); err != nil || got != "private" || reads.Load() != 2 {
		t.Fatalf("expired failure = %q, %v, %d reads; want private from GitHub", got, err, reads.Load())
	}
}

func TestProjectVisibilityDoesNotAcceptInvalidAnswers(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if reads.Add(1) == 1 {
			_, _ = fmt.Fprint(w, `{"visibility":"unknown"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"visibility":"private"}`)
	}})
	now := time.Now()
	cache := newProjectVisibility(roleTokens{}, url, func() time.Time { return now })
	repo := ghrepo.MustParse("acme/widgets")
	if _, _, err := cache.read(context.Background(), repo); err == nil {
		t.Fatal("invalid answer was accepted")
	}
	now = now.Add(30 * time.Second)
	if got, _, err := cache.read(context.Background(), repo); err != nil || got != "private" || reads.Load() != 2 {
		t.Fatalf("second read = %q, %v, %d reads; want private from GitHub", got, err, reads.Load())
	}
}

func TestProjectVisibilityDoesNotRememberCallerCancellation(t *testing.T) {
	t.Parallel()
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"visibility":"private"}`)
	}})
	cache := newProjectVisibility(roleTokens{}, url, time.Now)
	repo := ghrepo.MustParse("acme/widgets")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := cache.read(ctx, repo); err == nil {
		t.Fatal("canceled read succeeded")
	}
	if got, _, err := cache.read(context.Background(), repo); err != nil || got != "private" {
		t.Fatalf("subsequent read = %q, %v; want private", got, err)
	}
}

type observedVisibilityTokens struct {
	roleTokens
	contexts chan context.Context
}

func (t observedVisibilityTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.contexts <- ctx
	return t.roleTokens.Token(ctx, role, owner)
}

func (t observedVisibilityTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.contexts <- ctx
	return t.roleTokens.ReadToken(ctx, role, owner)
}

func TestProjectVisibilityCompletesAfterCallerCancels(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprintf("github_failure=%t", failed), func(t *testing.T) {
			var reads atomic.Int32
			started := make(chan struct{}, 2)
			release := make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				started <- struct{}{}
				<-release
				if failed {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				_, _ = fmt.Fprint(w, `{"visibility":"private"}`)
			}})
			defer unblock()
			contexts := make(chan context.Context, 2)
			cache := newProjectVisibility(observedVisibilityTokens{contexts: contexts}, url, time.Now)
			repo := ghrepo.MustParse("acme/widgets")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			type result struct {
				visibility string
				err        error
			}
			first := make(chan result, 1)
			go func() {
				visibility, _, err := cache.read(ctx, repo)
				first <- result{visibility, err}
			}()
			upstream := testwait.Receive(t, "the token request", contexts)
			if _, ok := upstream.Deadline(); !ok {
				t.Error("shared fetch has no deadline")
			}
			testwait.Receive(t, "the GitHub request", started)
			cancel()
			if err := upstream.Err(); err != nil {
				t.Errorf("caller cancellation reached the shared fetch: %v", err)
			}
			unblock()
			got := testwait.Receive(t, "the first visibility read", first)
			if failed {
				if got.err == nil {
					t.Error("failed GitHub read succeeded")
				}
			} else if got.err != nil || got.visibility != "private" {
				t.Errorf("first read = %q, %v; want private", got.visibility, got.err)
			}
			visibility, _, err := cache.read(context.Background(), repo)
			if failed {
				if err == nil {
					t.Error("cached GitHub failure was not returned")
				}
			} else if err != nil || visibility != "private" {
				t.Errorf("second read = %q, %v; want private", visibility, err)
			}
			if got := reads.Load(); got != 1 {
				t.Errorf("GitHub reads = %d; want one shared read", got)
			}
		})
	}
}
