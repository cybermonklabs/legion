package secrets_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
		t.Fatal("an App operation's error quotes the App JSON Web Token its upstream echoed")
	}
	if !strings.Contains(err.Error(), "GET /app") {
		t.Fatalf("an App operation's error = %v; want it to name the request", err)
	}
}

// TestAppOperationsGiveUpOnAStalledGitHubAfterOneAttempt: an App operation's attempt runs under
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
// the per-attempt bound a release's calls run under (MintAttemptTimeoutForTest, 5 s), within a
// caller's context that has no deadline of its own. A GitHub that never begins its answer fails
// the attempt as ErrAppUnanswered, and one that begins it and never ends its body fails the read
// of that body, each after the one request. Named revert: send with the caller's context alone,
// and each row waits on GitHub until the test gives up on it.
// If this test fails because it is brittle, delete it.
||||||| 31582146
// the per-attempt bound a release's calls run under (MintAttemptTimeoutForTest, 5 s), within a
// caller's context that has no deadline of its own. A GitHub that never begins its answer fails
// the attempt as ErrAppUnanswered, and one that begins it and never ends its body fails the read
// of that body, each after the one request. Named revert: send with the caller's context alone,
// and each row waits on GitHub until the test gives up on it.
=======
// the per-attempt bound a release's calls run under (MintAttemptTimeoutForTest, 5 s, armed on the
// Retry's Bound), within a caller's context that has no deadline of its own. A GitHub that never
// begins its answer fails the attempt as ErrAppUnanswered once the bound ends, and one that begins
// it and never ends its body fails the read of that body, each after the one request. The test
// ends the bound itself, once GitHub holds the request (and, for the second row, the operation
// holds the answer's head), so the result does not wait on the real 5 s or depend on the machine's
// load. Named revert: send with the caller's context alone, and each row waits on GitHub after
// its bound has ended until the test gives up on it.
>>>>>>> f18118e6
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

			bound := make(chan func(), 1)
			retry := &secrets.Retry{Bound: func(d time.Duration, end func()) func() bool {
				if d != secrets.MintAttemptTimeoutForTest {
					t.Errorf("an App operation's attempt armed a bound of %v, want %v", d, secrets.MintAttemptTimeoutForTest)
				}
				bound <- end
				return func() bool { return true }
			}}
			answered := make(chan struct{}, 1)
			done := make(chan struct{})
			var failed error
			go func() {
				defer close(done)
				response, err := (secrets.GitHubApp{Base: github.URL, Retry: retry}).AppOperation(context.Background(), app, secrets.AppRequest{Method: http.MethodGet, Path: "/app"})
				if err != nil {
					failed = err
					return
				}
				defer response.Body.Close()
				answered <- struct{}{}
				_, failed = io.ReadAll(response.Body)
			}()
			end := testwait.Receive(t, "the attempt's bound to be armed", bound)
			testwait.Receive(t, "GitHub to hold the operation's request", requests)
			if row.name == "a body never ended" {
				testwait.Receive(t, "the operation to hold the answer's head", answered)
			}
			end()
			testwait.Receive(t, "the App operation to give up once its bound ended", done)
			if !errors.Is(failed, context.DeadlineExceeded) {
				t.Fatalf("an App operation on a stalled GitHub failed with %v; want its attempt's deadline", failed)
			}
			if row.name == "no answer begun" && !errors.Is(failed, secrets.ErrAppUnanswered) {
				t.Fatalf("an App operation GitHub never began to answer failed with %v; want ErrAppUnanswered", failed)
			}
			if more := len(requests); more != 0 {
				t.Fatalf("an App operation on a stalled GitHub sent %d more requests after its first, want one in all", more)
			}
		})
	}
}
