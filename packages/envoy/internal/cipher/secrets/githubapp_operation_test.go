package secrets_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAppOperationsNeverQuoteWhatGitHubEchoes: an upstream that echoes the App's JSON Web Token in
// a status line Go's HTTP client refuses, quoting the field it read, never gets the token into the
// operation's error, which the broker logs; the error still names the request and is
// ErrAppUnanswered. Named revert: wrap the transport error itself, and the token is in the error.
func TestAppOperationsNeverQuoteWhatGitHubEchoes(t *testing.T) {
	t.Parallel()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	app := secrets.AppSource{Name: "WIDGETS_APP", Type: "github-app", Value: githubAppValue(t, "123456", key), AppID: "123456"}
	sent := make(chan string, 1)
	github := echoStatusLine(t, func(r *http.Request) string {
		select {
		case sent <- appJWT(r):
		default:
		}
		return appJWT(r)
	})
	_, err = (secrets.GitHubApp{Base: github}).AppOperation(context.Background(), app, secrets.AppRequest{Method: http.MethodGet, Path: "/app"})
	jwt := <-sent
	if jwt == "" {
		t.Fatal("the echoing upstream got no App JSON Web Token")
	}
	if err == nil || !errors.Is(err, secrets.ErrAppUnanswered) {
		t.Fatalf("an App operation whose upstream echoed its token in the status line = %v; want ErrAppUnanswered", err)
	}
	if strings.Contains(err.Error(), jwt) {
		// The error is not printed: it holds the token.
		t.Fatal("an App operation's error quotes the App JSON Web Token its upstream echoed")
	}
	if !strings.Contains(err.Error(), "GET /app") {
		t.Fatalf("an App operation's error = %v; want it to name the request", err)
	}
}

// TestAppOperationsGiveUpOnAStalledGitHubAfterOneAttempt: an App operation's attempt runs under
// the per-attempt bound a release's calls run under (MintAttemptTimeoutForTest, 5 s), within a
// caller's context that has no deadline of its own. A GitHub that never begins its answer fails
// the attempt as ErrAppUnanswered, and one that begins it and never ends its body fails the read
// of that body, each after the one request. Named revert: send with the caller's context alone,
// and each row waits on GitHub until the test gives up on it.
// If this test fails because it is brittle, delete it.
func TestAppOperationsGiveUpOnAStalledGitHubAfterOneAttempt(t *testing.T) {
	t.Parallel()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	app := secrets.AppSource{Name: "WIDGETS_APP", Type: "github-app", Value: githubAppValue(t, "123456", key), AppID: "123456"}
	for _, row := range []struct {
		name  string
		serve func(http.ResponseWriter, *http.Request)
	}{
		{"no answer begun", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
		{"a body never ended", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"id":`)
			http.NewResponseController(w).Flush()
			<-r.Context().Done()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requests := make(chan struct{}, 8)
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- struct{}{}
				row.serve(w, r)
			}))
			t.Cleanup(github.Close)

			var failed error
			testwait.Returns(t, "an App operation on a stalled GitHub", func() {
				response, err := (secrets.GitHubApp{Base: github.URL}).AppOperation(context.Background(), app, secrets.AppRequest{Method: http.MethodGet, Path: "/app"})
				if err != nil {
					failed = err
					return
				}
				defer response.Body.Close()
				_, failed = io.ReadAll(response.Body)
			})
			if !errors.Is(failed, context.DeadlineExceeded) {
				t.Fatalf("an App operation on a stalled GitHub failed with %v; want its attempt's deadline", failed)
			}
			if row.name == "no answer begun" && !errors.Is(failed, secrets.ErrAppUnanswered) {
				t.Fatalf("an App operation GitHub never began to answer failed with %v; want ErrAppUnanswered", failed)
			}
			if sent := len(requests); sent != 1 {
				t.Fatalf("an App operation on a stalled GitHub sent %d requests, want one", sent)
			}
		})
	}
}
