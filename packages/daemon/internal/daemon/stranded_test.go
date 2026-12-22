package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// strandedLine is the error the daemon logs once a boot has re-adopted its claims, naming every
// claim nothing will wake.
const strandedLine = "legion daemon started with claims nothing will wake"

// previousRun is what a previous daemon of cfg's project left: issue records, the admission slots
// of the roots that ran, the claims on them, and outbox rows. Every claim is bound to its tree's
// open lifecycle under the workflow's authority, as the workflow's starts bind theirs.
type previousRun struct {
	issues []record.Issue
	slots  []string
	claims []supervise.Claim
	rows   []record.OutboxRow
}

func putPreviousRun(t *testing.T, cfg config.Config, run previousRun) {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	records := record.NewStore()
	now := time.Now().UTC()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		// A slot's index is unique across every project's slots, so this run's take indices above
		// any the shared database already holds.
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		base := 0
		for _, slot := range taken {
			base = max(base, slot.Index+1)
		}
		// Each issue stands at its phase on the rows the daemon computes it from (seedIssueAt).
		for _, issue := range run.issues {
			if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
				return err
			}
		}
		for i, key := range run.slots {
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: base + i, AdmittedAt: now}); err != nil {
				return err
			}
		}
		for _, row := range run.rows {
			if err := records.Enqueue(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the previous run's issues: %v", err)
	}
	for _, c := range run.claims {
		if _, err := st.OpenTreeLifecycle(ctx, c.Project, c.Tree, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree of %s: %v", c.Token, err)
		}
		if _, err := st.AdmitClaim(ctx, c); err != nil {
			t.Fatalf("put %s: %v", c.Token, err)
		}
		if c.Pending != nil {
			if err := st.PutDelivery(ctx, c.Token, *c.Pending); err != nil {
				t.Fatalf("put the task %s kept: %v", c.Token, err)
			}
		}
	}
}

// previousClaim is the claim role held on issue of tree when the previous daemon stopped.
func previousClaim(t *testing.T, cfg config.Config, tree, issue string, role claim.Role, state supervise.ClaimState) supervise.Claim {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	return supervise.Claim{
		Token: token, Project: project, Tree: tree, Issue: issue, Role: role, Generation: 1, State: state,
		Session: "ses_" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl",
	}
}

// operatorHeld is c as the operator's suspend leaves it: suspended, recorded as the operator's.
func operatorHeld(c supervise.Claim) supervise.Claim {
	c.SuspendedBy = supervise.SuspendedByOperator
	return c
}

// holdingTask is c as a suspension leaves a worker that kept the task its start gave it: the
// delivery stays unconfirmed through the suspension (supervise's settle), so the work is still the
// claim's. Admission's repair of a slot whose worker has no task passes such a claim over
// (admit's resumeSlottedWorkers), which is what a previous daemon's slotted worker looks like.
func holdingTask(c supervise.Claim, p phase.Phase, task string) supervise.Claim {
	c.Pending = &supervise.Delivery{ID: "delivery:" + string(c.Token), Task: task, Generation: c.Generation, Phase: p, QueuedAt: time.Now().UTC()}
	return c
}

// runningRoot is a root admitted at generation 1 and working phase p, showing the status that
// phase shows (workflow.PhaseStatus): what the daemon that ran it recorded, and what the boot's
// correction of a status that is not its phase's leaves alone.
func runningRoot(key string, p phase.Phase) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: projectOf(key), Title: key, Phase: p, Generation: 1, Status: workflow.PhaseStatus(p), Rank: "m", HandedOver: true}
}

// projectOf is the Dispatch project key an issue key names.
func projectOf(key string) string {
	for i := len(key) - 1; i >= 0; i-- {
		if key[i] == '-' {
			return key[:i]
		}
	}
	return key
}

// bootState is the state document a booted daemon serves, decoded as JSON, so the test reads the
// wire rather than the Go type that writes it.
func bootState(t *testing.T, d *daemon) map[string]json.RawMessage {
	t.Helper()
	status, body := d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d; body %s", status, body)
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	return state
}

// strandedOnTheWire is the state's strandedClaims, failing the test when the state has none: the
// field is never absent, an empty list included.
func strandedOnTheWire(t *testing.T, state map[string]json.RawMessage) []map[string]string {
	t.Helper()
	raw, ok := state["strandedClaims"]
	if !ok {
		t.Fatalf("the state carries no strandedClaims: %v", keysOf(state))
	}
	var stranded []map[string]string
	if err := json.Unmarshal(raw, &stranded); err != nil {
		t.Fatalf("decode strandedClaims %s: %v", raw, err)
	}
	if stranded == nil {
		t.Fatalf("strandedClaims = %s, want a list", raw)
	}
	return stranded
}

