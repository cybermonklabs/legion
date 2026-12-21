package store

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// thisBranchsMigrations are the versions this branch adds (dispatch://INFRA-714), which main has
// not recorded; main carries every other version of the embedded set and nothing of its own beyond
// mainsNewestMigration. Store.apply asks each migration whether its own version is recorded, so an
// upgrade of a database main migrated applies exactly these, in version order, over main's rows —
// the three that rewrite outbox_kind_check (20261105081500, 20261107095842 and 20261108152000)
// after main's own 20261108000545, which added the claim-release kind, and after main's
// 20261110225246, which added the hook prompt's — so each of the three names that kind, since a
// database main migrated can carry a hook-prompt row the constraint would otherwise refuse — and
// after both the head-arrival column and the drop that takes it away again (20261109130413),
// which leaves the table as main has it, and the resume's own anchor (20261111181500). The nine
// versions of main's above the claim-death charge, the drop of the waiting-for-slot notice
// (20261109060737), the retirement's write mark (20261109191929), the backward-move counts with
// the hook prompt (20261110225246), the unmarked start of accepting, retro or merging
// (20261110233602), the kind of the rule that wrote a release mark (20261111001612), the issue's
// movement time (20261111010031), the declined ask (20261111021610), the tree-stalled mark
// (20261111041503) and the claim's failure cause (20261111212544), are main's own and are applied
// as main's run applied them.
//
// The set is computed rather than written (thisBranchsMigrations): the versions this branch added
// at or below main's newest (thisBranchsMigrationsAtOrBelowMainsNewest), and every embedded version
// above it. A version is a timestamp rather than a place in a line, so the branch wrote some of its
// own before main recorded its newest, and main took three more only after it recorded its newest
// (cybermonklabs/legion#3575's experiment assignments, 20261111045636, and
// cybermonklabs/legion#3519's pod volume notices and pod end, 20261111090000 and 20261111091500),
// which a database main migrated has not recorded either. That list is closed: a migration written
// now takes a timestamp of now, far above main's newest. Main recorded nothing above its newest, so
// a database main migrated lacks every version above it, and a migration added since joins the set
// with no edit here.
//
// What the upgrade needs of a migration of the set is what this test holds: one that rewrites
// outbox_kind_check admits the kind of every row still queued when it runs — main's
// (mainsOutboxKinds), less the ones an earlier migration of the set deleted — or the Migrate below
// fails on that row (SQLSTATE 23514); and one that rewrites or deletes a row main's daemon writes
// is read back after the upgrade below, as the merge-lane rows (20261029120800) and the queued
// phase_ended rows (20261119003157) are.
func thisBranchsMigrations(t *testing.T, all []migrations.Migration) map[int]bool {
	t.Helper()
	embedded := map[int]bool{}
	for _, migration := range all {
		embedded[migration.Version] = true
	}
	ours := map[int]bool{}
	for _, version := range thisBranchsMigrationsAtOrBelowMainsNewest {
		if version > mainsNewestMigration || !embedded[version] {
			t.Fatalf("thisBranchsMigrationsAtOrBelowMainsNewest names %d, which is not an embedded version at or below main's newest, %d", version, mainsNewestMigration)
		}
		ours[version] = true
	}
	for _, migration := range all {
		if migration.Version > mainsNewestMigration {
			ours[migration.Version] = true
		}
	}
	return ours
}

// thisBranchsMigrationsAtOrBelowMainsNewest are the versions of thisBranchsMigrations that stand at
// or below mainsNewestMigration, which main had not recorded.
var thisBranchsMigrationsAtOrBelowMainsNewest = []int{
	20261029120000, 20261029120100, 20261029120200, 20261029120300, 20261029120400,
	20261029120600, 20261029120700, 20261029120800, 20261029120900, 20261029121000,
	20261029121100, 20261029121200, 20261102003600, 20261105081500, 20261105183200,
	20261107095842, 20261108152000, 20261108190000, 20261109130413, 20261111045636, 20261111090000,
	20261111091500, 20261111181500,
}

// mainsNewestMigration is the newest version main carried at the forward merge of 2026-11-12
// that brought it into dispatch://INFRA-714's branch: the claim's failure cause. Every embedded
// version above it is this branch's (thisBranchsMigrations).
const mainsNewestMigration = 20261111212544

// mainsKindCheck is the constraint main's own 20261110235320 wrote, which is what a database main
// migrated carries. The embedded copy of that migration is the merged one — it names the kinds the
// merged daemon writes, `role_message` among them and the merge lane's three out, since a branch
// database with a pending role message would otherwise fail the upgrade on it — so main's own text
// is written here and put back over the database this test upgrades. Without it the seeds below
// could not be written at all, and the upgrade's one hard case, a merge-lane row of a release that
// still merged, would go untested.
const mainsKindCheck = `alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'merge_queue_publish', 'issue_branch', 'issue_suspend',
  'auto_merge_disable', 'ready_merge', 'check_wake', 'check_look', 'check_bound',
  'phase_ended', 'issue_bundle', 'issue_release', 'gated_steps_publish', 'claim_release',
  'hook_prompt', 'design_gates_publish'))`

// mainsOutboxKinds is every kind main's daemon writes, which is the list main's own
// 20261110235320 admits. A database main migrated can carry a row of each at the upgrade.
var mainsOutboxKinds = []string{
	"dispatch_status", "dispatch_message", "notice", "controller_notice", "supervise", "gate_seed",
	"linger_close", "workspace_remove", "merge_queue_publish", "issue_branch", "issue_suspend",
	"auto_merge_disable", "ready_merge", "check_wake", "check_look", "check_bound",
	"phase_ended", "issue_bundle", "issue_release", "gated_steps_publish", "claim_release",
	"hook_prompt", "design_gates_publish",
}

