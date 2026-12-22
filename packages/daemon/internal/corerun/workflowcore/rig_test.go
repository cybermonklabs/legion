package workflowcore_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// workflowcoreTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Each test clones a database of its own (newRig, testpg.ClonePool) and opens
// pools on it, and go test's default of GOMAXPROCS would run every one of them at once: hundreds on
// a dev box, which opens more connections than a test server allows (SQLSTATE 53300, too many
// clients) and, beside the other packages of a whole run, more shared memory than its /dev/shm
// holds. Four is the CI runner's own count, the one the module's other database packages hold
// (internal/workflow's workflowTestParallelism among them).
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const workflowcoreTestParallelism = 4

// TestMain sets this package's default -parallel (workflowcoreTestParallelism) and drops the
// migrated template newRig clones its databases from (testpg.Main).
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(workflowcoreTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(testpg.Main("legion_workflowcore_test", func() int { return testwait.Run(m) }))
}

// issueKey is the one issue each test seeds, a root of its own tree, at generation 7 of the default
// plan (the task default on today's steps: planner, implementer, tester, reviewer, the owner's
// acceptance, then the retro and the merge).
const issueKey = "LEGION-208"

// epoch is the runner's clock in every test, after any moment the database's own clock writes, so
// the issue's movement (issues.moved_at, which a seed writes at the database's now) is the apply's.
var epoch = time.Date(2027, 6, 1, 9, 0, 0, 0, time.UTC)

type rig struct {
	t    *testing.T
	pool *pgxpool.Pool
	// facts is pool as the daemon hands it out (testpg.ForProject): each runner and each transaction
	// that applies a fact takes it, and so waits in its fact gate and takes the barrier of its project
	// on a connection counted in facts. Seeding and the outbox's own writes take no barrier and read
	// pool itself.
	facts *store.Pool
	clock *clocktest.Fake
	// reads is each pull request whose merge state the rig's engines asked GitHub for.
	reads chan engine.PullRequestKey
	// log is the logger of the rig's engines, which logs nothing where it is nil.
	log *slog.Logger
}

// newRig seeds the issue standing at at, held by hold where at is held, on a migrated database of
// its own.
func newRig(t *testing.T, at phase.Phase, hold *record.Hold) *rig {
	t.Helper()
	pool := testpg.ClonePool(t, "legion_workflowcore_test")
	recordtest.Seed(t, pool, record.Issue{Key: issueKey, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: issueKey, Project: "LEGION", Title: "root", Phase: at, Hold: hold, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, at)
	return &rig{t: t, pool: pool, facts: testpg.ForProject(pool).(*store.Pool), clock: clocktest.New(epoch), reads: make(chan engine.PullRequestKey, 16)}
}

// seedEntry raises entry as role's on the issue, on the run of role's step (recordtest.SeedEntry).
func (r *rig) seedEntry(role claim.Role, entry record.RunEntry) {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), issueKey, role, entry, epoch.Add(-time.Hour))
		return err
	})
}

// seedPullRequest writes pr as the pull request of the issue's task default, sjawhar/legion#42 on
// the issue's branch unless pr names another.
func (r *rig) seedPullRequest(pr record.PullRequest) {
	r.t.Helper()
	pr.Issue, pr.Repo, pr.Task, pr.Generation = issueKey, "sjawhar/legion", "default", 7
	if pr.Number == 0 {
		pr.Number = 42
	}
	if pr.Branch == "" {
		pr.Branch = claim.IssueBranch(issueKey)
	}
	if pr.Failing == nil {
		pr.Failing = []string{}
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, pr, record.PullRequestWritePut)
	})
}

func (r *rig) write(write func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	tx, err := r.pool.Begin(r.t.Context())
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := write(r.t.Context(), tx); err != nil {
		r.t.Fatal(err)
	}
	if err := tx.Commit(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

// adapter is a new adapter over a new store and engine, as a daemon started again builds them,
// the engine logging to the rig's log.
func (r *rig) adapter() workflowcore.Core {
	records := record.NewStore()
	return workflowcore.New(records, r.engine(records))
}

// engine is a new engine over records, as a daemon started again builds it, logging to the rig's
// log.
func (r *rig) engine(records record.Store) *engine.Engine {
	log := r.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch },
		ReadMergeState: func(pr engine.PullRequestKey) { r.reads <- pr },
		Hooks: []engine.Hook{{Name: "back", On: engine.HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer},
			Prompt: "Read the failing check first."}}}, log, workflowtest.Core)
}

