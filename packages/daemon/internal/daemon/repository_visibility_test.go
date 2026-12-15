package daemon

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets" || r.Header.Get("Authorization") != "Bearer implement-app-token-for-acme" {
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
