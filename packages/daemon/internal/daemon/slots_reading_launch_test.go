package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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