// runner is a new runner of a new adapter on the rig's clock.
func (r *rig) runner() *corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect] {
	return workflowcore.Runner(r.facts, r.adapter()).WithClock(r.clock)
}

func (r *rig) apply(key string, e workflow.Event) corerun.Result[composed.WorkflowEffect] {
	r.t.Helper()
	result, err := r.runner().Apply(r.t.Context(), issueKey, key, workflowcore.Event(issueKey, e))
	if err != nil {
		r.t.Fatalf("apply %s: %v", key, err)
	}
	return result
}

// workflowEffects selects the real workflow effects from a composed result;
// table effects remain available on the original result.
func workflowEffects(effects []composed.WorkflowEffect) []workflow.Effect {
	var selected []workflow.Effect
	for _, effect := range effects {
		if effect.Part == composed.PartWorkflow {
			selected = append(selected, effect.Workflow)
		}
	}
	return selected
}

// table reads exactly what the runner committed of the rig's issue's obligation table (tableOf).
func (r *rig) table() composed.Table {
	r.t.Helper()
	return r.tableOf(issueKey)
}

// tableOf reads exactly what the runner committed of issue's obligation table: the issue's row
// (core_issue_tables), whose state holds no field but its entries, Highest rows and counter, beside
// the project's outage row (outageRow).
func (r *rig) tableOf(issue string) composed.Table {
	r.t.Helper()
	var body []byte
	if err := r.pool.QueryRow(r.t.Context(), `select state from core_issue_tables where core = $1 and project = $2 and issue = $3`,
		workflowcore.Name, rigProject, issue).Scan(&body); err != nil {
		r.t.Fatalf("read the obligation table of %s: %v", issue, err)
	}
	var stored struct {
		Entries    []composed.Entry
		Highest    []composed.Highest
		LastEffect core.EffectID
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&stored); err != nil {
		r.t.Fatalf("decode the obligation table of %s: %v", issue, err)
	}
	return composed.Table{Entries: stored.Entries, Highest: stored.Highest, LastEffect: stored.LastEffect, Outage: composed.OutageRow(r.outageRow())}
}

// outageRow is the project's outage row (core_obligation_tables) as a test compares it.
type outageRow composed.OutageRow

// equal says whether o is want, an empty Members list equal to none.
func (o outageRow) equal(want composed.OutageRow) bool {
	return o.Item == want.Item && o.LastItem == want.LastItem && slices.Equal(o.Members, want.Members) && o.LastEffect == want.LastEffect
}

// outageRow reads exactly what the runner committed of the rig project's outage row, whose state
// holds no field but the row's.
func (r *rig) outageRow() outageRow {
	r.t.Helper()
	var body []byte
	if err := r.pool.QueryRow(r.t.Context(), `select state from core_obligation_tables where core = $1 and project = $2`,
		workflowcore.Name, rigProject).Scan(&body); err != nil {
		r.t.Fatalf("read the outage row of %s: %v", rigProject, err)
	}
	var row composed.OutageRow
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&row); err != nil {
		r.t.Fatalf("decode the outage row of %s: %v", rigProject, err)
	}
	return outageRow(row)
}

func (r *rig) requireTableEntry(id composed.ID, open bool) {
	r.t.Helper()
	table := r.table()
	found := false
	for _, entry := range table.Entries {
		if entry.ID == id {
			found = true
		}
	}
	if found != open {
		r.t.Fatalf("obligation %+v present = %v, want %v; table = %+v", id, found, open, table)
	}
	for _, highest := range table.Highest {
		if highest.Kind == id.Kind && highest.Subject == id.Subject && highest.Episode == id.Episode {
			return
		}
	}
	r.t.Fatalf("obligation %+v has no exact highest episode; table = %+v", id, table)
}

// load is the state a new adapter loads for e, with what the runner keeps for the issue, in a
// transaction with a commit scope, as the runner's apply loads (transact): a load that holds the
// issue writes it and logs at the commit.
func (r *rig) load(e workflow.Event) workflow.State {
	r.t.Helper()
	var s workflow.State
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		kept, err := keptOf(ctx, tx)
		if err != nil {
			return err
		}
		s, err = r.adapter().Load(ctx, tx, issueKey, e, kept)
		return err
	})
	return s
}