func keysOf(state map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(state))
	for key := range state {
		keys = append(keys, key)
	}
	return keys
}

// A daemon restarted after an operator suspended its fleet mid-phase names, once it has re-adopted
// every claim, the claims nothing will wake: a suspended worker owning its issue's phase (nothing
// but a start for that phase resumes it, and its start already ran), one whose phase start the
// outbox still holds (that start waits for the operator's resume, since the operator suspended the
// claim), a suspended tree architect (a notice to it is held, and only an admission starts it), a
// failed phase worker (its issue is held from that phase), a failed tree architect and a retired
// worker owning its issue's phase (no rule the daemon runs starts a retired claim, and the boot's
// repair reads only a suspension). It names none of the claims something will still start: a
// worker whose phase is not its own, and the members of a tree that lingers, which re-admission
// starts again. One error line names them all,
// each under the key of the move that brings it back (api.StrandedClaim.Move): the suspended
// architects under `resume`, the suspended phase workers under `suspendedWorkers`, the failed
// architects under `retry` and the failed phase workers and the retired claims under
// `needsWorkflowStart`; the state carries the same claims, each with its state, `retired` among
// them (INFRA-1480).
//
// Every slot here holds a worker with work, as a previous daemon's slot does: the suspended,
// failed and retired workers kept the task their start gave them (holdingTask) and the planner's
// start is still queued. A slot whose worker has neither is not stranded but repaired, since
// admission starts that worker's phase again on its first pass (admit's resumeSlottedWorkers).
func TestABootNamesTheClaimsNothingWillWake(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	key := func(n string) string { return cfg.Project + "-" + n }
	implementing, reviewing, tested, lingering, lingeringChild, planning := key("1"), key("2"), key("3"), key("4"), key("5"), key("6")
	// The tree whose tester a close retired while the tree runs again: its session is kept and
	// the start executor would retry it, but nothing queues that start.
	retired := key("7")
	until := time.Now().Add(time.Hour)
	parked := record.Issue{Key: lingering, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: lingering, Project: cfg.Project, Title: lingering, Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "n", HandedOver: true, LingerUntil: &until}
	child := runningRoot(lingeringChild, phase.Retro)
	child.Tree, child.Parent = lingering, &parked.Key
	// The tester's start for its phase is due in an hour: the outbox holds it, but the operator
	// suspended the tester, so the start waits for the operator's resume and wakes nothing. The
	// planner's is due then too, so the planning root's slot holds a worker whose start is owed
	// and only its architect, which that start does not wake, is stranded.
	queuedStart, err := record.NewOutboxRow(tested, record.SuperviseRequest{Op: "start", Tree: tested, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Test it."}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	queuedPlan, err := record.NewOutboxRow(planning, record.SuperviseRequest{Op: "start", Tree: planning, Role: claim.RolePlanner, Generation: 1, Phase: phase.Planning, Task: "Plan it."}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(implementing, phase.Implementing), runningRoot(reviewing, phase.Reviewing), runningRoot(tested, phase.Testing), parked, child, runningRoot(planning, phase.Planning), runningRoot(retired, phase.Testing)},
		slots:  []string{implementing, reviewing, tested, planning, retired},
		claims: []supervise.Claim{
			previousClaim(t, cfg, implementing, implementing, claim.RoleArchitect, supervise.StateSuspended),
			previousClaim(t, cfg, implementing, implementing, claim.RolePlanner, supervise.StateSuspended),
			holdingTask(previousClaim(t, cfg, implementing, implementing, claim.RoleImplementer, supervise.StateSuspended), phase.Implementing, "Implement it."),
			holdingTask(previousClaim(t, cfg, reviewing, reviewing, claim.RoleReviewer, supervise.StateFailed), phase.Reviewing, "Review it."),
			operatorHeld(previousClaim(t, cfg, tested, tested, claim.RoleTester, supervise.StateSuspended)),
			previousClaim(t, cfg, lingering, lingeringChild, claim.RoleImplementer, supervise.StateSuspended),
			previousClaim(t, cfg, planning, planning, claim.RoleArchitect, supervise.StateFailed),
			holdingTask(previousClaim(t, cfg, retired, retired, claim.RoleTester, supervise.StateRetired), phase.Testing, "Test it."),
		},
		rows: []record.OutboxRow{queuedStart, queuedPlan},
	})
	var logs syncBuffer
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	reported := strandedReportDone(&o)

	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))

	awaitStrandedReport(t, reported)
	lines := loggedLines(t, logs.String(), strandedLine)
	if len(lines) != 1 {
		t.Fatalf("the boot logged %d lines %q, want one; log:\n%s", len(lines), strandedLine, logs.String())
	}
	line := lines[0]
	listed := func(attribute string) []string {
		named := []string{}
		values, _ := line[attribute].([]any)
		for _, value := range values {
			named = append(named, value.(string))
		}
		return named
	}
	resume := []string{implementing + " architect"}
	workers := []string{implementing + " implementer", tested + " tester"}
	retry := []string{planning + " architect"}
	workflowStart := []string{reviewing + " reviewer", retired + " tester"}
	if line["level"] != "ERROR" || line["project"] != cfg.Project || line["count"] != float64(len(resume)+len(workers)+len(retry)+len(workflowStart)) ||
		!reflect.DeepEqual(listed("resume"), resume) || !reflect.DeepEqual(listed("suspendedWorkers"), workers) ||
		!reflect.DeepEqual(listed("retry"), retry) || !reflect.DeepEqual(listed("needsWorkflowStart"), workflowStart) {
		t.Fatalf("the boot's line = %v, want an error for project %s naming %q to resume, %q as suspended workers, %q to retry and %q needing a workflow start",
			line, cfg.Project, resume, workers, retry, workflowStart)
	}
	wantWire := []map[string]string{
		{"issue": implementing, "role": "architect", "state": "suspended"},
		{"issue": implementing, "role": "implementer", "state": "suspended"},
		{"issue": reviewing, "role": "reviewer", "state": "failed"},
		{"issue": tested, "role": "tester", "state": "suspended"},
		{"issue": planning, "role": "architect", "state": "failed"},
		{"issue": retired, "role": "tester", "state": "retired"},
	}
	if got := strandedOnTheWire(t, bootState(t, d)); !reflect.DeepEqual(got, wantWire) {
		t.Fatalf("strandedClaims = %v, want %v", got, wantWire)
	}
}

