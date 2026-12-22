package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// memoryGuardIssue is the issue whose pod's guard reports the kills below.
const memoryGuardIssue = "LEGION-209"

// memoryGuardKill is one kill of memoryGuardIssue's pod, as its launcher reports it.
func memoryGuardKill() shimwire.LauncherMemoryKill {
	return shimwire.LauncherMemoryKill{Guard: "guard-7f3a", Sequence: 3, PID: 4242, Executable: "python3",
		SizeBytes: 851862979, ReadingBytes: 3360811909, CounterBytes: 3500000000, LimitBytes: 4 << 30,
		At: time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC)}
}

// roleMessageRows is every role message the outbox holds for issue, oldest first.
func roleMessageRows(t *testing.T, pool *store.Pool, issue string) []record.OutboxRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox
		where kind = $1 and issue = $2 order by id`, string(record.OutboxKindRoleMessage), issue)
	if err != nil {
		t.Fatalf("read the role messages of %s: %v", issue, err)
	}
	defer rows.Close()
	var held []record.OutboxRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan a role message of %s: %v", issue, err)
		}
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the role messages of %s: %v", issue, err)
	}
	return held
}

// boundMemoryGuardKills is a holder bound to a workflow over an isolated outbox pool that records
// memoryGuardIssue in testing, and the claim token of that issue's tester.
func boundMemoryGuardKills(t *testing.T) (*store.Pool, *memoryGuardKills, claim.Token) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: memoryGuardIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: memoryGuardIssue, Project: "LEGION", Title: memoryGuardIssue, Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true})
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	kills := &memoryGuardKills{}
	kills.bind(pool, []intake.Handler{engine})
	token, err := claim.NewToken("legion", memoryGuardIssue, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	return pool, kills, token
}

// appliedMemoryGuardKills is how many facts the launcher source applied under eventID.
func appliedMemoryGuardKills(t *testing.T, pool *store.Pool, eventID string) int {
	t.Helper()
	var applied int
	if err := pool.QueryRow(context.Background(), `select count(*) from processed_events where source = 'launcher' and event_id = $1`,
		eventID).Scan(&applied); err != nil {
		t.Fatalf("read the applied facts: %v", err)
	}
	return applied
}

// memoryGuardNoteRunner is an outbox over pool that runs a kill's note to token, the tester of
// memoryGuardIssue, with the publisher it answers. The note goes through the notice core, which
// publishes it to a role that holds its session, so the tester's claim works on a session of its
// own, as the role whose connection reported the kill does. A publish its holder answered leaves
// the row waiting for Envoy's receipt.
func memoryGuardNoteRunner(t *testing.T, pool *store.Pool, token claim.Token) (*outbox, *outboxPublisher) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: memoryGuardIssue,
		Issue: memoryGuardIssue, Role: claim.RoleTester, State: supervise.StateWorking, Session: "ses_tester"}, ""); err != nil {
		t.Fatalf("create the tester's claim: %v", err)
	}
	publisher := &outboxPublisher{}
	return &outbox{log: quietLogger(), pool: pool, records: record.NewStore(), supervisor: sup, notices: publisher,
		project: "legion", dispatchProject: "LEGION", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}, publisher
}

// The holder applies a kill as one fact under the kill's own identity, so the same report sent
// twice is one fact and one note; the note's row, run by the outbox's role message executor, is
// published once, to the role topic of the role whose connection reported the kill, and to no
// other topic.
func TestMemoryGuardAKillReportedTwiceIsOneNoteOnTheReportingRolesTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, kills, token := boundMemoryGuardKills(t)
	report := memoryGuardKill()

	for range 2 {
		if err := kills.killed(ctx, memoryGuardIssue, token, "pod-209", report); err != nil {
			t.Fatalf("apply the kill: %v", err)
		}
	}

	if applied := appliedMemoryGuardKills(t, pool, "memory-guard-kill:guard-7f3a:3"); applied != 1 {
		t.Fatalf("the kill is applied as %d facts under memory-guard-kill:guard-7f3a:3, want one", applied)
	}

	rows := roleMessageRows(t, pool, memoryGuardIssue)
	if len(rows) != 1 {
		t.Fatalf("the outbox holds %d role messages of %s, want the one note of the one kill", len(rows), memoryGuardIssue)
	}

	runner, publisher := memoryGuardNoteRunner(t, pool, token)
	if err := runner.execute(ctx, rows[0]); err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("run the note's row: %v", err)
	}
	const topic = "notifications.role.legion-legion-legion-209-tester"
	if topic != notify.RoleTopicPrefix+string(token) {
		t.Fatalf("the tester's topic is %q, want %q", notify.RoleTopicPrefix+string(token), topic)
	}
	if got := publisher.topics(); !slices.Equal(got, []string{topic}) {
		t.Fatalf("the note was published to %q, want once to %q alone", got, topic)
	}
	message := publisher.publishes()[0].message
	for _, part := range []string{"SIGKILL", "`python3` (pid 4242)", "812.40 MiB", "3.13 GiB", "4.00 GiB"} {
		if !strings.Contains(message, part) {
			t.Fatalf("the note %q does not name %q", message, part)
		}
	}

	// The guard's next kill is another fact, and another note.
	next := report
	next.Sequence = 4
	if err := kills.killed(ctx, memoryGuardIssue, token, "pod-209", next); err != nil {
		t.Fatalf("apply the next kill: %v", err)
	}
	if rows := roleMessageRows(t, pool, memoryGuardIssue); len(rows) != 2 {
		t.Fatalf("the outbox holds %d role messages of %s after the guard's next kill, want two", len(rows), memoryGuardIssue)
	}
}

// The holder applies a kill of the controller's pod as one fact under the kill's own identity, so
// the same report sent twice is one fact and one controller notice; the outbox's run publishes
// that notice once, to the controller's role topic while the registered controller session holds
// the role live, as `memory-guard-kill on LEGION`, and to no other topic. The notice's reason is
// the guard's note whole: the process, its pid, its size, the pod's reading and the limit, then
// the advice, with no pointer to the controller's skill, which has no section for this notice
// (dispatch://INFRA-3368/ask/aa99c6ba-8a58-4830-998c-7f8102f65dd0).
func TestMemoryGuardAControllerKillReportedTwiceIsOneNoticeOnTheControllersRoleTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	kills := &memoryGuardKills{}
	kills.bind(pool, []intake.Handler{engine})
	token := claim.ControllerToken("legion")
	report := memoryGuardKill()
	report.Guard = "guard-c0de"

	for range 2 {
		if err := kills.controllerKilled(ctx, token, "pod-controller", report); err != nil {
			t.Fatalf("apply the controller's kill: %v", err)
		}
	}

	if applied := appliedMemoryGuardKills(t, pool, "memory-guard-kill:guard-c0de:3"); applied != 1 {
		t.Fatalf("the kill is applied as %d facts under memory-guard-kill:guard-c0de:3, want one", applied)
	}

	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &outboxPublisher{}
	publisher.holds(legionController, "ses_controller")
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	for run := range 2 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
	}
	const topic = controllerRoleTopic
	published := publisher.publishes()
	if len(published) != 1 || published[0].topic != topic || published[0].message != "memory-guard-kill on LEGION" {
		t.Fatalf("published %+v, want one notice on %s as memory-guard-kill on LEGION", published, topic)
	}
	notice, ok := published[0].payload.(record.Notice)
	if !ok || notice.Kind != record.MemoryGuardKillNotice || notice.Role != claim.RoleController {
		t.Fatalf("the published payload is %#v, want a memory-guard-kill notice of the controller", published[0].payload)
	}
	const reason = "The launcher's memory guard stopped one of your processes with SIGKILL because your pod was near its memory limit: " +
		"`python3` (pid 4242) held 812.40 MiB of anonymous memory while the pod's anonymous memory read 3.13 GiB of its 4.00 GiB limit. " +
		"Your session and the pod's other processes go on. " +
		"Do not run the same program again unchanged: bound its output (a page, a limit, a stream), " +
		"or send heavy work where your deployment's instructions say."
	if notice.Reason != reason {
		t.Fatalf("the notice's reason is %q, want %q", notice.Reason, reason)
	}
}

// A holder the boot never bound refuses a kill of the controller's pod as it refuses an issue
// pod's, so the runtime logs the failed attempt while it retains the report for retry.
func TestMemoryGuardAnUnboundHolderRefusesEveryControllerKill(t *testing.T) {
	t.Parallel()
	err := (&memoryGuardKills{}).controllerKilled(context.Background(), claim.ControllerToken("legion"), "pod-controller", memoryGuardKill())
	if !errors.Is(err, errMemoryGuardKillsUnbound) {
		t.Fatalf("controllerKilled = %v, want errMemoryGuardKillsUnbound", err)
	}
}

// A kill the pod's kernel made reaches the workflow through the same holder, with its cause: it is
// applied once under the same identity a guard's kill is, memory-guard-kill:<guard>:<sequence>,
// and the role is told the kernel's note rather than the guard's.
func TestMemoryGuardAKernelKillReachesIntakeWithItsCauseUnderTheSameEventID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, kills, token := boundMemoryGuardKills(t)
	report := memoryGuardKill()
	report.Cause = shimwire.MemoryKillCauseKernel

	if err := kills.killed(ctx, memoryGuardIssue, token, "pod-209", report); err != nil {
		t.Fatalf("apply the kill: %v", err)
	}
	if applied := appliedMemoryGuardKills(t, pool, "memory-guard-kill:guard-7f3a:3"); applied != 1 {
		t.Fatalf("the kernel's kill is applied as %d facts under memory-guard-kill:guard-7f3a:3, want one", applied)
	}
	rows := roleMessageRows(t, pool, memoryGuardIssue)
	if len(rows) != 1 {
		t.Fatalf("the outbox holds %d role messages of %s, want the one note of the one kill", len(rows), memoryGuardIssue)
	}
	runner, publisher := memoryGuardNoteRunner(t, pool, token)
	if err := runner.execute(ctx, rows[0]); err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("run the note's row: %v", err)
	}
	message := publisher.publishes()[0].message
	if !strings.HasPrefix(message, "The pod's kernel stopped one of your processes because the pod ran out of memory: `python3` (pid 4242)") ||
		strings.Contains(message, "SIGKILL") {
		t.Fatalf("the note is %q, want the kernel's note of `python3` (pid 4242), not the guard's", message)
	}
}

// A holder the boot never bound has no fact path, and says so to the runtime, which logs each
// failed attempt while it retries: a boot that skipped the bind shows in the log rather than nowhere.
func TestMemoryGuardAnUnboundHolderRefusesEveryKill(t *testing.T) {
	t.Parallel()
	err := (&memoryGuardKills{}).killed(context.Background(), memoryGuardIssue, "legion-legion-legion-209-tester", "pod-209", memoryGuardKill())
	if !errors.Is(err, errMemoryGuardKillsUnbound) {
		t.Fatalf("killed = %v, want errMemoryGuardKillsUnbound", err)
	}
}

// runtime.kubernetes.memory_guard reaches sandbox.Options each pod kind's block apart: with
// different numbers in the two, Options.MemoryGuard carries issue_pods' settings, which an issue
// pod's launchers are handed, and Options.ControllerMemoryGuard controller_pod's, which the
// controller pod's launcher is handed, neither ever the other's; a kind turned off is none, and
// leaves the other kind's settings as they were. Options.IssuePodsActPercentSet carries whether
// the file sets issue_pods' act share, by which the runtime settles the act share of an issue pod
// launcher whose hello does not say that it acts again after a give-up, with either kind on or
// off. At the defaults the issue pods' settings act at 75, with no act share set, and the
// controller pod's at 85.
func TestMemoryGuardEachPodKindsSettingsReachTheSandboxRuntime(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Project: "TEST", Projects: map[string]config.Project{"TEST": {}}}
	issue := config.MemoryGuardPodConfig{Enabled: true, ActPercent: 80, FloorPercent: 15, WaitSeconds: 8, IntervalMilliseconds: 250}
	controller := config.MemoryGuardPodConfig{Enabled: true, ActPercent: 70, FloorPercent: 20, WaitSeconds: 9, IntervalMilliseconds: 400}
	issueWire := &shimwire.LauncherMemoryGuard{ActPercent: 80, FloorPercent: 15, WaitSeconds: 8, IntervalMilliseconds: 250}
	controllerWire := &shimwire.LauncherMemoryGuard{ActPercent: 70, FloorPercent: 20, WaitSeconds: 9, IntervalMilliseconds: 400}
	off := func(g config.MemoryGuardPodConfig) config.MemoryGuardPodConfig {
		g.Enabled = false
		return g
	}
	defaults := func(act, wait int) *shimwire.LauncherMemoryGuard {
		return &shimwire.LauncherMemoryGuard{ActPercent: act, FloorPercent: 10, WaitSeconds: wait, IntervalMilliseconds: 100}
	}
	for _, tc := range []struct {
		name                      string
		guard                     config.MemoryGuardConfig
		wantIssue, wantController *shimwire.LauncherMemoryGuard
		wantActSet                bool
	}{
		{"both on", config.MemoryGuardConfig{IssuePods: issue, ControllerPod: controller, IssuePodsActPercentSet: true}, issueWire, controllerWire, true},
		{"both on with no act share set", config.MemoryGuardConfig{IssuePods: issue, ControllerPod: controller}, issueWire, controllerWire, false},
		{"the issue pods' guard off", config.MemoryGuardConfig{IssuePods: off(issue), ControllerPod: controller, IssuePodsActPercentSet: true}, nil, controllerWire, true},
		{"the controller pod's guard off", config.MemoryGuardConfig{IssuePods: issue, ControllerPod: off(controller), IssuePodsActPercentSet: true}, issueWire, nil, true},
		{"both off", config.MemoryGuardConfig{IssuePods: off(issue), ControllerPod: off(controller), IssuePodsActPercentSet: true}, nil, nil, true},
		{"the defaults", config.DefaultMemoryGuard(), defaults(75, 5), defaults(85, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := config.Kubernetes{
				Namespace: "legion", Image: "ghcr.io/cybermonklabs/legion-worker@sha256:" + strings.Repeat("a", 64),
				StorageClass: "gp2", IssueVolume: "20Gi", Resources: config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
				MemoryGuard: tc.guard,
			}
			opts, err := sandboxOptions(cfg, k, "test", sandbox.DispatchCredential{}, lookup(nil), quietLogger())
			if err != nil {
				t.Fatalf("sandboxOptions: %v", err)
			}
			for _, member := range []struct {
				name      string
				got, want *shimwire.LauncherMemoryGuard
			}{
				{"MemoryGuard", opts.MemoryGuard, tc.wantIssue},
				{"ControllerMemoryGuard", opts.ControllerMemoryGuard, tc.wantController},
			} {
				if (member.got == nil) != (member.want == nil) || (member.got != nil && *member.got != *member.want) {
					t.Errorf("Options.%s = %+v, want %+v", member.name, member.got, member.want)
				}
			}
			if opts.IssuePodsActPercentSet != tc.wantActSet {
				t.Errorf("Options.IssuePodsActPercentSet = %t, want %t", opts.IssuePodsActPercentSet, tc.wantActSet)
			}
		})
	}
}

// memoryKillShutdownRuntime exposes only the runtime's report-worker join. No observation has
// started when the early-boot stop below reaches it.
type memoryKillShutdownRuntime struct {
	*fake.Runtime
	ctx       context.Context
	waiting   chan struct{}
	release   <-chan struct{}
	cancelled error
}

func (r *memoryKillShutdownRuntime) WaitMemoryKillReports() {
	r.cancelled = r.ctx.Err()
	close(r.waiting)
	<-r.release
}

func TestMemoryGuardSupervisionStopWaitsForReportsBeforeObservationWithinTheStopBudget(t *testing.T) {
	t.Parallel()
	for _, exceedsBudget := range []bool{false, true} {
		name := "workers_finish"
		if exceedsBudget {
			name = "outer_stop_budget_expires"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				release := make(chan struct{})
				releaseWorker := sync.OnceFunc(func() { close(release) })
				defer releaseWorker()
				rt := &memoryKillShutdownRuntime{Runtime: fake.NewRuntime(), ctx: ctx,
					waiting: make(chan struct{}), release: release}
				draining, endDrain := context.WithCancel(context.Background())
				defer endDrain()
				stopping, beginStop := context.WithCancel(context.Background())
				defer beginStop()
				s := &supervision{
					cfg: config.Config{Project: "LEGION"}, log: quietLogger(),
					plan: plan{stopBudget: time.Second}, runtime: rt,
					supervisor: newSupervisor(ctx, nil, "legion", "LEGION", "", quietLogger()),
					stream:     &stream.Listener{}, cancel: cancel,
					draining: draining, endDrain: endDrain, decided: api.NewRouteDecisions(),
					stopping: stopping, beginStop: beginStop, sessionStops: &sessionStopsInFlight{},
				}
				stopped := make(chan struct{})
				lived := make(chan error, 1)
				go func() {
					s.stop()
					lived <- nil
					close(stopped)
				}()
				select {
				case <-rt.waiting:
				case <-stopped:
					t.Fatal("supervision.stop returned without joining the runtime's report workers")
				}
				if rt.cancelled != context.Canceled {
					t.Fatalf("the runtime context at its worker join = %v, want context.Canceled", rt.cancelled)
				}
				for _, call := range rt.Calls() {
					if call.Method == "Observe" {
						t.Fatal("observation already started, so this does not cover an early-boot stop")
					}
				}
				returned := make(chan error, 1)
				go func() { returned <- s.awaitStop(lived, nil, 0) }()
				synctest.Wait()
				select {
				case <-stopped:
					t.Fatal("supervision.stop returned while report workers were still held")
				case <-returned:
					t.Fatal("the outer stop returned before the workers finished or its budget expired")
				default:
				}
				if exceedsBudget {
					time.Sleep(s.plan.stopBudget)
					if err := <-returned; err != nil {
						t.Fatalf("the outer stop at its budget = %v, want nil", err)
					}
					select {
					case <-stopped:
						t.Fatal("supervision.stop stopped joining workers when only the outer budget expired")
					default:
					}
				}
				releaseWorker()
				<-stopped
				if !exceedsBudget {
					if err := <-returned; err != nil {
						t.Fatalf("the outer stop after workers finished = %v, want nil", err)
					}
				}
			})
		})
	}
}