// queueRowOfKind writes one outbox row of kind for LEGION-208, with an empty payload, and answers
// the write's error rather than failing the test: a caller requires either that the outbox's kind
// check takes the row or that it refuses it.
func queueRowOfKind(store *Store, kind string) error {
	_, err := store.pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'LEGION-208', '{}', 0, now(), '')`, kind)
	return err
}

// A daemon of this release is deployed over a database main migrated, and that database's outbox
// holds the rows main's daemon left: a park queues a claim-release row and retries it for up to an
// hour (internal/workflow's linger, internal/daemon's claim release), so one pending at the
// upgrade is an ordinary state, and so is a merge-lane row of a release that still merged. The
// upgrade applies every version that database has not recorded, every kind list of this branch
// among them, and a list that leaves a kind out is refused by the constraint over the row that
// carries it (SQLSTATE 23514), which fails Migrate and leaves the daemon unable to boot.
//
// The database this test upgrades is main's: every migration up to and including main's own
// 20261108000545 except the two this branch adds below it, which is what main has recorded and
// what it leaves unrecorded. The negative control is the fix's own absence: with `claim_release`
// out of either list, the Migrate below fails on the pending release row.
func TestADatabaseMainMigratedUpgradesWithEveryRowItHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	ours := thisBranchsMigrations(t, all)
	applied := 0
	for _, migration := range all {
		if ours[migration.Version] {
			continue
		}
		if _, err := store.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s as main's own run did: %v", migration.Name, err)
		}
		applied++
	}
	if applied == 0 {
		t.Fatalf("main's run applied no migration, so this database is not main's")
	}
	// Every version above main's newest is this branch's own: one the set left out is applied here
	// as if main had recorded it, which no deployment's database ever did, and the upgrade this
	// test is for would go untested at that version.
	for _, migration := range all {
		if migration.Version > mainsNewestMigration && !ours[migration.Version] {
			t.Fatalf("%s is above main's newest version %d and thisBranchsMigrations left it out, so this test upgrades a database no deployment has",
				migration.Name, mainsNewestMigration)
		}
	}

	// The database now stands where main's run left it in every way but its kind constraint, which
	// the embedded migration wrote as the merged list; main's own text goes back over it here.
	if _, err := store.pool.Exec(ctx, mainsKindCheck); err != nil {
		t.Fatalf("put main's own kind constraint back: %v", err)
	}

	for _, kind := range mainsOutboxKinds {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Fatalf("queue the %s row main's daemon writes: %v", kind, err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the database main migrated: %v", err)
	}

	var pending int
	if err := store.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'claim_release'`).Scan(&pending); err != nil {
		t.Fatalf("count the claim-release rows the upgrade left: %v", err)
	}
	if pending != 1 {
		t.Fatalf("claim-release rows after the upgrade = %d, want the pending one kept", pending)
	}
	var merged int
	if err := store.pool.QueryRow(ctx, `select count(*) from outbox where kind in ('merge_queue_publish', 'auto_merge_disable', 'ready_merge')`).Scan(&merged); err != nil {
		t.Fatalf("count the merge-lane rows the upgrade left: %v", err)
	}
	if merged != 0 {
		t.Fatalf("merge-lane rows after the upgrade = %d, want 20261029120800 to have deleted every one", merged)
	}
	var ended int
	if err := store.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'phase_ended'`).Scan(&ended); err != nil {
		t.Fatalf("count the phase-ended rows the upgrade left: %v", err)
	}
	if ended != 0 {
		t.Fatalf("phase_ended rows after the upgrade = %d, want 20261119003157 to have deleted the one main's daemon queued", ended)
	}
}

// thisBranchsMigrationsMainLacks are the versions the pinned baseline database has not recorded:
// the baseline recorded each step (cybermonklabs/legion#4400) and, after it, read a conflict twice
// and merged the base forward (cybermonklabs/legion#4464, 20261119003157), fenced each value of
// the copy of Dispatch's issues (cybermonklabs/legion#4598, 20261120055717) and marked a launch
// that had Oh My Pi resume a claim's session by its id (cybermonklabs/legion#4581,
// 20261120042902), and every other embedded version up through migrations.OutboxKinds — the step
// record's three, 20261119003157, 20261120042902 and 20261120055717 among them — is one that
// baseline's run applied. One rewrites claims_suspended_by_check, one deletes the controller
// notices of two kinds the daemon no longer writes, and 20261126110259 rewrites outbox_kind_check
// over the rows that baseline's daemon left, and so do dispatch://INFRA-3931's state events
// (20261126163320), dispatch://INFRA-5602's run retros (20261126164240), the removal of the merge
// holds (20261129041016), the controller publication (20261201022639, beside 20261201022640, which
// adds controllers.publication_revision), the done-by-checks (20261201223437) and merged-new-work
// (20261201223438) migrations and then the task copies (20261202072600), whose list, written after
// every other, is the last word of the check. The slot binding (20261201135504), the branch
// refusals (20261202160500) and stacked merge (20261203030000) migrations write no kind list, the
// mark of the line each run walks on run_retros (20261201090000) alters that table and writes no
// kind list either, and the outbox kinds (20261203030347) put the task copies' list in the table
// outbox_kinds and replace the check with a foreign key to it. The database the test builds
// records none of them, and the upgrade applies all of them whatever the newest version that
// baseline recorded is: Store.apply asks each migration whether its own version is recorded. A
// version above migrations.OutboxKinds is skipped with no line of its own: the baseline predates
// the outbox kinds' table and every migration above it, so the test leaves out each such version
// too, and the upgrade applies it.
var thisBranchsMigrationsMainLacks = map[int]bool{
	// The baseline predates the stacked merge record, which writes no kind list.
	mergedIntoIssueBaseVersion: true,

	// The outbox kinds write no kind list of the old kind; their table holds the last list. Every
	// migration above migrations.OutboxKinds is skipped below without a line of its own.
	migrations.OutboxKinds: true,

	20261115060739: true, 20261115121838: true, 20261126110259: true, stateEventsVersion: true, runRetrosVersion: true,
	dropMergeHoldsVersion: true,
	// The branch refusals (20261202160500) and slot binding (20261201135504) write no kind list;
	// the upgrade applies them too.
	branchRefusalsVersion:   true,
	slotBindingVersion:      true,
	20261201022639:          true,
	20261201022640:          true,
	retroBesideMergeVersion: true,
	doneByChecksVersion:     true,
	mergedNewWorkVersion:    true,
	migrations.TaskCopies:   true,
}

// A daemon of this release is also deployed over a database the pinned baseline migrated once it
// recorded each step and each plan rating, read a conflict twice and read a root's design-gate
// basis, and that database's outbox can hold a row of each of that baseline's newest kinds: that
// release's daemon queues a step_record at each start and end of a step, its roll forward
// (20261117064152) queues one for each run a rollback left open, it queues a plan_record for each
// retro that rates its plan, a conflict_confirm for the second read of each head a first read
// found conflicting, a merge_forward for each message of a merge forward, a design_changes row for
// each reconcile of a tree's news of its approved design (20261119203047), a phase_ended row for
// each parent the admission pass moves into awaiting_children in the middle of its worker's phase,
// and a pending_basis_seed and a reparent_seed for each read of a root's design-gate basis and of
// a re-parented root (20261122154643). The upgrade applies the later kind lists with the merge
// holds change (20261126110259), the state events (20261126163320), the run retros
// (20261126164240), the removal of the merge holds (20261129041016), the controller publication
// (20261201022639), the done-by-checks (20261201223437) and merged-new-work (20261201223438)
// migrations and then the task copies (20261202072600) over those rows, and `ADD CONSTRAINT …
// CHECK` validates the rows the table holds, so a list that left any of the eight kinds out would
// fail Migrate (SQLSTATE 23514) and leave the daemon unable to boot. The outbox kinds
// (20261203030347) then put the task copies' list in the table outbox_kinds, whose foreign key
// validates those rows too. A project can still use the older daemon after the database upgrade,
// so the migration leaves its queued reads and reparent notices intact.
func TestADatabaseMainMigratedWithRowsOfItsNewestKindsUpgrades(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if thisBranchsMigrationsMainLacks[migration.Version] || migration.Version > migrations.OutboxKinds {
			continue
		}
		if _, err := store.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s as the baseline's run did: %v", migration.Name, err)
		}
	}
	kinds := []struct {
		kind string
		want int
	}{
		{"step_record", 1}, {"plan_record", 1}, {"conflict_confirm", 1}, {"merge_forward", 1},
		{"design_changes", 1}, {"phase_ended", 1}, {"pending_basis_seed", 1}, {"reparent_seed", 1},
	}
	for _, row := range kinds {
		if err := queueRowOfKind(store, row.kind); err != nil {
			t.Fatalf("queue the %s row the baseline's daemon writes: %v", row.kind, err)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the baseline database with a row of each of %v pending: %v", kinds, err)
	}
	for _, row := range kinds {
		var pending int
		if err := store.pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, row.kind).Scan(&pending); err != nil {
			t.Fatalf("count the %s rows the upgrade left: %v", row.kind, err)
		}
		if pending != row.want {
			t.Fatalf("%s rows after the upgrade = %d, want %d", row.kind, pending, row.want)
		}
	}
}

