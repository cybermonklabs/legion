package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAControllerTickKeepsAHeldAnsweredRootThatHoldsNoSlotInTheHeldCount(t *testing.T) {
	const interval = 7500 * time.Millisecond
	legion := buildLegion(t)
	r := newPacingLive(t, time.Now().Add(-5*time.Minute).Truncate(time.Minute))
	r.cfg.AdmissionCap, r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = 5, 8, 1
	r.cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	r.o.githubAPI = admissionIssuesGitHub(t)
	keys := []string{r.key(1), r.key(2), r.key(3)}
	for _, key := range keys {
		r.board.show(key, "todo")
	}
	blocker := r.key(99)
	r.board.place(blocker, "in_progress", "", false)
	answered := r.key(4)
	seedCapacityAnsweredRoot(t, r, answered)
	r.board.block(answered, []string{blocker})

	connect := providerCapacityLaunchers(t, r, keys)()
	awaitCapacityLiveAdmissions(t, r, 3, 2)
	for i := range 3 {
		r.clock.advanceTo(r.origin.Add(time.Duration(i) * interval))
		testwait.Eventually(t, fmt.Sprintf("%d runtime starts", i+1), func() bool { return len(r.rt.launches()) == i+1 })
	}
	codes := [...]int{429, 529, 429}
	var cause []capacityLiveRefusal
	for i, launch := range r.rt.launches() {
		worker := connect(launch.claim, i)
		worker.start(1)
		r.clock.advanceTo(r.origin.Add(time.Duration(58+i) * time.Second))
		worker.end(1, codes[i])
		cause = append(cause, capacityLiveRefusal{Claim: string(worker.token), Status: codes[i], At: r.clock.Now()})
	}
	until := r.origin.Add(3 * time.Minute)
	if hold := readCapacityLiveHold(t, r); hold == nil || !hold.Until.Equal(until) || hold.HeldAdmissions != 0 {
		t.Fatalf("after three refusals from three claims, hold = %+v; want one until %s that holds no admission while %s waits on %s",
			hold, until, answered, blocker)
	}

	tick := func(name string) map[string]any {
		t.Helper()
		ticks := len(capacityLiveTickPasses(t, r))
		if result, err := r.apply(t.Context(), "controller", name, intake.ControllerTick{}); err != nil || result.Refusal != nil {
			t.Fatalf("controller tick %s: result %+v, error %v", name, result, err)
		}
		return testwait.Until(t, "the admission pass of the controller tick "+name, func() (map[string]any, bool) {
			passes := capacityLiveTickPasses(t, r)
			if len(passes) <= ticks {
				return nil, false
			}
			return passes[ticks], true
		})
	}
	r.board.place(blocker, "done", "", false)
	r.board.block(answered, []string{})
	tick("tick-after-the-blocker-closed")
	testwait.Eventually(t, "the answered root that holds no slot held back by provider capacity", func() bool {
		hold := readCapacityLiveHold(t, r)
		return hold != nil && hold.HeldAdmissions == 1
	})
	wakes := readCapacityLiveHold(t, r).HeldWakes
	checkCapacityLiveStateCommand(t, r, legion, until, wakes, 1, cause)

	if pass := tick("tick-without-a-fresh-read"); pass["capacityHeld"] != float64(1) {
		t.Fatalf("the pass of a controller tick with no fresh read of %s during the hold = %v; want the answered root it did not judge again still counted",
			answered, pass)
	}
	if hold := readCapacityLiveHold(t, r); hold == nil || hold.HeldAdmissions != 1 {
		t.Fatalf("after a controller tick with no fresh read of %s during the hold, state shows %+v; want the answered root still counted", answered, hold)
	}
	checkCapacityLiveStateCommand(t, r, legion, until, wakes, 1, cause)
	if slots := capacityLiveSlots(t, r, []string{answered}); len(slots) != 0 {
		t.Fatalf("the hold until %s admitted the answered root %s: %v", until, answered, slots)
	}
}

func seedCapacityAnsweredRoot(t *testing.T, r *pacingLive, key string) {
	t.Helper()
	answeredAt := r.origin.Add(-time.Minute)
	root := record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: r.cfg.Project, Tree: key, Title: key,
		Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U",
		LastDispatchSeq: 1, Resolved: record.Resolved{Known: true},
		Awaiting: &record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 1}, AnsweredAt: &answeredAt, AnsweredBy: record.AnsweredByAsk}}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, record.NewStore(), root, root.Phase)
		return err
	}); err != nil {
		t.Fatalf("record the answered root %s: %v", key, err)
	}
	if _, err := r.st.OpenTreeLifecycle(t.Context(), r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	r.board.place(key, "in_progress", "", true)
}
