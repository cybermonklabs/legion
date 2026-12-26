package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	cutoverNewSchema = 20261226031330
	cutoverRoot      = "LEGION-880"
	cutoverLauncher  = "LEGION-881"
	cutoverRoles     = "LEGION-882"
)

func TestTheFullUpgradeRetiresLeftPodClosesAndTheReadsNotices(t *testing.T) {
	t.Parallel()
	r := newSandboxCutoverUpgrade(t)
	r.seedChild(cutoverLauncher, "launcher child", true)
	r.seedChild(cutoverRoles, "roles child", false)
	architect := r.seedClaim(cutoverRoot, claim.RoleArchitect, "idle")
	r.publisher.holds(architectTopic(t, cutoverRoot), "ses-"+string(architect))
	r.enqueue(cutoverRoot, "notice", map[string]any{
		"kind": "workspace-kept", "role": "architect", "reason": "The daemon did not delete the pod of LEGION-880.",
	})

	r.upgrade()
	r.checkNoChildRows(cutoverLauncher, "launcher child")
	r.checkNoChildRows(cutoverRoles, "roles child")
	r.bootWorkflow()
	r.bootWorkflow()
	r.drain()

	r.checkChildPodKept(cutoverLauncher, "launcher child")
	r.checkChildPodKept(cutoverRoles, "roles child")
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		r.checkChildRoleLive(role)
	}
	for _, payload := range r.publisher.payloads() {
		var kind record.NoticeKind
		switch notice := payload.(type) {
		case record.Notice:
			kind = notice.Kind
		case record.ControllerNotice:
			kind = notice.Kind
		}
		switch string(kind) {
		case "workspace-kept", "workspace-taken", "workspace-no-reader":
			t.Errorf("retired notice %q was published", kind)
		}
	}
}

func (r *sandboxCutoverUpgrade) bootWorkflow() {
	r.t.Helper()
	pool := r.st.Pool()
	engine := workflow.New(r.runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := coreRuntime(r.t, pool, engine)
	if err := w.booted(r.t.Context(), recordedBoot(r.t, pool)); err != nil {
		r.t.Fatalf("boot workflow: %v", err)
	}
	r.runner.engine, r.runner.handlers = engine, w.handlers
	r.runner.owedDelivered, r.runner.corePoint = w.owedTaskDelivered, w.deliverCorePoint
}

type sandboxCutoverUpgrade struct {
	t         *testing.T
	st        *store.Store
	rt        *sandboxCutoverRuntime
	publisher *outboxPublisher
	runner    *outbox
	turn      time.Time
}

func newSandboxCutoverUpgrade(t *testing.T) *sandboxCutoverUpgrade {
	t.Helper()
	testdb.RequireUnderBazel(t)
	st, err := store.Open(t.Context(), testdb.Database(t, "legion_sandbox_cutover"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject("legion")
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == cutoverNewSchema })
	if at <= 0 {
		t.Fatalf("no old schema before cutover migration %d", cutoverNewSchema)
	}
	applyMigrationsByHand(t, st, all[:at])
	var now time.Time
	if err := st.Pool().QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	r := &sandboxCutoverUpgrade{t: t, st: st, turn: now.UTC().Add(-time.Hour), publisher: &outboxPublisher{}}
	rt := fake.NewRuntime()
	rt.InPod = true
	r.rt = &sandboxCutoverRuntime{Runtime: rt, suspensions: make(map[string]int)}
	r.seedIssue(cutoverRoot, "running root", false)
	r.exec(`insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', $1, 1, 'workflow')`, cutoverRoot)
	return r
}

func (r *sandboxCutoverUpgrade) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(r.t.Context(), sql, args...); err != nil {
		r.t.Fatalf("seed old database: %v\n%s\narguments: %v", err, sql, args)
	}
}

func (r *sandboxCutoverUpgrade) seedIssue(issue, title string, left bool) {
	r.t.Helper()
	var parent *string
	if issue != cutoverRoot {
		root := cutoverRoot
		parent = &root
	}
	status, phase := "in_progress", "implementing"
	if left {
		status, phase = "backlog", "done"
	}
	r.exec(`insert into issues (key, tree, project, parent, title, status, dispatch_status, phase, generation,
		tree_generation, rank, last_dispatch_seq, repo, github_repo, default_branch)
		values ($1, $2, 'LEGION', $3, $4, $5, $5, $6, 3, 2, 'U', 1, 'acme/widgets', 'acme/widgets', 'main')`,
		issue, cutoverRoot, parent, title, status, phase)
	r.rt.ScriptIssuePod(issue, cutoverPod(issue))
}

func cutoverPod(issue string) string { return "pod-" + strings.ToLower(issue) }

