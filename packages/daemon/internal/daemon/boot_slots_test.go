package daemon

import (
	"context"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const bootProject = "LEGION"

func bootIssue(key, tree, status string, stands phase.Phase) record.Issue {
	issue := record.Issue{Key: key, Tree: tree, Project: bootProject, Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: key, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if key != tree {
		parent := tree
		issue.Parent = &parent
	}
	return issue
}

func bootHandlers(t *testing.T, records record.Store, cap int) []intake.Handler {
	t.Helper()
	engine := workflow.New(records, workflow.Config{Project: bootProject, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	return []intake.Handler{engine, admit.New(records, engine, cap, bootProject, quietLogger())}
}

type bootAdmission struct {
	slots   []record.Slot
	owed    []record.OwedStart
	waiting []string
}

func readBootAdmission(t *testing.T, pool *store.Pool) bootAdmission {
	t.Helper()
	ctx := context.Background()
	var got bootAdmission
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		var err error
		if got.slots, err = records.Slots(ctx, tx); err != nil {
			return err
		}
		if got.owed, err = records.OwedStarts(ctx, tx, bootProject); err != nil {
			return err
		}
		state, err := projection.Project(ctx, projection.Inputs{
			Tx: tx, Store: records, Project: bootProject, Now: time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		got.waiting = state.Admission.Waiting
		return nil
	}); err != nil {
		t.Fatalf("read the boot state: %v", err)
	}
	return got
}

func deliverableStarts(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> ''`, issue).Scan(&count); err != nil {
		t.Fatalf("count the deliverable starts of %s: %v", issue, err)
	}
	return count
}

func TestASecondBootOnTheSameStoreLeavesEverySlotStartAndPlaceAsItWas(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	project, err := claim.ProjectToken(bootProject)
	if err != nil {
		t.Fatal(err)
	}
	root, child := bootProject+"-1", bootProject+"-2"
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, bootIssue(root, root, "in_progress", phase.Admitted)); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, bootIssue(child, root, "in_progress", phase.Implementing), phase.Implementing); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, bootProject, root)
	}); err != nil {
		t.Fatalf("seed the running tree: %v", err)
	}
	implementer, err := claim.NewToken(project, child, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AdmitClaim(ctx, supervise.Claim{Token: implementer, Project: project, Tree: root, Issue: child,
		Role: claim.RoleImplementer, Generation: 1, State: supervise.StateQueued,
		Session: "ses_implementer", SessionFile: "/dev/null"}); err != nil {
		t.Fatalf("record the suspended implementer: %v", err)
	}

	handlers := bootHandlers(t, records, 1)
	if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot-1", intake.DaemonBooted{Boot: 1}, handlers...); err != nil {
		t.Fatalf("apply the first boot: %v", err)
	}
	first := readBootAdmission(t, pool)
	if len(first.slots) != 1 || first.slots[0].Issue != root {
		t.Fatalf("slots after the first boot = %#v, want the root's alone while its architect writes the spec", first.slots)
	}
	if len(first.owed) != 1 || first.owed[0].Issue != child {
		t.Fatalf("the starts owed after the first boot = %#v, want the resumed child's alone", first.owed)
	}
	if !reflect.DeepEqual(first.waiting, []string{child}) {
		t.Fatalf("admission.waiting after the first boot = %#v, want the child whose start waits", first.waiting)
	}
	if got := deliverableStarts(t, pool, child); got != 1 {
		t.Fatalf("the child holds %d start rows carrying a task after the first boot, want one", got)
	}

	if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot-2", intake.DaemonBooted{Boot: 2}, handlers...); err != nil {
		t.Fatalf("apply the second boot: %v", err)
	}
	second := readBootAdmission(t, pool)
	if !reflect.DeepEqual(second.slots, first.slots) {
		t.Fatalf("slots after the second boot = %#v, want the first boot's %#v", second.slots, first.slots)
	}
	if !reflect.DeepEqual(second.owed, first.owed) {
		t.Fatalf("the starts owed after the second boot = %#v, want the first boot's %#v: a restart moves no issue's place in the line",
			second.owed, first.owed)
	}
	if !reflect.DeepEqual(second.waiting, first.waiting) {
		t.Fatalf("admission.waiting after the second boot = %#v, want the first boot's %#v", second.waiting, first.waiting)
	}
	if got := deliverableStarts(t, pool, child); got != 1 {
		t.Fatalf("the child holds %d start rows carrying a task after the second boot, want the first boot's one: no worker starts twice", got)
	}
}

const issueSlotsMigration = 20261103183833

const dispatchValueSequencesMigration = 20261120055717

func preReleaseStore(t *testing.T) *store.Store {
	t.Helper()
	st, _ := storeWithholding(t, "legion_first_boot", issueSlotsMigration, dispatchValueSequencesMigration)
	return st
}

const treeFenceMigration = 20261222035058

const blockerMergeReadsMigration = 20261222161319

const sharedReturnReportsFenceMigration = 20261222161205

const workerEventsFenceMigration = 20261223023410

const flowRunsMigration = 20261223063823

const idleReleaseRemovedMigration = 20261225235258

func withheldWithTheFence(version int) bool {
	return version == treeFenceMigration || version == sharedReturnReportsFenceMigration ||
		version == blockerMergeReadsMigration || version == workerEventsFenceMigration || version == flowRunsMigration ||
		version >= idleReleaseRemovedMigration
}

func namesWithheldWithTheFence(t *testing.T) []string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var names []string
	for _, migration := range all {
		if withheldWithTheFence(migration.Version) {
			names = append(names, migration.Name)
		}
	}
	return names
}

const bootFixtureLastMigration = 20261223125516

func storeWithholding(t *testing.T, database string, versions ...int) (*store.Store, string) {
	t.Helper()
	dsn := testdb.Database(t, database)
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store of %s: %v", database, err)
	}
	t.Cleanup(st.Close)
	migrateBeforeDaemonTaskWritesRemoval(t, st, versions...)
	return st, dsn
}

func migrateBeforeDaemonTaskWritesRemoval(t *testing.T, st *store.Store, versions ...int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	cut := slices.IndexFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == bootFixtureLastMigration
	})
	if cut < 0 {
		t.Fatalf("no embedded migration has version %d", bootFixtureLastMigration)
	}
	applyMigrationsByHand(t, st, withPlanColumns(slices.DeleteFunc(all[:cut+1], func(migration migrations.Migration) bool {
		switch migration.Version {
		case treeFenceMigration, sharedReturnReportsFenceMigration, blockerMergeReadsMigration, workerEventsFenceMigration, flowRunsMigration:
			return true
		default:
			return slices.Contains(versions, migration.Version)
		}
	}), all))
}

func withPlanColumns(set, all []migrations.Migration) []migrations.Migration {
	for _, migration := range all {
		if planColumnMigrations[migration.Version] &&
			!slices.ContainsFunc(set, func(applied migrations.Migration) bool { return applied.Version == migration.Version }) {
			set = append(slices.Clip(set), migration)
		}
	}
	return set
}

func applyMigrationsByHand(t *testing.T, st *store.Store, set []migrations.Migration) {
	t.Helper()
	ctx := context.Background()
	widened := false
	for _, migration := range set {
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
}

func TestTheFirstBootOnTheReleaseKeepsEveryWorkingIssueAtItsTurn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := preReleaseStore(t)
	pool := st.Pool()
	records := record.NewStore()
	project, err := claim.ProjectToken(bootProject)
	if err != nil {
		t.Fatal(err)
	}
	spec, running, lingering, queued := bootProject+"-1", bootProject+"-2", bootProject+"-7", bootProject+"-9"
	building, testing := bootProject+"-3", bootProject+"-4"
	heldReady, merging, lingerChild := bootProject+"-5", bootProject+"-6", bootProject+"-8"
	lingers := time.Now().UTC().Add(time.Hour)
	seeded := []record.Issue{
		bootIssue(spec, spec, "in_progress", phase.Admitted),
		bootIssue(running, running, "needs_review", phase.Accepting),
		bootIssue(building, running, "in_progress", phase.Implementing),
		bootIssue(testing, running, "testing", phase.Testing),
		bootIssue(merging, running, "retro", phase.Merging),
		bootIssue(lingering, lingering, "done", phase.Done),
		bootIssue(lingerChild, lingering, "in_progress", phase.Implementing),
		bootIssue(queued, queued, "todo", phase.Admitted),
	}
	seeded = append(seeded, bootIssue(heldReady, running, "retro", phase.Merging))
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range seeded {
			if _, err := seedIssueAt(ctx, tx, records, issue, issue.Phase); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update issues set linger_until = $2 where key = $1`, lingering, lingers); err != nil {
			return err
		}
		for index, root := range []string{spec, running, lingering} {
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the pre-release records: %v", err)
	}
	for _, root := range []string{spec, running, lingering} {
		if _, err := st.OpenTreeLifecycle(ctx, project, root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", root, err)
		}
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the pre-release store onto the release: %v", err)
	}
	granted := slotHolders(t, pool)
	if want := []string{spec, running, building, testing, heldReady, merging, lingering}; !reflect.DeepEqual(granted, want) {
		t.Fatalf("the slots the migration left = %v, want %v: every issue of a live tree at work, and the roots that already held one",
			granted, want)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return blockers.Reconcile(ctx, tx, records, bootProject, bootListing(seeded), nil)
	}); err != nil {
		t.Fatalf("write the boot's listing into the copy of Dispatch: %v", err)
	}

	handlers := bootHandlers(t, records, 2)
	applyFact(t, pool, "daemon", "boot-1", intake.DaemonBooted{Boot: 1}, handlers...)
	working := slotHolders(t, pool)
	if want := []string{spec, running, building, testing}; !reflect.DeepEqual(working, want) {
		t.Fatalf("the slots after the first boot = %v, want %v: the spec's root, the root in accepting, which keeps the slot it held at the release before while it waits on its open children (R58), and the two children at work, above the cap of 2, with the two in merging holding none",
			working, want)
	}
	if len(working) <= 2 {
		t.Fatalf("the first boot left %d slot holders, want it above the cap of 2: the surplus is the migration's and drains as issues finish", len(working))
	}
	if waiting := readBootAdmission(t, pool).waiting; !reflect.DeepEqual(waiting, []string{queued}) {
		t.Fatalf("admission.waiting after the first boot = %v, want the root that never ran", waiting)
	}

	finishListed(t, pool, records, seeded, heldReady)
	finishListed(t, pool, records, seeded, merging)
	finishListed(t, pool, records, seeded, building)
	tick(t, pool, handlers, "tick-above-the-cap")
	if holders := slotHolders(t, pool); !reflect.DeepEqual(holders, []string{spec, running, testing}) {
		t.Fatalf("the slots after the first drain = %v, want the two still at work and the root that waits on its open child (R58), above the cap of 2, and nothing new started", holders)
	}

	finishListed(t, pool, records, seeded, testing)
	tick(t, pool, handlers, "tick-at-the-cap")
	if holders := slotHolders(t, pool); !reflect.DeepEqual(holders, []string{spec, running}) {
		t.Fatalf("the slots at the cap = %v, want the spec's root and the root whose wait on its children ended: the return took it back to testing, where it is at work and keeps its slot (R58), and nothing new started", holders)
	}

	finishListed(t, pool, records, seeded, running)
	tick(t, pool, handlers, "tick-under-the-cap")
	if holders := slotHolders(t, pool); !reflect.DeepEqual(holders, []string{spec, queued}) {
		t.Fatalf("the slots under the cap = %v, want the root that never ran admitted into the row the root at testing freed when it closed", holders)
	}
}

func bootListing(issues []record.Issue) []dispatch.IssueSummary {
	listed := make([]dispatch.IssueSummary, len(issues))
	for i, issue := range issues {
		listed[i] = dispatch.IssueSummary{Key: issue.Key, Title: issue.Title, Status: issue.DispatchStatus, Parent: issue.Parent,
			Rank: issue.Rank, HandedOver: true, Labels: []string{"legion"}, LastSeq: 1, Eligible: new(true)}
	}
	return listed
}

// finishListed finishes key as finish does and writes Dispatch's reading of it at done, as the
// mirror does when Dispatch's issue.updated reaches the daemon: its parent's wait on its children
// reads the child's status from the copy of Dispatch (record.ChildOpen).
func finishListed(t *testing.T, pool *store.Pool, records record.Store, seeded []record.Issue, key string) {
	t.Helper()
	finish(t, pool, records, key)
	done := seeded[slices.IndexFunc(seeded, func(issue record.Issue) bool { return issue.Key == key })]
	done.DispatchStatus = "done"
	listed := bootListing([]record.Issue{done})
	listed[0].LastSeq = 2
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return blockers.Reconcile(ctx, tx, records, bootProject, listed, nil)
	}); err != nil {
		t.Fatalf("write Dispatch's reading of %s at done into the copy: %v", key, err)
	}
}

func slotHolders(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select issue from slots order by issue`)
	if err != nil {
		t.Fatalf("list the slot holders: %v", err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			t.Fatalf("scan a slot: %v", err)
		}
		held = append(held, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the slots: %v", err)
	}
	return held
}

func finish(t *testing.T, pool *store.Pool, records record.Store, key string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Status, issue.DispatchStatus = "done", "done"
		_, err = seedIssueAt(ctx, tx, records, *issue, phase.Done)
		return err
	}); err != nil {
		t.Fatalf("finish %s: %v", key, err)
	}
}

func tick(t *testing.T, pool *store.Pool, handlers []intake.Handler, eventID string) {
	t.Helper()
	applyFact(t, pool, "controller", eventID, intake.ControllerTick{}, handlers...)
}
