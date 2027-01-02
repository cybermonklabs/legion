package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wakepace"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

type priorityWakeRig struct {
	t        *testing.T
	pool     *store.Pool
	st       *store.Store
	records  record.Store
	stateDir string
	clock    *waveClock
	rt       *waveRuntime
	sup      *supervisor
	runner   *outbox
	logged   *syncBuffer
	issue    int
}

func newPriorityWakeRig(t *testing.T) *priorityWakeRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	r := &priorityWakeRig{t: t, pool: pool, st: outboxTreeStore(t, pool), records: record.NewStore(), stateDir: t.TempDir()}
	r.open()
	return r
}

func (r *priorityWakeRig) open() {
	r.clock = &waveClock{now: wakeOrigin}
	r.rt, r.logged = newWaveRuntime(r.clock), &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(r.logged, nil))
	sup := newSupervisor(r.t.Context(), r.st, "legion", "LEGION", r.t.TempDir(), log)
	sup.deps = supervise.Deps{
		Runtime: r.rt, Conns: fake.NewConns(), Store: r.st, Specs: outboxSpecs{}, Clock: r.clock, Log: log,
		Limits:         supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 3},
		PluginContract: 24,
		RefreshGate:    supervise.NewRefreshGate(0),
		Timeouts:       supervise.Timeouts{Boot: time.Hour, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Hour, Stop: time.Second, LaunchBackoff: time.Millisecond},
		WakePace:       wakePaceOf(wakepace.New(testWakeRate, testWakeBurst, nil), r.clock),
	}
	r.sup = sup
	r.t.Cleanup(sup.stop)
	r.runner = &outbox{log: log, pool: r.pool, records: r.records, supervisor: sup, trees: r.st,
		project: "legion", dispatchProject: "LEGION", now: r.clock.Now, tokens: outboxTokens{}, stateDir: r.stateDir,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now,
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}}}
	if _, out := sup.deps.WakePace.Pacer.Join(wakepace.Second).Let(); !out {
		r.t.Fatal("the fresh bucket did not let its burst out")
	}
}

func (r *priorityWakeRig) seed(state supervise.ClaimState) supervise.Claim {
	r.t.Helper()
	return r.seedRole(state, claim.RoleImplementer)
}

func (r *priorityWakeRig) seedRole(state supervise.ClaimState, role claim.Role) supervise.Claim {
	r.t.Helper()
	r.issue++
	issue := fmt.Sprintf("LEGION-%d", r.issue)
	token := mustClaimToken(r.t, issue, role)
	putOutboxIssue(r.t, r.pool, r.records, record.Issue{Key: issue, Tree: issue, Project: "LEGION", Title: issue,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "U"})
	if _, err := r.st.OpenTreeLifecycle(r.t.Context(), "legion", issue, "workflow"); err != nil {
		r.t.Fatal(err)
	}
	c := liveClaim(r.issue, token, r.sup.deps.PluginContract)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, "legion", issue, issue, role
	c.State, c.ServingGeneration = state, 1
	if state == supervise.StateQueued || state == supervise.StateLaunching {
		c.Locator = nil
	}
	if _, _, err := createPinnedForTest(r.t, r.sup, r.t.Context(), c); err != nil {
		r.t.Fatal(err)
	}
	return c
}

func (r *priorityWakeRig) start(kind string) supervise.Claim {
	r.t.Helper()
	c := r.seed(supervise.StateQueued)
	r.runStart(c, kind)
	return c
}

func (r *priorityWakeRig) runStart(c supervise.Claim, kind string) record.OutboxRow {
	r.t.Helper()
	var id int64
	if _, err := fmt.Sscanf(c.Issue, "LEGION-%d", &id); err != nil {
		r.t.Fatalf("read the number of issue %s: %v", c.Issue, err)
	}
	row := mustOutboxRow(r.t, c.Issue, record.SuperviseRequest{Op: "start", Tree: c.Tree, Role: c.Role,
		Generation: 1, WakeKind: kind}, r.clock.Now())
	row.ID, row.CreatedAt = id, r.clock.Now()
	if err := r.runner.execute(r.t.Context(), row); err != nil {
		r.t.Fatalf("execute %s start of %s: %v", kind, c.Token, err)
	}
	return row
}

func (r *priorityWakeRig) wave(n int, kind string) []claim.Token {
	r.t.Helper()
	tokens := make([]claim.Token, 0, n)
	for range n {
		tokens = append(tokens, r.start(kind).Token)
	}
	return tokens
}

