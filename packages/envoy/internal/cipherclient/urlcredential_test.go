package cipherclient

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testport"
)

var credentialMarkers = []string{"demouser7q", "demopass9z-not-a-secret", "demoquery4k", "demofrag8w"}

func credentialed(base string) map[string]string {
	return map[string]string{
		"a user name and password": strings.Replace(base, "://", "://demouser7q:demopass9z-not-a-secret@", 1),
		"a query":                  base + "/?token=demoquery4k",
		"a fragment":               base + "#demofrag8w",
	}
}

func leakedMarker(text string) string {
	for _, marker := range credentialMarkers {
		if strings.Contains(text, marker) {
			return marker
		}
	}
	return ""
}

func tradeOnce(t *testing.T, address string, httpClient *http.Client) (string, error) {
	t.Helper()
	var logged logtest.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, err := New(Config{
		BrokerURL: cipheraddr.New(address), Key: testKey(t), Subject: projectedStub(), HTTP: httpClient,
		Log:   slog.New(slog.NewTextHandler(&logged, nil)),
		After: func(time.Duration) <-chan time.Time { cancel(); return make(chan time.Time) },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, tokenErr := client.Token(ctx)
	if err := client.Run(ctx, func(context.Context, *Token) error { return nil }); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return logged.String(), tokenErr
}

// If this test fails because it is brittle, delete it.
func TestATradePrintsNoPartOfTheBrokerURLCredential(t *testing.T) {
	t.Parallel()
	repeated := strings.Join(credentialMarkers, " ")
	for _, answer := range []struct {
		name   string
		status int
		body   string
		taken  bool
	}{
		{"a trade the broker takes", 200, `{"access_token":"demo-access-not-a-secret","token_type":"DPoP","expires_in":3600}`, true},
		{"a body that is not JSON", 200, `<html>a proxy's page</html>`, false},
		{"an expiry that is not a number and repeats the credential", 200, `{"access_token":"demo-access-not-a-secret","token_type":"DPoP","expires_in":"` + repeated + `"}`, false},
		{"a non-2xx status", 503, `{"error":"temporarily_unavailable"}`, false},
		{"a non-2xx status whose words repeat the credential", 503, `{"error":"` + repeated + `"}`, false},
		{"a non-2xx status with no body", 500, ``, false},
		{"no access token", 200, `{"token_type":"DPoP","expires_in":3600}`, false},
		{"a token type that is not DPoP", 200, `{"access_token":"demo-access-not-a-secret","token_type":"Bearer","expires_in":3600}`, false},
		{"a token type that repeats the credential", 200, `{"access_token":"demo-access-not-a-secret","token_type":"` + repeated + `","expires_in":3600}`, false},
		{"a refresh token", 200, `{"access_token":"demo-access-not-a-secret","token_type":"DPoP","expires_in":3600,"refresh_token":"r"}`, false},
		{"no usable expiry", 200, `{"access_token":"demo-access-not-a-secret","token_type":"DPoP","expires_in":0}`, false},
		{"a credential expiry that is no time", 200, `{"access_token":"demo-access-not-a-secret","token_type":"DPoP","expires_in":3600,"credential_expires_at":"soon"}`, false},
		{"a credential expiry that repeats the credential", 200, `{"access_token":"demo-access-not-a-secret","token_type":"DPoP","expires_in":3600,"credential_expires_at":"` + repeated + `"}`, false},
	} {
		var asked atomic.Int64
		base := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(answer.status)
			_, _ = w.Write([]byte(answer.body))
		})
		for form, address := range credentialed(base) {
			t.Run(answer.name+" beside "+form, func(t *testing.T) {
				before := asked.Load()
				logged, tokenErr := tradeOnce(t, address, ownHTTPClient(t))
				if asked.Load() == before {
					t.Fatalf("the trade never reached the broker (Token: %v)", tokenErr)
				}
				switch {
				case answer.taken && tokenErr != nil:
					t.Fatalf("Token: %v, want the broker's token", tokenErr)
				case !answer.taken && tokenErr == nil:
					t.Fatal("Token took an answer that is not this grant's")
				case tokenErr != nil && leakedMarker(tokenErr.Error()) != "":
					t.Errorf("the trade's error holds %q: %s", leakedMarker(tokenErr.Error()), tokenErr)
				}
				if marker := leakedMarker(logged); marker != "" {
					t.Errorf("the trade's log holds %q:\n%s", marker, logged)
				}
				if !strings.Contains(logged, "broker=") {
					t.Errorf("the log names no broker at all:\n%s", logged)
				}
			})
		}
	}
}

