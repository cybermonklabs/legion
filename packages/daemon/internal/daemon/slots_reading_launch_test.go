// The booted-daemon proof that the slots reading dates a holder whose architect's launch is still
// in the runtime: the holder is working, and its state is dated from the moment its start was
// queued (record.HolderStateOf: "for working, the oldest lastTurnStart of its claims in a turn,
// or else the oldest start queued"). A Sandbox launch waits for its pod for minutes, so a holder
// whose launch is under way must not read working with no time in `legion state`, in its JSON
// and in the tick notice: docs/site/src/content/docs/legion/running-legion.md says a count prints
// no `oldest` only for a state that began before the release that added the line.
//
// It boots the whole daemon through this package's whole-daemon harness (startDaemonLogging) over
// liveProof's Dispatch stand-in, with the fake runtime's Spawn held until the read is made, as
// outbox_lanes_test.go's gatedSpawn holds a lane on the runtime. Like p0_start_live_test.go it
// carries no build tag and runs in the ordinary `go test ./internal/daemon/`.
package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAHolderWhoseLaunchIsInTheRuntimeIsWorkingSinceItsStartWasQueued hands one root to Legion,
// holds its architect's launch in the runtime, and reads GET /legion/v1/state while the launch
// waits: the root holds its slot, its slot's state is working, and both the slot's `since` and the
// reading's oldest working time are known, at or before the moment the launch reached the
// runtime, and the slots line prints that oldest time.
func TestAHolderWhoseLaunchIsInTheRuntimeIsWorkingSinceItsStartWasQueued(t *testing.T) {
	t.Parallel()
	r := &p0StartLive{liveProof: newLiveProofOn(t, workflowNATS(t)), logs: &syncBuffer{}}
	r.cfg.AdmissionCap = 1
	rt := fake.NewRuntime()
	rt.InPod = true
	entered := make(chan time.Time, 1)
	release := make(chan struct{})
	rt.OnSpawn = func(ctx context.Context) error {
		select {
		case entered <- time.Now():
		default:
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(t)
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	// Registered after the daemon's own cleanup, so it runs first and the held launch returns
	// before the daemon stops.
	t.Cleanup(func() { close(release) })

	key := r.handOver(1, "", p0StartOwnP2)
	var launchAt time.Time
	select {
	case launchAt = <-entered:
	case <-testwait.Context(t).Done():
		t.Fatalf("the launch of %s's architect never reached the runtime", key)
	}
	state := r.quoted("the state while " + key + "'s architect's launch waits in the runtime")
	slot := state.Issues[key].Slot
	if slot == nil {
		t.Fatalf("%s holds no slot while its architect's launch waits in the runtime", key)
	}
	if slot.State != "working" {
		t.Fatalf("%s's slot state is %q while its architect's launch waits in the runtime, want working", key, slot.State)
	}
	if slot.Since == nil {
		t.Fatalf("%s's slot is working with no since while its architect's launch waits in the runtime: "+
			"its start was queued at or before %s, so the reading must date it", key, launchAt.UTC().Format(time.RFC3339Nano))
	}
	if slot.Since.After(launchAt) {
		t.Fatalf("%s's slot is working since %s, after its launch reached the runtime at %s: want the moment its start was queued",
			key, slot.Since.Format(time.RFC3339Nano), launchAt.UTC().Format(time.RFC3339Nano))
	}
	reading := state.Admission.Slots
	if reading == nil || reading.Working.Count != 1 || reading.Working.Oldest == nil {
		t.Fatalf("admission.slots = %+v, want one working holder with its oldest time", reading)
	}
	if want := "1 working (oldest " + reading.Working.Oldest.UTC().Format("2006-01-02T15:04Z") + ")"; !strings.Contains(reading.Line, want) {
		t.Fatalf("the slots line %q does not say %q", reading.Line, want)
	}
}