func (r *priorityWakeRig) report(c supervise.Claim, kind string) {
	r.t.Helper()
	pods, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		r.t.Fatal(err)
	}
	w := &workflowRuntime{}
	w.outboxWake.Store(r.runner)
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Pods: pods, MessageMarked: w.messageMarked, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)
	session, role, topic := "", string(c.Token), ""
	switch kind {
	case intake.ListenerWakeAgent, intake.ListenerWakeReady:
		session, role = c.Session, ""
	case intake.ListenerWakeFollowed:
		session, role, topic = c.Session, "", "notifications.team.x"
	}
	if _, err := intake.ApplyFact(r.t.Context(), r.pool, "listener", "report-wake", intake.ListenerWake{
		Kind: kind, Session: session, Role: role, Topic: topic, At: r.clock.Now(), Report: "report-wake",
	}, engine); err != nil {
		r.t.Fatal(err)
	}
	fence := make(chan struct{})
	r.sup.drained(c.Token, fence)
	testwait.Receive(r.t, "supervision to drain the listener report", fence)
}

func (r *priorityWakeRig) observe(c supervise.Claim, displaced bool) {
	r.t.Helper()
	m, _ := r.sup.Machine(c.Token)
	if err := m.Handle(r.t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: displaced, OutOfMemory: !displaced,
	}}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *priorityWakeRig) run(n int) []waveLaunch {
	r.t.Helper()
	for i := 0; len(r.rt.launches()) < n && i < n+1; i++ {
		if !r.clock.fireNext() {
			break
		}
	}
	got := r.rt.launches()
	if len(got) != n {
		r.t.Fatalf("got %d launches, want %d: %v", len(got), n, got)
	}
	return got
}

func wantWakeOrder(t *testing.T, launches []waveLaunch, want []claim.Token) {
	t.Helper()
	got := make([]claim.Token, 0, len(launches))
	for _, launch := range launches {
		got = append(got, launch.claim)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("launch order = %v; want %v", got, want)
	}
}

func TestAMessageWakeGoesAheadOfTheRuleResumesItFindsQueued(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	other := r.wave(20, pods.WakeChecks)
	message := r.start(pods.WakeRoleMessage).Token
	launches := r.run(21)
	wantWakeOrder(t, launches, append([]claim.Token{message}, other...))
	if at := launches[0].at; !at.Equal(wakeOrigin.Add(testWakeInterval)) {
		t.Fatalf("message ran at %s; want the earliest held turn", at)
	}
}

func TestAFollowedTopicWakeGoesAheadOfTheRuleResumesItFindsQueued(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	other := r.wave(20, pods.WakeChecks)
	message := r.start(pods.WakeFollowedTopic).Token
	launches := r.run(21)
	wantWakeOrder(t, launches, append([]claim.Token{message}, other...))
	if at := launches[0].at; !at.Equal(wakeOrigin.Add(testWakeInterval)) {
		t.Fatalf("message ran at %s; want the earliest held turn", at)
	}
}

func TestAListenerReportMarksAWaitingWake(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	other := r.wave(3, pods.WakeChecks)
	waiting := r.start(pods.WakeChecks)
	r.report(waiting, intake.ListenerWakeAgent)
	wantWakeOrder(t, r.run(4), append([]claim.Token{waiting.Token}, other...))
}

func TestAFollowedTopicReportMarksAWaitingWake(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	other := r.wave(3, pods.WakeChecks)
	waiting := r.start(pods.WakeChecks)
	r.report(waiting, intake.ListenerWakeFollowed)
	wantWakeOrder(t, r.run(4), append([]claim.Token{waiting.Token}, other...))
}

func TestAReportThatMessagesReachASessionAgainMarksNoWake(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	other := r.wave(3, pods.WakeChecks)
	waiting := r.start(pods.WakeChecks)
	r.report(waiting, intake.ListenerWakeReady)
	wantWakeOrder(t, r.run(4), append(other, waiting.Token))
}