func TestATradeTheBrokerNeverAnswersPrintsNoPartOfTheBrokerURLCredential(t *testing.T) {
	t.Parallel()
	for form, address := range credentialed("http://" + testport.Refused(t)) {
		t.Run(form, func(t *testing.T) {
			logged, tokenErr := tradeOnce(t, address, ownHTTPClient(t))
			if !errors.Is(tokenErr, syscall.ECONNREFUSED) {
				t.Fatalf("Token: %v, want the refused connection", tokenErr)
			}
			if marker := leakedMarker(tokenErr.Error()); marker != "" {
				t.Errorf("the trade's error holds %q: %s", marker, tokenErr)
			}
			if marker := leakedMarker(logged); marker != "" {
				t.Errorf("the trade's log holds %q:\n%s", marker, logged)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestACleanBrokerURLStillPrintsAsWritten(t *testing.T) {
	t.Parallel()
	base := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"temporarily_unavailable"}`))
	})
	logged, tokenErr := tradeOnce(t, base, ownHTTPClient(t))
	if tokenErr == nil || !strings.Contains(tokenErr.Error(), base+TokenPath+" ") || !strings.Contains(tokenErr.Error(), " 503 temporarily_unavailable") {
		t.Errorf("Token: %v, want it to name %s as written, and the status and code", tokenErr, base+TokenPath)
	}
	if !strings.Contains(logged, "broker="+base) {
		t.Errorf("the log does not name the broker as written:\n%s", logged)
	}
}

func TestATradesFailurePrintsNoCodeThatHoldsACredential(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusFound, http.StatusBadRequest, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		for _, c := range []struct{ name, code, rest, printed string }{
			{"a code", "slow_down", "}", "slow_down"},
			{"a URL in its place", "https://demouser7q:demopass9z-not-a-secret@id.example.test", "}", ""},
			{"an answer cut at the read limit", "slow_down", `,"error_description":"DEMO"}` + strings.Repeat(" ", redact.AnswerLimit), ""},
		} {
			t.Run(strconv.Itoa(status)+", "+c.name, func(t *testing.T) {
				base := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"error":"` + c.code + `"` + c.rest))
				})
				client, err := New(Config{BrokerURL: cipheraddr.New(base), Key: testKey(t), Subject: projectedStub(), HTTP: ownHTTPClient(t)})
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				_, failure := client.Token(context.Background())
				if failure == nil {
					t.Fatal("the trade landed")
				}
				var refused *RefusedError
				if status/100 == 4 && (!errors.As(failure, &refused) || refused.Status != status || refused.Code != c.printed) {
					t.Errorf("the trade did not return a refusal with HTTP status %d and the expected redacted code", status)
				}
				_, attrs := retriedTrade(failure)
				for what, text := range map[string]string{
					"the error": failure.Error(), "the retry's fields": fmt.Sprint(attrs...), "the placeholder's error": unquotedAnswer(failure).Error(),
				} {
					if marker := leakedMarker(text); marker != "" || strings.Contains(text, "DEMO") {
						t.Errorf("%s = %q, which holds the answer's words", what, text)
					}
					if !strings.Contains(text, strconv.Itoa(status)) || strings.Contains(text, "slow_down") != (c.printed != "") {
						t.Errorf("%s = %q, want the status %d and the code %q", what, text, status, c.printed)
					}
				}
			})
		}
	}
}

