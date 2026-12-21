package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestFirstBootPublishesHistoricallyApprovedDesignAfterADraft(t *testing.T) {
	t.Parallel()
	for _, withoutApproval := range []bool{false, true} {
		name := "approval required"
		if withoutApproval {
			name = "no approval required"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st, _ := storeWithholding(t, "legion_design_completion_upgrade", 20261221083923, 20261221215755)
			pool := st.Pool()
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			const started, inherited, notStarted, neverApproved = "LEGION-811", "LEGION-812", "LEGION-813", "LEGION-814"
			exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, $1, 'LEGION', 'Started then drafted', 'planning', 1, 'in_progress', 'A', 1),
				($2, $1, 'LEGION', 'Member', 'admitted', 1, 'todo', 'B', 1),
				($3, $3, 'LEGION', 'Approved with no start', 'admitted', 1, 'in_progress', 'C', 1),
				($4, $4, 'LEGION', 'Started only', 'planning', 1, 'in_progress', 'D', 1)`, started, inherited, notStarted, neverApproved)
			exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, role, entry, branch)
				values ($1, 1, 'default', 'step', 1, 1, 'legion-legion-legion-811-planner', now(), 'ended', 'planner', 1, 'legion/LEGION-811'),
				($2, 1, 'default', 'step', 1, 1, 'legion-legion-legion-814-planner', now(), 'ended', 'planner', 1, 'legion/LEGION-814')`, started, neverApproved)
			if !withoutApproval {
				// An admitted root with every legacy gate opened gets a start receipt on upgrade.
				// The negative control has approvals, but its Verification gate never opened.
				exec(`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, ever_opened)
					values ($1, 'spec', 'old-spec', 2, 1, true), ($1, 'criteria', 'old-verification', 2, 1, true),
					($2, 'spec', 'new-spec', 1, 1, true), ($2, 'criteria', 'new-verification', 1, 1, false)`, started, notStarted)
			}
			if _, err := st.RecordBoot(ctx, gatePublishProject, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			var before string
			const previousRows = `select coalesce(jsonb_agg(to_jsonb(g) order by issue, step)::text, '[]') from design_gates g`
			if err := pool.QueryRow(ctx, previousRows).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			records := record.NewStore()
			boot := &workflowRuntime{pool: pool, records: records, log: quietLogger(), dispatchProject: gatePublishProject}
			if !withoutApproval {
				boot.gatedSteps = []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}
			}
			boot.engine = workflow.New(records, workflow.Config{Project: gatePublishProject, Repositories: testRepositories,
				Steps: boot.gatedSteps}, quietLogger(), workflowtest.Core)
			if err := boot.recordBoot(ctx, st); err != nil {
				t.Fatal(err)
			}
			if err := boot.queueRecordedGatesPublish(ctx); err != nil {
				t.Fatal(err)
			}
			client := &gatePublishDispatch{}
			runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: gatePublishProject,
				now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if drained, _ := runner.drain(ctx, "", []record.OutboxKind{record.OutboxKindDesignGatesPublish}); !drained {
				t.Fatal("the design-gate lane did not drain")
			}
			got := map[string]bool{}
			for _, publication := range client.taken() {
				if publication.Open == nil {
					t.Fatalf("publication for %s carries no verdict", publication.Issue)
				}
				got[publication.Issue] = *publication.Open
			}
			want := map[string]bool{started: true, inherited: true, notStarted: false, neverApproved: withoutApproval}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("first boot published %v, want %v", got, want)
			}
			var after string
			if err := pool.QueryRow(ctx, previousRows).Scan(&after); err != nil || before != after {
				t.Fatalf("upgrade changed legacy gate rows: %v; before %s, after %s", err, before, after)
			}
			wayBack, err := migrations.WayBack(20261221083923)
			if err != nil {
				t.Fatal(err)
			}
			exec(wayBack)
			var retainsNewMark bool
			if err := pool.QueryRow(ctx, `select to_regclass('design_openings') is not null`).Scan(&retainsNewMark); err != nil || retainsNewMark {
				t.Fatalf("the opening table still stands after the way back: %t, error %v", retainsNewMark, err)
			}
			if err := pool.QueryRow(ctx, previousRows).Scan(&after); err != nil || before != after {
				t.Fatalf("the way back changed legacy gate rows: %v; before %s, after %s", err, before, after)
			}
		})
	}
}