func cutoverLocator(issue string, token claim.Token, generation uint64) runtime.Locator {
	pod := cutoverPod(issue)
	return runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: sandbox.SandboxName(token),
			PodUID: pod, Container: runtime.IssuePodContainer, Generation: generation}}
}

func (r *sandboxCutoverUpgrade) seedClaim(issue string, role claim.Role, state string) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, issue, role)
	session := "ses-" + string(token)
	file := "/sessions/" + session + ".jsonl"
	var locator []byte
	if state == "idle" {
		var err error
		locator, err = json.Marshal(cutoverLocator(issue, token, 1))
		if err != nil {
			r.t.Fatal(err)
		}
	}
	r.exec(`insert into claims (token, project, tree, tree_epoch, issue, role, generation, serving_generation,
		state, session, session_file, locator, plugin_contract, last_start_row, last_turn_start, last_turn_end,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at, activity_at)
		values ($1, 'legion', $2, 1, $3, $4, 1, 3, $5, $6, $7, $8::jsonb, $9,
			nextval(pg_get_serial_sequence('outbox', 'id')), $10, $11, 0, 0, 0, 0, $11, $11)`,
		string(token), cutoverRoot, issue, string(role), state, session, file, locator,
		api.DaemonAPIVersion(), r.turn, r.turn.Add(time.Minute))
	if _, err := r.st.HoldSessions(r.t.Context(), "legion", token, supervise.RecordedHolds(session, file)); err != nil {
		r.t.Fatalf("seed session holds for %s: %v", token, err)
	}
	return token
}

func (r *sandboxCutoverUpgrade) enqueue(issue, kind string, payload map[string]any) int64 {
	r.t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		r.t.Fatal(err)
	}
	var id int64
	if err := r.st.Pool().QueryRow(r.t.Context(), `insert into outbox (issue, kind, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, now(), '') returning id`, issue, kind, body).Scan(&id); err != nil {
		r.t.Fatalf("queue old %s row for %s: %v", kind, issue, err)
	}
	return id
}

func (r *sandboxCutoverUpgrade) seedChild(issue, title string, launcher bool) {
	r.t.Helper()
	r.seedIssue(issue, title, true)
	payload := map[string]any{"tree": cutoverRoot, "generation": 3, "treeGeneration": 2, "podUid": cutoverPod(issue), "turnStart": r.turn}
	if launcher {
		r.seedClaim(issue, claim.RolePlanner, "failed")
		payload["role"], payload["launcher"], payload["close"] = "", true, true
	} else {
		r.seedClaim(issue, claim.RoleArchitect, "idle")
		r.seedClaim(issue, claim.RolePlanner, "idle")
		payload["role"], payload["closeRoles"] = "architect", []string{"architect", "planner"}
	}
	r.enqueue(issue, "issue_bundle", payload)
}

func (r *sandboxCutoverUpgrade) upgrade() {
	r.t.Helper()
	ctx := r.t.Context()
	if count, err := r.st.Migrate(ctx); err != nil || count == 0 {
		r.t.Fatalf("apply the upgrade through cutover migration %d: %d migrations applied, error: %v", cutoverNewSchema, count, err)
	}
	var applied bool
	if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from schema_version where version = $1::bigint)`,
		cutoverNewSchema).Scan(&applied); err != nil || !applied {
		r.t.Fatalf("cutover migration %d is recorded = %t (error: %v)", cutoverNewSchema, applied, err)
	}
	for _, tc := range []struct {
		issue string
		want  []string
	}{
		{cutoverLauncher, []string{"issue_suspend"}},
		{cutoverRoles, []string{"supervise", "supervise", "issue_suspend"}},
	} {
		rows, err := r.st.Pool().Query(ctx, `select kind from outbox where issue = $1
			and payload->>'podUid' = $2
			and (kind = 'issue_suspend' or kind = 'supervise' and payload->>'op' = 'end_session')
			order by id`, tc.issue, cutoverPod(tc.issue))
		if err != nil {
			r.t.Fatal(err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, tc.want) {
			r.t.Fatalf("before boot, %s has converted close rows %q (read error %v), want %q", tc.issue, got, err, tc.want)
		}
	}
	if err := r.st.RetireAtBoot(ctx, "LEGION"); err != nil {
		r.t.Fatalf("retire the project's own obsolete work at its boot: %v", err)
	}
	r.checkNoRetiredRows()
	claims, err := snapshotClaims(ctx, r.st, "legion")
	if err != nil {
		r.t.Fatalf("load migrated claims: %v", err)
	}
	stateDir := r.t.TempDir()
	sup, _ := newOutboxSupervisor(r.t, "legion", stateDir)
	sup.deps.Runtime, sup.deps.Store, sup.deps.PluginContract = r.rt, r.st, api.DaemonAPIVersion()
	sup.deps.Clock = &heldClock{at: r.turn.Add(30 * time.Minute)}
	sup.store = r.st
	if unfinished, err := sup.restore(ctx, claims); err != nil || len(unfinished) != 0 {
		r.t.Fatalf("restore migrated claims: unfinished %v, error: %v", unfinished, err)
	}
	r.runner = &outbox{pool: r.st.Pool(), records: record.NewStore(), project: "legion", dispatchProject: "LEGION",
		supervisor: sup, trees: r.st, notices: r.publisher, dispatch: &roleHoldersDispatch{}, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, stateDir: stateDir,
		hold: func(row record.OutboxRow) bool {
			if row.Kind == "issue_bundle" {
				r.t.Errorf("outbox offered retired sandbox check %d for %s", row.ID, row.Issue)
			}
			return false
		},
	}
}

func (r *sandboxCutoverUpgrade) checkNoChildRows(issue, label string) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select kind || ' ' || payload::text from outbox where issue = $1 order by id`, issue)
	if err != nil {
		r.t.Errorf("%s: read upgraded rows: %v", label, err)
		return
	}
	if left, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(left) != 0 {
		r.t.Errorf("%s: upgraded rows = %q, want none: the upgrade retires a left pod's close (read error: %v)", label, left, err)
	}
}

