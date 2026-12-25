package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const phaseEntryMigration = 20261111225552

const olderReleasesNewestMigration = 20261112180548

var appliedWithTheFixture = []int{20261112215432, 20261124060500, 20261125181828}

const (
	upgradeProject = "UPGRADE"
	upgradeRoot    = "UPGRADE-800"
)

func preEntryStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_phase_entry_upgrade"))
	if err != nil {
		t.Fatalf("open the database of the release before the phase entry: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	widened := false
	for _, migration := range all {
		if migration.Version == phaseEntryMigration || withheldByFixture(migration.Version) {
			continue
		}
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, migration.SQL); err != nil {
				return err
			}
			if migration.Version > math.MaxInt32 && !widened {
				if _, err := tx.Exec(ctx, "alter table schema_version alter column version type bigint"); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
	return st
}

func withheldByFixture(version int) bool {
	return version > olderReleasesNewestMigration && !slices.Contains(appliedWithTheFixture, version)
}

func migrationsAbove(t *testing.T) int {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	withheld := 0
	for _, migration := range all {
		if withheldByFixture(migration.Version) {
			withheld++
		}
	}
	return withheld
}

func putPreEntryIssue(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, parent, phase, generation, status, rank, handed_over,
		last_dispatch_seq, dispatch_status, repo, default_branch, github_repo)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
		issue.Key, issue.Tree, issue.Project, issue.Title, issue.Parent, string(issue.Phase), int64(issue.Generation), issue.Status,
		issue.Rank, issue.HandedOver, issue.LastDispatchSeq, issue.DispatchStatus, issue.Repo, issue.DefaultBranch, issue.GitHubRepo)
	if err != nil {
		return fmt.Errorf("record issue %s with the release before the phase entry's columns: %w", issue.Key, err)
	}
	return nil
}

type upgradeShape struct {
	key           string
	title         string
	assignment    string
	claimed       bool
	serving       string
	state         supervise.ClaimState
	suspendedBy   supervise.SuspendSource
	session       string
	delivery      string
	owedTask      string
	leftTask      string
	owedDelivered bool
	wantGiven     int64
	wantServed    int64
}