// releaseDatabase is the database one release left, which this branch's daemon upgrades.
type releaseDatabase struct {
	name string
	// newest is the newest version the release embeds, and lacks each version numbered below
	// it that its database never recorded.
	newest int
	lacks  []int
	// seed writes the rows the release left before the upgrade, and check, where it is set, reads
	// them after it.
	seed, check func(t *testing.T, store *Store)
}

// upgradeFrom builds the database release left from the embedded migrations numbered up to its
// newest but those it lacks, has seed write the release's rows, runs Migrate over it, and has
// check, where it is set, read the rows after it. It holds every upgrade to the same results, so a
// caller states only its release: the upgrade applies what the database lacks and what is numbered
// after its newest, records every embedded version once, and leaves the newest embedded the store's
// version.
func upgradeFrom(t *testing.T, release releaseDatabase) {
	t.Helper()
	ctx := context.Background()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, version := range release.lacks {
		if !slices.ContainsFunc(all, func(migration migrations.Migration) bool { return migration.Version == version }) {
			t.Fatalf("the embedded set has no migration %d, so the database %s migrated cannot lack it", version, release.name)
		}
	}
	store := emptyStore(t)
	var migrated []migrations.Migration
	later, newest := 0, 0
	for _, migration := range all {
		switch {
		case slices.Contains(release.lacks, migration.Version):
		case migration.Version <= release.newest:
			migrated = append(migrated, migration)
		default:
			later++
		}
		newest = max(newest, migration.Version)
	}
	if _, err := store.migrate(ctx, migrated); err != nil {
		t.Fatalf("migrate the database as %s did: %v", release.name, err)
	}
	if version, err := store.SchemaVersion(ctx); err != nil || version != release.newest {
		t.Fatalf("the database %s migrated reports version %d (%v), want its newest, %d", release.name, version, err, release.newest)
	}
	release.seed(t, store)

	applied, err := store.Migrate(ctx)
	if err != nil {
		t.Fatalf("upgrade the database %s migrated: %v", release.name, err)
	}
	if want := len(release.lacks) + later; applied != want {
		t.Errorf("the upgrade applied %d migrations, want %d: the %d below its newest it lacked, %v, and the %d numbered after it",
			applied, want, len(release.lacks), release.lacks, later)
	}
	for _, migration := range all {
		if recorded := timesRecorded(t, store, migration.Version); recorded != 1 {
			t.Errorf("after the upgrade schema_version has %d rows for %s, want 1", recorded, migration.Name)
		}
	}
	if version, err := store.SchemaVersion(ctx); err != nil || version != newest {
		t.Errorf("after the upgrade the store reports version %d (%v), want the newest embedded, %d", version, err, newest)
	}
	if release.check != nil {
		release.check(t, store)
	}
}

