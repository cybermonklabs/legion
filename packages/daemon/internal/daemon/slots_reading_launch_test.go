// The booted-daemon proofs that the slots reading reads a holder whose architect's start is on its
// way as working, dated from the moment its start was queued (the spec:
// "`working`: a role of the issue is in a turn, or a start or a task of one of its roles is on its
// way. Its time is the start of the oldest open turn, or the time the start was queued", and
// "`idle`: each other holder: no turn, nothing on its way and no named wait"). A Sandbox launch
// waits for its pod for minutes, and a launch the runtime refuses is tried again from the same
// start row for as long as its backoff runs, so neither may read as working with no time, nor as
// idle, in `legion state`, in its JSON and in the tick notice.
//
// Each boots the whole daemon through this package's whole-daemon harness (startDaemonLogging)
// over liveProof's Dispatch stand-in, with the fake runtime's Spawn held until the read is made, as
// outbox_lanes_test.go's gatedSpawn holds a lane on the runtime, or refused on every try. Like
// p0_start_live_test.go they carry no build tag and run in the ordinary `go test ./internal/daemon/`.
package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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

// TestAHolderWhoseLaunchTheRuntimeRefusesIsWorkingWhileItsStartWaitsToRetry hands one root to
// Legion with a runtime that refuses every launch. After the claim's launch budget runs out, the
// claim stands failed and its start row stays in the outbox, unleased, until its backoff brings it
// round again: a start of the architect is on its way. The test reads GET /legion/v1/state in that
// window, read the same before and after the state (the claim failed, the row its last start ran
// against in the outbox and held by no lane), and holds that the root's slot is working, dated at
// or before the moment its start row was queued, and that no holder reads idle.
func TestAHolderWhoseLaunchTheRuntimeRefusesIsWorkingWhileItsStartWaitsToRetry(t *testing.T) {
	t.Parallel()
	r := &p0StartLive{liveProof: newLiveProofOn(t, workflowNATS(t)), logs: &syncBuffer{}}
	r.cfg.AdmissionCap = 1
	rt := fake.NewRuntime()
	rt.InPod = true
	rt.OnSpawn = func(context.Context) error { return errors.New("the runtime refuses this launch") }
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(t)
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	pool, err := pgxpool.New(context.Background(), r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	t.Cleanup(pool.Close)

	key := r.handOver(1, "", p0StartOwnP2)
	// waiting reads whether the root's architect stands failed with the start row its last start
	// ran against still in the outbox and held by no lane, and that row's id, attempts and
	// creation time.
	type window struct {
		row, attempts int64
		queued        time.Time
	}
	waiting := func() (window, bool) {
		var w window
		err := pool.QueryRow(context.Background(), `select o.id, o.attempts, o.created_at
			from claims c join outbox o on o.id = c.last_start_row
			where c.issue = $1 and c.role = 'architect' and c.state = 'failed' and o.lease_token = ''`, key).
			Scan(&w.row, &w.attempts, &w.queued)
		return w, err == nil
	}
	var state api.State
	var start window
	testwait.Eventually(t, key+"'s architect failed, with its start row waiting in the outbox to retry", func() bool {
		before, ok := waiting()
		if !ok {
			return false
		}
		state = r.fetchState().state
		after, ok := waiting()
		start = before
		return ok && after == before
	})
	r.note("%s's architect stands failed; its start row %d (queued %s, %d attempts) waits in the outbox to retry",
		key, start.row, start.queued.UTC().Format(time.RFC3339Nano), start.attempts)
	slot := state.Issues[key].Slot
	if slot == nil {
		t.Fatalf("%s holds no slot while its architect's start waits to retry", key)
	}
	r.note("%s's slot: state %q, since %v; %s", key, slot.State, slot.Since, state.Admission.Slots.Line)
	if slot.State != "working" {
		t.Fatalf("%s's slot state is %q while its architect's start row %d waits in the outbox to retry, want working: "+
			"a start of one of its roles is on its way", key, slot.State, start.row)
	}
	if slot.Since == nil || slot.Since.After(start.queued) {
		t.Fatalf("%s's slot is working since %v, want a time at or before %s, when its start row was queued",
			key, slot.Since, start.queued.UTC().Format(time.RFC3339Nano))
	}
	if reading := state.Admission.Slots; reading == nil || reading.Idle.Count != 0 || reading.Working.Count != 1 {
		t.Fatalf("admission.slots = %+v, want its one holder working and none idle", reading)
	}
}