//nolint:paralleltest // its "the default client" rows send on http.DefaultTransport through New's http.DefaultClient, which another test's httptest.Server.Close cuts
func TestATradeFollowsNoRedirect(t *testing.T) {
	for _, status := range []int{
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		for name, httpClient := range map[string]*http.Client{"a supplied client": HTTPClient(), "the default client": nil} {
			t.Run(http.StatusText(status)+" with "+name, func(t *testing.T) {
				var asked, elsewhere atomic.Int64
				target := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
					elsewhere.Add(1)
					w.WriteHeader(http.StatusBadRequest)
				})
				broker := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
					asked.Add(1)
					http.Redirect(w, r, target+TokenPath, status)
				})
				client, err := New(Config{BrokerURL: cipheraddr.New(broker), Key: testKey(t), Subject: projectedStub(), HTTP: httpClient})
				if err != nil {
					t.Fatal(err)
				}
				_, tokenErr := client.Token(context.Background())
				if tokenErr == nil {
					t.Fatal("Token took a redirect as a token")
				}
				if got := elsewhere.Load(); got != 0 {
					t.Errorf("the redirect's target received %d requests, want none (Token: %v)", got, tokenErr)
				}
				if got := asked.Load(); got != 1 {
					t.Errorf("the broker received %d requests, want the trade once (Token: %v)", got, tokenErr)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusedSignInsLogNamesItsCodeOnlyBesideACleanAddress(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	answering := func(code, after string) string {
		return newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"` + code + `","error_description":"this sign-in was revoked"}` + after))
		})
	}
	base := answering(strings.Join(credentialMarkers, " "), "")
	refused := func(t *testing.T, address string) string {
		t.Helper()
		rig := newSignInRig(t, nil)
		rig.signIn(t, "ada@example.com")
		var logged logtest.Buffer
		rig.authority.BrokerURL = cipheraddr.New(address)
		rig.authority.Log = slog.New(slog.NewTextHandler(&logged, nil))
		before := asked.Load()
		if authority, err := rig.authority.Current(context.Background()); authority != nil || err != nil {
			t.Fatalf("a refused sign-in answered %+v, %v; want nil and no error", authority, err)
		}
		if asked.Load() == before {
			t.Fatal("the trade never reached the broker")
		}
		if !strings.Contains(logged.String(), " level=WARN ") || !strings.Contains(logged.String(), " person=ada@example.com ") {
			t.Fatalf("the refusal was not logged:\n%s", logged.String())
		}
		return logged.String()
	}
	for form, address := range credentialed(base) {
		t.Run("beside "+form, func(t *testing.T) {
			logged := refused(t, address)
			if marker := leakedMarker(logged); marker != "" {
				t.Errorf("the sign-in's log holds %q:\n%s", marker, logged)
			}
			if !strings.Contains(logged, cipheraddr.WordsNotPrinted) {
				t.Errorf("the sign-in's log does not say its code was not printed:\n%s", logged)
			}
		})
	}
	t.Run("beside a clean address", func(t *testing.T) {
		if logged := refused(t, base); leakedMarker(logged) != "" || !strings.Contains(logged, `code=""`) {
			t.Errorf("the sign-in's log prints a code that is not of a code's form:\n%s", logged)
		}
		if logged := refused(t, answering("invalid_grant", "")); !strings.Contains(logged, "code=invalid_grant") {
			t.Errorf("the sign-in's log does not name the broker's code:\n%s", logged)
		}
		if logged := refused(t, answering("invalid_grant", strings.Repeat(" ", redact.AnswerLimit))); !strings.Contains(logged, `code=""`) {
			t.Errorf("the sign-in's log prints the code of an answer cut at the read limit:\n%s", logged)
		}
	})
}
