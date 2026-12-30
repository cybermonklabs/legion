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

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/ciphertoken"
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
	const path, elsewhere = "/api/v2/access/list", "/elsewhere"
	var followed atomic.Int32
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == elsewhere {
			followed.Add(1)
			return
		}
		http.Redirect(w, r, elsewhere, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(dispatch.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("broker-account-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, client := range map[string]*http.Client{"the default client": nil, "a client of its own": dispatch.Client()} {
		reader := dispatchread.New("envoy-broker-test", dispatch.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", token), client, time.Second, 1<<10)
		for method, ask := range map[string]func() (dispatchread.Answer, error){
			http.MethodGet:  func() (dispatchread.Answer, error) { return reader.Get(t.Context(), "", path, nil) },
			http.MethodPost: func() (dispatchread.Answer, error) { return reader.Post(t.Context(), "", path, []byte("{}"), 1<<10) },
		} {
			answer, err := ask()
			if err != nil || answer.Status != http.StatusTemporaryRedirect || followed.Load() != 0 {
				t.Errorf("%s of %s over a redirect = %+v, %v after %d requests to its target, want the redirect itself and none", method, name, answer, err, followed.Swap(0))
			}
		}
	}
}
