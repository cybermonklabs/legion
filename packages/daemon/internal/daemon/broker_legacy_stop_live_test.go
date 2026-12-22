//go:build e2e

// The boot's conversion of the task stops an earlier release recorded (migration
// 20261222085100_legacy_owner_stop_backlog, workflowRuntime.backlogLegacyOwnerStops), on the
// broker rig of dispatch_broker_live_test.go: the real secrets broker, the real Dispatch behind the
// recording proxy, and the daemon's own Dispatch client as boot settles it under
// dispatch_token_broker. Each test seeds the store as that release left it (the store with
// 20261222085100 taken back by its header's way back), seeds the issues in Dispatch, migrates the
// store and boots the workflow as run does: openWorkflow, whose conversion runs before anything
// reads the issues, then the open of the uncounted runs. No bun client runs, so the rig is
// startDispatchBrokerRig's.
//
// TestBrokerBootConvertsOnlyTheLegacyOwnersLatestStop also runs what the boot starts: a supervisor
// over the store and the fake runtime, with the daemon's own launch specs (specs) and the
// deployment's roles, attached to the workflow as run attaches it, then the boot's fact
// (DaemonBooted) and the outbox's start rows. No boot listing and no Dispatch consumer runs there:
// the consumer is held back for good, so what the conversion wrote in Dispatch reaches the record
// only through the boot's own apply of it (recordLegacyBacklog). Every other outbox row is held, so
// the controller notices stay where the test counts them and no other write reaches Dispatch.
//
// The launch fence that keeps a backlogged issue from launching is store.Store.CheckLaunch's
// backlog read for now; the assertions read only whether the runtime was asked to launch, so they
// hold over whichever gate refuses the launch.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// legacyOwnerStopMigration is the version of 20261222085100_legacy_owner_stop_backlog.
const legacyOwnerStopMigration = 20261222085100

// legacyFormatter is a role the deployment of the earlier release defined and this deployment does
// not: a step that names it cannot start.
const legacyFormatter = claim.Role("formatter")

// legacyStopRig is one run of these proofs: the broker rig, the daemon's store, its Dispatch
// client and transport under dispatch_token_broker, the configuration it boots with, and the log
// every boot of the run writes to.
type legacyStopRig struct {
	t         *testing.T
	ctx       context.Context
	r         *dispatchBrokerRig
	pool      *store.Pool
	st        *store.Store
	project   string
	client    *dispatch.HTTPClient
	transport http.RoundTripper
	cfg       config.Config
	logs      *syncBuffer
	slots     int
}

// newLegacyStopRig starts the broker rig and opens a store of its own, taken back to the release
// before 20261222085100.
func newLegacyStopRig(t *testing.T) *legacyStopRig {
	t.Helper()
	r := startDispatchBrokerRig(t, 15*time.Minute)
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := pool.Exec(ctx, headerWayBack(t, legacyOwnerStopMigration), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("take the store back to the release before %d: %v", legacyOwnerStopMigration, err)
	}
	project, err := claim.ProjectToken(rigP)
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := r.daemonSubject()
	client, transport := r.daemonClient(subject)
	return &legacyStopRig{
		t: t, ctx: ctx, r: r, pool: pool, st: st, project: project, client: client, transport: transport,
		cfg: config.Config{Project: rigP, DispatchURL: r.url, DispatchTokenBroker: true, StateDir: t.TempDir(),
			AdmissionCap: 8, Projects: map[string]config.Project{rigP: {}}},
		logs: &syncBuffer{},
	}
}

// person writes fields on key as the person every token of the rig acts for.
func (g *legacyStopRig) person(key string, fields map[string]any) {
	g.t.Helper()
	g.r.call(http.MethodPatch, "/api/v1/issues/"+key, true, fields, http.StatusOK, nil)
}

// row is key as Dispatch shows it now, read with the daemon's own client.
func (g *legacyStopRig) row(key string) dispatch.Issue {
	g.t.Helper()
	issue, err := g.client.IssueRow(g.ctx, key)
	if err != nil {
		g.t.Fatalf("read %s from Dispatch: %v", key, err)
	}
	return issue
}

// legacyTask is one issue of one task, a, as the earlier release left it: the task's state and why
// it stopped, the issue's phase and its Dispatch status, the roles of the task's steps, the step it
// stands at, the entry of the run its stop ended (none for 0) and the session that run's claim
// kept ("" for no claim).
type legacyTask struct {
	key, reason, state, phase, status string
	roles                             []claim.Role
	position                          int
	entry                             int64
	session                           string
	// seq is the issue's last Dispatch sequence once seeded, run the run the stop ended, and token
	// the claim of that run's role, and given the entry that run stood on.
	seq   int64
	run   record.Run
	token claim.Token
	given record.RunEntry
}

// stepType is the type a step of role had in the earlier release's plan.
func stepType(role claim.Role) string {
	if role == claim.RoleImplementer {
		return "implementation"
	}
	return "testing"
}

