package daemon

import (
	"context"
	"encoding/json"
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
	cutoverOldSchema = 20261225235356
	cutoverNewSchema = 20261226031330
	cutoverRoot      = "LEGION-880"
	cutoverLauncher  = "LEGION-881"
	cutoverRoles     = "LEGION-882"
)

func TestTheFullUpgradeKeepsChildStopsAndRetiresTheReadsNotices(t *testing.T) {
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
	r.checkChildRows(cutoverLauncher, "launcher child", nil)
	r.checkChildRows(cutoverRoles, "roles child", []string{"architect", "planner"})
	r.bootWorkflow()
	r.bootWorkflow()
	r.drain()

	r.checkChildPod(cutoverLauncher, "launcher child", false)
	r.checkChildPod(cutoverRoles, "roles child", false)
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		r.checkChildRole(role, false)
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

func TestAMigratedChildStopHonoursItsTurnFence(t *testing.T) {
	t.Parallel()
	r := newSandboxCutoverUpgrade(t)
	r.seedChild(cutoverRoles, "roles child", false)
	r.upgrade()
	r.checkChildRows(cutoverRoles, "roles child", []string{"architect", "planner"})

	token := mustClaimToken(t, cutoverRoles, claim.RolePlanner)
	machine, found := r.runner.supervisor.Machine(token)
	if !found {
		t.Fatalf("roles child: no machine for %s", token)
	}
	for _, event := range []supervise.Event{supervise.StreamTurnStart{Claim: token}, supervise.StreamTurnEnd{Claim: token}} {
		if err := machine.Handle(t.Context(), event); err != nil {
			t.Fatalf("roles child: handle %T for %s: %v", event, token, err)
		}
	}
	machine.Wait()
	if got := machine.Claim(); !got.LastTurnStart.After(r.turn) || got.State != supervise.StateIdle {
		t.Fatalf("roles child: planner state %s and turn start %v after the turn, want idle and a start after %v", got.State, got.LastTurnStart, r.turn)
	}
	r.drain()
	r.checkChildRole(claim.RolePlanner, true)
	r.checkChildRole(claim.RoleArchitect, false)
	r.checkChildPod(cutoverRoles, "roles child", true)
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
	for i, migration := range all {
		if migration.Version == cutoverOldSchema {
			applyMigrationsByHand(t, st, all[:i+1])
			break
		}
		if migration.Version > cutoverOldSchema || i == len(all)-1 {
			t.Fatalf("missing old schema migration %d", cutoverOldSchema)
		}
	}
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
		r.t.Fatalf("apply the upgrade over schema %d: %d migrations applied, error: %v", cutoverOldSchema, count, err)
	}
	var applied bool
	if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from schema_version where version = $1::bigint)`,
		cutoverNewSchema).Scan(&applied); err != nil || !applied {
		r.t.Fatalf("cutover migration %d is recorded = %t (error: %v)", cutoverNewSchema, applied, err)
	}
	if err := r.st.RetireObsoleteWorkAtBoot(ctx, "LEGION"); err != nil {
		r.t.Fatalf("retire the project's sandbox checks at boot: %v", err)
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

func (r *sandboxCutoverUpgrade) checkChildRows(issue, label string, roles []string) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select id, kind, issue, payload, coalesce(payload->>'podUid', '')
		from outbox where issue = $1 order by id`, issue)
	if err != nil {
		r.t.Errorf("%s: read migrated rows: %v", label, err)
		return
	}
	var count, suspensions int
	seen := make(map[string]bool)
	for rows.Next() {
		count++
		var row record.OutboxRow
		var kind, podUID string
		if err := rows.Scan(&row.ID, &kind, &row.Issue, &row.Payload, &podUID); err != nil {
			r.t.Errorf("%s: scan migrated row: %v", label, err)
			break
		}
		row.Kind = record.OutboxKind(kind)
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Errorf("%s: decode migrated %s row: %v", label, kind, err)
			continue
		}
		switch got := payload.(type) {
		case record.SuperviseRequest:
			role := string(got.Role)
			if seen[role] || suspensions != 0 || got.Op != "end_session" || got.Tree != cutoverRoot || got.Generation != 3 ||
				podUID != cutoverPod(issue) || got.TurnStart == nil || !got.TurnStart.Equal(r.turn) {
				r.t.Errorf("%s: stop is duplicate, out of order, or has the wrong fence: %s", label, row.Payload)
			}
			seen[role] = true
		case record.IssueSuspend:
			suspensions++
			if got.Tree != cutoverRoot || got.Generation != 3 || got.TreeGeneration != 2 || got.PodUID != cutoverPod(issue) ||
				got.TurnStart == nil || !got.TurnStart.Equal(r.turn) {
				r.t.Errorf("%s: wrong issue suspension fence: %s", label, row.Payload)
			}
		default:
			r.t.Errorf("%s: unexpected migrated row %s: %s", label, kind, row.Payload)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		r.t.Errorf("%s: read migrated rows: %v", label, err)
	}
	if count != len(roles)+1 || suspensions != 1 || len(seen) != len(roles) {
		r.t.Errorf("%s: migrated %d rows, stops for %v and %d suspensions; want stops for %v followed by one suspension", label, count, seen, suspensions, roles)
	}
	for _, role := range roles {
		if !seen[role] {
			r.t.Errorf("%s: no migrated stop for %s", label, role)
		}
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

func (r *sandboxCutoverUpgrade) checkChildRole(role claim.Role, live bool) {
	r.t.Helper()
	token := mustClaimToken(r.t, cutoverRoles, role)
	got, found, err := r.st.ReadClaim(r.t.Context(), token)
	stops := 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == token && call.Locator.Sandbox != nil && call.Locator.Sandbox.PodUID == cutoverPod(cutoverRoles) {
			stops++
		}
	}
	wantState, wantStops := supervise.StateQueued, 1
	if live {
		wantState, wantStops = supervise.StateIdle, 0
	}
	if err != nil || !found || got.State != wantState || (got.Locator != nil) != live || stops != wantStops {
		r.t.Errorf("roles child: %s state = %s, has process = %t, stopped %d times; want %s, has process = %t, stopped %d times (found %t, read error: %v)",
			role, got.State, got.Locator != nil, stops, wantState, live, wantStops, found, err)
	}
}

func (r *sandboxCutoverUpgrade) checkChildPod(issue, label string, kept bool) {
	r.t.Helper()
	wantPod := ""
	if kept {
		wantPod = cutoverPod(issue)
	}
	if pod, _ := r.rt.IssuePod(issue); pod != wantPod || r.rt.suspensions[issue] != 1 {
		r.t.Errorf("%s: after the outbox ran, pod = %q and suspension attempts = %d, want pod %q and one suspension attempt",
			label, pod, r.rt.suspensions[issue], wantPod)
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
