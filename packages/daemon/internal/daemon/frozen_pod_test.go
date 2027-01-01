package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	frozenTestPod = "uid-of-the-frozen-pod"
	otherTestPod  = "uid-of-another-pod"
)

type frozenReplacerStandIn struct {
	mu       sync.Mutex
	again    *runtime.FrozenPodHolds
	replaced []string
	hold     chan struct{}
	settled  chan string
}

func (r *frozenReplacerStandIn) ReplaceFrozenPod(_ context.Context, issue, podUID string) (*runtime.FrozenPodHolds, error) {
	r.mu.Lock()
	r.replaced = append(r.replaced, issue+" "+podUID)
	again, hold := r.again, r.hold
	r.mu.Unlock()
	if hold != nil {
		<-hold
	}
	return again, nil
}

func (r *frozenReplacerStandIn) FrozenAgainSettled(_ context.Context, issue, podUID string) error {
	r.settled <- issue + " " + podUID
	return nil
}

func (r *frozenReplacerStandIn) LauncherMissed(context.Context, runtime.Locator) bool {
	return false
}

func (r *frozenReplacerStandIn) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.replaced)
}

type frozenRig struct {
	t        *testing.T
	pool     *store.Pool
	st       *store.Store
	sup      *supervisor
	w        *workflowRuntime
	alerts   *fleetalert.Writer
	logs     *syncBuffer
	replacer *frozenReplacerStandIn
	pods     *frozenPods
}

func newFrozenRig(t *testing.T) *frozenRig {
	t.Helper()
	r := &frozenRig{t: t, pool: isolatedOutboxPool(t), logs: &syncBuffer{}, replacer: &frozenReplacerStandIn{settled: make(chan string, 4)}}
	records := record.NewStore()
	noticeTree(t, r.pool, records, false)
	r.st = outboxTreeStore(t, r.pool, "LEGION-1")
	r.sup, _ = newOutboxSupervisor(t, "legion", t.TempDir())
	r.sup.store, r.sup.deps.Store = r.st, r.st
	r.sup.deps.StopRow, r.sup.deps.LiftStop = outboxStopRow(r.st), r.st.LiftClaimStop
	r.alerts = fleetalert.New(slog.New(slog.NewJSONHandler(r.logs, nil)), "LEGION")
	r.w = &workflowRuntime{pool: r.pool, records: records, projectID: "legion", dispatchProject: "LEGION", stateDir: t.TempDir(),
		log: quietLogger(), readied: newWakeSet[claim.Token]()}
	r.w.attach(&supervision{supervisor: r.sup, log: quietLogger(), alerts: r.alerts})
	r.restartWatch()
	return r
}

func (r *frozenRig) restartWatch() {
	r.pods = &frozenPods{}
	r.pods.bind(&supervision{supervisor: r.sup, log: quietLogger(), alerts: r.alerts}, r.replacer, r.w)
}

func (r *frozenRig) agent(issue string, role claim.Role, state supervise.ClaimState, pod string) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue, Role: role, TreeEpoch: 1, State: state}
	if pod != "" {
		locator := frozenLocator(token, pod)
		c.Generation, c.ServingGeneration, c.Locator, c.Session, c.SessionFile = 1, 1, &locator, "ses-"+string(token), "/tmp/"+string(token)+".jsonl"
		c.PluginContract = r.sup.deps.PluginContract
	}
	if _, err := r.st.PutClaim(r.t.Context(), c); err != nil {
		r.t.Fatalf("seed %s: %v", token, err)
	}
	if _, err := r.sup.restore(r.t.Context(), []supervise.Claim{c}); err != nil {
		r.t.Fatalf("restore %s: %v", token, err)
	}
	return token
}

func frozenLocator(token claim.Token, pod string) runtime.Locator {
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-" + strings.ToLower(string(token)), PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: 1}}
}

func (r *frozenRig) quiet() {
	r.t.Helper()
	testwait.Eventually(r.t, "the work on the frozen pod to end", func() bool {
		r.pods.mu.Lock()
		defer r.pods.mu.Unlock()
		return len(r.pods.busy) == 0
	})
}