// seed hands task's issue to Legion in Dispatch as the person (todo with the legion label, then
// in_progress, then done for a closed one) and records it as the earlier release left it: the
// issue, its plan of one task a with task.roles for steps, the task stopped (or left) at its
// position, the run that position's role ran and the stop ended, under the tree's lifecycle and an
// admission slot, and that role's claim queued with the session it kept.
func (g *legacyStopRig) seed(task *legacyTask) {
	t := g.t
	t.Helper()
	g.person(task.key, map[string]any{"status": "todo", "labels": []string{"legion"}})
	g.person(task.key, map[string]any{"status": "in_progress"})
	if task.status == "done" {
		g.person(task.key, map[string]any{"status": "done"})
	}
	issue := g.row(task.key)
	if issue.Status != task.status {
		t.Fatalf("seed %s: Dispatch shows %s, want %s", task.key, issue.Status, task.status)
	}
	task.seq = issue.LastSeq
	g.slots++
	if _, err := g.pool.Exec(g.ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq,
		 repo, github_repo, default_branch, handed_over)
		values ($1, $1, $2, $1, $3, 1, $4, $4, $5, $6, 'acme/widgets', 'acme/widgets', 'main', true)`,
		task.key, rigP, task.phase, task.status, string(rune('A'+g.slots)), task.seq); err != nil {
		t.Fatalf("record %s: %v", task.key, err)
	}
	if _, err := g.pool.Exec(g.ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', 'old-plan', 'legacy-owner', now())`, task.key); err != nil {
		t.Fatalf("record the plan of %s: %v", task.key, err)
	}
	if _, err := g.pool.Exec(g.ctx, `insert into plan_tasks
		(issue, generation, task, plan_version, block_text, needs, merges, state, running_kind, position, stopped_reason)
		values ($1, 1, 'a', 1, 'Keep the work.', '{}', false, $2, 'step', $3, $4)`, task.key, task.state, task.position, task.reason); err != nil {
		t.Fatalf("record the task of %s: %v", task.key, err)
	}
	for i, role := range task.roles {
		if _, err := g.pool.Exec(g.ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 1, 'a', $2, $3, $4, $3, $3)`, task.key, i+1, string(role), stepType(role)); err != nil {
			t.Fatalf("record step %d of %s: %v", i+1, task.key, err)
		}
	}
	if task.entry == 0 {
		return
	}
	role := task.roles[task.position-1]
	token, err := claim.NewToken(g.project, task.key, role)
	if err != nil {
		t.Fatal(err)
	}
	task.token = token
	task.given = record.RunEntry{Entry: task.entry, Task: "Keep the work of entry " + strconv.FormatInt(task.entry, 10) + ".", Given: "Keep this exact entry."}
	entry := task.given
	// The tree lifecycle's writes take the fact lock, which a connection counted in facts holds.
	if err := store.Transact(pg.InClass(g.ctx, pg.ClassFacts), g.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.OpenTreeLifecycle(ctx, tx, g.project, task.key, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		at := time.Now().UTC()
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: task.key, Index: g.slots, AdmittedAt: at}); err != nil {
			return err
		}
		place := record.TaskPlace{Kind: record.PlaceStep, Position: task.position}
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, task.key, 1, "a"), place,
			record.RunStart{Claim: token, StartedAt: at, Entry: entry, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(task.key, 1, ref.Place(), ref.Starts()), Task: "a", Step: task.position,
					Kind: place.Kind, Role: string(role), Agent: string(token), Generation: 1, StartedAt: &at}
			}})
		if err != nil {
			return err
		}
		task.run = run
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("record the run %s's stop ended: %v", task.key, err)
	}
	if task.session == "" {
		return
	}
	writePrompt(t, g.cfg, token)
	if _, err := g.st.AdmitClaim(g.ctx, supervise.Claim{Token: token, Project: g.project, Tree: task.key, Issue: task.key, Role: role,
		State: supervise.StateQueued, Generation: 1, Session: task.session, ServedEntry: task.entry - 1}); err != nil {
		t.Fatalf("record the claim of %s's %s: %v", task.key, role, err)
	}
}

// migrate runs this release's migrations over the seeded store.
func (g *legacyStopRig) migrate() {
	g.t.Helper()
	if _, err := g.st.Migrate(g.ctx); err != nil {
		g.t.Fatalf("migrate the earlier release's store: %v", err)
	}
}

// open boots the workflow on cfg over transport as run does up to its listing: openWorkflow, with
// the conversion first, then the open of the uncounted runs. It answers openWorkflow's error
// rather than failing the test; the caller stops the workflow.
func (g *legacyStopRig) open(cfg config.Config, transport http.RoundTripper) (*workflowRuntime, error) {
	g.t.Helper()
	tokens := loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}
	log := slog.New(slog.NewJSONHandler(g.logs, nil))
	w, err := openWorkflow(g.ctx, cfg, g.st, stateTestRun, g.project, transport, nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
		appauth.NewInstalled(), log, tokens, repositoriesGitHub(g.t), nil, "", time.Now, nil, nil, ownActs{}, coredaemon.Limits{})
	if err != nil {
		return nil, err
	}
	if err := w.openUncountedRuns(g.ctx); err != nil {
		w.stop()
		g.t.Fatalf("open the uncounted runs: %v", err)
	}
	return w, nil
}

// boot is open under dispatch_token_broker, failing the test on a refused boot, and then the boot's
// fact; the caller stops the workflow.
func (g *legacyStopRig) boot() *workflowRuntime {
	g.t.Helper()
	w, err := g.open(g.cfg, g.transport)
	if err != nil {
		g.t.Fatalf("open the workflow: %v", err)
	}
	if err := w.booted(g.ctx, w.bootRecord); err != nil {
		w.stop()
		g.t.Fatalf("apply the boot's fact: %v", err)
	}
	return w
}

// stands is whether the conversion queue holds a row of issue.
func (g *legacyStopRig) stands(issue string) bool {
	g.t.Helper()
	var count int
	if err := g.pool.QueryRow(g.ctx, `select count(*) from stopped_task_backlogs where issue = $1`, issue).Scan(&count); err != nil {
		g.t.Fatalf("read the conversion queue's row of %s: %v", issue, err)
	}
	return count == 1
}

// queueRow is the conversion queue's row of an issue: whether it stands, and its record of a
// refusal.
type queueRow struct {
	stands, refused, told bool
	refusal               string
}

func (g *legacyStopRig) queued(issue string) queueRow {
	g.t.Helper()
	var row queueRow
	err := g.pool.QueryRow(g.ctx, `select refused_at is not null, coalesce(refusal, ''), told_at is not null
		from stopped_task_backlogs where issue = $1`, issue).Scan(&row.refused, &row.refusal, &row.told)
	if errors.Is(err, pgx.ErrNoRows) {
		return row
	}
	if err != nil {
		g.t.Fatalf("read the conversion queue's row of %s: %v", issue, err)
	}
	row.stands = true
	return row
}

// refusedStopAlert is the kind of the operator's alert of a conversion Dispatch refused
// (backlogLegacyOwnerStops' legacyStopRefusedKind).
const refusedStopAlert = "legacy-stop-refused"

// alerts is how many operator alerts of a refused conversion of issue's old stop the boots of the
// run wrote (alertline.Log's line).
func (g *legacyStopRig) alerts(issue string) int {
	g.t.Helper()
	count := 0
	for line := range strings.Lines(g.logs.String()) {
		var entry struct {
			Msg, Kind, Issue string
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == alertline.Message && entry.Kind == refusedStopAlert && entry.Issue == issue {
			count++
		}
	}
	return count
}

// legacyLaunch is what runs the boot's starts: the supervisor over the store and the fake
// runtime, attached to the workflow.
type legacyLaunch struct {
	g   *legacyStopRig
	w   *workflowRuntime
	sup *supervisor
	rt  *fake.Runtime
}

// supervise restores the store's claims into a supervisor that launches through the fake runtime
// (which provisions each workspace itself) with the daemon's launch specs, and attaches it to w as
// run attaches supervision; every outbox row but a supervise row is held.
func (g *legacyStopRig) supervise(w *workflowRuntime) *legacyLaunch {
	t := g.t
	t.Helper()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	cfg := g.cfg
	launches := specs{
		stateDir: cfg.StateDir, project: g.project, prompts: composer, appOwners: noAppOwners,
		roleOf: cfg.RoleOf, roles: cfg.Roles, deployed: deploymentApps(cfg.Roles), models: cfg.ListedModels(), backendFor: cfg.BackendFor,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, nil
		},
		identity: func(context.Context, appauth.AppRole, claim.Role, ghrepo.Repository) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-implementer[bot]", Email: "1+legion-implementer[bot]@users.noreply.github.com"}, nil
		},
	}
	rt := fake.NewRuntime()
	rt.InPod = true
	log := slog.New(slog.NewJSONHandler(g.logs, nil))
	ctx := pg.Worker(g.ctx, pg.ClassSupervise)
	sup := newSupervisor(ctx, g.st, g.project, rigP, cfg.StateDir, log)
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: g.st, Specs: launches, Clock: stillClock{}, Log: log,
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Hour, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	stored, err := sup.EveryClaimOfProject(ctx)
	if err != nil {
		t.Fatalf("read the stored claims: %v", err)
	}
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore the stored claims: %v", err)
	}
	w.attach(&supervision{supervisor: sup, log: log})
	w.outbox.hold = func(row record.OutboxRow) bool { return row.Kind != record.OutboxKindSupervise }
	return &legacyLaunch{g: g, w: w, sup: sup, rt: rt}
}

// drain runs every outbox row due now once.
func (l *legacyLaunch) drain() {
	l.g.t.Helper()
	if err := l.w.outbox.RunOnce(l.g.ctx); err != nil {
		l.g.t.Fatalf("run the outbox: %v", err)
	}
}

// launches is every Spawn and Resume the runtime was asked for, of token's claim, or of any claim of
// issue where token is "".
func (l *legacyLaunch) launches(token claim.Token, issue string) []fake.Call {
	var of []fake.Call
	for _, call := range l.rt.Calls() {
		if call.Method != "Spawn" && call.Method != "Resume" {
			continue
		}
		if (token != "" && call.Spec.Claim == token) || (token == "" && call.Spec.Issue == issue) {
			of = append(of, call)
		}
	}
	return of
}

// claimOf is token's claim as its machine holds it, and false where no machine holds it.
func (l *legacyLaunch) claimOf(token claim.Token) (supervise.Claim, bool) {
	machine, ok := l.sup.Machine(token)
	if !ok {
		return supervise.Claim{}, false
	}
	machine.Wait()
	return machine.Claim(), true
}

// standing is issue's phase and its task a's state.
func (g *legacyStopRig) standing(issue string) (string, string) {
	g.t.Helper()
	var at, state string
	if err := g.pool.QueryRow(g.ctx, `select i.phase, t.state from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation
		where i.key = $1 and t.task = 'a'`, issue).Scan(&at, &state); err != nil {
		g.t.Fatalf("read %s's phase and task: %v", issue, err)
	}
	return at, state
}

// One store of the earlier release holds an owner's stop of current work, the same stop a person's
// later todo superseded, an automatic stop, a stop for a due step whose role the deployment no
// longer defines, a stop for a later step whose role it no longer defines, and an owner's stop on
// work that has since closed. The upgraded boot moves only the first to Dispatch backlog, with the
// daemon's own marked broker write, and records that move before it starts anything: the issue
// launches nothing while the Dispatch consumer holds the move back. The automatic stop resumes its
// role's claim once, at the entry its run stood on. The due step whose role is gone launches
// nothing: its start is refused at the workflow core's door (refuseLostStart), recorded against the
// step's owed start, and the controller is told once, holding nothing; the step that is not due
// starts nothing and records and tells nothing, and the task's due step resumes. A second boot
// after a person's todo applies no stop again, starts nothing again and tells nothing again.
func TestBrokerBootConvertsOnlyTheLegacyOwnersLatestStop(t *testing.T) {
	t.Parallel()
	g := newLegacyStopRig(t)
	ownerReason := func(key string) string { return "task a of " + key + " was stopped by its owner" }
	implementer := []claim.Role{claim.RoleImplementer}
	withFormatter := []claim.Role{claim.RoleImplementer, legacyFormatter}
	owner := &legacyTask{key: g.r.createIssue(rigP, "Owner paused rollout", ""), state: "stopped", phase: "implementing", status: "in_progress",
		roles: implementer, position: 1, entry: 3, session: "ses-owner-implementer"}
	reentered := &legacyTask{key: g.r.createIssue(rigP, "Person resumed cleanup", ""), state: "stopped", phase: "implementing", status: "in_progress",
		roles: implementer, position: 1}
	failed := &legacyTask{key: g.r.createIssue(rigP, "Automatic tester failure", ""), state: "stopped", phase: "implementing", status: "in_progress",
		roles: implementer, position: 1, entry: 7, session: "ses-automatic-implementer",
		reason: "step 1 (tester) failed and no earlier step of the type implementation can take the work"}
	lostRole := &legacyTask{key: g.r.createIssue(rigP, "Dropped formatter due now", ""), state: "stopped", phase: "step", status: "in_progress",
		roles: withFormatter, position: 2, entry: 2, session: "ses-due-formatter",
		reason: "step 2 names the role formatter, which the deployment no longer defines"}
	notDue := &legacyTask{key: g.r.createIssue(rigP, "Formatter waits behind implementation", ""), state: "stopped", phase: "implementing", status: "in_progress",
		roles: withFormatter, position: 1, entry: 4, session: "ses-waiting-implementer",
		reason: "step 2 names the role formatter, which the deployment no longer defines"}
	closed := &legacyTask{key: g.r.createIssue(rigP, "Shipped archive export", ""), state: "left", phase: "done", status: "done",
		roles: implementer, position: 1}
	owner.reason, reentered.reason, closed.reason = ownerReason(owner.key), ownerReason(reentered.key), ownerReason(closed.key)
	tasks := []*legacyTask{owner, reentered, failed, lostRole, notDue, closed}
	for _, task := range tasks {
		g.seed(task)
	}
	// The earlier release applied the person's later todo, and its stopped task still stood.
	g.person(reentered.key, map[string]any{"status": "todo"})
	if _, err := g.pool.Exec(g.ctx, `update issues set last_dispatch_seq = $2 where key = $1`, reentered.key, g.row(reentered.key).LastSeq); err != nil {
		t.Fatal(err)
	}
	g.migrate()
	if !g.stands(owner.key) {
		t.Fatalf("the migration queued no conversion of %s's owner stop", owner.key)
	}
	mark := g.r.proxy.count()
	told := countCoreObligationTold(t, g.pool)

	w := g.boot()
	defer w.stop()
	// The conversion: the owner's stop is Dispatch backlog, written once by the daemon's own
	// broker token under the queue row's write identity; nothing else moved.
	for _, task := range tasks {
		want := task.status
		switch task {
		case owner:
			want = "backlog"
		case reentered:
			want = "todo"
		}
		if got := g.row(task.key).Status; got != want {
			t.Errorf("conversion: %s after the upgraded boot = %s, want %s", task.key, got, want)
		}
	}
	var writes []proxyRecord
	for _, request := range g.r.proxy.since(mark) {
		if request.Method == http.MethodPost && strings.HasSuffix(request.Route, "/status-writes") {
			writes = append(writes, request)
		}
	}
	if len(writes) != 1 || writes[0].Route != "/api/v2/issues/"+owner.key+"/status-writes" || writes[0].Scheme != "DPoP" ||
		writes[0].Status != http.StatusOK || g.r.introspect(writes[0].Token).Session != dispatch.DaemonSession(rigP) {
		t.Errorf("conversion: the boot's marked status writes = %+v, want the one DPoP write of %s by %s, taken", writes, owner.key, dispatch.DaemonSession(rigP))
	}
	if g.stands(owner.key) {
		t.Errorf("conversion: the queue row of %s stands after its conversion was taken", owner.key)
	}
	var backlogAt *time.Time
	if err := g.pool.QueryRow(g.ctx, `select backlog_at from issues where key = $1`, owner.key).Scan(&backlogAt); err != nil || backlogAt == nil {
		t.Errorf("local-backlog: %s records no backlog stop before any Dispatch event reached the daemon (%v)", owner.key, err)
	}

	// The automatic stop's run reopens at its own place on its original entry, and the boot owes one
	// ordinary start of it.
	resumed := roleEntryRun(t, g.pool, failed.key, claim.RoleImplementer)
	if resumed.Mark != record.RunOpen || resumed.Ref.Place() != failed.run.Ref.Place() ||
		resumed.Ref.Generation() != failed.run.Ref.Generation() || resumed.Ref.Starts() != failed.run.Ref.Starts()+1 ||
		resumed.Entry != failed.given || resumed.Claim != failed.token {
		t.Fatalf("automatic stop resumed as %+v, want one continuation of %+v at its original entry %d", resumed, failed.run, failed.entry)
	}
	starts := roleStartRows(t, g.pool, failed.key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].request.Entry != failed.entry || starts[0].request.PlanTask != "a" {
		t.Fatalf("automatic stop queued %+v, want one ordinary start of task a for entry %d", starts, failed.entry)
	}

	l := g.supervise(w)
	// The boot's starts have settled once both resumed claims launched and the lost role's refused
	// start is on record against its owed start (core_start_errors), which the core's door writes
	// in the transaction that tells the controller (refuseLostStart).
	const refused = "step 2 names the role " + string(legacyFormatter) + ", which the deployment no longer defines"
	settled := func() bool {
		l.drain()
		recorded := startErrorsOfIssue(t, g.pool, lostRole.key)
		return len(l.launches(failed.token, "")) > 0 && len(l.launches(notDue.token, "")) > 0 &&
			len(recorded) == 1 && strings.HasPrefix(recorded[0], refused)
	}
	if !testwait.Holds(2*time.Minute, 200*time.Millisecond, settled) {
		t.Fatalf("the boot's starts did not settle: %s launched %d times, %s %d times, %s's start errors %q, %d controller notices of %s; runtime calls %+v",
			failed.token, len(l.launches(failed.token, "")), notDue.token, len(l.launches(notDue.token, "")), lostRole.key,
			startErrorsOfIssue(t, g.pool, lostRole.key), told(lostRole.key), lostRole.key, l.rt.Methods())
	}
	// More drains change nothing below.
	l.drain()
	l.drain()

	// Dispatch backlog wants no agent on the owner's issue: nothing of it launches.
	if launched := l.launches("", owner.key); len(launched) != 0 {
		t.Errorf("owner-launched: %s, in Dispatch backlog, was launched %d times: %+v", owner.key, len(launched), launched)
	}
	// The automatic stop's claim relaunches once, given its original entry's task.
	if launched := l.launches(failed.token, ""); len(launched) != 1 {
		t.Errorf("entry-launch: %s was launched %d times, want once", failed.token, len(launched))
	}
	if got, ok := l.claimOf(failed.token); !ok || got.Pending == nil || got.Pending.Entry != failed.entry || got.Pending.PlanTask != "a" {
		t.Errorf("entry-launch: %s holds %+v (machine %t), want the task of task a at entry %d", failed.token, got.Pending, ok, failed.entry)
	}
	// The due step whose role the deployment no longer defines launches nothing, its refused start is
	// on record, the controller is told once, and neither its task nor its issue is held.
	if launched := l.launches(lostRole.token, ""); len(launched) != 0 {
		t.Errorf("lost-role: %s was launched %d times, want none: its start is refused before any launch", lostRole.token, len(launched))
	}
	if recorded := startErrorsOfIssue(t, g.pool, lostRole.key); len(recorded) != 1 || !strings.HasPrefix(recorded[0], refused) {
		t.Errorf("lost-role: the start errors of %s = %q, want the one refusal %q", lostRole.key, recorded, refused)
	}
	if got := told(lostRole.key); got != 1 {
		t.Errorf("lost-role: %s told the controller of its refused start %d times, want exactly once", lostRole.key, got)
	}
	// The step that is not due starts nothing of the role and records and tells nothing; the task's
	// due step resumes.
	if recorded := startErrorsOfIssue(t, g.pool, notDue.key); len(recorded) != 0 {
		t.Errorf("not-due: %s holds the start errors %q at boot for a step that is not due, want none", notDue.key, recorded)
	}
	if got := told(notDue.key); got != 0 {
		t.Errorf("not-due: %s told the controller %d times at boot for a step that is not due, want none", notDue.key, got)
	}
	if launched := l.launches(notDue.token, ""); len(launched) != 1 {
		t.Errorf("not-due: %s was launched %d times, want its due step resumed once", notDue.token, len(launched))
	}
	notDueFormatter, err := claim.NewToken(g.project, notDue.key, legacyFormatter)
	if err != nil {
		t.Fatal(err)
	}
	if launched := l.launches(notDueFormatter, ""); len(launched) != 0 {
		t.Errorf("not-due: %s was launched %d times before its step is due", notDueFormatter, len(launched))
	}
	for _, task := range []*legacyTask{lostRole, notDue, failed} {
		if at, state := g.standing(task.key); at == "held" || state != "running" {
			t.Errorf("no-hold: %s stands %s with task a %s, want its task running and no hold", task.key, at, state)
		}
	}
	if _, state := g.standing(closed.key); state != "left" {
		t.Errorf("history: %s's task is %s, want the closed run's task left", closed.key, state)
	}
	w.stop()

	// A person's todo after the conversion: the next boot converts nothing again.
	g.person(owner.key, map[string]any{"status": "todo"})
	again := g.boot()
	defer again.stop()
	if got := g.row(owner.key).Status; got != "todo" {
		t.Errorf("second-boot: the second boot reapplied the owner stop: %s is %s, want todo", owner.key, got)
	}
	if rows := roleStartRows(t, g.pool, failed.key, claim.RoleImplementer); len(rows) != 0 ||
		roleEntryRun(t, g.pool, failed.key, claim.RoleImplementer).Ref != resumed.Ref {
		t.Errorf("second-boot: the second boot started the resumed run again: start rows %+v", rows)
	}
	if got := told(lostRole.key); got != 1 {
		t.Errorf("second-boot: %s told the controller of its refused start %d times after the second boot, want still once", lostRole.key, got)
	}
	if recorded := startErrorsOfIssue(t, g.pool, lostRole.key); len(recorded) != 1 || !strings.HasPrefix(recorded[0], refused) {
		t.Errorf("second-boot: the start errors of %s after the second boot = %q, want still the one refusal %q", lostRole.key, recorded, refused)
	}
}

// A child's owner stopped its task a while its task b ran, so the earlier release wrote no hold of
// the issue, and a person then moved the child to todo, which that release applied without ending
// the stop (only a version, or a todo on a root, ended one): the record's last sequence is the
// todo's, and the issue's last movement is that apply. The person's todo came after the stop, so
// it prevails: the boot writes no backlog and drops the conversion. The stop's time is read from
// the stopped task's own run, never from the issue's last movement or hold.
func TestBrokerBootKeepsAPersonsTodoThatCameAfterAChildsStop(t *testing.T) {
	t.Parallel()
	g := newLegacyStopRig(t)
	parent := g.r.createIssue(rigP, "Parent of a stopped child", "")
	child := g.r.createIssue(rigP, "Child whose owner stopped it", "")
	for _, key := range []string{parent, child} {
		g.person(key, map[string]any{"status": "todo", "labels": []string{"legion"}})
		g.person(key, map[string]any{"status": "in_progress"})
	}
	g.person(child, map[string]any{"parent": parent})
	stoppedAt := g.row(child).LastSeq
	if _, err := g.pool.Exec(g.ctx, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, handed_over)
		values ($1, $1, $2, $1, 'implementing', 1, 'in_progress', 'in_progress', 'A', $3, 'acme/widgets', 'acme/widgets', 'main', true)`,
		parent, rigP, g.row(parent).LastSeq); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pool.Exec(g.ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, dispatch_status, rank,
		last_dispatch_seq, repo, github_repo, default_branch, handed_over)
		values ($1, $2, $2, $3, $1, 'implementing', 1, 'in_progress', 'in_progress', 'B', $4, 'acme/widgets', 'acme/widgets', 'main', true)`,
		child, parent, rigP, stoppedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pool.Exec(g.ctx, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', 'old-plan', 'legacy-owner', now())`, child); err != nil {
		t.Fatal(err)
	}
	for _, task := range []struct{ id, state, reason string }{{"a", "stopped", "task a of " + child + " was stopped by its owner"}, {"b", "running", ""}} {
		if _, err := g.pool.Exec(g.ctx, `insert into plan_tasks
			(issue, generation, task, plan_version, block_text, needs, merges, state, running_kind, position, stopped_reason)
			values ($1, 1, $2, 1, 'Keep the work.', '{}', false, $3, 'step', 1, $4)`, child, task.id, task.state, task.reason); err != nil {
			t.Fatal(err)
		}
		if _, err := g.pool.Exec(g.ctx, `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
			values ($1, 1, $2, 1, 'implementer', 'implementation', 'implementer', 'implementer')`, child, task.id); err != nil {
			t.Fatal(err)
		}
	}
	// Task a's run, which its owner's stop ended.
	token, err := claim.NewToken(g.project, child, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(pg.InClass(g.ctx, pg.ClassFacts), g.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		at := time.Now().UTC()
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, child, 1, "a"), place,
			record.RunStart{Claim: token, StartedAt: at, Entry: record.RunEntry{Entry: 2, Task: "Implement a.", Given: "Implement a."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(child, 1, ref.Place(), ref.Starts()), Task: "a", Step: 1,
						Kind: place.Kind, Role: string(claim.RoleImplementer), Agent: string(token), Generation: 1, StartedAt: &at}
				}})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatalf("record task a's run: %v", err)
	}
	// The stop came after the run's start; the person's todo comes after the stop. Dispatch dates
	// the todo's event by its Postgres's clock (now()), the test DSN's Postgres, which holds the
	// store too, and the run's start was read on this process's clock: once that Postgres reads
	// later than the run's start as stored, every event it dates from then on is dated after the
	// stop, whatever the skew between the two clocks.
	type stopClocks struct{ Postgres, RunStart time.Time }
	testwait.Until(t, "the test Postgres's clock, which dates Dispatch's events, to read later than the start of "+child+"'s stopped run",
		func() (stopClocks, bool) {
			var read stopClocks
			if err := g.pool.QueryRow(g.ctx, `select clock_timestamp(), max(started_at) from step_starts where issue = $1`, child).
				Scan(&read.Postgres, &read.RunStart); err != nil {
				t.Fatalf("read the test Postgres's clock and the start of %s's stopped run: %v", child, err)
			}
			return read, read.Postgres.After(read.RunStart)
		})
	g.person(child, map[string]any{"status": "todo"})
	todo := g.row(child)
	if todo.Status != "todo" || todo.LastSeq <= stoppedAt {
		t.Fatalf("the person's todo of %s = %+v, want todo after sequence %d", child, todo, stoppedAt)
	}
	// The earlier release applied that todo: the record stands at its sequence, and the issue's last
	// movement is the apply, after the todo.
	if _, err := g.pool.Exec(g.ctx, `update issues set last_dispatch_seq = $2, dispatch_status = 'todo', moved_at = now() + interval '1 second'
		where key = $1`, child, todo.LastSeq); err != nil {
		t.Fatal(err)
	}
	g.migrate()
	if !g.stands(child) {
		t.Fatalf("the migration queued no conversion of %s's owner stop", child)
	}
	w, err := g.open(g.cfg, g.transport)
	if err != nil {
		t.Fatalf("open the workflow: %v", err)
	}
	defer w.stop()
	after := g.row(child)
	if after.Status != "todo" || after.LastSeq != todo.LastSeq {
		t.Errorf("later-todo: the boot moved %s to %s at sequence %d over the person's todo at %d, want todo and no write",
			child, after.Status, after.LastSeq, todo.LastSeq)
	}
	if g.stands(child) {
		t.Errorf("later-todo: the conversion of %s still stands after the person's later todo prevailed", child)
	}
}

