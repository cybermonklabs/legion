package secrets_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

// If this test fails because it is brittle, delete it.
func TestAppOperationsGiveUpOnAStalledGitHubAfterOneAttempt(t *testing.T) {
	t.Parallel()
	key, err := testAppKey()
	if err != nil {
		t.Fatal(err)
	}
	app := secrets.AppSource{Name: "WIDGETS_APP", Type: "github-app", Value: githubAppValue(t, "123456", key), AppID: "123456"}
	for _, row := range []struct {
		name   string
		answer roundTripFunc
	}{
		{"no answer begun", func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}},
		{"a body never ended", func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Length": {"100"}},
				ContentLength: 100,
				Body:          io.NopCloser(io.MultiReader(strings.NewReader(`{"id":`), stalledUntil{r.Context()})),
			}, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// The attempt's 5 s bound runs out on the bubble's clock, which moves only once every
			// goroutine of the bubble is durably blocked; one waiting on a socket never is, so
			// GitHub answers in memory.
			testwait.Bubble(t, func(t testing.TB) {
				requests := make(chan struct{}, 8)
				github := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					requests <- struct{}{}
					return row.answer(r)
				})}
				response, failed := (secrets.GitHubApp{HTTP: github}).AppOperation(context.Background(), app, secrets.AppRequest{Method: http.MethodGet, Path: "/app"})
				if failed == nil {
					_, failed = io.ReadAll(response.Body)
					_ = response.Body.Close()
				}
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
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type stalledUntil struct{ ctx context.Context }

func (s stalledUntil) Read([]byte) (int, error) {
	<-s.ctx.Done()
	return 0, s.ctx.Err()
}
