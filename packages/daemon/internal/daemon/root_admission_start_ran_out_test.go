package daemon

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A root architect's admission start whose every launch the runtime refuses is held at its launch failure limit,
// not ended: no failure budget ends an architect, and INFRA-3570's hourly hold holds its launch, so the bound of the
// admission start is the hold. After its three refused launches the claim stays launching with no failure, and
// Dispatch takes no question: the daemon notes that the root's architect cannot start in its log alone and tells no
// one. Inside the hour the admission start launches nothing more, with each supervise row of the root kept due, which
// passes every outbox backoff; a start that ran again on a new launch budget would launch at once. Once the rig
// passes the hour of the failed launches on the daemon's clock, the hold launches the architect again, and still
// nobody is asked.
func TestARootArchitectsAdmissionStartWhoseLaunchesTheRuntimeRefusesIsHeldAndLaunchedAgainAfterTheHour(t *testing.T) {
	t.Parallel()
	r := &p0StartLive{liveProof: newLiveProofOn(t, workflowNATS(t)), logs: &syncBuffer{}}
	r.cfg.AdmissionCap = 1
	clock := &hourClock{}
	var launches atomic.Int64
	var refusals sync.Mutex
	var firstRefusal time.Time
	rt := fake.NewRuntime()
	rt.InPod = true
	rt.OnSpawn = func(context.Context) error {
		launches.Add(1)
		refusals.Lock()
		if firstRefusal.IsZero() {
			firstRefusal = clock.Now()
		}
		refusals.Unlock()
		return errors.New("the runtime refuses this launch")
	}
	o := fakeRuntime(rt, &built{})
	o.clock = clock
	o.outboxSweep = 100 * time.Millisecond
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(t)
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	pool := r.d.storePool()

	key := r.handOver(1, "", p0StartOwnP2)
	architect, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	questions := "/api/v2/issues/" + key + "/messages"
	testwait.Eventually(t, key+"'s architect to wait in the launch hold", func() bool {
		held, found, err := r.st.ReadClaim(context.Background(), architect)
		return err == nil && found && held.Budgets.LaunchFailures == 3 && launches.Load() == 3
	})
	held, _, err := r.st.ReadClaim(context.Background(), architect)
	if err != nil {
		t.Fatal(err)
	}
	if held.State != supervise.StateLaunching || held.Locator != nil || held.Failure != "" {
		t.Fatalf("premise: after 3 refused launches %s's architect is %s over %+v with failure %q, want it launching with no process and "+
			"no failure: an architect at its launch failure limit is held, not ended", key, held.State, held.Locator, held.Failure)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := pool.Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2 and next_at > now()`,
			key, string(record.OutboxKindSupervise)); err != nil {
			t.Fatalf("make the supervise rows of %s due now: %v", key, err)
		}
	}
	inside, _, err := r.st.ReadClaim(context.Background(), architect)
	if err != nil {
		t.Fatal(err)
	}
	if got := launches.Load(); got != 3 || supervise.IsGone(inside.State) || inside.Failure != "" {
		t.Fatalf("inside the hour %s's architect was launched %d times, and its claim is %s with failure %q, with every supervise row of the "+
			"root kept due; want 3 launches and the claim held with no failure: the admission start ran again past the hold", key, got,
			inside.State, inside.Failure)
	}
	if asked := ranOutQuestionsTo(questions); len(asked) != 0 {
		t.Errorf("Dispatch took the questions %v about %s's held architect inside the hour, want none: its claim did not end", asked, key)
	}
	refusals.Lock()
	hourAfter := firstRefusal.Add(launchFailureHour)
	refusals.Unlock()
	clock.passTheHold(hourAfter)
	testwait.Eventually(t, key+"'s held architect to be launched again once the hour passed", func() bool { return launches.Load() >= 4 })
	if asked := ranOutQuestionsTo(questions); len(asked) != 0 {
		t.Errorf("Dispatch took the questions %v about %s's architect, want none: its claim never ended", asked, key)
	}
}
