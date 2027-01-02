package ciphertoken_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func newLoginReader(t *testing.T, clock *clocktest.Fake, account ciphertoken.ContextAccount, answer http.HandlerFunc) *ciphertoken.LoginReader {
	t.Helper()
	broker := httptest.NewServer(answer)
	t.Cleanup(broker.Close)
	reader, err := ciphertoken.NewLoginReader(broker.URL, account, nil, clock)
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

func TestTheLoginAsksWithWhatIsLeft(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		left    time.Duration
		account time.Duration
		want    []url.Values
	}{
		{"700 ms", 700 * time.Millisecond, 0, []url.Values{{"token": {"example-token"}, "left_ms": {"600"}}}},
		{"700 ms, of which its account takes 300", 700 * time.Millisecond, 300 * time.Millisecond, []url.Values{{"token": {"example-token"}, "left_ms": {"300"}}}},
		{"700 ms, which its account takes whole", 700 * time.Millisecond, 700 * time.Millisecond, nil},
		{"100 ms", 100 * time.Millisecond, 0, nil},
		{"a minute", time.Minute, 0, []url.Values{{"token": {"example-token"}, "left_ms": {"30000"}}}},
		{"no limit", 0, 0, []url.Values{{"token": {"example-token"}, "left_ms": {"4900"}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			asked := make(chan url.Values, 1)
			clock := clocktest.New(time.Now().Add(time.Hour))
			account := accountRead(func(ctx context.Context) (string, error) {
				if ctx.Done() == nil {
					return "", errors.New("the account is read without the login's context")
				}
				clock.Advance(row.account)
				return accountToken, nil
			})
			reader := newLoginReader(t, clock, account, func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/nats/login/introspect" || r.Header.Get("Authorization") != "Bearer "+accountToken {
					http.Error(w, "another question", http.StatusBadRequest)
					return
				}
				asked <- r.PostForm
				_ = json.NewEncoder(w).Encode(oauthwire.ForLogin(oauthwire.Introspection{}, "example-database"))
			})
			ctx := t.Context()
			if row.left > 0 {
				bounded, cancel := context.WithDeadline(ctx, clock.Now().Add(row.left))
				defer cancel()
				ctx = bounded
			}
			_, database, err := reader.Read(ctx, "example-token")
			if answered := err == nil && database == "example-database"; answered != (row.want != nil) {
				t.Errorf("Read = %q, %v; want an answer: %v", database, err, row.want != nil)
			}
			if err != nil && !errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
				t.Errorf("Read = %v, want %v", err, ciphertoken.ErrBrokerUnreachable)
			}
			close(asked)
			var got []url.Values
			for form := range asked {
				got = append(got, form)
			}
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("the broker was asked %v, want %v", got, row.want)
			}
		})
	}
}

func TestALoginsRefusalKeepsItsCause(t *testing.T) {
	t.Parallel()
	causes := []error{oauthwire.ErrHoldUncheckable, ciphertoken.ErrNoLoginRoute, ciphertoken.ErrNotTheLoginsAccount}
	for _, row := range []struct {
		name   string
		status int
		body   string
		cause  error
		want   *ciphertoken.BrokerRefusal
	}{
		{"an uncheckable hold", 503, `{"code":"HOLD_UNCHECKABLE","error":"example words"}`, oauthwire.ErrHoldUncheckable,
			&ciphertoken.BrokerRefusal{Status: 503, Code: "HOLD_UNCHECKABLE", Message: "example words"}},
		{"a malformed claim", 500, `{"code":"STORED_CLAIM_MALFORMED","error":"example words"}`, nil,
			&ciphertoken.BrokerRefusal{Status: 500, Code: "STORED_CLAIM_MALFORMED", Message: "example words"}},
		{"an unread database", 503, `{"code":"DATABASE_UNAVAILABLE","error":"example words"}`, nil,
			&ciphertoken.BrokerRefusal{Status: 503, Code: "DATABASE_UNAVAILABLE", Message: "example words"}},
		{"too many questions", 429, `{"code":"RATE_LIMITED","error":"example words"}`, nil,
			&ciphertoken.BrokerRefusal{Status: 429, Code: "RATE_LIMITED", Message: "example words"}},
		{"an older broker", 404, "404 page not found\n", ciphertoken.ErrNoLoginRoute, &ciphertoken.BrokerRefusal{Status: 404}},
		{"an account that is not listed", 403, `{"code":"ACCOUNT_NOT_LISTED","error":"example words"}`, ciphertoken.ErrNotTheLoginsAccount,
			&ciphertoken.BrokerRefusal{Status: 403, Code: "ACCOUNT_NOT_LISTED", Message: "example words"}},
		{"another caller's account", 403, `{"code":"ACCOUNT_LACKS_POWER","error":"example words"}`, ciphertoken.ErrNotTheLoginsAccount,
			&ciphertoken.BrokerRefusal{Status: 403, Code: "ACCOUNT_LACKS_POWER", Message: "example words"}},
		{"an answer without login", 200, `{"active":false}`, nil, nil},
		{"no answer", 0, "", nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			account := ciphertoken.NewAccountToken("", accountTokenFile(t, accountToken))
			reader := newLoginReader(t, clocktest.New(time.Now().Add(time.Hour)), account, func(w http.ResponseWriter, _ *http.Request) {
				if row.status == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
			})
			answer, database, err := reader.Read(t.Context(), "example-token")
			if !errors.Is(err, ciphertoken.ErrBrokerUnreachable) || !reflect.DeepEqual(answer, oauthwire.Introspection{}) || database != "" {
				t.Fatalf("Read = %+v, %q, %v; want no answer and %v", answer, database, err, ciphertoken.ErrBrokerUnreachable)
			}
			for _, cause := range causes {
				if got := errors.Is(err, cause); got != (cause == row.cause) {
					t.Errorf("errors.Is(%v, %v) = %v", err, cause, got)
				}
			}
			var refusal *ciphertoken.BrokerRefusal
			if errors.As(err, &refusal); !reflect.DeepEqual(refusal, row.want) {
				t.Errorf("Read refuses with %+v, want %+v", refusal, row.want)
			}
		})
	}
}
