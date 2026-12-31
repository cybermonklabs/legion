package dispatchread_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestBrokerPostUsesConfiguredAccountAndBoundsTheAnswer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	token := filepath.Join(dir, "account")
	if err := os.WriteFile(token, []byte("project-account\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{200, 401, 403, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer project-account" || r.Header.Get("Content-Type") != "application/json" || string(body) != `{"uses":[]}` {
					t.Error("POST changed its authenticated request")
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"code":"ACCOUNT_REFUSED"}`)
			}))
			defer server.Close()
			reader := dispatchread.New("broker-uses", server.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", token), nil, time.Second, 1024)
			answer, err := reader.Post(t.Context(), "test", "/uses", []byte(`{"uses":[]}`))
			if status == 401 || status == 403 {
				if !errors.Is(err, dispatchread.ErrBrokerRefused) {
					t.Fatalf("refusal became %v", err)
				}
			} else if err != nil || answer.Status != status {
				t.Fatalf("answer=%+v err=%v", answer, err)
			}
		})
	}
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/uses" {
			t.Errorf("the POST went on to %s", r.URL.Path)
		}
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer redirecting.Close()
	redirected := dispatchread.New("broker-uses", redirecting.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", token), nil, time.Second, 1024)
	if answer, err := redirected.Post(t.Context(), "test", "/uses", []byte(`{"uses":[]}`)); err != nil || answer.Status != http.StatusTemporaryRedirect {
		t.Fatalf("a redirect gave %+v, %v; want the redirect itself", answer, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, strings.Repeat("x", 1025)) }))
	defer server.Close()
	reader := dispatchread.New("broker-uses", server.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", token), nil, time.Second, 1024)
	if _, err := reader.Post(t.Context(), "test", "/uses", nil); err == nil {
		t.Fatal("accepted oversized answer")
	}
}
