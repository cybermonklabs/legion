package workflowcore_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"reflect"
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

const issueKey = "LEGION-208"

var epoch = time.Date(2027, 6, 1, 9, 0, 0, 0, time.UTC)

type rig struct {
	t     *testing.T
	pool  *pgxpool.Pool
	facts *store.Pool
	clock *clocktest.Fake
	reads chan engine.PullRequestKey
	log   *slog.Logger
}

func newRig(t *testing.T, at phase.Phase, hold *record.Hold) *rig {
	t.Helper()
	pool := testpg.ClonePool(t, "legion_workflowcore_test")
	recordtest.Seed(t, pool, record.Issue{Key: issueKey, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: issueKey, Project: "LEGION", Title: "root", Phase: at, Hold: hold, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, at)
	return &rig{t: t, pool: pool, facts: testpg.ForProject(pool).(*store.Pool), clock: clocktest.New(epoch), reads: make(chan engine.PullRequestKey, 16)}
}

func (r *rig) seedEntry(role claim.Role, entry record.RunEntry) {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), issueKey, role, entry, epoch.Add(-time.Hour))
		return err
	})
}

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
	r.write(func(ctx context.Context, tx pgx.Tx) error { return record.NewStore().PutPullRequest(ctx, tx, pr) })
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

func (r *rig) adapter() workflowcore.Core {
	records := record.NewStore()
	log := r.log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return workflowcore.New(records, engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch },
		ReadMergeState: func(pr engine.PullRequestKey) { r.reads <- pr },
		Hooks: []engine.Hook{{Name: "back", On: engine.HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer},
			Prompt: "Read the failing check first."}}}, log, workflowtest.Core))
}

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

func workflowEffects(effects []composed.WorkflowEffect) []workflow.Effect {
	var selected []workflow.Effect
	for _, effect := range effects {
		if effect.Part == composed.PartWorkflow {
			selected = append(selected, effect.Workflow)
		}
	}
	return selected
}

func (r *rig) projectState() composed.WorkflowState {
	r.t.Helper()
	var body []byte
	if err := r.pool.QueryRow(r.t.Context(), `select state from core_obligation_tables where core = $1 and project = $2`,
		workflowcore.Name, "LEGION").Scan(&body); err != nil {
		r.t.Fatal(err)
	}
	var state composed.WorkflowState
	if err := json.Unmarshal(body, &state); err != nil {
		r.t.Fatal(err)
	}
	return state
}

func (r *rig) requireTableEntry(id composed.ID, open bool) {
	r.t.Helper()
	table := r.projectState().Table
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

func (r *rig) transact(write func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.facts, write); err != nil {
		r.t.Fatal(err)
	}
}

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