func TestMessageWakesKeepTheirOrderTheShareAndTheRate(t *testing.T) {
	t.Parallel()
	t.Run("share", func(t *testing.T) {
		r := newPriorityWakeRig(t)
		other := r.wave(20, pods.WakeChecks)
		message := r.wave(8, pods.WakeRoleMessage)
		want := slices.Concat(message[:3], other[:1], message[3:6], other[1:2], message[6:], other[2:])
		wantWakeOrder(t, r.run(28), want)
	})
	t.Run("refill", func(t *testing.T) {
		r := newPriorityWakeRig(t)
		message := r.wave(13, pods.WakeAgentMessage)
		wantWakeOrder(t, r.run(10), message[:10])
		other := r.wave(3, pods.WakeChecks)
		want := slices.Concat(message[:10], other[:1], message[10:], other[1:])
		wantWakeOrder(t, r.run(16), want)
	})
	t.Run("interval", func(t *testing.T) {
		r := newPriorityWakeRig(t)
		r.wave(20, pods.WakeChecks)
		r.wave(8, pods.WakeRoleMessage)
		launches := r.run(28)
		for i := 1; i < len(launches); i++ {
			if gap := launches[i].at.Sub(launches[i-1].at); gap < testWakeInterval {
				t.Fatalf("launches %s and %s were %s apart; want at least %s", launches[i-1].claim, launches[i].claim, gap, testWakeInterval)
			}
		}
	})
}

func (r *priorityWakeRig) restart(older, priority claim.Token) {
	r.t.Helper()
	r.bootOwing(owedWork{older, wakeOrigin.Add(-time.Hour)}, owedWork{priority, wakeOrigin.Add(-time.Minute)})
	wantWakeOrder(r.t, r.run(2), []claim.Token{priority, older})
	if line, ok := wakeLineOf(r.t, r.logged, priority); !ok || line["queue"] != "message" {
		r.t.Fatalf("the restart's first launch wrote %v; want the first queue", line)
	}
}

func TestARestartKeepsTheMessageMark(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	older := r.start(pods.WakeChecks)
	message := r.seed(supervise.StateQueued)
	r.runStart(message, pods.WakeRoleMessage)
	r.restart(older.Token, message.Token)
}

func TestARestartKeepsAReportedMark(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	older := r.start(pods.WakeChecks)
	unfinished := r.seed(supervise.StateLaunching)
	r.report(unfinished, intake.ListenerWakeRole)
	r.restart(older.Token, unfinished.Token)
}

func TestARetriedMessageStartAfterATurnMarksNothingThatStands(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	c := r.seed(supervise.StateIdle)
	row := r.runStart(c, pods.WakeRoleMessage)
	m, _ := r.sup.Machine(c.Token)
	if got := m.Claim(); !got.MessageMarked() {
		t.Fatalf("the start left %s marked at %s; want a mark that stands before the role's turn", c.Token, got.MessageMarkAt)
	}
	r.clock.advance(time.Second)
	if err := m.Handle(t.Context(), supervise.StreamTurnStart{Claim: c.Token}); err != nil {
		t.Fatal(err)
	}
	r.clock.advance(time.Second)
	if err := r.runner.execute(t.Context(), row); err != nil {
		t.Fatalf("run the start row again: %v", err)
	}
	claims, err := snapshotClaims(t.Context(), r.st, "legion")
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]supervise.Claim{"in the machine": m.Claim()}
	for _, stored := range claims {
		if stored.Token == c.Token {
			held["in the store"] = stored
		}
	}
	if len(held) != 2 {
		t.Fatalf("the store holds no claim %s", c.Token)
	}
	for where, got := range held {
		if got.MessageMarked() {
			t.Fatalf("%s, the retried start left %s marked at %s after its turn at %s; want no mark that stands",
				where, c.Token, got.MessageMarkAt, got.LastTurnStart)
		}
	}
	other := r.wave(3, pods.WakeChecks)
	r.observe(c, true)
	wantWakeOrder(t, r.run(4), append(other, c.Token))
}

func TestADeathRelaunchGoesAheadOfDisplacedRelaunches(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	var displaced []claim.Token
	for range 20 {
		c := r.seed(supervise.StateWorking)
		r.observe(c, true)
		displaced = append(displaced, c.Token)
	}
	dead := r.seed(supervise.StateWorking)
	r.observe(dead, false)
	launches := r.run(21)
	wantWakeOrder(t, launches, append([]claim.Token{dead.Token}, displaced...))
	if !launches[0].at.Equal(wakeOrigin.Add(testWakeInterval)) {
		t.Fatalf("charged relaunch ran at %s; want the earliest held turn", launches[0].at)
	}
	for _, token := range displaced {
		if line, ok := wakeLineOf(t, r.logged, token); !ok || line["queue"] != "other" {
			t.Fatalf("displaced relaunch of %s wrote %v; want the other queue", token, line)
		}
	}
}

func TestARestartKeepsTheDeathRelaunchInTheFirstQueue(t *testing.T) {
	t.Parallel()
	r := newPriorityWakeRig(t)
	older := r.start(pods.WakeChecks)
	dead := r.seed(supervise.StateWorking)
	r.observe(dead, false)
	r.restart(older.Token, dead.Token)
}