func TestTheUpgradeToThePhaseEntrySendsEachRoleBehindItTheWorkItsEntryNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := preEntryStore(t)
	pool := st.Pool()
	log := quietLogger()
	records := record.NewStore()

	shapes := []upgradeShape{
		{key: "UPGRADE-801", title: "the claim that confirmed its assignment", assignment: "a-801",
			claimed: true, serving: "a-801", state: supervise.StateWorking, session: "ses-801",
			wantGiven: 1, wantServed: 1},
		{key: "UPGRADE-802", title: "the claim holding a delivery of it", assignment: "a-802",
			claimed: true, state: supervise.StateWorking, session: "ses-802", delivery: "a-802",
			wantGiven: 1},
		{key: "UPGRADE-803", title: "the claim never given it", assignment: "a-803-entered-again",
			claimed: true, serving: "a-803-handed-out", state: supervise.StateReady, session: "ses-803"},
		{key: "UPGRADE-804", title: "the claim an operator suspended", assignment: "a-804",
			claimed: true, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByOperator, session: "ses-804"},
		{key: "UPGRADE-805", title: "the claim an idle release suspended", assignment: "a-805",
			claimed: true, state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased, session: "ses-805"},
		{key: "UPGRADE-806", title: "the role with no claim row", assignment: "a-806"},
		{key: "UPGRADE-807", title: "the role whose start was still owed", assignment: "a-807",
			claimed: true, state: supervise.StateReady, session: "ses-807",
			owedTask: "Test the change. Issue: UPGRADE-807. Phase: testing. Handoff: test version 1."},
		{key: "UPGRADE-808", title: "the claim that confirmed it, owed the retry of its own phase", assignment: "a-808",
			claimed: true, serving: "a-808", state: supervise.StateReady, session: "ses-808",
			owedTask:  "Test the change again. Issue: UPGRADE-808. Phase: testing. Retry: the tester's claim failed.",
			wantGiven: 1, wantServed: 1},
		{key: "UPGRADE-809", title: "the role owed a start of an entry it has left", assignment: "a-809",
			claimed: true, state: supervise.StateReady, session: "ses-809",
			leftTask: "Test the change. Issue: UPGRADE-809. Phase: testing. Handoff: test version 1.",
			owedTask: "Test the change. Issue: UPGRADE-809. Phase: testing. Handoff: test version 2."},
		{key: "UPGRADE-810", title: "the claim never given it, owed the row it had queued a task from", assignment: "a-810-entered-again",
			claimed: true, serving: "a-810-handed-out", state: supervise.StateReady, session: "ses-810",
			owedTask:      "Test the change. Issue: UPGRADE-810. Phase: testing. Handoff: test version 2.",
			owedDelivered: true},
	}

	project, err := claim.ProjectToken(upgradeProject)
	if err != nil {
		t.Fatal(err)
	}
	root := record.Issue{Key: upgradeRoot, Tree: upgradeRoot, Project: upgradeProject, Title: "the root",
		Phase: phase.Accepting, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
		Rank: upgradeRoot, HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	issues := map[string]record.Issue{}
	tokens := map[string]claim.Token{}
	for _, shape := range shapes {
		parent := root.Key
		issues[shape.key] = record.Issue{Key: shape.key, Tree: root.Key, Parent: &parent, Project: upgradeProject,
			Title: shape.title, Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: shape.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		token, err := claim.NewToken(project, shape.key, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		tokens[shape.key] = token
	}

	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putPreEntryIssue(ctx, tx, root); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, $3)`,
			string(project), root.Key, string(treelifecycle.AuthorityWorkflow)); err != nil {
			return err
		}
		for index, shape := range shapes {
			if err := putPreEntryIssue(ctx, tx, issues[shape.key]); err != nil {
				return err
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: shape.key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the tree as the release before the phase entry left it: %v", err)
	}

	owedRows, leftRows := map[string]int64{}, map[string]int64{}
	for _, shape := range shapes {
		if _, err := pool.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, assignment)
			values ($1, 'tester', $2, '', 0, '', $3)`, shape.key, string(tokens[shape.key]), shape.assignment); err != nil {
			t.Fatalf("record the phases row of %s: %v", shape.key, err)
		}
		if shape.claimed {
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, capability_hash,
				serving_generation, serving_assignment, suspended_by)
				values ($1, $2, $3, $4, 'tester', 1, $5, '', $6, 0, 0, 0, 0, $7, 1, $8, $9)`,
				string(tokens[shape.key]), project, root.Key, shape.key, shape.session, string(shape.state),
				[]byte("capability-"+shape.key), shape.serving, string(shape.suspendedBy)); err != nil {
				t.Fatalf("record the claim of %s: %v", shape.key, err)
			}
		}
		if shape.delivery != "" {
			if _, err := pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase,
				generation, queued_at, marked_by, interrupted, assignment)
				values ($1, $2, $3, 'testing', 1, now(), '', false, $4)`,
				string(tokens[shape.key]), "outbox:"+shape.key, "Test the change. Issue: "+shape.key+". Phase: testing.",
				shape.delivery); err != nil {
				t.Fatalf("record the delivery in flight on %s: %v", shape.key, err)
			}
		}
		owes := func(task, assignment string) int64 {
			t.Helper()
			payload, err := json.Marshal(map[string]any{"op": "start", "tree": root.Key, "role": "tester",
				"phase": "testing", "generation": 1, "assignment": assignment, "needsSlot": true, "task": task})
			if err != nil {
				t.Fatal(err)
			}
			var row int64
			if err := pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ('supervise', $1, $2, 0, now(), '') returning id`, shape.key, string(payload)).Scan(&row); err != nil {
				t.Fatalf("record a start %s still owes its tester: %v", shape.key, err)
			}
			return row
		}
		if shape.leftTask != "" {
			leftRows[shape.key] = owes(shape.leftTask, shape.assignment+"-left")
		}
		if shape.owedTask != "" {
			owedRows[shape.key] = owes(shape.owedTask, shape.assignment)
		}
		if shape.owedDelivered {
			if _, err := pool.Exec(ctx, "update claims set delivered_rows = array[$1::bigint] where token = $2",
				owedRows[shape.key], string(tokens[shape.key])); err != nil {
				t.Fatalf("record the row %s's tester already queued a task from: %v", shape.key, err)
			}
		}
	}

	var assigned int
	if err := pool.QueryRow(ctx, "select count(*) from phases where assignment <> ''").Scan(&assigned); err != nil {
		t.Fatalf("read the phases rows the release before this one left: %v", err)
	}
	if assigned != len(shapes) {
		t.Fatalf("phases rows carrying an assignment = %d, want %d: the record this upgrade is read on is the old one", assigned, len(shapes))
	}
	if _, err := pool.Exec(ctx, "update phases set entry = 1 where issue = $1", shapes[0].key); err == nil {
		t.Fatal("raising a phases row's entry before the migration was taken, want the column to be unknown: the fixture is not the old shape")
	}

	applied, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("run the upgrade: %v", err)
	}
	if want := 1 + migrationsAbove(t); applied != want {
		t.Fatalf("the upgrade applied %d migrations, want the phase entry and the %d above the older release's newest: every other migration is the fixture's own",
			applied, want-1)
	}

	for _, shape := range shapes {
		var entry int64
		var entryTask string
		if err := pool.QueryRow(ctx, "select entry, entry_task from phases where issue = $1 and role = 'tester'",
			shape.key).Scan(&entry, &entryTask); err != nil {
			t.Fatalf("read the phases row of %s after the upgrade: %v", shape.key, err)
		}
		if entry != 1 || entryTask != shape.owedTask {
			t.Fatalf("the phases row of %s (%s) = entry %d carrying %q, want entry 1 carrying %q: a role that release handed work is at entry 1, with the task of the start it still owes",
				shape.key, shape.title, entry, entryTask, shape.owedTask)
		}
		if owed, owes := owedRows[shape.key]; owes {
			carried, resend := stampOf(t, pool, owed)
			if carried != 1 || resend != (shape.wantGiven > 0) {
				t.Fatalf("the start row %d %s (%s) still owes its tester carries entry %d marked a resend %v, want entry 1 marked %v: the row the issue owes is the start of entry 1, and the mark is what has a claim already at that entry take its task",
					owed, shape.key, shape.title, carried, resend, shape.wantGiven > 0)
			}
		}
		if left, has := leftRows[shape.key]; has {
			carried, resend := stampOf(t, pool, left)
			if carried != 0 || resend {
				t.Fatalf("the start row %d %s (%s) owes under a token it has left carries entry %d marked a resend %v, want no entry and no mark: the fill reads the token its phases row names",
					left, shape.key, shape.title, carried, resend)
			}
		}
		if !shape.claimed {
			continue
		}
		var given, served int64
		if err := pool.QueryRow(ctx, "select given_entry, served_entry from claims where token = $1",
			string(tokens[shape.key])).Scan(&given, &served); err != nil {
			t.Fatalf("read the claim of %s after the upgrade: %v", shape.key, err)
		}
		if given != shape.wantGiven || served != shape.wantServed {
			t.Fatalf("the claim of %s (%s) was given entry %d and served entry %d, want %d and %d",
				shape.key, shape.title, given, served, shape.wantGiven, shape.wantServed)
		}
	}

	w := &workflowRuntime{pool: pool, records: records, dispatchProject: upgradeProject, bootID: "test-boot", log: log}
	engine := workflow.New(records, workflow.Config{Project: upgradeProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, w.workflowCore)
	admission := admit.New(records, engine, len(shapes), upgradeProject, log)
	w.engine, w.admission, w.handlers = engine, admission, []intake.Handler{engine, admission}
	if owed, err := w.owesEntryWork(ctx); err != nil || owed {
		t.Fatalf("the entry sweep gate over migrated positional testers = %t, %v, want no work to enqueue", owed, err)
	}
	w.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now())
	for _, shape := range shapes {
		stage, err := store.ReadTaskWorkflowImport(ctx, pool, shape.key)
		if err != nil || stage.ID == "" || stage.Imported {
			t.Fatalf("retained import of %s = %+v, %v, want the staged predecessor state", shape.key, stage, err)
		}
		var source struct {
			Phases []struct {
				Claim string `json:"claim"`
				Entry int64  `json:"entry"`
				Task  string `json:"entry_task"`
			} `json:"phases"`
			Outbox []record.OutboxRow `json:"outbox"`
		}
		if err := json.Unmarshal(stage.Legacy, &source); err != nil {
			t.Fatal(err)
		}
		if len(source.Phases) != 1 || source.Phases[0].Claim != string(tokens[shape.key]) ||
			source.Phases[0].Entry != 1 || source.Phases[0].Task != shape.owedTask {
			t.Fatalf("the import of %s retained phase rows %+v, want its tester at entry 1 carrying %q", shape.key, source.Phases, shape.owedTask)
		}
		var want []int64
		if id, found := leftRows[shape.key]; found {
			want = append(want, id)
		}
		if id, found := owedRows[shape.key]; found {
			want = append(want, id)
		}
		var staged, live []int64
		for _, row := range source.Outbox {
			if row.Kind == record.OutboxKindSupervise {
				staged = append(staged, row.ID)
			}
		}
		for _, start := range sweptStarts(t, pool, shape.key) {
			live = append(live, start.id)
		}
		if !slices.Equal(staged, want) || !slices.Equal(live, want) {
			t.Fatalf("the starts of %s are staged %v and live %v, want the original rows %v in both", shape.key, staged, live, want)
		}
	}

	held := claimsByToken(t, st)
	if c := held[tokens["UPGRADE-804"]]; !c.RuleHolds() {
		t.Fatalf("the claim of UPGRADE-804 = state %q suspended by %q, want the operator's suspension preserved", c.State, c.SuspendedBy)
	}
	if c := held[tokens["UPGRADE-805"]]; !c.Released() || !c.RuleMayResume() {
		t.Fatalf("the claim of UPGRADE-805 = state %q suspended by %q, want the resumable idle release preserved", c.State, c.SuspendedBy)
	}

	upgradeOwedStartGivesItsEntry(t, st, issues["UPGRADE-807"], held[tokens["UPGRADE-807"]], owedRows["UPGRADE-807"], false)

	upgradeOwedStartGivesItsEntry(t, st, issues["UPGRADE-808"], held[tokens["UPGRADE-808"]], owedRows["UPGRADE-808"], true)

	upgradeOwedStartGivesItsEntry(t, st, issues["UPGRADE-810"], held[tokens["UPGRADE-810"]], owedRows["UPGRADE-810"], false)

	removed := upgradeRecoveryReadsAnswer(t, pool, tokens["UPGRADE-802"], "UPGRADE-802")
	if applied, err := st.Migrate(ctx); err != nil || applied != removed {
		t.Fatalf("roll forward re-applied %d migrations, %v, want the %d that ran their way back", applied, err, removed)
	}
}

func claimsByToken(t *testing.T, st *store.Store) map[claim.Token]supervise.Claim {
	t.Helper()
	project, err := claim.ProjectToken(upgradeProject)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := snapshotClaims(context.Background(), st, project)
	if err != nil {
		t.Fatalf("read the claims the upgrade left: %v", err)
	}
	held := make(map[claim.Token]supervise.Claim, len(claims))
	for _, c := range claims {
		held[c.Token] = c
	}
	return held
}

func stampOf(t *testing.T, pool *store.Pool, row int64) (int64, bool) {
	t.Helper()
	var entry int64
	var resend bool
	if err := pool.QueryRow(context.Background(), `select coalesce((payload->>'entry')::bigint, 0),
		coalesce((payload->>'resendEntry')::boolean, false) from outbox where id = $1`, row).Scan(&entry, &resend); err != nil {
		t.Fatalf("read the start row %d after the upgrade: %v", row, err)
	}
	return entry, resend
}

func upgradeOwedStartGivesItsEntry(t *testing.T, st *store.Store, issue record.Issue, held supervise.Claim, owed int64, resend bool) {
	t.Helper()
	ctx := context.Background()
	pool := st.Pool()
	var payload []byte
	if err := pool.QueryRow(ctx, "select payload from outbox where id = $1", owed).Scan(&payload); err != nil {
		t.Fatalf("read the start row %d %s still owes its tester: %v", owed, issue.Key, err)
	}
	row := record.OutboxRow{ID: owed, Kind: record.OutboxKindSupervise, Issue: issue.Key,
		Payload: json.RawMessage(payload), NextAt: time.Now()}
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the start row %d %s still owes its tester: %v", owed, issue.Key, err)
	}
	request, ok := decoded.(record.SuperviseRequest)
	if !ok || request.Entry != 1 || request.ResendEntry != resend {
		t.Fatalf("the start row %d %s still owes its tester = %+v, want a supervise start of entry 1 marked a resend %v: the fill stamps the entry the row's delivery records, and the mark where its claim already holds that entry",
			owed, issue.Key, decoded, resend)
	}

	project, err := claim.ProjectToken(upgradeProject)
	if err != nil {
		t.Fatal(err)
	}
	sup := newSupervisor(ctx, st, project, strings.ToUpper(project), t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24,
	}
	t.Cleanup(sup.stop)
	machine, _, err := createPinnedForTest(t, sup, ctx, held, "")
	if err != nil {
		t.Fatalf("supervise the claim the upgrade left on %s: %v", issue.Key, err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: upgradeProject, records: record.NewStore(),
		supervisor: sup, trees: st, tokens: outboxTokens{}, project: project, stateDir: t.TempDir(),
		now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("run the start row %d %s still owed its tester: %v", owed, issue.Key, err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)

	if pending := machine.Claim().Pending; pending == nil || pending.Task != request.Task || pending.Entry != 1 {
		t.Fatalf("the delivery the owed start made = %+v, want its own task at entry 1: the row carries the entry to the claim", pending)
	}
	var given int64
	if err := pool.QueryRow(ctx, "select given_entry from claims where token = $1", string(held.Token)).Scan(&given); err != nil {
		t.Fatalf("read the entry the record holds %s's tester as given: %v", issue.Key, err)
	}
	if given != 1 {
		t.Fatalf("the claim of %s was given entry %d once the start it owed ran, want 1: a claim at its role's entry is holding that entry's work, and the sweep sends it nothing",
			issue.Key, given)
	}
}
