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

// A reader reports the setting of the file it could not read and sends no request to Dispatch.
func TestAnUnreadableTokenFileIsNamedByTheSettingThatHoldsIt(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { asked.Add(1) }))
	t.Cleanup(dispatch.Close)
	missing := filepath.Join(t.TempDir(), "no-such-token")
	for setting, other := range map[string]string{
		"BROKER_JUDGE_DISPATCH_TOKEN_FILE": "BROKER_PROJECT_ACCESS_TOKEN_FILE",
		"BROKER_PROJECT_ACCESS_TOKEN_FILE": "BROKER_JUDGE_DISPATCH_TOKEN_FILE",
	} {
		reader := dispatchread.New("envoy-broker-test", dispatch.URL, ciphertoken.NewAccountToken(setting, missing), nil, time.Second, 1<<10)
		_, err := reader.Get(t.Context(), "", "/api/v1/access/person", nil)
		if !errors.Is(err, dispatchread.ErrBrokerRefused) || !strings.Contains(err.Error(), setting) || strings.Contains(err.Error(), other) {
			t.Errorf("the reader of %s's unreadable token file answered %v; want ErrBrokerRefused naming %s and not %s", setting, err, setting, other)
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("Dispatch was asked %d times with no token read; want none", n)
	}
}
