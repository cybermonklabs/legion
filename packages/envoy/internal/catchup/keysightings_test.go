package catchup_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
)

func newUnstartedService(t *testing.T) *catchup.Service {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("unused-before-start"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings, err := catchup.ReadSettings([]string{
		catchup.NATSURLsSetting + "=nats://127.0.0.1:4222",
		catchup.IdentitySetting + "=key-sightings",
		catchup.NATSTokenFileSetting + "=" + token,
		catchup.ContextCapSetting + "=2",
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := catchup.New(catchup.Config{Settings: settings, ProfileHistory: servedSeriesHistory{}})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

// The program's defaults, with neither natslive test setting of the missing-key sightings set: a
// sighting's confirming read comes 25 seconds after it, past the 10 to 20 seconds in which a server
// that lost its quorum can still answer as leader with an older state, and an uncounted sighting is
// dropped, and a held counted sighting read again, after 10 minutes.
func TestTheKeySightingTimesDefaultTo25SecondsAnd10Minutes(t *testing.T) {
	t.Parallel()
	window, drop := catchup.KeySightingTimesForTest(newUnstartedService(t))
	if window != 25*time.Second || window <= 20*time.Second {
		t.Errorf("a missing-key sighting's confirming read comes %s after it, want 25 seconds, past the 20 in which a deposed leader can answer", window)
	}
	if drop != 10*time.Minute {
		t.Errorf("an uncounted missing-key sighting is dropped after %s, want 10 minutes", drop)
	}
}
