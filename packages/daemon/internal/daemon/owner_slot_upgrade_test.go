package daemon

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release this one upgrades from tells the owner its acceptance as a notice owner-step, and
// writes no owner's slot: it queues no slot_credential row, and its launchers answer no credential
// check. A database that release wrote, filled by plain SQL in its columns, holds LEGION-208 at
// accepting on the default steps, its run of step 5 open and its owner-step queued, and LEGION-210
// at retro, its retro's run open. Its schema is every migration but the step runs' and the owner
// steps' (stepRunsMigration, ownerStepsMigration), as TestTheOwnersAcceptanceUpgradeGoesOn seeds
// the release before: its rows name no column the step runs add, and the step runs' fill writes
// each issue its plan of one task, default, standing where it stands. The daemon boots on this
// release over a runtime whose launchers are of that release's image and cannot answer a
// credential check (runtime.ErrAwaitsPodUpdate). The acceptance acts as the review App, the
// owner's own, which the slot held from its launch: its owner-step is published after one ask of
// the slot and no write. The owner's sign-off takes LEGION-208 to its retro, LEGION-210's retro
// goes on, back to implementing, and no slot_credential row is queued.
//
// The control: the owner-step executor that holds a step of the owner's own App on
// runtime.ErrAwaitsPodUpdate holds the acceptance's notice for the pod's update round.
func TestAnUpgradeToTheOwnersSlotAppGoesOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, testdb.Database(t, "legion_owner_slot_upgrade"))
	if err != nil {
		t.Fatalf("open the database of the release before: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(slices.Clone(all), func(migration migrations.Migration) bool {
		return migration.Version == stepRunsMigration || migration.Version == ownerStepsMigration
	}))
	pool := st.Pool()
	records := record.NewStore()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, default_branch, github_repo) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'accepting', 1, 'needs_review', 'U', 1, 'acme/widgets', 'main', 'acme/widgets'),
		('LEGION-210', 'LEGION-210', 'LEGION', 'other', 'retro', 1, 'in_progress', 'V', 1, 'acme/widgets', 'main', 'acme/widgets')`); err != nil {
		t.Fatalf("seed the issues with the columns of the release before: %v", err)
	}
	before := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	for _, run := range []struct {
		issue, kind string
		place       int
	}{{"LEGION-208", "step", 5}, {"LEGION-210", "retro", 0}} {
		if _, err := pool.Exec(ctx, `insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record)
			values ($1, 'default', $2, $3, 1, '', 'open', $4, jsonb_build_object('generation', 1))`, run.issue, run.kind, run.place, before); err != nil {
			t.Fatalf("seed the open run of %s with the columns of the release before: %v", run.issue, err)
		}
	}
	var queued int64
	if err := pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'LEGION-208', $1::jsonb, 0, now(), '') returning id`,
		`{"kind":"owner-step","role":"acceptance","phase":"accepting","reason":"Continue LEGION-208. Phase: accepting.","ownerStep":{"task":"default","kind":"step","place":5,"starts":1}}`).
		Scan(&queued); err != nil {
		t.Fatalf("seed the queued owner-step of LEGION-208 as the release before writes it: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("boot on this release: %v", err)
	}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	owner := mustClaimToken(t, "LEGION-208", claim.RoleArchitect)
	if _, _, err := sup.Create(ctx, supervise.Claim{Token: owner, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect,
		State: supervise.StateWorking}, ""); err != nil {
		t.Fatalf("create the owner's claim: %v", err)
	}
	rt.ScriptSlotHolds(runtime.ErrAwaitsPodUpdate)
	pub := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.DiscardHandler), pool: pool, dispatchProject: "LEGION", records: records, notices: pub, supervisor: sup,
		project: "legion", now: time.Now}
	row := record.OutboxRow{ID: queued, Kind: record.OutboxKindNotice, Issue: "LEGION-208"}
	if err := pool.QueryRow(ctx, `select payload from outbox where id = $1`, queued).Scan(&row.Payload); err != nil {
		t.Fatalf("read the queued owner-step: %v", err)
	}
	row.LeaseToken = leaseOutboxRow(t, pool, queued)
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the acceptance's owner-step on a pod whose launcher cannot answer a credential check = %v, want it published", err)
	}
	if _, delivered := pub.snapshot(); len(delivered) != 1 || delivered[0].topic != architectTopic(t, "LEGION-208") {
		t.Fatalf("the acceptance's owner-step published %+v, want one to the owner's role topic", delivered)
	}
	if got := slotCalls(rt, owner); strings.Join(got, ",") != "SlotHoldsCredential acceptance" {
		t.Fatalf("the acceptance's owner-step asked the runtime %q of the owner's slot, want one ask and no write", got)
	}
	if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, queued); err != nil {
		t.Fatal(err)
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: time.Now, WorkerSilence: ownerBound}, quietLogger())
	var entry record.StepEntry
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = records.OpenStep(ctx, tx, "LEGION-208")
		return err
	}); err != nil {
		t.Fatalf("read the open step of LEGION-208: %v", err)
	}
	applyFact(t, pool, "api", "sign-off", intake.SignOff{Issue: "LEGION-208", By: owner, Generation: 1, Entry: entry}, engine)
	applyFact(t, pool, "api", "move-back", intake.BackwardMove{Issue: "LEGION-210", Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "the retro found a missing case"}, engine)
	for key, want := range map[string]phase.Phase{"LEGION-208": phase.Retro, "LEGION-210": phase.Implementing} {
		var at string
		if err := pool.QueryRow(ctx, `select phase from issues where key = $1`, key).Scan(&at); err != nil || phase.Phase(at) != want {
			t.Fatalf("%s stands at %s (%v) after the upgrade, want %s", key, at, err, want)
		}
	}
	var written int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'slot_credential'`).Scan(&written); err != nil || written != 0 {
		t.Fatalf("the upgrade queued %d slot_credential rows (%v), want none", written, err)
	}
}
