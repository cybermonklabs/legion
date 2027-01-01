package dispatchread_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/dispatchread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

func TestAnUnreadableTokenFileIsNamedByTheSettingThatHoldsIt(t *testing.T) {
	t.Parallel()
	const token = "broker-account-token"
	var asked atomic.Int32
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	t.Cleanup(dispatch.Close)
	dir := t.TempDir()
	missing := filepath.Join(dir, "no-such-token")
	readable := filepath.Join(dir, "token")
	if err := os.WriteFile(readable, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const path = "/api/v1/access/projects/PRIV/repositories"
	for _, setting := range []string{"BROKER_PROJECT_REPOSITORIES_TOKEN_FILE", "BROKER_PROJECT_ACCESS_TOKEN_FILE"} {
		reader := dispatchread.New("envoy-broker-test", dispatch.URL, ciphertoken.NewAccountToken(setting, missing), nil, time.Second, 1<<10)
		_, err := reader.Get(t.Context(), "", path, nil)
		var unread *ciphertoken.AccountTokenError
		if !errors.Is(err, dispatchread.ErrBrokerRefused) || !errors.As(err, &unread) || unread.Setting != setting || unread.Path != missing {
			t.Errorf("the reader of %s's unreadable token file answered %v; want ErrBrokerRefused carrying an AccountTokenError of %s at %s", setting, err, setting, missing)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("Dispatch was asked %d times with no token read; want none", n)
	}
	reader := dispatchread.New("envoy-broker-test", dispatch.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", readable), nil, time.Second, 1<<10)
	answer, err := reader.Get(t.Context(), "", path, nil)
	if err != nil || answer.Status != http.StatusOK || asked.Load() != 1 {
		t.Fatalf("the reader of a readable token file answered %+v, %v after %d asks; want 200 after one ask", answer, err, asked.Load())
	}
}

func TestARedirectIsAnAnswerAndTheTokenGoesNoFurther(t *testing.T) {
	t.Parallel()
	const path = "/api/v2/access/projects/PRIV/repositories"
	for name, own := range map[string]bool{"the default client": false, "a client of its own": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var followed atomic.Int32
			elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
			t.Cleanup(elsewhere.Close)
			dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
			}))
			t.Cleanup(dispatch.Close)
			token := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(token, []byte("broker-account-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			var client *http.Client
			if own {
				client = dispatch.Client()
			}
			reader := dispatchread.New("envoy-broker-test", dispatch.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", token), client, time.Second, 1<<10)
			answer, err := reader.Get(t.Context(), "", path, nil)
			if err != nil || answer.Status != http.StatusTemporaryRedirect || followed.Load() != 0 {
				t.Errorf("a redirect gave %+v, %v and %d requests to the other address, want the redirect itself and none", answer, err, followed.Load())
			}
			if own && client.CheckRedirect != nil {
				t.Error("the reader changed how the caller's own client follows a redirect")
			}
		})
	}
}