// A daemon restarted with only claims something will still start — workers suspended once their
// phase was over or before it began, and the members of a lingering tree, its architect included —
// reports nothing: no line, and an empty list in the state.
func TestABootWithOnlyIdleSuspendedClaimsReportsNothing(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	key := func(n string) string { return cfg.Project + "-" + n }
	root, lingering, lingeringChild := key("1"), key("2"), key("3")
	until := time.Now().Add(time.Hour)
	parked := record.Issue{Key: lingering, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: lingering, Project: cfg.Project, Title: lingering, Phase: phase.Done, Generation: 1, Status: "backlog", Rank: "n", HandedOver: true, LingerUntil: &until}
	child := runningRoot(lingeringChild, phase.Implementing)
	child.Tree, child.Parent = lingering, &parked.Key
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(root, phase.Implementing), parked, child},
		slots:  []string{root},
		claims: []supervise.Claim{
			previousClaim(t, cfg, root, root, claim.RolePlanner, supervise.StateSuspended),
			previousClaim(t, cfg, root, root, claim.RoleTester, supervise.StateSuspended),
			previousClaim(t, cfg, lingering, lingering, claim.RoleArchitect, supervise.StateSuspended),
			previousClaim(t, cfg, lingering, lingeringChild, claim.RoleImplementer, supervise.StateSuspended),
		},
	})
	var logs syncBuffer
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	reported := strandedReportDone(&o)

	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))

	// The report runs beside the API: /healthz answering says nothing about whether it has read
	// yet, so "no line" is asserted only once it has finished.
	awaitStrandedReport(t, reported)
	if lines := loggedLines(t, logs.String(), strandedLine); len(lines) != 0 {
		t.Fatalf("the boot logged %v, want no line %q", lines, strandedLine)
	}
	if got := strandedOnTheWire(t, bootState(t, d)); len(got) != 0 {
		t.Fatalf("strandedClaims = %v, want none", got)
	}
}

