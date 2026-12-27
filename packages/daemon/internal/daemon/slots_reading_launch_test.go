package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

func TestAHolderWhoseLaunchTheRuntimeRefusesIsWorkingWhileItsArchitectWaitsToLaunchAgain(t *testing.T) {
	t.Parallel()
	r := &p0StartLive{liveProof: newLiveProofOn(t, workflowNATS(t)), logs: &syncBuffer{}}
	r.cfg.AdmissionCap = 1
	rt := fake.NewRuntime()
	rt.InPod = true
	rt.OnSpawn = func(context.Context) error {
		return &runtime.PromptTooLarge{Role: claim.RoleArchitect, Bytes: 1 << 24, Frame: 1 << 24}
	}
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
	type window struct {
		failures int64
		owed     time.Time
	}
	waiting := func() (window, bool) {
		var w window
		err := pool.QueryRow(context.Background(), `select launch_failures, start_owed_since from claims
			where issue = $1 and role = 'architect' and state = 'launching' and last_start_failure <> '' and locator is null
			and start_owed_since is not null`, key).Scan(&w.failures, &w.owed)
		return w, err == nil
	}
	var state api.State
	var start window
	testwait.Eventually(t, key+"'s architect refused and waiting to launch again", func() bool {
		before, ok := waiting()
		if !ok {
			return false
		}
		state = r.fetchState().state
		after, ok := waiting()
		start = before
		return ok && after == before
	})
	r.note("%s's architect stands launching after %d refused launches; its start has been owed since %s",
		key, start.failures, start.owed.UTC().Format(time.RFC3339Nano))
	slot := state.Issues[key].Slot
	if slot == nil {
		t.Fatalf("%s holds no slot while its architect waits to launch again", key)
	}
	r.note("%s's slot: state %q, since %v; %s", key, slot.State, slot.Since, state.Admission.Slots.Line)
	if slot.State != "working" {
		t.Fatalf("%s's slot state is %q while its architect waits to launch again, want working: "+
			"a start of one of its roles is on its way (R49: an architect's refused launch is tried again, not failed)", key, slot.State)
	}
	if slot.Since == nil || slot.Since.After(start.owed) {
		t.Fatalf("%s's slot is working since %v, want a time at or before %s, when its architect's start became owed",
			key, slot.Since, start.owed.UTC().Format(time.RFC3339Nano))
	}
	if reading := state.Admission.Slots; reading == nil || reading.Idle.Count != 0 || reading.Working.Count != 1 {
		t.Fatalf("admission.slots = %+v, want its one holder working and none idle", reading)
	}
}