func (r *frozenRig) told() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), "select issue || ' ' || kind from outbox order by id")
	if err != nil {
		r.t.Fatal(err)
	}
	told, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	return told
}

func (r *frozenRig) wantTold(when string, want ...string) {
	r.t.Helper()
	r.quiet()
	if told := r.told(); !slices.Equal(told, want) {
		r.t.Fatalf("%s the queued messages are %q, want %q", when, told, want)
	}
}

func (r *frozenRig) claimOf(token claim.Token) supervise.Claim {
	r.t.Helper()
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("no machine for %s", token)
	}
	m.Wait()
	return m.Claim()
}

func frozenHolds(again bool) runtime.FrozenPodHolds {
	holds := runtime.FrozenPodHolds{Namespace: "legion", Sandbox: "legion-legion-legion-2", PodUID: frozenTestPod, Node: "node-7", Mark: "legion.dev/frozen-pod", Again: again}
	if again {
		holds.Mark = "legion.dev/frozen-pod-again"
	}
	return holds
}

func TestAFrozenPodThatHoldsItsIssueIsToldToTheNearestArchitectInAnotherPod(t *testing.T) {
	t.Parallel()
	type architect struct {
		issue string
		state supervise.ClaimState
		pod   string
	}
	for _, tc := range []struct {
		name       string
		issue      string
		architects []architect
		reader     string
	}{
		{"its own architect runs in another pod", "LEGION-2", []architect{{"LEGION-2", supervise.StateIdle, otherTestPod}, {"LEGION-1", supervise.StateIdle, otherTestPod}}, "LEGION-2"},
		{"its own architect was in the frozen pod", "LEGION-2", []architect{{"LEGION-2", supervise.StateIdle, frozenTestPod}, {"LEGION-1", supervise.StateIdle, otherTestPod}}, "LEGION-1"},
		{"it has no architect", "LEGION-3", []architect{{"LEGION-2", supervise.StateWorking, otherTestPod}, {"LEGION-1", supervise.StateIdle, otherTestPod}}, "LEGION-2"},
		{"the architect above does not run", "LEGION-3", []architect{{"LEGION-2", supervise.StateQueued, ""}, {"LEGION-1", supervise.StateIdle, otherTestPod}}, "LEGION-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newFrozenRig(t)
			for _, a := range tc.architects {
				r.agent(a.issue, claim.RoleArchitect, a.state, a.pod)
			}
			before := r.told()

			r.pods.holds(tc.issue, frozenHolds(false))

			r.wantTold("after the pod held a start back", append(before, tc.reader+" notice")...)
			notices := noticesOfKind(t, r.pool, tc.reader, record.MessageRefusedNotice)
			if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
				t.Fatalf("the notices of %s are %+v, want one for its architect", tc.reader, notices)
			}
			for _, word := range []string{tc.issue, frozenTestPod, "node-7", "still there", "kubectl annotate sandboxes.agents.x-k8s.io -n legion legion-legion-legion-2 legion.dev/frozen-pod-"} {
				if !strings.Contains(notices[0].Reason, word) {
					t.Errorf("the notice does not say %q: %s", word, notices[0].Reason)
				}
			}
			r.pods.holds(tc.issue, frozenHolds(false))
			r.wantTold("after a second start was held back", append(before, tc.reader+" notice")...)
			r.restartWatch()
			r.pods.holds(tc.issue, frozenHolds(false))
			r.wantTold("after a restart of the daemon", append(before, tc.reader+" notice")...)
			if opened := loggedLines(t, r.logs.String(), fleetalert.Prefix); len(opened) != 0 {
				t.Errorf("an alert opened although an architect was told: %v", opened)
			}
		})
	}
}