func (r *sandboxCutoverUpgrade) drain() {
	r.t.Helper()
	ctx := r.t.Context()
	now := time.Now().UTC().Add(time.Minute)
	r.runner.now = func() time.Time { return now }
	r.runner.coreNow = r.runner.now
	var pending []string
	for range 8 {
		if err := r.runner.RunOnce(ctx); err != nil {
			r.t.Errorf("run migrated outbox: %v", err)
			return
		}
		for _, machine := range r.runner.supervisor.supervised() {
			machine.Wait()
		}
		rows, err := r.st.Pool().Query(ctx, `select issue || ' ' || kind || ': ' || last_error from outbox order by id`)
		if err != nil {
			r.t.Errorf("list remaining migrated rows: %v", err)
			return
		}
		pending, err = pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			r.t.Errorf("read remaining migrated rows: %v", err)
			return
		}
		if len(pending) == 0 {
			return
		}
		now = now.Add(time.Minute)
	}
	r.t.Errorf("migrated outbox did not drain: %q", pending)
}

func (r *sandboxCutoverUpgrade) checkChildRoleLive(role claim.Role) {
	r.t.Helper()
	token := mustClaimToken(r.t, cutoverRoles, role)
	got, found, err := r.st.ReadClaim(r.t.Context(), token)
	stops := 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			stops++
		}
	}
	if err != nil || !found || got.State != supervise.StateIdle || got.Locator == nil || stops != 0 {
		r.t.Errorf("roles child: %s state = %s, has process = %t, stopped %d times; want idle with its process and no stop (found %t, read error: %v)",
			role, got.State, got.Locator != nil, stops, found, err)
	}
}

func (r *sandboxCutoverUpgrade) checkChildPodKept(issue, label string) {
	r.t.Helper()
	if pod, _ := r.rt.IssuePod(issue); pod != cutoverPod(issue) || r.rt.suspensions[issue] != 0 {
		r.t.Errorf("%s: after the outbox ran, pod = %q and suspension attempts = %d, want pod %q and no suspension attempt",
			label, pod, r.rt.suspensions[issue], cutoverPod(issue))
	}
}

func (r *sandboxCutoverUpgrade) checkNoRetiredRows() {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select id::text || ' ' || issue || ' ' || kind from outbox
		where kind = 'issue_bundle'
		or (kind in ('notice', 'controller_notice') and payload->>'kind' in ('workspace-kept', 'workspace-taken', 'workspace-no-reader'))`)
	if err != nil {
		r.t.Errorf("list retired sandbox rows after migration: %v", err)
		return
	}
	if pending, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || len(pending) != 0 {
		r.t.Errorf("retired sandbox rows after migration = %q, want none (read error: %v)", pending, err)
	}
}

type sandboxCutoverRuntime struct {
	*fake.Runtime
	suspensions map[string]int
}

func (r *sandboxCutoverRuntime) IssueSandbox(issue string) (string, bool) {
	pod, _ := r.IssuePod(issue)
	return cutoverPod(issue), pod != ""
}

func (r *sandboxCutoverRuntime) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	_ ...func(context.Context, runtime.ActRead) error) error {
	r.suspensions[issue]++
	return r.takePod(ctx, issue, authorize)
}

var _ runtime.IssueSuspender = (*sandboxCutoverRuntime)(nil)

func (r *sandboxCutoverRuntime) takePod(ctx context.Context, issue string, authorize func(context.Context) (bool, error)) error {
	allowed, err := authorize(ctx)
	if err != nil || !allowed {
		return err
	}
	if pod, _ := r.IssuePod(issue); pod != "" {
		r.ScriptIssuePod(issue, "")
	}
	return nil
}
