package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A root architect's admission start whose every launch the runtime refuses ends with the claim's three launch
// failures. The outbox finishes the start row and does not run it again: a retry would give the claim a new launch
// budget at each outbox backoff for as long as the runtime refuses, and start the architect again forever. The claim's
// end is one question to the root's assignee, and nothing launches the architect again, also after each outbox row of
// the root is moved ten minutes earlier, well past the outbox's longest backoff of 64 seconds.
func TestARootArchitectsAdmissionStartWhoseLaunchesTheRuntimeRefusesEndsAndAsksOnce(t *testing.T) {
	t.Parallel()
	r := &p0StartLive{liveProof: newLiveProofOn(t, workflowNATS(t)), logs: &syncBuffer{}}
	r.cfg.AdmissionCap = 1
	var launches atomic.Int64
	rt := fake.NewRuntime()
	rt.InPod = true
	rt.OnSpawn = func(context.Context) error {
		launches.Add(1)
		return errors.New("the runtime refuses this launch")
	}
	o := fakeRuntime(rt, &built{})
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
	held, _, err := r.st.ReadClaim(context.Background(), architect)
	if err != nil {
		t.Fatal(err)
	}
	if held.Failure != "launch failures ran out: the runtime refuses this launch" || held.Budgets.LaunchFailures != 3 || launches.Load() != 3 {
		t.Fatalf("premise: %s's architect failed with %q after %d launch failures and %d launches, want %q after 3 and 3",
			key, held.Failure, held.Budgets.LaunchFailures, launches.Load(), "launch failures ran out: the runtime refuses this launch")
	}
	startRows := func() int {
		var rows int
		if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start'`, key).Scan(&rows); err != nil {
			t.Fatalf("count %s's start rows: %v", key, err)
		}
		return rows
	}
	if !testwait.Holds(20*time.Second, 50*time.Millisecond, func() bool {
		return startRows() == 0 && len(ranOutQuestionsTo(questions)) == 1
	}) {
		t.Fatalf("%s holds %d start rows and Dispatch took the questions %v, want no start row left and one question: "+
			"the admission start whose launches spent the launch budget runs again", key, startRows(), ranOutQuestionsTo(questions))
	}
	if _, err := pool.Exec(context.Background(), `update outbox set next_at = next_at - interval '10 minutes' where issue = $1`, key); err != nil {
		t.Fatalf("move %s's outbox rows ten minutes earlier: %v", key, err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if got := launches.Load(); got != 3 {
			t.Fatalf("%s's architect was launched %d times after its claim ended with 3 launch failures, want no launch", key, got-3)
		}
	}
	if asked := ranOutQuestionsTo(questions); len(asked) != 1 || !strings.Contains(asked[0], "-outbox-") {
		t.Errorf("Dispatch took the questions %v about %s's ended claim, want one under the key of its outbox row", asked, key)
	}
}
