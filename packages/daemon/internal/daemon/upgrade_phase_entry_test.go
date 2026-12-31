package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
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
	t.Run("upgrade to Dispatch tasks", func(t *testing.T) {
		checkPhaseEntryUpgrade(t, false)
	})
	t.Run("phase entry rollback and roll-forward", func(t *testing.T) {
		checkPhaseEntryUpgrade(t, true)
	})
}

func checkPhaseEntryUpgrade(t *testing.T, wayBack bool) {
	t.Helper()
	ctx := context.Background()
	st := preEntryStore(t)
	pool := st.Pool()
	log := quietLogger()
	records := record.NewStore()
	const deliveryTask = "Test the change. Issue: UPGRADE-802. Phase: testing."

	shapes := []upgradeShape{
		{key: "UPGRADE-801", title: "the claim that confirmed its assignment", assignment: "a-801",
			claimed: true, serving: "a-801", state: supervise.StateWorking, session: "ses-801",
			wantGiven: 1, wantServed: 1},
		{key: "UPGRADE-802", title: "the claim holding a delivery of it", assignment: "a-802",
			claimed: true, state: supervise.StateWorking, session: "ses-802", delivery: "a-802",
			wantGiven: 1},
		{key: "UPGRADE-803", title: "the claim never given it", assignment: "a-803-entered-again",
			claimed: true, serving: "a-803-handed-out", state: supervise.StateReady, session: "ses-803"},
		{key: "UPGRADE-805", title: "the claim whose session ended", assignment: "a-805",
			claimed: true, state: supervise.StateQueued, session: "ses-805"},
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
			// The release before the entry wrote its slot row as this insert. Today's PutSlot also reads
			// admission_slot_reservations, a table that release's schema does not hold.
			if _, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, $2, $3)`,
				shape.key, index, time.Now().UTC()); err != nil {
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
				serving_generation, serving_assignment)
				values ($1, $2, $3, $4, 'tester', 1, $5, '', $6, 0, 0, 0, 0, $7, 1, $8)`,
				string(tokens[shape.key]), project, root.Key, shape.key, shape.session, string(shape.state),
				[]byte("capability-"+shape.key), shape.serving); err != nil {
				t.Fatalf("record the claim of %s: %v", shape.key, err)
			}
		}
		if shape.delivery != "" {
			if _, err := pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase,
				generation, queued_at, marked_by, interrupted, assignment)
				values ($1, $2, $3, 'testing', 1, now(), '', false, $4)`,
				string(tokens[shape.key]), "outbox:"+shape.key, deliveryTask,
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

	if wayBack {
		applyPhaseEntryMigration(t, st)
	} else {
		applied, err := st.Migrate(ctx)
		if err != nil {
			t.Fatalf("run the upgrade: %v", err)
		}
		if want := 1 + migrationsAbove(t); applied != want {
			t.Fatalf("the upgrade applied %d migrations, want %d including the phase entry", applied, want)
		}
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
	if wayBack {
		upgradeRecoveryReadsAnswer(t, pool, tokens["UPGRADE-802"], "UPGRADE-802")
		upgradeRollForwardRetainsTheNewClaimEntry(t, st, w, root)
		return
	}

	applyFactPass(t, pool, upgradeRoot, "upgrade-pass", w.handlers...)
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
		type start struct {
			id         int64
			assignment string
			task       string
			entry      int64
			resend     bool
		}
		var want, staged []start
		if id, found := leftRows[shape.key]; found {
			want = append(want, start{id: id, assignment: shape.assignment + "-left", task: shape.leftTask})
		}
		if id, found := owedRows[shape.key]; found {
			want = append(want, start{id: id, assignment: shape.assignment, task: shape.owedTask, entry: 1, resend: shape.wantGiven > 0})
		}
		for _, row := range source.Outbox {
			if row.Kind != record.OutboxKindSupervise {
				continue
			}
			decoded, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode retained supervise row %d of %s: %v", row.ID, shape.key, err)
			}
			request := decoded.(record.SuperviseRequest)
			if row.Issue != shape.key || request.Tree != root.Key || request.Claim != "" ||
				request.Op != "start" || request.Role != claim.RoleTester || request.Phase != phase.Testing ||
				request.Generation != 1 || !request.NeedsSlot {
				t.Fatalf("retained row %d on %s = %+v, want a positional tester start for %s in tree %s at generation 1 waiting for a slot",
					row.ID, row.Issue, request, shape.key, root.Key)
			}
			staged = append(staged, start{id: row.ID, assignment: request.Assignment, task: request.Task, entry: request.Entry, resend: request.ResendEntry})
		}
		if !slices.Equal(staged, want) {
			t.Fatalf("the staged starts of %s = %+v, want %+v", shape.key, staged, want)
		}
		if live := sweptStarts(t, pool, shape.key); len(live) != 0 {
			t.Fatalf("the admission pass left live positional starts for %s: %+v", shape.key, live)
		}
	}

	held := claimsByToken(t, st)
	if c, found := held[tokens["UPGRADE-805"]]; !found || c.State != supervise.StateQueued ||
		c.Session != "ses-805" || c.Locator != nil {
		t.Fatalf("the claim of UPGRADE-805 = %+v (found %t), want queued, retaining ses-805, without a process", c, found)
	}

	for _, shape := range shapes {
		c, found := held[tokens[shape.key]]
		if !shape.claimed {
			if found {
				t.Fatalf("the admission pass created a claim for %s: %+v", shape.key, c)
			}
			continue
		}
		if !found {
			t.Fatalf("the admission pass lost the claim for %s", shape.key)
		}
		if shape.delivery == "" && c.Pending != nil {
			t.Fatalf("the admission pass queued a legacy delivery for %s: %+v", shape.key, c.Pending)
		}
		if shape.delivery != "" && (c.Pending == nil || c.Pending.ID != "outbox:"+shape.key ||
			c.Pending.Entry != 1 || c.Pending.Task != deliveryTask) {
			t.Fatalf("the admission pass left delivery %+v for %s, want its original task at entry 1", c.Pending, shape.key)
		}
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
