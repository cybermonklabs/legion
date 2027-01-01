package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

type brokerTransport func(*http.Request) (*http.Response, error)

func (answer brokerTransport) RoundTrip(r *http.Request) (*http.Response, error) { return answer(r) }

type proofStore func(context.Context) error

func (record proofStore) CheckAndSetDPoPProofUsed(ctx context.Context, _, _, _, _, _ string, _ time.Time) (bool, error) {
	return false, record(ctx)
}

// TestACallerWhoHangsUpIsNotABrokenDependency ends the first of the callers that present one access token while the
// secrets broker or the proof store holds its check. That caller's line says 499 with no warning. Each failure of the
// broker or the store itself, of a context that the server ended, and of a caller who waits stays a 503 with its warning.
func TestACallerWhoHangsUpIsNotABrokenDependency(t *testing.T) {
	t.Parallel()
	live := func(context.Context) error { return nil }
	held := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		<-ctx.Done()
		return ctx.Err()
	}
	outage := func(context.Context) error {
		time.Sleep(time.Second)
		return &pgconn.PgError{Severity: "FATAL", Code: pgerrcode.AdminShutdown, Message: "terminating connection"}
	}
	canceled := func(context.Context) error { return context.Canceled }
	for _, row := range []struct {
		name           string
		broker, proofs func(context.Context) error
		callers        int
		leaves         bool
		code           apicode.Code
		statuses       []string
	}{
		{"its client left while the broker held the check", outage, live, 1, true, apicode.BrokerUnavailable, []string{"499"}},
		{"its client left while the proof store held the check", live, held, 1, true, apicode.ProofStoreUnavailable, []string{"499"}},
		{"one of three clients left while the broker held their check", outage, live, 3, true, apicode.BrokerUnavailable, []string{"499", "503", "503"}},
		{"the broker is out", outage, live, 1, false, apicode.BrokerUnavailable, []string{"503"}},
		{"the server canceled its call of the broker", canceled, live, 1, false, apicode.BrokerUnavailable, []string{"503"}},
		{"the proof store is out", live, outage, 1, false, apicode.ProofStoreUnavailable, []string{"503"}},
		{"the proof store is out as its client leaves", live, outage, 1, true, apicode.ProofStoreUnavailable, []string{"503"}},
		{"the proof store passes its bound", live, held, 1, false, apicode.ProofStoreUnavailable, []string{"503"}},
		{"the server canceled its call of the proof store", live, canceled, 1, false, apicode.ProofStoreUnavailable, []string{"503"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			account := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(account, []byte("account-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				caller := ciphertokentest.NewCaller(t)
				token, err := json.Marshal(ciphertoken.Introspection{
					Active: true, Session: "session-of-the-caller", Person: "alice", ProjectScope: ciphertoken.ProjectScopeNamed,
					Projects: []string{"TEST"}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(),
					ValidFor: new(int64(8)), ClientID: ciphertoken.ExchangeClientID, Thumbprint: caller.JKT(),
				})
				if err != nil {
					t.Fatal(err)
				}
				const origin = "https://dispatch.test"
				asked := 0
				broker := brokerTransport(func(r *http.Request) (*http.Response, error) {
					asked++
					if err := row.broker(r.Context()); err != nil {
						return nil, err
					}
					answer := httptest.NewRecorder()
					_, _ = answer.Write(token)
					return answer.Result(), nil
				})
				verifier, err := ciphertoken.New(ciphertoken.Options{
					BrokerURL: "https://broker.test", Account: ciphertoken.NewAccountToken("TEST_ACCOUNT_TOKEN", account),
					Origins: []string{origin}, Address: func(r *http.Request) string { return r.RemoteAddr }, Replay: proofStore(row.proofs),
					HTTP: &http.Client{Transport: broker},
				})
				if err != nil {
					t.Fatal(err)
				}
				var logs logtest.Buffer
				logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
				s := &Server{Deps: Deps{Logger: logger, BrokerTokens: verifier}}
				handler := accesslog.HandlerOn("/held", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _, err := s.BrokerTokenActor(r)
					s.WriteHandlerError(w, r, err)
				}), nil, logger, nil)
				answers := make([]*httptest.ResponseRecorder, row.callers)
				var leave context.CancelFunc
				for i := range answers {
					ctx, hangUp := context.WithCancel(t.Context())
					defer hangUp()
					if i == 0 {
						leave = hangUp
					}
					request := caller.Signed(t, http.MethodGet, origin+"/held", "access-token").WithContext(ctx)
					request.RemoteAddr = "192.0.2.1:1"
					answers[i] = httptest.NewRecorder()
					go handler.ServeHTTP(answers[i], request)
					synctest.Wait()
				}
				if row.leaves {
					leave()
				}
				time.Sleep(time.Minute)

				if asked != 1 {
					t.Errorf("the broker was asked %d times, want the callers to share one check", asked)
				}
				for _, answer := range answers {
					if code := fmt.Sprintf("%q:%q", "code", row.code.Name()); answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), code) {
						t.Errorf("a caller was sent %d %s, want 503 %s", answer.Code, answer.Body, row.code.Name())
					}
				}
				var statuses []string
				for _, line := range accesslogtest.Lines(logs.String()) {
					statuses = append(statuses, accesslogtest.Field(line, "status"))
				}
				faults := len(slices.DeleteFunc(slices.Clone(row.statuses), func(status string) bool { return status == "499" }))
				if warnings := strings.Count(logs.String(), "level=WARN "); !slices.Equal(statuses, row.statuses) || warnings != faults {
					t.Errorf("the request lines say %q with %d warnings, want %q with %d:\n%s", statuses, warnings, row.statuses, faults, logs.String())
				}
			})
		})
	}
}
