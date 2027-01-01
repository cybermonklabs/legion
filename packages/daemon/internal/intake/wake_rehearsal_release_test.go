package intake

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

var stageFaultTestsEnabled bool

func TestReleaseBuildIgnoresOwnerFaultsFile(t *testing.T) {
	if stageFaultTestsEnabled {
		return
	}

	name := consumernames.DaemonConsumerName(captureProject, consumernames.DaemonWake)
	file := filepath.Join(t.TempDir(), "owner-faults")
	if err := os.WriteFile(file, []byte("hold-wake "+name+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWNER_FAULTS_FILE", file)

	if got := OwnerFaultsFileFromEnv(); got != "" {
		t.Errorf("release build read OWNER_FAULTS_FILE = %q", got)
	}
	spec := consumerSpec(&lockedBuffer{})
	spec.OwnerFaultsFile = file
	spec.holds = newWakeHolds(spec)
	t.Cleanup(spec.holds.close)
	if spec.holds != nil {
		t.Fatal("release build set up a hold from an explicit fault file")
	}
	delivery := newDelivery(t, name, legionWakeSubject, nil, 1, time.Now())
	run := consumerRun{spec: spec}
	if !acknowledged(delivery, &delivery.metadata, run, run.position(&delivery.metadata, false)) {
		t.Fatal("release build did not acknowledge the wake immediately")
	}
	if acks, terms, naks := delivery.asked(); acks != 1 || terms != 0 || len(naks) != 0 {
		t.Fatalf("release build sent %d acknowledgements, %d terminations, and %v negative acknowledgements, want a single acknowledgement", acks, terms, naks)
	}
}