func TestTheFrozenPodOfARootIsToldOnItsIssueAndByOneAlertUntilItsArchitectIsBack(t *testing.T) {
	t.Parallel()
	r := newFrozenRig(t)
	architect := r.agent("LEGION-1", claim.RoleArchitect, supervise.StateIdle, frozenTestPod)
	r.agent("LEGION-2", claim.RoleArchitect, supervise.StateIdle, otherTestPod)
	holds := frozenHolds(false)
	holds.Gone = true
	before := r.told()

	r.pods.holds("LEGION-1", holds)
	r.wantTold("after the root's pod held a start back", append(before, "LEGION-1 "+string(record.OutboxKindDispatchMessage))...)
	r.restartWatch()
	r.pods.holds("LEGION-1", holds)
	r.wantTold("after a restart of the daemon", append(before, "LEGION-1 "+string(record.OutboxKindDispatchMessage))...)

	var payload []byte
	if err := r.pool.QueryRow(t.Context(), "select payload from outbox where kind = $1", string(record.OutboxKindDispatchMessage)).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var post record.MessagePost
	if err := json.Unmarshal(payload, &post); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(post.Body, "nothing proves that its processes ended") || !strings.Contains(post.Body, "node-7") {
		t.Errorf("the comment does not say what happened and what to do: %s", post.Body)
	}
	opened := loggedLines(t, r.logs.String(), fleetalert.Prefix)
	if len(opened) != 1 || opened[0]["claim"] != string(architect) || opened[0]["issue"] != "LEGION-1" || opened[0]["pod"] != frozenTestPod || opened[0]["node"] != "node-7" {
		t.Fatalf("the alerts are %v, want one for %s that names the issue, the pod and the node", opened, architect)
	}

	r.w.claimReady(supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleImplementer), Role: claim.RoleImplementer})
	if r.alerts.Open(fleetalert.ClaimRelaunchRefused, string(architect)) {
		t.Fatal("the alert closed when another agent was ready, want it open until the architect is back")
	}
	r.w.claimReady(supervise.Claim{Token: architect, Role: claim.RoleArchitect})
	if !r.alerts.Open(fleetalert.ClaimRelaunchRefused, string(architect)) {
		t.Fatal("the alert is still open after the architect was ready again")
	}
}

func TestASecondFrozenPodStopsItsAgentsAndTellsHowToStartThem(t *testing.T) {
	t.Parallel()
	r := newFrozenRig(t)
	r.agent("LEGION-1", claim.RoleArchitect, supervise.StateIdle, otherTestPod)
	implementer := r.agent("LEGION-2", claim.RoleImplementer, supervise.StateWorking, frozenTestPod)
	tester := r.agent("LEGION-2", claim.RoleTester, supervise.StateIdle, frozenTestPod)
	reviewer := r.agent("LEGION-2", claim.RoleReviewer, supervise.StateIdle, otherTestPod)
	planner := r.agent("LEGION-2", claim.RolePlanner, supervise.StateQueued, "")
	again := frozenHolds(true)
	r.replacer.again = &again
	frozen := runtime.Observation{Locator: frozenLocator(implementer, frozenTestPod), Kind: runtime.Alive, Frozen: true}
	before := len(noticesOfKind(t, r.pool, "LEGION-1", record.MessageRefusedNotice))

	r.pods.seen(frozen)

	if settled := testwait.Receive(t, "the mark of the second freeze to be settled", r.replacer.settled); settled != "LEGION-2 "+frozenTestPod {
		t.Fatalf("settled %s", settled)
	}
	r.quiet()
	for token, want := range map[claim.Token]bool{implementer: true, tester: true, reviewer: false, planner: false} {
		c := r.claimOf(token)
		if c.StopHolds() != want {
			t.Errorf("a stop holds %s: %t, want %t", token, c.StopHolds(), want)
		}
		if want && (c.EndCause.By != string(supervise.AskedByDaemon) || c.EndCause.Reason != frozenAgainHold) {
			t.Errorf("%s ended with %+v, want the daemon's stop to say %q", token, c.EndCause, frozenAgainHold)
		}
	}
	notices := noticesOfKind(t, r.pool, "LEGION-1", record.MessageRefusedNotice)
	if len(notices) != before+1 {
		t.Fatalf("the architect above has %d notices, want one more than %d", len(notices), before)
	}
	for token, want := range map[claim.Token]bool{implementer: true, tester: true, reviewer: false, planner: false} {
		if text := notices[before].Reason; strings.Contains(text, "legion claims retry --claim "+string(token)+"\n") != want {
			t.Errorf("the notice names the command to start %s: %t, want %t: %s", token, !want, want, text)
		}
	}

	m, _ := r.sup.Machine(implementer)
	if err := m.LiftHold(t.Context(), supervise.AskedByController); !errors.As(err, new(*supervise.RefusedError)) {
		t.Fatalf("the controller's start of %s = %v, want it refused", implementer, err)
	}
	if err := m.LiftHold(t.Context(), supervise.AskedByOperator); err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(t.Context(), supervise.RequestRetry{Claim: implementer}); err != nil {
		t.Fatalf("a person starts %s: %v", implementer, err)
	}
	r.restartWatch()
	r.pods.holds("LEGION-2", again)
	testwait.Receive(t, "the mark to be settled after a restart of the daemon", r.replacer.settled)
	r.quiet()
	if r.claimOf(implementer).StopHolds() {
		t.Error("the restarted daemon stopped the agent that a person had started")
	}
	if notices := noticesOfKind(t, r.pool, "LEGION-1", record.MessageRefusedNotice); len(notices) != before+1 {
		t.Errorf("the architect above has %d notices after the restart, want no second one", len(notices))
	}
}

