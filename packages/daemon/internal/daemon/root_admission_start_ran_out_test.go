package daemon

import (
	"context"
	"errors"
	"strings"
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

// A root architect's admission start whose every launch the runtime refuses ends with the claim's three launch
// failures, and the claim's end asks the root's assignee one question. The outbox finishes the start row and does not
// run it again. Running it again would retry the failed claim on a new launch budget; the daemon would hold that
// claim's next launch until the oldest of its failed launches is an hour old, then launch the architect again, and
// the next end would ask a second question. So the rig keeps each supervise row of the root due, which passes every
// outbox backoff, and passes the hour of the failed launches on the daemon's clock, which fires a held launch. The
// architect is not launched again, its claim stays failed at the generation it ended at, and Dispatch takes one
// question.
func TestARootArchitectsAdmissionStartWhoseLaunchesTheRuntimeRefusesEndsAndAsksOnce(t *testing.T) {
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
	testwait.Eventually(t, key+"'s architect to fail", func() bool {
		held, found, err := r.st.ReadClaim(context.Background(), architect)
		return err == nil && found && held.State == supervise.StateFailed
	})
	ended, _, err := r.st.ReadClaim(context.Background(), architect)
	if err != nil {
		t.Fatal(err)
	}
	if ended.Failure != "launch failures ran out: the runtime refuses this launch" || ended.Budgets.LaunchFailures != 3 || launches.Load() != 3 {
		t.Fatalf("premise: %s's architect failed with %q after %d launch failures and %d launches, want %q after 3 and 3",
			key, ended.Failure, ended.Budgets.LaunchFailures, launches.Load(), "launch failures ran out: the runtime refuses this launch")
	}
	if !testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool { return len(ranOutQuestionsTo(questions)) >= 1 }) {
		t.Fatalf("Dispatch took no question about %s's ended claim %s", key, architect)
	}
	refusals.Lock()
	hourAfter := firstRefusal.Add(launchFailureHour)
	refusals.Unlock()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := pool.Exec(context.Background(), `update outbox set next_at = now() where issue = $1 and kind = $2 and next_at > now()`,
			key, string(record.OutboxKindSupervise)); err != nil {
			t.Fatalf("make the supervise rows of %s due now: %v", key, err)
		}
		clock.passTheHold(hourAfter)
	}
	held, _, err := r.st.ReadClaim(context.Background(), architect)
	if err != nil {
		t.Fatal(err)
	}
	if got := launches.Load(); got != 3 || held.State != supervise.StateFailed || held.Generation != ended.Generation {
		t.Fatalf("%s's architect was launched %d times, and its claim is %s at generation %d, after its claim ended with 3 launch "+
			"failures at generation %d and the rig passed the outbox's backoff and the hour of the failed launches; want 3 launches "+
			"and the claim failed at generation %d: the admission start whose launches spent the launch budget ran again",
			key, got, held.State, held.Generation, ended.Generation, ended.Generation)
	}
	if asked := ranOutQuestionsTo(questions); len(asked) != 1 || !strings.Contains(asked[0], "-outbox-") {
		t.Errorf("Dispatch took the questions %v about %s's ended claim, want one under the key of its outbox row", asked, key)
	}
}
