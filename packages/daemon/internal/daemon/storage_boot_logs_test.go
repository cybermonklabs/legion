package daemon

import (
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
)

func TestTheBootLogsTheEpochItTook(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	for boot, daemonCfg := range []config.Config{cfg, secondOf(t, cfg)} {
		logs := &testlog.Buffer{}
		b := startBoot(t, daemonCfg, fakeRuntime(fake.NewRuntime(), &built{}), slog.New(slog.NewJSONHandler(logs, nil)))
		awaitServed(t, b)
		if err := b.stop(t); err != nil {
			t.Fatalf("boot %d's stop: %v", boot+1, err)
		}
		took := loggedMessages(t, logs.String(), tookEpochLine)
		want := map[string]any{"level": "INFO", "project": cfg.Project, "epoch": float64(boot + 1), "previous": float64(boot)}
		if len(took) != 1 {
			t.Fatalf("boot %d logged %d epoch lines, want 1; the log holds:\n%s", boot+1, len(took), logs.String())
		}
		for key, value := range want {
			if took[0][key] != value {
				t.Errorf("boot %d's epoch line has %s %v, want %v", boot+1, key, took[0][key], value)
			}
		}
	}
}