func TestOnlyAFrozenPodOfAnIssueIsReplacedAndOnlyOnceAtATime(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-2", claim.RoleImplementer)
	frozen := runtime.Observation{Locator: frozenLocator(token, frozenTestPod), Kind: runtime.Alive, Frozen: true}
	healthy := frozen
	healthy.Frozen = false
	controller := runtime.Observation{Locator: frozenLocator(claim.ControllerToken("legion"), otherTestPod), Kind: runtime.Alive, Frozen: true}

	var none *frozenPods
	none.seen(frozen)
	(&frozenPods{}).seen(frozen)

	replacer := &frozenReplacerStandIn{hold: make(chan struct{}), settled: make(chan string, 1)}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	pods := &frozenPods{}
	pods.bind(&supervision{supervisor: sup, log: quietLogger()}, replacer, nil)
	pods.seen(healthy)
	pods.seen(controller)
	pods.seen(frozen)
	pods.seen(frozen)
	testwait.Eventually(t, "the replacement of the frozen pod", func() bool { return len(replacer.calls()) != 0 })
	close(replacer.hold)
	testwait.Eventually(t, "the replacement to end", func() bool {
		pods.mu.Lock()
		defer pods.mu.Unlock()
		return len(pods.busy) == 0
	})
	if calls := replacer.calls(); !slices.Equal(calls, []string{"LEGION-2 " + frozenTestPod}) {
		t.Fatalf("the replaced pods are %q, want the frozen pod of the issue once", calls)
	}
}

func TestAStartThatAFrozenPodHoldsIsTriedAgainAfterThirtySecondsBesideALongerWait(t *testing.T) {
	t.Parallel()
	w := &workflowRuntime{dispatchProject: "LEGION", log: quietLogger(), issueReconcileWake: make(chan struct{}, 1)}
	w.taskIssues = &taskIssueQueue{work: w, issues: map[string]*pendingTaskIssue{"LEGION-9": {count: 2}}}
	var mu sync.Mutex
	var wait time.Duration
	at, fire := time.Unix(1_800_000_000, 0), make(chan time.Time)
	w.recheckAfter = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		defer mu.Unlock()
		wait = d
		return fire
	}
	loop, stop := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.runIssueReconciliation(loop, nil, func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return at
		})
	}()
	t.Cleanup(func() { stop(); <-ended })
	wants := func(want time.Duration) {
		t.Helper()
		testwait.Until(t, "a wait of "+want.String()+" before the next try", func() (struct{}, bool) {
			mu.Lock()
			defer mu.Unlock()
			return struct{}{}, wait == want
		})
	}
	hint := intake.IssueHint{Issue: "LEGION-9", Revision: 1}
	w.taskIssues.deferRead(hint)
	for spacing := 30 * time.Second; spacing < 8*time.Minute; spacing *= 2 {
		wants(spacing)
		mu.Lock()
		at, wait = at.Add(spacing), 0
		now := at
		mu.Unlock()
		fire <- now
	}
	wants(8 * time.Minute)
	w.taskIssues.deferFrozen(hint)
	wants(30 * time.Second)
}
