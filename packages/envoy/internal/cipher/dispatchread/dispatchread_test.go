package dispatchread_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// TestAnUnreadableTokenFileIsNamedByTheSettingThatHoldsIt: each of the broker's readers of Dispatch
// presents a token from a file of its own setting, so a token file a reader cannot read is that
// reader's ErrBrokerRefused naming that reader's setting alone, never another reader's, and Dispatch
// is asked nothing.
func TestAnUnreadableTokenFileIsNamedByTheSettingThatHoldsIt(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked.Add(1) }))
	t.Cleanup(dispatch.Close)
	missing := filepath.Join(t.TempDir(), "no-such-token")
	for setting, other := range map[string]string{
		"BROKER_PROJECT_REPOSITORIES_TOKEN_FILE": "BROKER_PROJECT_ACCESS_TOKEN_FILE",
		"BROKER_PROJECT_ACCESS_TOKEN_FILE":       "BROKER_PROJECT_REPOSITORIES_TOKEN_FILE",
	} {
		reader := dispatchread.New("envoy-broker-test", dispatch.URL, ciphertoken.NewAccountToken(setting, missing), nil, time.Second, 1<<10)
		_, err := reader.Get(t.Context(), "", "/api/v1/access/projects/PRIV/repositories", nil)
		if !errors.Is(err, dispatchread.ErrBrokerRefused) || !strings.Contains(err.Error(), setting) || strings.Contains(err.Error(), other) {
			t.Errorf("the reader of %s's unreadable token file answered %v; want ErrBrokerRefused naming %s and not %s", setting, err, setting, other)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("Dispatch was asked %d times with no token read; want none", n)
	}
}