// strandedReportDone hooks o so the returned channel closes once the boot's stranded report has
// finished, logged or not.
func strandedReportDone(o *overrides) <-chan struct{} {
	reported := make(chan struct{})
	o.strandedReported = func() { close(reported) }
	return reported
}

// awaitStrandedReport waits for the report strandedReportDone hooked, bounded by the report's own
// timeout with room for the boot around it.
func awaitStrandedReport(t *testing.T, reported <-chan struct{}) {
	t.Helper()
	select {
	case <-reported:
	case <-time.After(strandedReportTimeout + 30*time.Second):
		t.Fatal("the boot's stranded report did not finish")
	}
}

type strandedGateContextKey struct{}

type strandedQueryGate struct {
	entered chan uint32
	release chan struct{}
	seen    atomic.Bool
}

func (g *strandedQueryGate) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(strandedGateContextKey{}) == true && strings.HasPrefix(strings.TrimSpace(data.SQL), "with retired_tokens as materialized") && g.seen.CompareAndSwap(false, true) {
		g.entered <- conn.PgConn().PID()
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*strandedQueryGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The report's shown-claims read must not hold the already-started API. The gate lets boot's
// essential reads finish, then a real table lock holds the report's own query inside Postgres.
func TestABootServesHealthzWhileTheStrandedReportStoreReadWaits(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	lock, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the report lock: %v", err)
	}
	gate := &strandedQueryGate{entered: make(chan uint32, 1), release: make(chan struct{})}

	runCtx, cancel := context.WithCancel(context.Background())
	deadline := time.Now().Add(3 * time.Second)
	// exited closes once run returns, with runErr its answer: every wait below, and the cleanup,
	// can see the return, which a value taken off a channel by one of them would hide from the rest.
	exited := make(chan struct{})
	var runErr error
	o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	o.strandedReportContext = func(ctx context.Context) context.Context {
		return context.WithValue(ctx, strandedGateContextKey{}, true)
	}
	o.storeTracer = gate
	go func() {
		runErr = run(runCtx, cfg, quietLogger(), o)
		close(exited)
	}()
	t.Cleanup(func() {
		// The lock's transaction holds a connection of the store's pool until it ends, and the
		// store's Close (an earlier cleanup, so a later one to run) waits for every connection:
		// end it whether or not the table lock was taken. After the body's own Rollback this
		// answers pgx.ErrTxClosed, which is nothing to report.
		_ = lock.Rollback(context.Background())
		cancel()
		select {
		case <-exited:
			if runErr != nil {
				t.Errorf("run: %v", runErr)
			}
		case <-time.After(15 * time.Second):
			t.Error("run did not return after the report lock released")
		}
	})

	var reportPID uint32
	select {
	case reportPID = <-gate.entered:
	case <-exited:
		t.Fatalf("the daemon exited before the report's read: %v", runErr)
	case <-time.After(time.Until(deadline)):
		t.Fatal("the stranded report did not start its shown-claims read")
	}
	lockCtx, cancelLock := context.WithDeadline(ctx, deadline)
	defer cancelLock()
	if _, err := lock.Exec(lockCtx, "lock table issues in access exclusive mode"); err != nil {
		t.Fatalf("lock the report's issues read: %v", err)
	}
	close(gate.release)
	testwait.Eventually(t, "the stranded report's Postgres connection to wait for the lock", func() bool {
		var waiting bool
		select {
		case <-exited:
			t.Fatalf("the daemon exited before the report's read waited on the lock: %v", runErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the stranded report did not reach the database lock within the boot deadline")
		}
		err := st.Pool().QueryRow(ctx, `select exists(select 1 from pg_stat_activity
			where pid = $1 and `+lockwaittest.WaitingOn("relation")+`)`, reportPID).Scan(&waiting)
		if err != nil {
			t.Fatalf("read the report connection's wait: %v", err)
		}
		return waiting
	})

	base := "http://127.0.0.1:" + strconv.Itoa(cfg.Port)
	for !answersHealthz(base) {
		select {
		case <-exited:
			t.Fatalf("the daemon exited before /healthz answered: %v", runErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("/healthz did not answer while the stranded report read waited on the store")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatalf("release the report lock: %v", err)
	}
}

// A state transaction is a snapshot: when a claim changes after that snapshot begins, its worker
// view and strandedClaims must both say what the snapshot saw. Reading worker state from the live
// supervisor after beginning the transaction, while RoleRuns stayed in the transaction, used to
// answer the newer `suspended` worker with no stranded entry.
//
// The claim the snapshot saw retired is the other half of that consistency (INFRA-1480): its
// worker view says `retired` and the report names it, since only a start of its phase relaunches
// it and no rule queues one.
func TestStateSnapshotKeepsStrandedClaimsConsistentWithWorkerStates(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	issue := cfg.Project + "-1"
	retiredIssue := cfg.Project + "-2"
	held := previousClaim(t, cfg, issue, issue, claim.RoleImplementer, supervise.StateIdle)
	retired := previousClaim(t, cfg, retiredIssue, retiredIssue, claim.RoleTester, supervise.StateRetired)
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(issue, phase.Implementing), runningRoot(retiredIssue, phase.Testing)},
		slots:  []string{issue, retiredIssue},
		claims: []supervise.Claim{held, retired},
	})

	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the state snapshot: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := st.SchemaVersionTx(ctx, tx); err != nil {
		t.Fatalf("establish the state snapshot: %v", err)
	}

	current, found, err := st.ReadClaim(ctx, held.Token)
	if err != nil {
		t.Fatalf("read the stored claim: %v", err)
	}
	if !found {
		t.Fatalf("the stored claims omit %s", held.Token)
	}
	current.State = supervise.StateSuspended
	if err := st.PutClaim(ctx, current); err != nil {
		t.Fatalf("suspend the claim after the snapshot: %v", err)
	}

	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	view := &source{
		store: st, records: record.NewStore(), project: cfg.Project, projectToken: project, runtime: "tmux", admissionCap: cfg.AdmissionCap,
		startedAt: time.Now(), deployment: func([]sandbox.CacheStatus) capabilities.Deployment { return capabilities.Deployment{} },
		reports: func() map[claim.Token]capabilities.Report { return nil },
	}
	state, _, err := view.State(ctx, tx)
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	worker := state.Issues[issue].Workers[claim.RoleImplementer].Claim
	tester := state.Issues[retiredIssue].Workers[claim.RoleTester].Claim
	wantStranded := []api.StrandedClaim{{Issue: retiredIssue, Role: claim.RoleTester, State: string(supervise.StateRetired)}}
	if worker.State != string(supervise.StateIdle) || tester.State != string(supervise.StateRetired) ||
		!reflect.DeepEqual(state.StrandedClaims, wantStranded) {
		t.Fatalf("snapshot state = implementer %s, tester %s, stranded %v; want the idle implementer the snapshot saw, a retired tester and %v",
			worker.State, tester.State, state.StrandedClaims, wantStranded)
	}
}