// transact runs write in one transaction with a commit scope (store.Transact), as the runner's
// apply does, failing the test on its error.
func (r *rig) transact(write func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.facts, write); err != nil {
		r.t.Fatal(err)
	}
}

// loadRefused is load for a case whose load may be refused: the issue as the record holds it once
// what the load wrote committed, and the load's error.
func (r *rig) loadRefused(e workflow.Event) (record.Issue, error) {
	r.t.Helper()
	var refused error
	var issue *record.Issue
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		kept, err := keptOf(ctx, tx)
		if err != nil {
			return err
		}
		_, refused = r.adapter().Load(ctx, tx, issueKey, e, kept)
		return nil
	})
	r.write(func(ctx context.Context, tx pgx.Tx) (err error) {
		issue, err = record.NewStore().Issue(ctx, tx, issueKey)
		return err
	})
	if issue == nil {
		r.t.Fatalf("the record holds no %s", issueKey)
	}
	return *issue, refused
}

// keptOf is what the runner keeps of the issue: its last minted id and its kept effects.
func keptOf(ctx context.Context, tx pgx.Tx) (corerun.Kept[workflow.Effect], error) {
	var kept corerun.Kept[workflow.Effect]
	err := tx.QueryRow(ctx, `select now, minted from core_subjects where core = $1 and subject = $2`, workflowcore.Name, issueKey).
		Scan(&kept.Now, &kept.Minted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return kept, err
	}
	rows, err := tx.Query(ctx, `select effect from core_effects where core = $1 and subject = $2 order by id`, workflowcore.Name, issueKey)
	if err != nil {
		return kept, err
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return kept, err
	}
	for _, body := range bodies {
		var f composed.WorkflowEffect
		if err := json.Unmarshal(body, &f); err != nil {
			return kept, err
		}
		if f.Part == composed.PartWorkflow {
			kept.Effects = append(kept.Effects, f.Workflow)
		}
	}
	return kept, nil
}

// keptIDs is the id of each effect the runner keeps for the issue, in order.
func (r *rig) keptIDs() []core.EffectID {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id from core_effects where core = $1 and subject = $2 order by id`, workflowcore.Name, issueKey)
	if err != nil {
		r.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[core.EffectID])
	if err != nil {
		r.t.Fatal(err)
	}
	return ids
}

// starts is each worker start the outbox holds for the issue, in order.
func (r *rig) starts() []record.SuperviseRequest {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select payload from outbox where issue = $1 and kind = 'supervise' order by id`, issueKey)
	if err != nil {
		r.t.Fatal(err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		r.t.Fatal(err)
	}
	var starts []record.SuperviseRequest
	for _, body := range bodies {
		var start record.SuperviseRequest
		if err := json.Unmarshal(body, &start); err != nil {
			r.t.Fatal(err)
		}
		if start.Op == "start" {
			starts = append(starts, start)
		}
	}
	return starts
}

// requireNotice fails the test unless the outbox holds want as the issue's one notice.
func (r *rig) requireNotice(want record.Notice) {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select payload from outbox where issue = $1 and kind = 'notice' order by id`, issueKey)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var got []record.Notice
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			r.t.Fatal(err)
		}
		var notice record.Notice
		if err := json.Unmarshal(body, &notice); err != nil {
			r.t.Fatal(err)
		}
		got = append(got, notice)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		r.t.Fatalf("the issue's notices = %+v, want the one %+v", got, want)
	}
}

func (r *rig) count(query string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.t.Context(), query, args...).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	return n
}

// runOf is the run of role in s, the one of the highest entry.
func runOf(t *testing.T, s workflow.State, role string) workflow.Run {
	t.Helper()
	var found workflow.Run
	for _, run := range s.Runs {
		if run.Role == role && run.Entry > found.Entry {
			found = run
		}
	}
	if found.Entry == 0 {
		t.Fatalf("the state holds no run of %s: %+v", role, s.Runs)
	}
	return found
}

func ms(t time.Time) core.Time { return core.Time(t.UnixMilli()) }
