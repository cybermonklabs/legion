package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackgroundWaitJoinsCredentialCheckAfterItsTimeoutAnswer(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		served.socketCheckBound = time.Second
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		answered := served.startBoundedCheck(httptest.NewRequest(http.MethodGet, "/ws/live", nil), func(r *http.Request) error {
			close(started)
			<-release
			return r.Context().Err()
		})
		testwait.Receive(t, "the credential check to start", started)
		if err := testwait.Receive(t, "the credential check's bounded answer", answered); !errors.Is(err, errCheckPastBound) {
			t.Fatalf("startBoundedCheck answered %v, want %v", err, errCheckPastBound)
		}
		waited := make(chan struct{})
		go func() { defer close(waited); served.waitBackground(); served.closeAfterDrain() }()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("the background joins returned while the timed-out credential check still ran")
		default:
		}
		release <- struct{}{}
		select {
		case <-waited:
		case <-time.After(time.Second):
			t.Fatal("the background joins did not return within 1 s after the credential check returned")
		}
	})
}

func TestBackgroundWaitJoinsSnippetFetchAfterItsCallerLeaves(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		served.githubSnippets.init()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, release := make(chan struct{}), make(chan struct{})
		defer close(release)
		answered := make(chan error, 1)
		go func() {
			_, err := served.githubSnippets.shared(ctx, "held", func() (gitHubSnippetFile, bool, error) {
				return gitHubSnippetFile{}, false, nil
			}, func(gitHubSnippetFile, error) {}, func(context.Context) (gitHubSnippetFile, error) {
				close(started)
				<-release
				return gitHubSnippetFile{content: "released"}, nil
			})
			answered <- err
		}()
		testwait.Receive(t, "the shared snippet fetch to start", started)
		cancel()
		if err := testwait.Receive(t, "the cancelled snippet caller to return", answered); !errors.Is(err, context.Canceled) {
			t.Fatalf("shared = %v, want %v", err, context.Canceled)
		}
		waited := make(chan struct{})
		go func() { defer close(waited); served.waitBackground(); served.closeAfterDrain() }()
		synctest.Wait()
		select {
		case <-waited:
			t.Fatal("the background joins returned while the departed caller's shared snippet fetch still ran")
		default:
		}
		release <- struct{}{}
		select {
		case <-waited:
		case <-time.After(time.Second):
			t.Fatal("the background joins did not return within 1 s after the shared snippet fetch returned")
		}
	})
}