// Two claims of one role on one issue can both be released, each the worker of a step of a task
// of its own: the issue in implementing, its tasks a and b each at its implementer's step, a's open
// run on the role's own claim and b's on the numbered agent implementer-2's, both claims left
// `released` by the pod's release. One wake was taken since, of implementer-2's claim alone, an
// hour ago, and its role has taken no first turn: the pod that wake was for never came back, and
// the wake's record names that claim (store.PodResume.Claim). The claims nothing will wake, read as
// the boot's report and the state route read them — the real store's unfinished resumes
// (strandedReleaseWakes, over store.UnfinishedPodResumesTx) judged by workflow.Stranded in one
// snapshot — name implementer-2's claim and not the role's own: nothing woke the own claim, so it
// waits for a delivery, as a released pod is meant to (workflow.Stranded's rule for a released
// claim).
//
// The fault it catches is a wake matched to a released claim by its issue and role alone, which
// names every released claim of the role stranded once one of them has a wake that ran out.
func TestAStuckWakeStrandsTheReleasedClaimItWasForAndNotAnotherClaimOfItsRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U",
		LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, issue)
	own := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	second := secondAgentToken(t, issue.Key, claim.RoleImplementer)
	// The plan rows are written as TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep writes
	// them, so the record reads both tasks already at their implementer's steps, each step's open run
	// started under its agent's claim.
	v := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, planned := range []struct {
		task  string
		agent claim.Agent
	}{{"a", claim.Agent(claim.RoleImplementer)}, {"b", claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)}} {
		tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: 1, Task: planned.task, PlanVersion: 1, BlockText: "Do " + planned.task + ".",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		steps = append(steps,
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: planned.task, Position: 1, Role: "implementer", Type: "implementation",
				Agent: planned.agent},
			record.PlanStep{Issue: issue.Key, Generation: 1, Task: planned.task, Position: 2, Role: "reviewer", Type: "review",
				Agent: claim.Agent("reviewer-" + planned.task)})
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return err
		}
		if err := recordtest.PutPlan(ctx, tx, records, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		for _, task := range stored.Tasks {
			step, _ := record.StepOfPlace(stored.Steps[task.Task], task.Place)
			token, err := claim.AgentToken("legion", issue.Key, step.AgentName())
			if err != nil {
				return err
			}
			started := time.Now().UTC()
			if _, err := records.StartRun(ctx, tx, task.ID, task.Place, record.RunStart{Claim: token, StartedAt: started,
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task.Task, Step: task.Place.Position, Kind: task.Place.Kind, Role: step.Role,
						Agent: string(token), Generation: task.Generation, StartedAt: &started}
				}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", issue.Key, err)
	}
	st := outboxTreeStore(t, pool, issue.Key)
	// Each claim as the idle release leaves it: suspended with the source `released`, serving the
	// issue's generation.
	for _, token := range []claim.Token{own, second} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
			SuspendedBy: supervise.SuspendedByReleased, Session: "ses-" + string(token), SessionFile: "/tmp/" + string(token) + ".jsonl",
			PluginContract: api.DaemonAPIVersion()}); err != nil {
			t.Fatalf("seed the released claim %s: %v", token, err)
		}
	}
	// The pod's release, then a wake of the second claim an hour ago that no turn followed: an open
	// resume of the pod's newest release, which the stranded read reads.
	woke := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	release, _, err := st.RecordPodRelease(ctx, store.PodRelease{Project: "legion", Issue: issue.Key, Generation: 1,
		Roles: []string{string(claim.RoleImplementer)}, Claims: []string{string(own), string(second)}, At: woke.Add(-time.Minute)})
	if err != nil {
		t.Fatalf("record the pod's release: %v", err)
	}
	resume := recordPodWake(t, st, store.PodResume{Release: release, Project: "legion", Issue: issue.Key,
		Role: string(claim.RoleImplementer), Claim: string(second), Kind: pods.WakeDelivery, At: woke})
	var named string
	if err := pool.QueryRow(ctx, `select claim from pod_resumes where id = $1`, resume).Scan(&named); err != nil || named != string(second) {
		t.Fatalf("premise: the wake on record names the claim %q (%v), want the second claim %s", named, err, second)
	}

	var running []record.RunningStep
	var runs []record.Run
	var wakes []workflow.ReleasedWake
	var stranded []supervise.Claim
	if err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stood, err := records.Issue(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if stood != nil {
			running = stood.Running
		}
		if runs, err = records.Runs(ctx, tx, []string{issue.Key}); err != nil {
			return err
		}
		claims, err := testpg.ClaimSnapshotTx(ctx, st, tx, "legion")
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if wakes, err = strandedReleaseWakes(ctx, st, tx, "legion", claims, now); err != nil {
			return err
		}
		stranded, err = workflow.Stranded(ctx, tx, records, issue.Project, nil, claims, wakes, now)
		return err
	}); err != nil {
		t.Fatalf("read the claims nothing will wake as the boot's report reads them: %v", err)
	}
	// The case's premise: both claims are genuine workers, each of the step of a task of its own, so
	// neither is left out because it works no step.
	workers := map[string]claim.Token{}
	for _, step := range running {
		if step.Role != claim.RoleImplementer {
			continue
		}
		if run, found := record.RunOfStep(runs, issue.Key, step); found {
			workers[step.Task] = run.Claim
		}
	}
	if len(running) != 2 || !reflect.DeepEqual(workers, map[string]claim.Token{"a": own, "b": second}) {
		t.Fatalf("premise: %s runs the steps %+v worked by %v, want task a's implementer's step on the role's own claim %s and task b's on the second claim %s",
			issue.Key, running, workers, own, second)
	}
	if len(wakes) != 1 || wakes[0].Claim != second {
		t.Fatalf("premise: the stranded read = %+v, want the one wake of the second claim %s, taken at %s", wakes, second, woke)
	}
	var tokens []claim.Token
	for _, c := range stranded {
		tokens = append(tokens, c.Token)
	}
	if !reflect.DeepEqual(tokens, []claim.Token{second}) {
		t.Fatalf("the claims nothing will wake = %v, want the second claim %s alone: its wake ran out with no turn, and nothing woke the role's own claim %s, which waits for a delivery",
			tokens, second, own)
	}
}
