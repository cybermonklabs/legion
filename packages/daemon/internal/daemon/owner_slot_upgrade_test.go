package daemon

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The release this one upgrades from tells the owner its acceptance as a notice owner-step, and
// writes no owner's slot: it queues no slot_credential row, and its launchers answer no credential
// check. A database that release wrote, filled by plain SQL in its columns, holds LEGION-208 at
// accepting on the default steps, its run of step 5 open and its owner-step queued, and LEGION-210
// at retro, its retro's run open. Its schema excludes the step runs, the owner's steps and the
// legacy reviewer runs (stepRunsMigration, ownerStepsMigration, legacyReviewerRunsMigration), as
// TestTheOwnersAcceptanceUpgradeGoesOn seeds the release before: the step-run upgrade gives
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
	st := releaseBeforeStore(t, "legion_owner_slot_upgrade", stepRunsMigration, ownerStepsMigration, legacyReviewerRunsMigration)
	pool := st.Pool()
	records := record.NewStore()
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, default_branch, github_repo) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'accepting', 1, 'needs_review', 'U', 1, 'acme/widgets', 'main', 'acme/widgets'),
		('LEGION-210', 'LEGION-210', 'LEGION', 'other', 'retro', 1, 'in_progress', 'V', 1, 'acme/widgets', 'main', 'acme/widgets')`); err != nil {
		t.Fatalf("seed the issues with the columns of the release before: %v", err)
	}
	before := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	seedReleaseBeforeRuns(t, pool, before)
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
	if got := slotCalls(rt, owner); !slices.Equal(got, []string{"SlotHoldsCredential acceptance"}) {
		t.Fatalf("the acceptance's owner-step asked the runtime %q of the owner's slot, want one ask and no write", got)
	}
	if _, err := pool.Exec(ctx, `delete from outbox where id = $1`, queued); err != nil {
		t.Fatal(err)
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: time.Now, WorkerSilence: ownerBound}, quietLogger())
	upgradedIssuesGoOn(t, pool, records, engine, owner)
	if written := slotCredentialRows(t, pool); written != 0 {
		t.Fatalf("the upgrade queued %d slot_credential rows, want none", written)
	}
}