// refusingTransport is the daemon's Dispatch transport with one write answered as Dispatch answers
// a refusal no release of the daemon names: POST path answers 409 and a code of its own, and asked
// counts the answers.
type refusingTransport struct {
	next  http.RoundTripper
	path  string
	asked atomic.Int32
}

func (r *refusingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodPost || request.URL.Path != r.path {
		return r.next.RoundTrip(request)
	}
	if request.Body != nil {
		_, _ = io.Copy(io.Discard, request.Body)
		_ = request.Body.Close()
	}
	r.asked.Add(1)
	const body = `{"code":"LEGACY_STOP_UNLISTED","error":"a refusal no release of the daemon names"}`
	return &http.Response{StatusCode: http.StatusConflict, Status: "409 Conflict", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)), Request: request}, nil
}

// Two owner stops whose conversions are refused for good: Dispatch's own 403 STATUS_WRITE_NOT_PERMITTED to
// a daemon that writes with the shared token, which no daemon's broker session proves, and a 409
// with a code no release of the daemon names, which a transport in front of Dispatch answers for
// the second issue. The boot goes on. Each refusal is recorded on its queue row and the operator is
// told of it once, through the alert route. A later boot under the broker neither writes the move
// again nor tells the operator again, and both issues keep the status their person gave them.
func TestBrokerBootTellsTheOperatorOnceOfAConversionDispatchRefuses(t *testing.T) {
	t.Parallel()
	g := newLegacyStopRig(t)
	refused := &legacyTask{key: g.r.createIssue(rigP, "Shared token stop", ""), state: "stopped", phase: "implementing", status: "in_progress",
		roles: []claim.Role{claim.RoleImplementer}, position: 1}
	unlisted := &legacyTask{key: g.r.createIssue(rigP, "Unlisted refusal stop", ""), state: "stopped", phase: "implementing", status: "in_progress",
		roles: []claim.Role{claim.RoleImplementer}, position: 1}
	for _, task := range []*legacyTask{refused, unlisted} {
		task.reason = "task a of " + task.key + " was stopped by its owner"
		g.seed(task)
	}
	g.migrate()
	shared := g.cfg
	shared.DispatchTokenBroker = false
	shared.DispatchTokenFile = g.r.file("legacy-stop-shared-token", g.r.dispatch.token)
	sharedTransport, err := settledDispatch(g.ctx, shared, getenvOf(nil), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	refusing := &refusingTransport{next: sharedTransport, path: "/api/v2/issues/" + unlisted.key + "/status-writes"}
	mark := g.r.proxy.count()
	w, err := g.open(shared, refusing)
	if err != nil {
		t.Fatalf("boot-refused: openWorkflow failed on Dispatch's refusal of a conversion: %v; want the boot to go on", err)
	}
	w.stop()
	var answered []proxyRecord
	for _, request := range g.r.proxy.since(mark) {
		if request.Method == http.MethodPost && request.Route == "/api/v2/issues/"+refused.key+"/status-writes" {
			answered = append(answered, request)
		}
	}
	if len(answered) != 1 || answered[0].Status != http.StatusForbidden || answered[0].Code != "STATUS_WRITE_NOT_PERMITTED" {
		t.Fatalf("Dispatch answered the shared token's conversion of %s with %+v, want one 403 STATUS_WRITE_NOT_PERMITTED", refused.key, answered)
	}
	if got := refusing.asked.Load(); got != 1 {
		t.Fatalf("the conversion of %s asked for %d writes, want one, answered 409 LEGACY_STOP_UNLISTED", unlisted.key, got)
	}
	for _, tc := range []struct {
		task *legacyTask
		code string
	}{{refused, "STATUS_WRITE_NOT_PERMITTED"}, {unlisted, "LEGACY_STOP_UNLISTED"}} {
		if row := g.queued(tc.task.key); !row.stands || !row.refused || !strings.Contains(row.refusal, tc.code) || !row.told {
			t.Errorf("row-disposition: the queue row of %s = %+v, want it kept with the refusal %s recorded and told", tc.task.key, row, tc.code)
		}
		if got := g.alerts(tc.task.key); got != 1 {
			t.Errorf("told-once: the boot wrote %d alerts of the refused conversion of %s, want one", got, tc.task.key)
		}
		if got := g.row(tc.task.key).Status; got != "in_progress" {
			t.Errorf("no-write: %s is %s after its refused conversion, want in_progress", tc.task.key, got)
		}
	}

	mark = g.r.proxy.count()
	again, err := g.open(g.cfg, g.transport)
	if err != nil {
		t.Fatalf("retried: the boot under the broker failed after the conversions were refused: %v", err)
	}
	again.stop()
	for _, request := range g.r.proxy.since(mark) {
		if request.Method == http.MethodPost && strings.HasSuffix(request.Route, "/status-writes") {
			t.Errorf("retried: the boot under the broker wrote %s %s after the conversion was refused", request.Method, request.Route)
		}
	}
	for _, task := range []*legacyTask{refused, unlisted} {
		if got := g.alerts(task.key); got != 1 {
			t.Errorf("told-again: after the second boot the run holds %d alerts of the refused conversion of %s, want still one", got, task.key)
		}
		if got := g.row(task.key).Status; got != "in_progress" {
			t.Errorf("retried: %s is %s after the second boot, want in_progress", task.key, got)
		}
		if row := g.queued(task.key); !row.stands || !row.told {
			t.Errorf("row-disposition: the queue row of %s after the second boot = %+v, want it kept, told", task.key, row)
		}
	}
}