// todaysMainsNewestMigration is the pinned baseline this test upgrades from: main's newest
// migration at this branch's merge of main f21107b285c7, the sequence of each value of the copy of
// Dispatch's issues. Main has numbered newer migrations since, and this test does not follow them.
// It and the other migrations main numbered after this branch's claim_sessions (20261116144907) —
// the role-holders publication (20261116165926), the reviewer's reviewed commit (20261116234034),
// the step records' three (20261117000528, 20261117004117, 20261117064152), the plan record's kind
// list (20261117023932), the pull request statuses (20261117112334), the update ask mark's cutover
// (20261117200337), the conflict's second read and the merge forward (20261119003157) and the mark
// of a launch that had Oh My Pi resume a session by its id (20261120042902) — stand above it.
// A deployment of main applies them first, so this branch's daemon finds a database whose newest
// recorded version stands above its own new migration.
const todaysMainsNewestMigration = 20261120055717

// thisBranchsClaimSessions is this branch's one daemon migration main has not recorded.
const thisBranchsClaimSessions = 20261116144907

// A database main migrated to the pinned baseline, 20261120055717, has recorded every migration
// up to it but claim_sessions, which is numbered below it. Store.Migrate applies every
// migration that database has not recorded, whatever version stands highest (apply asks each
// migration whether its own version is recorded), so the upgrade applies 20261116144907 below that
// baseline: claim_sessions is created, and its backfill holds the session a claim of main's daemon
// recorded for that claim. So this branch's migration keeps its number.
//
// The database is built from the migrations numbered up to the pinned baseline alone (review round
// 13), so a migration added after this test still finds the database that baseline leaves, and the
// upgrade applies it too, after claim_sessions.
//
// The control (the pull request records the run): a loader that skips a migration numbered below
// the newest version recorded leaves claim_sessions unapplied, and the test fails naming it.
func TestADatabaseTodaysMainMigratedTakesTheClaimSessionsMigrationBelowItsNewest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const token, session = "legion-legion-legion-901-implementer", "ses_main"
	upgradeFrom(t, releaseDatabase{
		name:   "main at the pinned baseline",
		newest: todaysMainsNewestMigration,
		lacks:  []int{thisBranchsClaimSessions},
		seed: func(t *testing.T, store *Store) {
			if _, err := store.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', 'LEGION-901', 'LEGION-901', 'implementer', 1, $2, '/state/sessions/2026-11-17T00-00-00-000Z_ses_main.jsonl',
					'idle', 0, 0, 0, 0)`, token, session); err != nil {
				t.Fatalf("seed a claim main's daemon recorded: %v", err)
			}
		},
		check: func(t *testing.T, store *Store) {
			var holder string
			if err := store.pool.QueryRow(ctx, `select claim from claim_sessions where project = 'legion' and kind = 'session' and name = $1`,
				session).Scan(&holder); err != nil {
				t.Fatalf("read the hold of %s after the upgrade: %v", session, err)
			}
			if holder != token {
				t.Errorf("%s is held for %q after the upgrade, want %s, the claim that recorded it", session, holder, token)
			}
		},
	})
}

// mainsAppliedSequence is main's newest migration at each of this branch's merges of main from
// 77eac01e35d0 to 4a8d82bfd090: the applied sequence of the copy of Dispatch's issues.
// dispatch://INFRA-3320's gate basis (20261114064234) and phase awaiting_children (20261114232555)
// stand below it, and its kind list with the two basis seeds (20261122154643), this branch's
// newest, above it.
const mainsAppliedSequence = 20261121170714

// basisSeedsVersion is the version of 20261122154643_outbox_kinds_with_the_basis_seeds, the kind
// list that admits the two basis seeds, which the cases below name as the newest version of this
// branch's databases and as one that main's databases lack.
const basisSeedsVersion = 20261122154643

// Main and legion/INFRA-4728 each held migrations the other did not, so the daemon of this head
// meets databases whose newest version does not tell what they hold. Each case below is the
// database one commit's daemon left, `main at <sha>` a commit of main and `this branch at <sha>` a
// commit of legion/INFRA-4728: its newest is the newest version
// `git ls-tree <sha> -- packages/daemon/internal/store/migrations/` holds, and it lacks every
// version embedded here that the tree does not hold, those numbered below its newest (its lacks)
// and above its newest every later one.
// Store.Migrate asks each embedded migration whether its own version is recorded (apply) and never
// compares it with the newest, so each upgrade applies the versions that database lacks, below its
// newest and above it alike, and leaves every embedded version recorded once.
//
// Main's database holds an outbox row of each kind its own kind check admits, read off that check:
// the basis seeds' list rewrites the check, which validates every row the table holds, so a kind
// main's daemon can queue that the list leaves out fails the upgrade. Main's database at
// dc18a1fed31c holds a row of each of the thirty-six kinds its check admits, the three state kinds
// among them, which its daemon queues on each project's state lane, and the upgrade rewrites the
// check over them with the run retros' list, the list of the removal of the merge holds, the
// controller publication's (20261201022639), the done-by-checks and merged-new-work lists, and then
// the task copies' (20261202072600): each state row stands through all six. Main's database at
// e0d5db543e06 holds a row of each of the thirty-seven kinds its check admits and two architect's
// notices, one of the merge holds and one of another kind, and the upgrade applies the removal of
// the merge holds (20261129041016) and the migrations above it: it deletes the merger's
// merge_holds_changed row and the notice of the merge holds, and keeps every other row. This
// branch's database at 10e98a85ef53 holds a row of the copy of Dispatch's issues as the release
// before 20261121170714 writes one, and the upgrade gives it applied_seq at 0. Its database at
// 03ac783258da holds a phases row as the release before 20261117034837 writes one, and the upgrade
// leaves the row as it was, running no step (migration_20261117034837_test.go). Its database at
// dc73ab2f7f06 holds an experiment's draw as the release before 20261123165139 writes one, and the
// upgrade leaves the row of no group, its plan the empty word (migration_20261123165139_test.go).
// Its database at 8af2e555670f holds a ready claim and a failed one, each with a start failure, as
// the release before 20261123212127 writes them, and the upgrade empties the ready claim's and
// keeps the failed one's (migration_20261123212127_test.go).
//
// Each database is built from the migrations numbered up to its own newest alone, less those it
// lacks, so a migration added after this test still finds the database that release left, and the
// upgrade applies it too.
func TestTheDatabasesOfMainAndOfThisBranchAtTheMergeEachTakeWhatTheyLack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// queueMainsKinds writes a row of each kind main's kind check admits: the seed of a database main
	// migrated.
	queueMainsKinds := func(t *testing.T, store *Store) {
		kinds := admittedOutboxKinds(t, store)
		for _, kind := range kinds {
			if err := queueRowOfKind(store, kind); err != nil {
				t.Fatalf("queue the %s row main's kind check admits: %v", kind, err)
			}
		}
		t.Logf("main's database holds a row of each of the %d kinds its kind check admits", len(kinds))
	}
	// readmittedApprovalArtifactVersion is cybermonklabs/legion#3712's 20261122212816, the document
	// a kept approval names (readmitted_approvals.artifact), which main recorded after dc18a1fed31c;
	// no test file of its own declares it.
	const readmittedApprovalArtifactVersion = 20261122212816
	// 20261115060739_claim_suspended_by_controller.up.sql, which no test file of its own declares.
	const claimSuspendedByControllerVersion = 20261115060739
	// 20261120210000_issue_release_committed.up.sql, which no test file of its own declares.
	const issueReleaseCommittedVersion = 20261120210000
	for _, release := range []releaseDatabase{
		{
			name:   "main at 4a8d82bfd090",
			newest: mainsAppliedSequence,
			lacks: []int{
				repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion,
				awaitingChildrenVersion, claimSuspendedByControllerVersion, dropControllerWakesVersion,
				phaseEntryAwaitingVersion, backstopArmedAtVersion, intakeFailuresVersion,
				issueReleaseCommittedVersion,
			},
			seed: queueMainsKinds,
		},
		{
			name:   "main at 4ad19fe8459c",
			newest: experimentAssignmentPlanVersion,
			lacks: []int{
				repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion,
				awaitingChildrenVersion, claimSuspendedByControllerVersion, dropControllerWakesVersion,
				phaseEntryAwaitingVersion, backstopArmedAtVersion, intakeFailuresVersion,
				issueReleaseCommittedVersion, basisSeedsVersion, readmittedApprovalArtifactVersion,
				keepsNoWorkspaceVersion,
			},
			seed: queueMainsKinds,
		},
		{
			name:   "main at 8517faba31ac",
			newest: startFailureAfterReadyVersion,
			lacks: []int{
				repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion,
				awaitingChildrenVersion, claimSuspendedByControllerVersion, dropControllerWakesVersion,
				phaseEntryAwaitingVersion, backstopArmedAtVersion, intakeFailuresVersion,
				issueReleaseCommittedVersion, basisSeedsVersion, readmittedApprovalArtifactVersion,
				keepsNoWorkspaceVersion,
			},
			seed: queueMainsKinds,
		},
		{
			name:   "main at dc18a1fed31c",
			newest: stateEventsVersion,
			lacks: []int{
				repositoryCorrectionVersion, deliveryResumeVersion, phaseEntryAwaitingVersion,
				readmittedApprovalArtifactVersion, planTasksParentRefVersion, launchTotalsVersion,
				backstopArmedAtVersion,
			},
			seed: queueMainsKinds,
			check: func(t *testing.T, store *Store) {
				const pending = `select kind from outbox where kind in ('state_change', 'state_admission', 'state_boot') order by kind`
				if got, want := rowsAsText(t, store, pending), []string{"state_admission", "state_boot", "state_change"}; !slices.Equal(got, want) {
					t.Errorf("the state rows after the upgrade = %v, want %v: the one of each kind main's daemon left pending", got, want)
				}
			},
		},
		{
			name:   "main at e0d5db543e06",
			newest: claimLeftVersion,
			// Main numbered the look id's migration below its newest after that commit.
			lacks: []int{lookIDVersion},
			seed: func(t *testing.T, store *Store) {
				queueMainsKinds(t, store)
				for _, kind := range []string{"merge-holds-changed", "child-closed"} {
					if _, err := store.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
						values ('notice', 'LEGION-208', jsonb_build_object('kind', $1::text, 'role', 'architect'), 0, now(), '')`, kind); err != nil {
						t.Fatalf("queue the architect's %s notice main's daemon writes: %v", kind, err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const left = `select kind || ' ' || coalesce(payload->>'kind', '-') from outbox
					where kind in ('merge_holds_changed', 'notice', 'merge_queue_removal') order by id`
				if got, want := rowsAsText(t, store, left), []string{"notice -", "merge_queue_removal -", "notice child-closed"}; !slices.Equal(got, want) {
					t.Errorf("the notices and merger's messages after the upgrade = %v, want %v: the merge holds' row and notice gone, every other row kept", got, want)
				}
			},
		},
		{
			name:   "this branch at 10e98a85ef53",
			newest: basisSeedsVersion,
			lacks: []int{
				repositoryCorrectionVersion, deliveryResumeVersion, claimSuspendedByControllerVersion,
				dropControllerWakesVersion, issuePlansVersion, phaseEntryAwaitingVersion,
				backstopArmedAtVersion, intakeFailuresVersion, issueReleaseCommittedVersion,
				mainsAppliedSequence,
			},
			seed: func(t *testing.T, store *Store) {
				// The release before 20261121170714 names these columns and no other (record's
				// PutDispatchIssue).
				if _, err := store.pool.Exec(ctx, `insert into dispatch_issues (key, project, dispatch_seq, status, status_seq,
					parent, parent_seq, blockers, blockers_seq, labels, labels_seq, rank, rank_seq)
					values ('ACME-1', 'ACME', 5, 'todo', 5, null, 5, '{}', 5, '{legion}', 5, 'a0', 5)`); err != nil {
					t.Fatalf("write a row of the copy of Dispatch's issues as this branch's daemon did: %v", err)
				}
			},
			check: func(t *testing.T, store *Store) {
				const applied = `select row(key, dispatch_seq, applied_seq)::text from dispatch_issues order by key`
				if got, want := rowsAsText(t, store, applied), []string{"(ACME-1,5,0)"}; !slices.Equal(got, want) {
					t.Errorf("the copy after the upgrade (key, dispatch_seq, applied_seq) = %v, want %v: the row it held, at 0", got, want)
				}
			},
		},
		{
			name:   "this branch at 03ac783258da",
			newest: basisSeedsVersion,
			lacks: []int{
				repositoryCorrectionVersion, deliveryResumeVersion, claimSuspendedByControllerVersion,
				dropControllerWakesVersion, issuePlansVersion, phaseEntryAwaitingVersion,
				backstopArmedAtVersion, intakeFailuresVersion, issueReleaseCommittedVersion,
			},
			seed: func(t *testing.T, store *Store) {
				// The release before 20261117034837 names no step of a phases row.
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'reviewing', 1, 'needs_review', 'A', 1)`,
					`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task)
						values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', 'abc123', 2, '', 3, 'Continue root. Issue: LEGION-208. Phase: implementing.')`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a phases row as this branch's daemon did before the plan of an issue: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				// The upgrade runs the step runs' migration too (20261207052831): an issue with no plan
				// rows gets the plan of one task, default, and its role's row of no step is stamped with
				// that task and the role's place on today's line, the implementer's step 2 for an issue
				// in reviewing.
				const steps = `select row(issue, role, handoff_commit, entry, step_task, step_place)::text from phases order by issue, role`
				if got, want := rowsAsText(t, store, steps), []string{`(LEGION-208,implementer,abc123,3,default,2)`}; !slices.Equal(got, want) {
					t.Errorf("the phases rows after the upgrade (issue, role, handoff_commit, entry, step_task, step_place) = %v, want %v: the row it held, on the implementer's step of the default task", got, want)
				}
			},
		},
		{
			name:   "this branch at dc73ab2f7f06",
			newest: basisSeedsVersion,
			lacks: []int{
				repositoryCorrectionVersion, deliveryResumeVersion, claimSuspendedByControllerVersion,
				dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				intakeFailuresVersion, issueReleaseCommittedVersion,
			},
			seed: func(t *testing.T, store *Store) {
				// The release before 20261123165139 names these seven columns of a draw and no other
				// (record's PutAssignments).
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-501', 'LEGION-501', 'LEGION', 'root', 'admitted', 1, 'in_progress', 'A', 1)`,
					`insert into experiment_assignments (issue_key, experiment, unit, variant, mode, drawn_at, carried)
						values ('LEGION-501', 'planning', 'issue', 'b', 'random', now(), false)`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a draw as this branch's daemon did before the plan of a draw: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const drawn = `select row(issue_key, experiment, variant, plan)::text from experiment_assignments order by issue_key`
				if got, want := rowsAsText(t, store, drawn), []string{`(LEGION-501,planning,b,"")`}; !slices.Equal(got, want) {
					t.Errorf("the draws after the upgrade (issue_key, experiment, variant, plan) = %v, want %v: the row it held, of no group", got, want)
				}
			},
		},
		{
			name:   "this branch at 8af2e555670f",
			newest: experimentAssignmentPlanVersion,
			lacks: []int{
				repositoryCorrectionVersion, deliveryResumeVersion, claimSuspendedByControllerVersion,
				dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				intakeFailuresVersion, issueReleaseCommittedVersion, readmittedApprovalArtifactVersion,
				keepsNoWorkspaceVersion,
			},
			seed: func(t *testing.T, store *Store) {
				// The release before 20261123212127 keeps a claim's start failure through every later
				// ready (record's claims columns as that release writes them).
				for i, state := range []string{"ready", "failed"} {
					if _, err := store.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
						launch_failures, prompt_failures, prompt_retires, uncertain_streak, last_start_failure)
						values ($1, 'legion', $2, $2, 'implementer', 1, '', '', $3, 0, 0, 0, 0, 'launch: the pod never became ready')`,
						"legion-legion-legion-"+strconv.Itoa(600+i)+"-implementer", "LEGION-"+strconv.Itoa(600+i), state); err != nil {
						t.Fatalf("write a %s claim as this branch's daemon did before the start failure clear: %v", state, err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const kept = `select row(state, last_start_failure <> '')::text from claims order by issue`
				if got, want := rowsAsText(t, store, kept), []string{"(ready,f)", "(failed,t)"}; !slices.Equal(got, want) {
					t.Errorf("the claims after the upgrade (state, holds a start failure) = %v, want %v: the ready claim's emptied, the failed claim's kept", got, want)
				}
			},
		},
	} {
		t.Run(release.name, func(t *testing.T) { upgradeFrom(t, release) })
	}
}

// The answer migrations can arrive before or after main drops outbox_kinds. The historical
// baseline with the table lacks the answer records; the post-drop baseline also lacks the
// lower-numbered agent-message migration. Both upgrades must apply every missing migration once,
// keep rows still used by the daemon and accept agent_message without recreating the dropped table.
func TestADatabaseAtMainsNewestMigrationTakesTheAnswerLoopsMigrations(t *testing.T) {
	t.Parallel()
	for _, baseline := range []struct {
		name    string
		newest  int
		dropped bool
	}{
		{"with the kinds table", migrations.OutboxKinds, false},
		{"after the kinds table was dropped", dropOutboxKindsVersion, true},
	} {
		t.Run(baseline.name, func(t *testing.T) {
			t.Parallel()
			lacks := slices.Clone(answerRecordVersions)
			if baseline.dropped {
				lacks = append(lacks, agentMessageKindVersion)
			}
			var seeded []string
			upgradeFrom(t, releaseDatabase{
				name:   baseline.name,
				newest: baseline.newest,
				lacks:  lacks,
				seed: func(t *testing.T, store *Store) {
					if baseline.dropped {
						if got := rowsAsText(t, store, `select coalesce(to_regclass('outbox_kinds')::text, 'none')`); !slices.Equal(got, []string{"none"}) {
							t.Fatalf("post-drop baseline holds outbox_kinds: %v", got)
						}
						seeded = []string{"notice", "supervise"}
					} else {
						seeded = rowsAsText(t, store, `select kind from outbox_kinds order by kind`)
						if len(seeded) != 41 {
							t.Fatalf("historical outbox_kinds holds %v, want its 41 kinds", seeded)
						}
					}
					for _, kind := range seeded {
						if err := queueRowOfKind(store, kind); err != nil {
							t.Fatalf("queue %s before the upgrade: %v", kind, err)
						}
					}
				},
				check: func(t *testing.T, store *Store) {
					kept := rowsAsText(t, store, `select kind from outbox order by kind collate "C"`)
					want := slices.Sorted(slices.Values(seeded))
					if !slices.Equal(kept, want) {
						t.Errorf("rows after the upgrade = %v, want all pending rows: %v", kept, want)
					}
					if got := rowsAsText(t, store, `select coalesce(to_regclass('outbox_kinds')::text, 'none')`); !slices.Equal(got, []string{"none"}) {
						t.Errorf("outbox_kinds after the upgrade = %v, want no table", got)
					}
					if err := queueRowOfKind(store, "agent_message"); err != nil {
						t.Errorf("queue agent_message after the upgrade: %v", err)
					}
				},
			})
		})
	}
}

const designOpeningVersion = 20261221083923

func TestDesignOpeningUpgradeAndWayBackKeepLegacyGates(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, designOpeningVersion-1)
	before := schemaShape(t, store)
	execAll(t, store, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'A root', 'admitted', 1, 'in_progress', 'A', 1)`,
		`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at, ever_opened)
		values ('LEGION-208', 'spec', 'spec-208', 4, 4, 9, now(), true)`,
		`insert into design_gates (issue, step, artifact_id, latest_version, basis_issue, basis_artifact_id, basis_version,
			basis_registered_at, basis_pending_ask, basis_moves)
		values ('LEGION-208', 'criteria', 'criteria-208', 3, 'LEGION-100', 'criteria-100', 4, now(), 'ask-100', 1)`)
	const gates = `select to_jsonb(gate)::text from design_gates gate order by issue, step`
	legacy := rowsAsText(t, store, gates)
	if len(legacy) != 2 {
		t.Fatalf("before the migration there are %d legacy gates, want the approved and pending gates", len(legacy))
	}
	for _, kind := range []string{"gate_seed", "pending_basis_seed", "reparent_seed"} {
		if err := queueRowOfKind(store, kind); err != nil {
			t.Fatalf("queue %s before design opening: %v", kind, err)
		}
	}
	execAll(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('gate_seed', 'OTHER-208', '{}', 0, now(), ''),
			('pending_basis_seed', 'OTHER-208', '{}', 0, now(), '')`)
	const outboxKinds = `select kind || ':' || issue from outbox order by id`
	wantKinds := []string{"gate_seed:LEGION-208", "pending_basis_seed:LEGION-208", "reparent_seed:LEGION-208",
		"gate_seed:OTHER-208", "pending_basis_seed:OTHER-208"}
	if got := rowsAsText(t, store, outboxKinds); !slices.Equal(got, wantKinds) {
		t.Fatalf("outbox before the upgrade = %v, want %v", got, wantKinds)
	}
	legacyOutbox := rowsAsText(t, store, pendingRows)
	readGates := func(stage string) []string {
		t.Helper()
		if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, legacyOutbox) {
			t.Errorf("outbox %s = %v, want unchanged rows %v", stage, got, legacyOutbox)
		}
		return rowsAsText(t, store, gates)
	}

	if applied := migrateThrough(t, store, designOpeningVersion); applied != 1 {
		t.Fatalf("upgrade applied %d migrations, want 1", applied)
	}
	if got := readGates("after the upgrade"); !slices.Equal(got, legacy) {
		t.Fatalf("upgrade left %v, want the unchanged legacy rows %v", got, legacy)
	}
	upgraded := schemaShape(t, store)
	if got := rowsAsText(t, store, `select project from design_opening_backfills`); !slices.Equal(got, []string{"LEGION"}) {
		t.Errorf("projects due a design-opening backfill = %v, want [LEGION]", got)
	}
	execAll(t, store,
		`insert into design_approvals (issue, document, step, version)
		values ('LEGION-208', 'spec-208', 'spec', 4)`,
		`insert into design_approvals (issue, document, step, version, approval_seq, approval_at)
		values ('LEGION-208', 'spec-208', 'spec', 5, 10, now())`)
	const approvalMarks = `select row(approval_seq, approval_at is null)::text from design_approvals order by version`
	if got, want := rowsAsText(t, store, approvalMarks), []string{"(0,t)", "(10,f)"}; !slices.Equal(got, want) {
		t.Errorf("approval marks (sequence, time unknown) = %v, want %v", got, want)
	}

	const newRoot = "LEGION-209"
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION-209', 'LEGION', 'A root opened after upgrade', 'admitted', 1, 'in_progress', 'B', 1)`,
		`insert into design_approvals (issue, document, step, version, approval_seq, approval_at)
		values ('LEGION-209', 'spec-209', 'spec', 2, 11, to_timestamp(1100)),
		       ('LEGION-209', 'spec-209', 'spec', 4, 20, to_timestamp(2000)),
		       ('LEGION-209', 'spec-209', 'spec', 6, 22, to_timestamp(2200)),
		       ('LEGION-209', 'criteria-209', 'criteria', 3, 0, to_timestamp(1900))`,
		`insert into design_review_verdicts (issue, document, step, version, approved, review_seq, review_at)
		values ('LEGION-209', 'spec-209', 'spec', 4, true, 21, to_timestamp(2100)),
		       ('LEGION-209', 'spec-209', 'spec', 6, false, 23, to_timestamp(2300))`,
		`insert into design_openings (issue) values ('LEGION-209')`)
	readGate := func() record.TreeGate {
		t.Helper()
		gate := record.TreeGate{Steps: []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}}
		inTx(t, store, func(tx pgx.Tx) error {
			var err error
			gate.Rows, err = record.NewStore().GatesOf(t.Context(), tx, newRoot)
			return err
		})
		return gate
	}
	if gate := readGate(); len(gate.Rows) != 0 {
		t.Fatalf("post-upgrade root %s already has legacy gates before the way back: %+v", newRoot, gate.Rows)
	}

	execAll(t, store, wayBackOf(t, designOpeningVersion, "design opening"))
	if got := schemaShape(t, store); !slices.Equal(got, before) {
		extra, missing := shapeDiff(got, before)
		t.Fatalf("way back left a different schema: extra %q, missing %q", extra, missing)
	}
	restored := readGates("after the way back")
	if len(restored) != len(legacy)+2 || !slices.Equal(restored[:len(legacy)], legacy) {
		t.Fatalf("way back left %v, want the unchanged legacy rows %v and two rows for %s", restored, legacy, newRoot)
	}
	rebuilt := readGate()
	if !rebuilt.Open() || !rebuilt.EverOpened() {
		t.Fatalf("restored gate of %s is not open with an opening mark: %+v", newRoot, rebuilt.Rows)
	}
	spec := rebuilt.Rows[record.DesignStepSpec]
	if spec.ArtifactID != "spec-209" || spec.LatestVersion != 4 ||
		spec.ApprovedMark.Seq != 20 || !spec.ApprovedMark.At.Equal(time.Unix(2000, 0)) {
		t.Errorf("restored spec for %s did not take the newest approval still in force and its exact mark: %+v", newRoot, spec)
	}
	criteria := rebuilt.Rows[record.DesignStepCriteria]
	if criteria.ArtifactID != "criteria-209" || criteria.LatestVersion != 3 ||
		criteria.ApprovedMark.Seq != 0 || !criteria.ApprovedMark.At.Equal(time.Unix(1900, 0)) {
		t.Errorf("restored criteria for %s did not preserve the approval with no sequence: %+v", newRoot, criteria)
	}

	if applied := migrateThrough(t, store, designOpeningVersion); applied != 1 {
		t.Fatalf("roll forward applied %d migrations, want 1", applied)
	}
	if got := schemaShape(t, store); !slices.Equal(got, upgraded) {
		extra, missing := shapeDiff(got, upgraded)
		t.Fatalf("roll forward left a different schema: extra %q, missing %q", extra, missing)
	}
	if got := readGates("after the roll forward"); !slices.Equal(got, restored) {
		t.Errorf("roll forward left %v, want the unchanged legacy and restored rows %v", got, restored)
	}
}
