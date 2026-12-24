package actors

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestActorImageProbeRequiresTheRequestedAPIVersion(t *testing.T) {
	const want = 42
	for _, c := range []struct {
		name, output, failure string
		ok                    bool
	}{
		{name: "compatible", output: "probe-image: OK (omp) daemon-api-version=42\n", ok: true},
		{name: "version missing", output: "probe-image: OK (omp)\n"},
		{name: "version differs", output: "probe-image: OK (omp) daemon-api-version=41\n"},
		{name: "not an OK line", output: "checked daemon-api-version=42\n"},
		{name: "conflicting OK lines", output: "probe-image: OK (omp) daemon-api-version=41\nprobe-image: OK (omp) daemon-api-version=42\n"},
		{name: "command error", output: "probe-image: OK (omp) daemon-api-version=42\n", failure: "failed to run probe"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := checkImageProbe(want, shimwire.LauncherProbeResult{Output: c.output, Error: c.failure})
			if (err == nil) != c.ok {
				t.Fatalf("probe verdict = %v, want compatible=%v", err, c.ok)
			}
		})
	}
}
