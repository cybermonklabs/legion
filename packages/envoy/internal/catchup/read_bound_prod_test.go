//go:build !natslive

package catchup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProductionReadBoundRefusesTwentySecondsAndAcceptsTwentyOne(t *testing.T) {
	t.Parallel()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := func(extra ...string) []string {
		return append([]string{
			NATSURLsSetting + "=nats://127.0.0.1:4222",
			IdentitySetting + "=catchup-test",
			NATSTokenFileSetting + "=" + token,
			ContextCapSetting + "=2",
		}, extra...)
	}
	defaults, err := ReadSettings(base())
	if err != nil {
		t.Fatalf("default settings refused: %v", err)
	}
	if defaults.ReadBound != 5*time.Minute {
		t.Fatalf("default read bound = %s, want 5m", defaults.ReadBound)
	}
	for _, raw := range []string{"1s", "20s"} {
		if _, err := ReadSettings(base(ReadBoundSetting + "=" + raw)); err == nil || !strings.Contains(err.Error(), ReadBoundSetting) {
			t.Errorf("ReadSettings(%s=%s) = %v, want refusal naming %s", ReadBoundSetting, raw, err, ReadBoundSetting)
		}
		v := defaults
		d, _ := time.ParseDuration(raw)
		v.ReadBound = d
		if err := v.check(); err == nil || !strings.Contains(err.Error(), ReadBoundSetting) {
			t.Errorf("Values.check(ReadBound=%s) = %v, want refusal naming %s", raw, err, ReadBoundSetting)
		}
	}
	accepted, err := ReadSettings(base(ReadBoundSetting + "=21s"))
	if err != nil || accepted.ReadBound != 21*time.Second {
		t.Fatalf("ReadSettings(%s=21s) = %s, %v; want 21s", ReadBoundSetting, accepted.ReadBound, err)
	}
}
