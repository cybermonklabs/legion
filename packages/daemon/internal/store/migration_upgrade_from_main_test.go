package store

import (
	"context"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
	if err := queueRowOfKind(store, "claim_release"); err != nil {
		t.Fatalf("queue a claim release after the upgrade: %v", err)
	}
	for _, retired := range []string{"merge_queue_publish", "auto_merge_disable", "ready_merge"} {
		if err := queueRowOfKind(store, retired); err == nil {
			t.Fatalf("the upgraded constraint took a %s row, want it refused: this release writes no merge-lane row", retired)
		}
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

// Upgrade a database migrated by main with all its outbox kinds pending.
// The upgrade keeps those rows and adds only this release's kinds to the table: retention_end, and
// cap_prompt where main's database lacks it (mainsOutboxKindCount).
func TestADatabaseMainMigratedWithRowsOfItsNewestKindsUpgrades(t *testing.T) {
	t.Parallel()
	for _, release := range []releaseDatabase{
		{
			name:   "main at ad2efbea",
			newest: phaseStepKeyVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, retroBesideMergeVersion, slotBindingVersion},
		},
		{
			name:   "main at 3241fe3d",
			newest: claimSessionAgentVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, retroBesideMergeVersion, slotBindingVersion},
		},
		{
			name:   "main at fa7a102e",
			newest: deliveryBranchVersion,
			lacks: []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, retroBesideMergeVersion, slotBindingVersion,
				retentionEndVersion, statusCountOwnersVersion},
		},
		{
			name:   "main at b8933ef6",
			newest: stackedMergeSnapshotsVersion,
			lacks: []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, retroBesideMergeVersion, slotBindingVersion,
				retentionEndVersion, statusCountOwnersVersion},
		},
		{
			// Every migration of this release, gate run's too, although it stands above this
			// main's newest: so the database is main's whatever number gate run carries, and the
			// schema version the check reads after the upgrade is what proves gate run's stamp.
			name:   "main at 9fbb3afe",
			newest: releaseHoldsVersion,
			lacks: []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, retroBesideMergeVersion, slotBindingVersion,
				retentionEndVersion, statusCountOwnersVersion, capPromptVersion, claimStartingSinceVersion, gateRunVersion},
		},
		{
			// Main with #6706, which holds the slot binding (20261201135504) below its newest, and
			// lacks every migration of this release, gate run's too, as main at 9fbb3afe does: the
			// schema version the check reads after the upgrade is what proves gate run's stamp.
			name:   "main at 3602398c",
			newest: releaseHoldsVersion,
			lacks: []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, retroBesideMergeVersion,
				retentionEndVersion, statusCountOwnersVersion, capPromptVersion, claimStartingSinceVersion, gateRunVersion},
		},
		{
			// Main with #6689, which holds the retro beside the merge's two migrations
			// (20261201090000 and 20261204085751) below its newest, and lacks every migration of
			// this release, gate run's too, as main at 3602398c does: the schema version the check
			// reads after the upgrade is what proves gate run's stamp. Its outbox_kinds holds
			// cap_prompt (mainsOutboxKindCount).
			name:   "main at 4803fa09",
			newest: releaseHoldsVersion,
			lacks: []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, retentionEndVersion, statusCountOwnersVersion,
				claimStartingSinceVersion, gateRunVersion},
		},
		{
			// Main with #7303 holds the claim's starting time (20261205154717) below its newest.
			// It lacks every migration of this release, gate run's too, as the row above does.
			// The schema version after the upgrade still proves gate run's stamp.
			name:   "main at 5106334c",
			newest: releaseHoldsVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, retentionEndVersion, statusCountOwnersVersion, gateRunVersion},
		},
	} {
		t.Run(release.name, func(t *testing.T) {
			t.Parallel()
			var kinds []string
			release.seed = func(t *testing.T, store *Store) {
				kinds = seedMainsNewestKinds(t, store, mainsOutboxKindCount(release))
			}
			release.check = func(t *testing.T, store *Store) {
				checkMainsNewestKinds(t, store, kinds)
			}
			upgradeFrom(t, release)
		})
	}
}

// mainsOutboxKindCount is the count of kinds release's database holds in outbox_kinds: the 41 of
// migrations.OutboxKinds, and cap_prompt where release holds 20261204085751 (numbered at or below
// its newest and not among its lacks).
func mainsOutboxKindCount(release releaseDatabase) int {
	if release.newest >= capPromptVersion && !slices.Contains(release.lacks, capPromptVersion) {
		return 42
	}
	return 41
}

func seedMainsNewestKinds(t *testing.T, store *Store, count int) []string {
	t.Helper()
	kinds := rowsAsText(t, store, `select kind from outbox_kinds order by kind`)
	if len(kinds) != count {
		t.Fatalf("main's outbox_kinds holds %v, want the %d kinds of its migrations through %d and its newest", kinds, count, migrations.OutboxKinds)
	}
	if _, err := store.pool.Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select kind, 'LEGION-208', '{}', 0, now(), '' from outbox_kinds order by kind`); err != nil {
		t.Fatalf("queue one row of each kind main's daemon writes: %v", err)
	}
	return kinds
}

func checkMainsNewestKinds(t *testing.T, store *Store, kinds []string) {
	t.Helper()
	if once := rowsAsText(t, store, `select kind from outbox group by kind having count(*) = 1 order by kind`); !slices.Equal(once, kinds) {
		t.Fatalf("outbox kinds with exactly one pending row after the upgrade = %v, want %v", once, kinds)
	}
	if version, err := store.SchemaVersion(t.Context()); err != nil || version != gateRunVersion {
		t.Fatalf("after the upgrade the store reports schema version %d (%v), want %d", version, err, gateRunVersion)
	}
	if err := queueRowOfKind(store, "retention_end"); err != nil {
		t.Fatalf("queue a retention_end row after the upgrade: %v", err)
	}
	if err := queueRowOfKind(store, "merge_holds_changed"); !refusedForItsKind(err) {
		t.Fatalf("queue merge_holds_changed = %v, want the foreign key to refuse it (23503)", err)
	}
}

// releaseDatabase is the database one release left, which this branch's daemon upgrades. Its
// newest and its lacks are read off the release's commit, not reasoned out, and the next merge
// reads its own the same way: from the workspace root, with c the commit,
//
//	m=packages/daemon/internal/store/migrations
//	held=$(git ls-tree --name-only "$c" "$m/" | grep -oE '[0-9]{14}' | sort)
//	echo "$held" | tail -1
//	comm -23 <(ls "$m"/*.up.sql | grep -oE '[0-9]{14}' | sort) <(echo "$held") |
//		awk -v newest="$(echo "$held" | tail -1)" '$1 <= newest'
//
// prints newest and then lacks: every version this head embeds, numbered at or below newest, that
// the commit does not list.
type releaseDatabase struct {
	name string
	// newest is the newest version the release embeds, and lacks each version numbered below
	// it that its database never recorded.
	newest int
	lacks  []int
	// seed writes the rows the release left before the upgrade, and check reads them after it.
	seed, check func(t *testing.T, store *Store)
}

// upgradeFrom builds the database release left from the embedded migrations numbered up to its
// newest but those it lacks, has seed write the release's rows, runs Migrate over it, and has
// check read the rows after it. It holds every upgrade to the same results, so a caller states
// only its release: the upgrade applies what the database lacks and what is numbered after its
// newest, records every embedded version once, and leaves the newest embedded the store's version.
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
	release.check(t, store)
}

// todaysMainsNewestMigration is the pinned baseline this test upgrades from: the newest migration
// of main at 9aff682b90, the parent of #4220 (46795520eb), which brought claim_sessions
// (20261116144907) to main: the update ask mark's cutover (20261117200337). Main has numbered
// newer migrations since, and this test does not follow them. It and the other migrations main
// held at that commit numbered after claim_sessions — the role-holders publication
// (20261116165926), the reviewer's reviewed commit (20261116234034), the step records' three
// (20261117000528, 20261117004117, 20261117064152) and the pull request statuses (20261117112334) —
// stand above claim_sessions. A deployment of main applies them first, so this branch's daemon
// finds a database whose newest recorded version stands above claim_sessions.
const todaysMainsNewestMigration = 20261117200337

// A database main at 9aff682b90 migrated, to the pinned baseline, has recorded every migration this
// head embeds numbered up to it but ten, which releaseDatabase's command prints for that commit:
// claim_sessions (20261116144907), which #4220 brought next; cybermonklabs/legion#3712's
// repository correction (20261112012123) and held task's resume (20261112215432), which main took
// only at da1b3f8258; #4065's two (20261115060739 and 20261115121838), which main took at
// a2ac5fd7; the gate basis (20261114064234), the phase awaiting_children (20261114232555), the
// project pause (20261115194357), the plan record's kind list (20261117023932) and the plan of an
// issue (20261117034837). Store.Migrate applies every migration that database has not recorded,
// whatever version stands highest (apply asks each migration whether its own version is
// recorded), so the upgrade applies 20261116144907 below that baseline: claim_sessions is
// created, and its backfill holds the session a claim of main's daemon recorded for that claim.
// So claim_sessions keeps its number.
//
// The database is built from the migrations numbered up to the pinned baseline alone, but those it
// lacks (review round 13), so a migration added after this test still finds the database that
// baseline leaves, and the upgrade applies it too, after claim_sessions.
//
// The controls: a loader that skips a migration numbered below the newest version recorded leaves
// claim_sessions unapplied, and the test fails naming it (the pull request records the run); and
// claim_sessions taken out of the lacks builds a database that holds it before main's claim is
// written, whose backfill then holds nothing, and the test fails on the session it does not hold.
func TestADatabaseTodaysMainMigratedTakesTheClaimSessionsMigrationBelowItsNewest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const token, session = "legion-legion-legion-901-implementer", "ses_main"
	upgradeFrom(t, releaseDatabase{
		name:   "main at 9aff682b90",
		newest: todaysMainsNewestMigration,
		lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion, awaitingChildrenVersion,
			suspendedByControllerVersion, dropControllerWakesVersion, projectPauseVersion, claimSessionsVersion,
			planRecordKindVersion, issuePlansVersion},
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

// issueReleaseCommittedVersion and podReleaseGiveUpsVersion are #4194's two migrations, the mark
// that a release's teardown is committed and the record of a release given up on, which main took
// below this branch's newest at its merge of dc18a1fe.
const (
	issueReleaseCommittedVersion = 20261120210000
	podReleaseGiveUpsVersion     = 20261126001514
)

// stackedCheckWaitsVersion is #6420's stacked check waits, which main took at e95fb04f below the
// newest of its databases at d85a26a3 and at 5da5c22c.
const stackedCheckWaitsVersion = 20261130100000

// suspendedByControllerVersion is #4065's controller source of a claim's suspension, which main
// took at a2ac5fd7 beside the drop of the controller wakes for nothing (dropControllerWakesVersion),
// both below the newest of every database of an earlier merge.
const suspendedByControllerVersion = 20261115060739

// readmittedApprovalArtifactVersion is the document a kept approval names, one of
// cybermonklabs/legion#3712's four, which main took at da1b3f8258 below the newest of most
// databases here; repositoryCorrectionVersion, deliveryResumeVersion and phaseEntryAwaitingVersion
// are the other three.
const readmittedApprovalArtifactVersion = 20261122212816

// At each merge of main since 77eac01e35d0 each side has recorded a migration the other has not,
// and this branch's daemon meets a database that either side left. Each case below states its
// database's newest and lacks as releaseDatabase's command prints them for its commit, in version
// order. The paragraphs that follow say what each merge brought and which database holds it; a
// database lacks, besides what one paragraph names, what a later one says it lacks.
// One that main at 4a8d82bfd090, this head's merge of main before 4ad19fe8459c, migrated holds
// main's applied sequence (20261121170714) and the plan of an issue (20261117034837), which main
// took after 77eac01e35d0, and none of INFRA-3320's three versions, two of which stand below its
// newest. One that this branch's head before its merge of 77eac01e35d0 (10e98a85ef53) migrated
// holds the three and lacks both of main's, which stand below its newest, 20261122154643, and so
// does one that dispatch://INFRA-4730's head before its merge of main (910fabb572) migrated, whose
// newest is its own 20261122154645. One that this branch's head before its merge of a7fae897a408
// (03ac783258da), the merge that brought it the plan of an issue, migrated holds main's applied
// sequence too and lacks the plan of an issue. The merge of 4ad19fe8459c brought this branch
// main's plan of an experiment's draw (20261123165139), which stood above every version of this
// branch's then: one that main at 4ad19fe8459c migrated holds it and lacks INFRA-3320's three and
// dispatch://INFRA-4730's two (20261122154644 and 20261122154645), every one of them below its
// newest, and one that this branch's head before that merge (dc73ab2f7f06) migrated holds the
// plan of an issue and main's applied sequence, below its newest, 20261122154643, and lacks every
// version above it.
// The merge of 8517faba31ac brought dispatch://INFRA-5463's clear of the start failure of a claim
// whose agent is up (20261123212127), which stood above every other version this branch embedded
// then: one that main at 8517faba31ac migrated holds it and lacks INFRA-3320's three and
// INFRA-4730's two, and one that this branch's head before that merge (8af2e555670f) migrated
// lacks that one, above its newest, and INFRA-4730's two, below it. Each of the databases of the
// earlier merges lacks it too, above their newest.
// dispatch://INFRA-1575's intake failures (20261120144241), which this branch takes with main
// 843a9f45a3a0, stand below the newest of every one of these databases, and none of them recorded
// it: main took it after 8517faba31ac, and this branch only at this merge. So each lacks it too.
// The merge of 4e851eb15d0b brought dispatch://INFRA-5471's mark of a re-admission that still owes
// its tree's members their return (20261123224717), which stood above every other version this
// branch embedded then: one that main at 4e851eb15d0b migrated holds it and the intake failures and
// lacks INFRA-3320's three and INFRA-4730's two, every one of them below its newest, and one that
// this branch's head before that merge (9ed30ada122a) migrated lacks that one, above its newest,
// and holds INFRA-4730's two. Each of the databases of the earlier merges lacks it too, above their
// newest.
// The merge of main 1cd586b462b4, which this branch takes through dispatch://INFRA-4728, brought
// main's release that keeps no saved workspace (20261123050533), which stands above INFRA-4730's
// two and below the plan of an experiment's draw: no database of an earlier merge holds it, so
// the ones of main at 4ad19fe8459c, 8517faba31ac and 4e851eb15d0b and the ones of this branch at
// 8af2e555670f and 9ed30ada122a lack it below their newest, and the others above it.
// The merges of main fd2f03fb and bcc5d7e6 brought main's waiting line's issue priority
// (20261124060500) and #5349's cause times (20261124073512), which stand above every version an
// earlier merge brought: the database of main with Dispatch priority, main at fd2f03fb, holds the
// first and lacks the second, above its newest, and every database of an earlier merge lacks
// both, above its newest.
// The merge of main c227d046 brought dispatch://INFRA-3149's release teardown (20261124143026),
// which stands above every version an earlier merge brought: every database of an earlier merge
// lacks it, above its newest.
// The merge of main f69d69d2f71 brought #5310's earlier givers of a plan's version
// (20261124033010), which stands below the issue priority: the database of main with Dispatch
// priority lacks it, below its newest, and every other database of an earlier merge lacks it,
// above its newest.
// The merge of main a2ac5fd7 brought #4065's merge holds kind (20261126110259), which stands above
// every version an earlier merge brought, and #4065's controller source of a claim's suspension
// (20261115060739) and its drop of the controller wakes for nothing (20261115121838), which stand
// below the newest of every database of an earlier merge, none of which recorded them: each of
// those lacks the two. One that main at a2ac5fd7 migrated holds all three and lacks INFRA-4730's
// three (20261122154644, 20261122154645 and 20261126035722), every one of them below its newest,
// and can hold a merge_holds_changed row, which 20261122154645's list, applied over it, names. Its
// upgrade deletes that row (20261129041016) and takes retention_end after it, and refuses
// merge_holds_changed; with merge_holds_changed out of 20261122154645's list, the Migrate fails on
// the pending row instead.
// The merge of main ca20a512 brought #5487's claim session run (20261125021636) and #5488's P0
// bound (20261125181828), both below 20261126110259: one that main at a2ac5fd7 migrated lacks
// both, below its newest, and one that main at ca20a512 migrated holds them, an issue's resolved
// priority among their columns, and lacks INFRA-4730's three as main at a2ac5fd7 does. Neither
// adds an outbox kind, so the lists the upgrade applies over that database are the ones it applies
// over main's at a2ac5fd7.
// The merge of main dc18a1fe brought #4194's committed release (20261120210000) and give-ups
// (20261126001514), both below 20261126110259, and dispatch://INFRA-3931's state events
// (20261126163320), above it. One that main at dc18a1fe migrated holds all three and lacks
// INFRA-4730's three, below its newest, and can hold a row of each state kind, which
// 20261122154645's list, applied over it, names: with a state kind out of that list, the Migrate
// fails on its pending row.
// One that this branch's head before that merge (40b2ad0e) migrated holds INFRA-4730's three and
// lacks main's three, two below its newest and the state events above it. That head's daemon could
// leave a retention_end row, but no deployment runs a build of this branch, so its database is a
// scratch one (dispatch://INFRA-4730/comment/6ec85067-a4c2-4dbb-9f33-abfa048cce93, item 5): the
// case builds it from the embedded lists, main's own text, which admit no retention_end, seeds no
// row of that kind, and holds that the outbox takes one once Migrate has run. Every database of an
// earlier merge lacks the three too: the committed release below its newest, the give-ups below
// the newest of main's at a2ac5fd7 and at ca20a512 and above every other's, and the state events
// above its newest.
// Each upgrade leaves main's kind checks alone. 20261203030347 moves the last list into the
// table outbox_kinds, and 20261203194500 inserts retention_end.
// The merge of main 45f6e9d3 brought cybermonklabs/legion#3712's four, which main took at
// da1b3f8258: an issue's repository correction (20261112012123), the resume a held task carries
// (20261112215432), the wait on a resume's phase entry (20261118073048) and the document a kept
// approval names (20261122212816). None adds an outbox kind. No database of an earlier merge
// recorded any of them, and every one of them stands below the newest of each of those databases
// but 20261122212816, which stands above the newest of main's at 4a8d82bfd090 and of this
// branch's at 10e98a85ef53, 910fabb572, 03ac783258da and dc73ab2f7f06: each of those databases
// lacks the four, the ones below its newest among its lacks. One that main at 45f6e9d3 migrated
// holds them, an issue whose repository was corrected and an approval kept with its document
// among its rows, and lacks INFRA-4730's three, below its newest, 20261126163320, as main's at
// dc18a1fe does. One that this branch's head before that merge (f4a07e03) migrated lacks the four,
// every one of them below its newest that this head embeds, 20261126163320, and can hold a phase
// entry a resume raised marked to be sent as written (entry_verbatim), which 20261118073048 gives
// the empty wait.
// The merge of main f9809362 brought #5204's parent of a plan task (20261124022547), a column it
// adds to 20261117034837's plan_tasks, which stands below the issue priority (20261124060500).
// It adds no outbox kind. No database of an earlier merge recorded it: the one of main with
// Dispatch priority, main's at a2ac5fd7, ca20a512, dc18a1fe and 45f6e9d3 and this branch's at
// 40b2ad0e and f4a07e03 lack it below their newest, and every other one above its newest. One that
// main at f9809362 migrated holds it, a plan task whose block names its parent among its rows, and
// lacks INFRA-4730's three, below its newest, 20261126163320, as main's at 45f6e9d3 does.
// The merge of main 32b3c6c3 brought #5908's claim left (20261127193428), a column it adds to
// issues, which stands above every version an earlier merge brought but the union of the kind
// lists. It adds no outbox kind, though main's daemon at it queues, beside a move's claim_release
// row, which names no session, one that names a session the daemon left behind ({"session": …}).
// No database of an earlier merge recorded it, and it stands above the newest of each: each lacks
// it, above its newest. The scratch database of this branch at f4a07e03 recorded a now-removed
// kind migration under 20261127104032. That version row stays, but this release embeds no
// migration of that number; the upgrade applies the unrecorded migrations as usual.
// One that main at 32b3c6c3 migrated holds the claim left, an issue whose record names the claim a
// release left and a left session's claim release among its rows, and lacks INFRA-4730's three,
// below its newest, 20261127193428, as main's at f9809362 does; its upgrade moves the store's
// schema version to 20261206050310, above main's newest.
// The merge of main f16e32b4 brought #4539's moment a release armed a pod's backstop
// (20261119232419), a column it adds to pod_wake_backstops, and #6006's launches of a claim
// (20261125171320), the table claim_launches and a column of step_starts. Neither adds an outbox
// kind. No database of an earlier merge recorded either. The backstop's moment stands below the
// newest of each. The launches stand below the newest of main's at a2ac5fd7, ca20a512, dc18a1fe,
// 45f6e9d3, f9809362 and 32b3c6c3 and of this branch's at 40b2ad0e and f4a07e03, and above the
// newest of every other. Each of those databases lacks the ones below its newest among its lacks.
// One that main at f16e32b4 migrated holds both, a pod backstop with the moment its release armed
// it and a claim's launch among its rows, and lacks INFRA-4730's three, below its newest,
// 20261127193428, as main's at 32b3c6c3 does; its upgrade moves the store's schema version to
// 20261206050310, above main's newest.
// The merge of main 5e2a1c56 brought dispatch://INFRA-5602's run retros (20261126164240): the
// table run_retros, a column of claims and one of pending_task_deliveries, and the outbox kind
// retro_bound, which its kind list, written whole, names. It stands above the state events and
// below the claim left. No database of an earlier merge recorded it: the ones of main at 32b3c6c3
// and f16e32b4 lack it below their newest, 20261127193428, and every other one above its newest.
// One that main at 5e2a1c56 migrated holds it, a run's open retro after a close and a retro_bound
// row among its rows, and lacks INFRA-4730's three and #5894's look id (below), below its newest,
// 20261127193428. Its kind check stands on the run retros' list, main's own text, which names no
// retention_end, so no row of that kind is queued. The upgrade keeps the pending retro_bound row
// and moves the store's schema version to 20261206050310, above main's newest.
// The merge of main 6b7b64cf brought #5894's production check look id (20261127171352): five
// nullable columns on production_checks and pending_task_deliveries, and no outbox kind. It stands
// above the run retros and below the claim left. No database of an earlier merge recorded it: the
// ones of main at 32b3c6c3, f16e32b4 and 5e2a1c56 lack it below their newest, 20261127193428, and
// every other one above its newest. One that main at 6b7b64cf migrated holds it, an open
// production check with its look id and opened generation among its rows, and lacks INFRA-4730's
// three, below its newest, 20261127193428, and nothing else; its upgrade moves the store's schema
// version to 20261206050310, above main's newest.
// The merge of main 5dd96109 brought #5919's design gate verdict (20261127204213): the verdict's
// columns, told_open, basis_root_version and carried on design_gates, the table
// design_gate_verdict_boots, and no outbox kind. It stands above the claim left. No database of
// an earlier merge recorded it, and it stands above the
// newest of each: each lacks it, above its newest. One that main at 5dd96109 migrated holds it, a
// design gate step in hash mode with Dispatch's verdict, its told standing and a carried copy's
// mark, and a boot with its marker, among its rows, and lacks INFRA-4730's three, below its
// newest, 20261127204213, and nothing else; its upgrade moves the store's schema version to
// 20261206050310, above main's newest.
// The merge of main a4e7a55b brought #6377's claim review launch (20261130050204): the columns
// review_launch_head and review_launch_generation of claims, null on every row it finds, and no
// outbox kind. It stands above every version of main's an earlier merge brought. No database of
// an earlier merge recorded it; each lacks it above its newest. Main at a4e7a55b holds a
// reviewer's claim with the head its launch was given and a claim no reviewer launch gave one,
// and lacks INFRA-4730's three and the decline work key below its newest, 20261130050204.
// Its upgrade moves the store's schema version to
// 20261206050310, above main's newest.
// The merge of main e95fb04f brought #6420's stacked check waits (20261130100000): pull_requests'
// merged_at and the base and time a close's check waits for, and no outbox kind. It stands below
// the newest of main's at d85a26a3 and at 5da5c22c, each of which lacks it, and above the newest
// of every other earlier database. That merge brought #6610's done-by-checks and merged-new-work
// migrations too (20261201223437 and 20261201223438): the phase verifying, the close wait's
// columns and tables, and the outbox kinds close_read, close_wait_publish and merge_read, which
// their lists, each written whole, name. Main at e95fb04f holds all three, an issue in verifying
// with its merge and a row of each of the three kinds. It lacks INFRA-4730's three and the
// decline work key below its newest, 20261201223438; its upgrade moves the store's schema version to
// 20261206050310, above main's newest.
// Store.Migrate asks each embedded migration whether its own version is recorded (apply) and
// never compares it with the newest, so each upgrade applies the versions that database lacks,
// below its newest and above it alike, and leaves every embedded version recorded once.
//
// Main's database holds an outbox row of each kind its own kind check admits (queueKinds):
// the basis seeds' list rewrites the check, which validates every row the table holds, so a kind
// main's daemon can queue that the list leaves out fails the upgrade. After it the outbox takes the
// two basis seeds as well. At e0d5db543e06 it also holds a merge-holds row and notice and an
// unrelated notice. The upgrade removes the first two, keeps the unrelated rows and admits
// retention_end. At cef0916a it holds task_branch, which all three branch rewrites preserve.
// This branch's databases at 10e98a85ef53 and 910fabb572 hold an older copy of a Dispatch issue,
// and the upgrade gives it applied_seq at 0. This branch's database at
// 03ac783258da holds a phases row as the release before 20261117034837 writes one, and the upgrade
// leaves the row as it was, running no step (migration_20261117034837_test.go). Its database at
// dc73ab2f7f06 holds an experiment's draw as the release before 20261123165139 writes one, and the
// upgrade leaves the row of no group, its plan the empty word (migration_20261123165139_test.go).
// Its database at 8af2e555670f holds a ready claim and a failed one, each with a start failure, as
// the release before 20261123212127 writes them, and the upgrade empties the ready claim's and
// keeps the failed one's (migration_20261123212127_test.go). Its database at 9ed30ada122a holds an
// issue as this branch's daemon writes one, holding its own gate at its seen sequence, and the
// upgrade keeps both and gives it members_owed at its default, false, a column this release
// writes nowhere and reads only in its first boot's conversion and in `legion members-back`.
// Main's database at 45f6e9d3 holds an issue whose repository a correction moved, with the
// repository it left and the moment, and the approval its re-admission kept with the document
// approved, as #3712's daemon writes them (record's CorrectIssueRepository and
// KeepReadmittedApproval), and the upgrade keeps all three and gives the issue, a root, its own
// gate (20261122154644). This branch's database at f4a07e03 holds a root architect's entry that a
// resume raised, marked to be sent as written as the release before 20261118073048 marks it, and
// the upgrade gives it the empty wait (migration_20261118073048_test.go), and the row its daemon
// recorded for the union under 20261127104032 stays below the union's number now. Main's database
// at f9809362 holds a plan task whose block names its parent, as #5204's daemon writes it (record's
// PutPlan), and the upgrade keeps the parent (migration_20261124022547_test.go). Main's database at
// 32b3c6c3 holds an issue whose record names the claim a release left and a claim_release row that
// names the session a claim write left behind, as #5908's daemon writes them (record's
// RecordClaimLeft and store's putClaim), and the upgrade keeps both as they were. Main's database
// at f16e32b4 holds a pod backstop with the moment its release armed it, as #4539's daemon arms
// one (store's ArmPodBackstop), and the launch row a claim write adds for a claim's process, as
// #6006's daemon writes it (store's upsertClaim), and the upgrade keeps both as they were. Main's
// database at 5e2a1c56 holds a run's open retro after a close, with the tree main's daemon writes
// for it, as #5630's daemon opens one (record's OpenRetroAfterClose), and the upgrade keeps it as
// it was. Main's database at 6b7b64cf holds an open production check with its look id and opened
// generation, as #5894's daemon writes it (record's PutProductionCheck), and the upgrade keeps it
// as it was. Main's database at 5dd96109 holds a design gate step in hash mode, with Dispatch's
// verdict on it, the standing its daemon last told and a carried copy's mark, and a boot with its
// row of design_gate_verdict_boots, as #5919's daemon writes them (record's PutGate and store's
// RecordWorkflowBoot), and the upgrade keeps them as they were. Main's database at 73fb109d holds
// a pull request with a recorded conflict notice and a queued conflict notice role_message row, as
// #6233's daemon writes them, and the upgrade keeps both, moves the schema version to
// 20261206050310, takes retention_end and refuses merge_holds_changed. Main's database at 2099ee27
// holds an acceptance's open run with the told columns of 20261128211638 set and a queued
// owner-step notice, as #6133's daemon writes them (record's MarkOwnerStepTold and
// MarkOwnerStepEnded, workflow's tellOwner), and the upgrade keeps both as they were. Main's
// database at a4e7a55b holds a reviewer's claim with the head its launch was given and that
// launch's generation, as #6377's daemon writes them (store's upsertClaim), and a claim with
// neither, as every row from before 20261130050204 holds, and the upgrade keeps both, which the
// claim store reads back as that recorded launch and as no recorded launch, and moves the schema
// version to 20261206050310. Main's database at 5da5c22c holds a controller with the revision of
// its publication and a queued project_controller_publish row, as #6622's daemon writes them
// (store's MintController and record's EnqueueProjectController), and the upgrade keeps both.
// Main's database at e95fb04f holds an issue in verifying with its merge snapshot and since when
// its close waits, as #6610's schema holds one, and a row of close_read, of close_wait_publish
// and of merge_read, which its check admits, and the upgrade keeps them all and admits each kind.
//
// Each database is built from the migrations numbered up to its own newest alone, but those it
// lacks, so a migration added after this test still finds the database that release left, and the
// upgrade applies it too.
func TestTheDatabasesOfMainAndOfThisBranchAtTheMergeEachTakeWhatTheyLack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// queueKinds writes a row of each kind the kind check the database stands on admits: the rows
	// the daemon that migrated it could leave. Every embedded kind list a database main migrated
	// stands on is main's own text, since this branch leaves each of main's migrations as main
	// wrote it.
	queueKinds := func(t *testing.T, store *Store) {
		kinds := admittedOutboxKinds(t, store)
		for _, kind := range kinds {
			if err := queueRowOfKind(store, kind); err != nil {
				t.Fatalf("queue the %s row the database's kind check admits: %v", kind, err)
			}
		}
		t.Logf("the database holds a row of each of the %d kinds its kind check admits", len(kinds))
	}
	// queueBasisSeeds writes a row of each basis seed after the upgrade: the check of a database
	// main migrated, whose seed is queueKinds.
	queueBasisSeeds := func(t *testing.T, store *Store) {
		for _, kind := range []string{"pending_basis_seed", "reparent_seed"} {
			if err := queueRowOfKind(store, kind); err != nil {
				t.Errorf("queue a %s row after the upgrade: %v", kind, err)
			}
		}
	}
	// keepsMainsStateRows is the check of a database main migrated once it wrote the state events:
	// the row of each state kind queueKinds left is kept with its sequence, and the outbox
	// takes a row of each state kind, of retention_end and of retro_bound, and refuses
	// merge_holds_changed, after the upgrade.
	keepsMainsStateRows := func(t *testing.T, store *Store) {
		var sequenced int
		if err := store.pool.QueryRow(ctx, `select count(*) from outbox
			where kind in ('state_change', 'state_admission', 'state_boot') and state_seq is not null`).Scan(&sequenced); err != nil || sequenced != 3 {
			t.Errorf("state rows after the upgrade = %d (%v), want the one of each state kind main's daemon left, kept with its sequence", sequenced, err)
		}
		for _, kind := range []string{"state_change", "state_admission", "state_boot", "retention_end", "retro_bound"} {
			if err := queueRowOfKind(store, kind); err != nil {
				t.Errorf("queue a %s row after the upgrade: %v", kind, err)
			}
		}
		if err := queueRowOfKind(store, "merge_holds_changed"); !refusedForItsKind(err) {
			t.Errorf("queue merge_holds_changed = %v, want refusal by outbox_kind_fkey", err)
		}
	}
	for _, release := range []releaseDatabase{
		{
			name:   "main at 4a8d82bfd090",
			newest: mainsAppliedSequence,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion, awaitingChildrenVersion,
				suspendedByControllerVersion, dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				intakeFailuresVersion, issueReleaseCommittedVersion},
			seed:  queueKinds,
			check: queueBasisSeeds,
		},
		{
			name:   "main at 4ad19fe8459c",
			newest: experimentAssignmentPlanVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion, awaitingChildrenVersion,
				suspendedByControllerVersion, dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				intakeFailuresVersion, issueReleaseCommittedVersion, basisSeedsVersion, holdsGateVersion, issueFactsVersion,
				readmittedApprovalArtifactVersion, keepsNoWorkspaceVersion},
			seed:  queueKinds,
			check: queueBasisSeeds,
		},
		{
			name:   "main at 8517faba31ac",
			newest: startFailureAfterReadyVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion, awaitingChildrenVersion,
				suspendedByControllerVersion, dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				intakeFailuresVersion, issueReleaseCommittedVersion, basisSeedsVersion, holdsGateVersion, issueFactsVersion,
				readmittedApprovalArtifactVersion, keepsNoWorkspaceVersion},
			seed:  queueKinds,
			check: queueBasisSeeds,
		},
		{
			name:   "main at e0d5db543e06",
			newest: claimLeftVersion,
			// Main numbered the look id's migration below its newest after that commit, and this
			// branch adds its three below it.
			lacks: []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, lookIDVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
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
				if err := queueRowOfKind(store, "retention_end"); err != nil {
					t.Errorf("queue a retention_end row after the upgrade: %v", err)
				}
				if err := queueRowOfKind(store, "merge_holds_changed"); !refusedForItsKind(err) {
					t.Errorf("queue merge_holds_changed = %v, want refusal by outbox_kind_fkey", err)
				}
			},
		},
		{
			name:   "this branch at 10e98a85ef53",
			newest: basisSeedsVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, suspendedByControllerVersion,
				dropControllerWakesVersion, issuePlansVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				intakeFailuresVersion, issueReleaseCommittedVersion, mainsAppliedSequence},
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
			name:   "INFRA-4730 at 910fabb572",
			newest: issueFactsVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, suspendedByControllerVersion,
				dropControllerWakesVersion, issuePlansVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				intakeFailuresVersion, issueReleaseCommittedVersion, mainsAppliedSequence},
			seed: func(t *testing.T, store *Store) {
				// That release names the same columns as the one above, and no other (record's
				// PutDispatchIssue).
				if _, err := store.pool.Exec(ctx, `insert into dispatch_issues (key, project, dispatch_seq, status, status_seq,
					parent, parent_seq, blockers, blockers_seq, labels, labels_seq, rank, rank_seq)
					values ('ACME-1', 'ACME', 5, 'todo', 5, null, 5, '{}', 5, '{legion}', 5, 'a0', 5)`); err != nil {
					t.Fatalf("write a row of the copy of Dispatch's issues as INFRA-4730's daemon did: %v", err)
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
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, suspendedByControllerVersion,
				dropControllerWakesVersion, issuePlansVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				intakeFailuresVersion, issueReleaseCommittedVersion},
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
				const steps = `select row(issue, role, handoff_commit, entry, step_task, step_place)::text from phases order by issue, role`
				if got, want := rowsAsText(t, store, steps), []string{`(LEGION-208,implementer,abc123,3,"",0)`}; !slices.Equal(got, want) {
					t.Errorf("the phases rows after the upgrade (issue, role, handoff_commit, entry, step_task, step_place) = %v, want %v: the row it held, running no step", got, want)
				}
			},
		},
		{
			name:   "this branch at dc73ab2f7f06",
			newest: basisSeedsVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, suspendedByControllerVersion,
				dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion, intakeFailuresVersion,
				issueReleaseCommittedVersion},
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
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, suspendedByControllerVersion,
				dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion, intakeFailuresVersion,
				issueReleaseCommittedVersion, holdsGateVersion, issueFactsVersion, readmittedApprovalArtifactVersion,
				keepsNoWorkspaceVersion},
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
		{
			name:   "main at 4e851eb15d0b",
			newest: membersOwedVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion, awaitingChildrenVersion,
				suspendedByControllerVersion, dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				issueReleaseCommittedVersion, basisSeedsVersion, holdsGateVersion, issueFactsVersion,
				readmittedApprovalArtifactVersion, keepsNoWorkspaceVersion},
			seed:  queueKinds,
			check: queueBasisSeeds,
		},
		{
			name:   "main with Dispatch priority",
			newest: issuePriorityVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, gateBasisVersion, awaitingChildrenVersion,
				suspendedByControllerVersion, dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				issueReleaseCommittedVersion, basisSeedsVersion, holdsGateVersion, issueFactsVersion,
				readmittedApprovalArtifactVersion, planTasksParentRefVersion, planEarlierGiversVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				if _, err := store.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, priority)
					values ('LEGION-702', 'LEGION-702', 'LEGION', 'urgent root', 'admitted', 1, 'todo', 'A', 7, 0)`); err != nil {
					t.Fatalf("write an issue at P0 before the chain upgrade: %v", err)
				}
			},
			check: func(t *testing.T, store *Store) {
				queueBasisSeeds(t, store)
				const priority = `select priority::text from issues where key = 'LEGION-702'`
				if got := rowsAsText(t, store, priority); !slices.Equal(got, []string{"0"}) {
					t.Errorf("priority after the chain upgrade = %v, want Dispatch's P0", got)
				}
			},
		},
		{
			name:   "this branch at 9ed30ada122a",
			newest: startFailureAfterReadyVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, suspendedByControllerVersion,
				dropControllerWakesVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion, issueReleaseCommittedVersion,
				readmittedApprovalArtifactVersion, keepsNoWorkspaceVersion},
			seed: func(t *testing.T, store *Store) {
				// That release writes an issue's own facts on its record (record's PutIssue): the mark
				// that it holds its own gate and the newest Dispatch sequence its consumer saw.
				if _, err := store.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank,
					last_dispatch_seq, holds_gate, seen_seq)
					values ('LEGION-701', 'LEGION-701', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 7, true, 7)`); err != nil {
					t.Fatalf("write an issue as this branch's daemon did before the members' mark: %v", err)
				}
			},
			check: func(t *testing.T, store *Store) {
				const facts = `select row(key, holds_gate, seen_seq, members_owed, priority)::text from issues order by key`
				if got, want := rowsAsText(t, store, facts), []string{"(LEGION-701,t,7,f,)"}; !slices.Equal(got, want) {
					t.Errorf("the issues after upgrade = %v, want %v: own facts kept, no members owed, and null priority", got, want)
				}
			},
		},
		{
			name:   "main at a2ac5fd7",
			newest: mergeHoldsChangedVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				issueReleaseCommittedVersion, holdsGateVersion, issueFactsVersion, readmittedApprovalArtifactVersion,
				planTasksParentRefVersion, sessionRunVersion, launchTotalsVersion, p0StartVersion, podReleaseGiveUpsVersion,
				claimsIssueVersion},
			seed: queueKinds,
			check: func(t *testing.T, store *Store) {
				if err := queueRowOfKind(store, "retention_end"); err != nil {
					t.Errorf("queue a retention_end row after the upgrade: %v", err)
				}
				if err := queueRowOfKind(store, "merge_holds_changed"); !refusedForItsKind(err) {
					t.Errorf("queue merge_holds_changed = %v, want refusal by outbox_kind_fkey", err)
				}
			},
		},
		{
			name:   "main at ca20a512",
			newest: mergeHoldsChangedVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				issueReleaseCommittedVersion, holdsGateVersion, issueFactsVersion, readmittedApprovalArtifactVersion,
				planTasksParentRefVersion, launchTotalsVersion, podReleaseGiveUpsVersion, claimsIssueVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				if _, err := store.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
					resolved_known, resolved_priority, priority_from)
					values ('LEGION-703', 'LEGION-703', 'LEGION', 'inherited P0', 'admitted', 1, 'todo', 'A', 7, true, 0, 'OTHER-7')`); err != nil {
					t.Fatalf("write an issue at an inherited P0 as main's daemon did: %v", err)
				}
			},
			check: func(t *testing.T, store *Store) {
				if err := queueRowOfKind(store, "retention_end"); err != nil {
					t.Errorf("queue a retention_end row after the upgrade: %v", err)
				}
				if err := queueRowOfKind(store, "merge_holds_changed"); !refusedForItsKind(err) {
					t.Errorf("queue merge_holds_changed = %v, want refusal by outbox_kind_fkey", err)
				}
				const resolved = `select row(resolved_known, resolved_priority, priority_from)::text from issues where key = 'LEGION-703'`
				if got, want := rowsAsText(t, store, resolved), []string{"(t,0,OTHER-7)"}; !slices.Equal(got, want) {
					t.Errorf("the resolved priority after the upgrade = %v, want %v, as main's daemon wrote it", got, want)
				}
			},
		},
		{
			name:   "main at dc18a1fe",
			newest: stateEventsVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				holdsGateVersion, issueFactsVersion, readmittedApprovalArtifactVersion, planTasksParentRefVersion,
				launchTotalsVersion, claimsIssueVersion},
			seed:  queueKinds,
			check: keepsMainsStateRows,
		},
		{
			name:   "this branch at 40b2ad0e",
			newest: mergeHoldsChangedVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				issueReleaseCommittedVersion, readmittedApprovalArtifactVersion, planTasksParentRefVersion,
				launchTotalsVersion, podReleaseGiveUpsVersion},
			// That head's daemon queued every kind of its own list, retention_end among them, but
			// no deployment runs a build of this branch, so this database is a scratch one: built
			// from the embedded lists, main's own text, it holds a row of each kind main's
			// 20261126110259 admits and no retention_end row. The check holds that the outbox takes
			// a retention_end row, and a row of each state kind, once Migrate has run.
			seed: queueKinds,
			check: func(t *testing.T, store *Store) {
				for _, kind := range []string{"state_change", "state_admission", "state_boot", "retention_end"} {
					if err := queueRowOfKind(store, kind); err != nil {
						t.Errorf("queue a %s row after the upgrade: %v", kind, err)
					}
				}
			},
		},
		{
			name:   "main at 45f6e9d3",
			newest: stateEventsVersion,
			lacks: []int{backstopArmedAtVersion, holdsGateVersion, issueFactsVersion, planTasksParentRefVersion,
				launchTotalsVersion, claimsIssueVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #3712's daemon writes a correction with the repository the issue left and its
				// moment (record's CorrectIssueRepository), and keeps a re-admission's approval with
				// the document approved (record's KeepReadmittedApproval).
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
						repo, default_branch, github_repo, repo_before, repo_corrected_at)
						values ('LEGION-705', 'LEGION-705', 'LEGION', 'root', 'planning', 2, 'in_progress', 'A', 7,
							'acme/gadgets', 'main', 'Acme/Gadgets', 'acme/widgets', now())`,
					`insert into readmitted_approvals (issue, approved_version, latest_version, artifact)
						values ('LEGION-705', 2, 3, 'art-705')`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a corrected issue and its kept approval as main's daemon at 45f6e9d3 did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				keepsMainsStateRows(t, store)
				const kept = `select row(i.repo, i.repo_before, i.repo_corrected_at is not null, i.holds_gate, a.artifact)::text
					from issues i join readmitted_approvals a on a.issue = i.key order by i.key`
				if got, want := rowsAsText(t, store, kept), []string{"(acme/gadgets,acme/widgets,t,t,art-705)"}; !slices.Equal(got, want) {
					t.Errorf("the issue after the upgrade (repo, repo_before, corrected, holds_gate, kept artifact) = %v, want %v: the correction and the document kept, and the root holding its own gate", got, want)
				}
			},
		},
		{
			name: "this branch at f4a07e03",
			// That scratch build recorded a kind migration under its old number, 20261127104032.
			// Its newest version still embedded here is the state events'.
			newest: stateEventsVersion,
			lacks: []int{repositoryCorrectionVersion, deliveryResumeVersion, phaseEntryAwaitingVersion, backstopArmedAtVersion,
				readmittedApprovalArtifactVersion, planTasksParentRefVersion, launchTotalsVersion},
			seed: func(t *testing.T, store *Store) {
				// The release before 20261118073048 marks the entry a resume raises to be sent as
				// written (record's PutPhase, phases.entry_verbatim), and that head's daemon
				// recorded the union under its old number (Store.apply's row).
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-704', 'LEGION-704', 'LEGION', 'root', 'planning', 1, 'in_progress', 'A', 7)`,
					`insert into phases (issue, role, claim, handoff_commit, rounds, verdict, entry, entry_task, entry_verbatim)
						values ('LEGION-704', 'architect', '', '', 0, '', 2, 'A person approved the spec of LEGION-704.', true)`,
					`insert into schema_version (version) values (20261127104032)`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a resume's entry as this branch's daemon did before the wait on it: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const entries = `select row(issue, role, entry, entry_awaiting)::text from phases order by issue, role`
				if got, want := rowsAsText(t, store, entries), []string{"(LEGION-704,architect,2,{})"}; !slices.Equal(got, want) {
					t.Errorf("the phases rows after the upgrade (issue, role, entry, entry_awaiting) = %v, want %v: the resume's entry, holding the empty wait", got, want)
				}
				const oldUnion = `select count(*)::text from schema_version where version = 20261127104032`
				if got := rowsAsText(t, store, oldUnion); !slices.Equal(got, []string{"1"}) {
					t.Errorf("the rows of the union's old number after the upgrade = %v, want the one that head recorded, kept below the union's number now", got)
				}
			},
		},
		{
			name:   "main at f9809362",
			newest: stateEventsVersion,
			lacks:  []int{backstopArmedAtVersion, holdsGateVersion, issueFactsVersion, launchTotalsVersion, claimsIssueVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #5204's daemon writes the parent a task's block names on the task's row (record's
				// PutPlan, plan_tasks.parent_ref).
				for _, seed := range []string{
					`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
						values ('LEGION-706', 1, 1, 'owner', 'artifact-706', 'legion-legion-legion-706-architect', now())`,
					`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, parent_ref)
						values ('LEGION-706', 1, 'a', 1, 'Build the widget.', 'waiting', 'dispatch://LEGION-706/spec#b-r1')`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a plan task that names its parent as main's daemon at f9809362 did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				keepsMainsStateRows(t, store)
				const parents = `select task || '=' || parent_ref from plan_tasks where issue = 'LEGION-706' order by task`
				if got, want := rowsAsText(t, store, parents), []string{"a=dispatch://LEGION-706/spec#b-r1"}; !slices.Equal(got, want) {
					t.Errorf("the plan tasks after the upgrade (task=parent_ref) = %v, want %v: the parent its block names, kept", got, want)
				}
			},
		},
		{
			name:   "main at 32b3c6c3",
			newest: claimLeftVersion,
			lacks: []int{backstopArmedAtVersion, holdsGateVersion, issueFactsVersion, launchTotalsVersion, claimsIssueVersion,
				runRetrosVersion, lookIDVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #5908's daemon writes why a release left an issue's claim on its record (record's
				// RecordClaimLeft, issues.claim_left), and queues, beside a move's claim release,
				// which names no session, one that names the session a claim write left behind
				// (store's putClaim).
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, claim_left)
						values ('LEGION-707', 'LEGION-707', 'LEGION', 'parked root', 'admitted', 1, 'backlog', 'A', 7,
							'{"holder": "user:alice", "reason": "person", "at": "2026-11-27T09:00:00Z"}')`,
					`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
						values ('claim_release', 'LEGION-707', '{"session": "ses-left"}', 0, now(), '')`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a claim left and a left session's claim release as main's daemon at 32b3c6c3 did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				keepsMainsStateRows(t, store)
				const left = `select row(key, claim_left->>'holder', claim_left->>'reason', claim_left->>'at')::text from issues where key = 'LEGION-707'`
				if got, want := rowsAsText(t, store, left), []string{"(LEGION-707,user:alice,person,2026-11-27T09:00:00Z)"}; !slices.Equal(got, want) {
					t.Errorf("the claim left after the upgrade (key, holder, reason, at) = %v, want %v, as main's daemon wrote it", got, want)
				}
				const released = `select issue || ' ' || payload::text from outbox where kind = 'claim_release' order by id`
				if got, want := rowsAsText(t, store, released), []string{"LEGION-208 {}", `LEGION-707 {"session": "ses-left"}`}; !slices.Equal(got, want) {
					t.Errorf("the claim releases after the upgrade = %v, want %v: the move's and the left session's, each as main's daemon queued it", got, want)
				}
			},
		},
		{
			name:   "main at f16e32b4",
			newest: claimLeftVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, runRetrosVersion, lookIDVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #4539's daemon writes the moment a release armed a pod's backstop
				// (pod_wake_backstops.armed_at, store's ArmPodBackstop), and #6006's claim write adds
				// the launch row of a claim's process (claim_launches, store's upsertClaim).
				for _, seed := range []string{
					`insert into pod_wake_backstops (project, issue, role, release_id, armed_at, due_at)
						values ('legion', 'LEGION-708', 'implementer', 0, '2026-11-28T09:00:00Z', '2026-11-28T10:00:00Z')`,
					`insert into claim_launches (claim, generation) values ('legion-legion-legion-708-implementer', 2)`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a pod backstop and a claim's launch as main's daemon at f16e32b4 did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				keepsMainsStateRows(t, store)
				const armed = `select row(issue, role, armed_at = '2026-11-28T09:00:00Z'::timestamptz)::text from pod_wake_backstops order by issue`
				if got, want := rowsAsText(t, store, armed), []string{"(LEGION-708,implementer,t)"}; !slices.Equal(got, want) {
					t.Errorf("the pod backstops after the upgrade (issue, role, armed at its moment) = %v, want %v, as main's daemon armed it", got, want)
				}
				const launched = `select claim || ' ' || generation from claim_launches order by claim, generation`
				if got, want := rowsAsText(t, store, launched), []string{"legion-legion-legion-708-implementer 2"}; !slices.Equal(got, want) {
					t.Errorf("the claim launches after the upgrade = %v, want %v, as main's daemon recorded it", got, want)
				}
			},
		},
		{
			name:   "main at 5e2a1c56",
			newest: claimLeftVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, lookIDVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #5630's daemon opens the retro after a close on the run's row, with the tree it
				// reads off the issue's record (record's OpenRetroAfterClose).
				if _, err := store.pool.Exec(ctx, `insert into run_retros
					(issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent)
					values ('LEGION-709', 2, 'LEGION-700', '2026-11-28T08:00:00Z', '2026-11-28T08:30:00Z', '2026-11-28T09:00:00Z',
						'2026-11-29T08:30:00Z', 'legion-legion-legion-709-implementer')`); err != nil {
					t.Fatalf("write a run's open retro after a close as main's daemon at 5e2a1c56 did: %v", err)
				}
			},
			check: func(t *testing.T, store *Store) {
				const retros = `select row(issue, generation, tree, opened_at = '2026-11-28T09:00:00Z'::timestamptz, agent, ended_at is null)::text
					from run_retros order by issue`
				if got, want := rowsAsText(t, store, retros), []string{"(LEGION-709,2,LEGION-700,t,legion-legion-legion-709-implementer,t)"}; !slices.Equal(got, want) {
					t.Errorf("the run retros after the upgrade (issue, run, tree, opened at its moment, agent, open) = %v, want %v, as main's daemon wrote it", got, want)
				}
				const bounds = `select count(*)::text from outbox where kind = 'retro_bound'`
				if got := rowsAsText(t, store, bounds); !slices.Equal(got, []string{"1"}) {
					t.Errorf("the retro_bound rows after the upgrade = %v, want the one main's daemon left, kept", got)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at 6b7b64cf",
			newest: claimLeftVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #5894's daemon writes the look id and the generation a production check opened
				// in on production_checks (record's PutProductionCheck).
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-710', 'LEGION-710', 'LEGION', 'checked root', 'done', 2, 'done', 'A', 7)`,
					`insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, role,
						opened_at, bound_at, looks, look_open, look_id, look_id_look, look_id_opened_at, opened_generation)
						values ('LEGION-710', 'LEGION', 'LEGION-710', 'acme/widgets', 42, 'merge-42', 'tester',
							'2026-11-28T09:00:00Z', '2026-11-30T09:00:00Z', 1, true,
							'LOOKIDOF6B7B64CF0000000001', 1, '2026-11-28T09:00:00Z', 2)`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a production check with look id as main's daemon at 6b7b64cf did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const checks = `select row(issue, look_id, look_id_look, opened_generation)::text from production_checks order by issue`
				if got, want := rowsAsText(t, store, checks), []string{"(LEGION-710,LOOKIDOF6B7B64CF0000000001,1,2)"}; !slices.Equal(got, want) {
					t.Errorf("the production checks after the upgrade (issue, look_id, look_id_look, opened_generation) = %v, want %v, as main's daemon wrote it", got, want)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at 5dd96109",
			newest: hashGateVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #5919's daemon writes Dispatch's verdict on a gated document, the standing it last
				// told and a carried copy's mark on the step's row (record's PutGate), and each of
				// its boots with the workflow records its marker beside its daemon_boot row (store's
				// RecordWorkflowBoot).
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-711', 'LEGION-711', 'LEGION', 'gated root', 'admitted', 2, 'in_progress', 'A', 7)`,
					`insert into design_gates (issue, step, artifact_id, latest_version, approved_version, approved_seq, approved_at,
						ever_opened, latest_digest_version, approval_current, latest_digest, latest_digest_seq, latest_digest_at,
						approved_digest, told_open, carried)
						values ('LEGION-711', 'spec', 'doc-711', 3, 2, 21, '2026-11-29T08:00:00Z', true, 3, true, 'sha256:content-3', 30,
							'2026-11-29T09:00:00Z', 'sha256:approved-2', true, true)`,
					`with boot as (insert into daemon_boot (project, started_at) values ('LEGION', '2026-11-29T09:30:00Z') returning id)
						insert into design_gate_verdict_boots (boot) select id from boot`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a gate in hash mode and a boot's marker as main's daemon at 5dd96109 did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const gates = `select row(issue, approved_version, latest_digest_version, approval_current, digest_owed, told_open, carried)::text
					from design_gates order by issue`
				if got, want := rowsAsText(t, store, gates), []string{"(LEGION-711,2,3,t,f,t,t)"}; !slices.Equal(got, want) {
					t.Errorf("the design gates after the upgrade (issue, approved, verdict version, current, owed, told open, carried) = %v, want %v, as main's daemon wrote it", got, want)
				}
				const marked = `select count(*)::text from design_gate_verdict_boots join daemon_boot on daemon_boot.id = boot where project = 'LEGION'`
				if got := rowsAsText(t, store, marked); !slices.Equal(got, []string{"1"}) {
					t.Errorf("the boot markers after the upgrade = %v, want the one main's daemon recorded, kept", got)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at 73fb109d",
			newest: conflictNoticeVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #6233's daemon records a pull request's conflict notice state on pull_requests
				// (pull_requests.conflict_notice) and queues role_message rows carrying conflict.
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-712', 'LEGION-712', 'LEGION', 'conflicting root', 'testing', 2, 'testing', 'A', 7)`,
					`insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at, failing, fix_attempts,
						blocked_attempts, check_runs, generation, snapshot, head_counted, state, conflict_notice)
						values ('LEGION-712', 'acme/widgets', 712, 'legion/LEGION-712', 'main', 'sha-712', now(), '[]', 0, 0, '[]', 2, '', '', 'open',
							'{"head":"sha-712","generation":2,"phase":"testing","owner":"legion-legion-legion-712-tester","delivered":false,"sentLaunch":1}')`,
					`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
						values ('role_message', 'LEGION-712', '{"role":"legion-legion-legion-712-tester","body":"conflict","conflict":{"generation":2,"phase":"testing","repo":"acme/widgets","number":712,"head":"sha-712","sentLaunch":1}}', 0, now(), '')`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a pull request conflict notice as main's daemon at 73fb109d did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const notice = `select row(issue, conflict_notice->>'head', conflict_notice->>'phase', conflict_notice->>'owner')::text
					from pull_requests where issue = 'LEGION-712'`
				if got, want := rowsAsText(t, store, notice), []string{"(LEGION-712,sha-712,testing,legion-legion-legion-712-tester)"}; !slices.Equal(got, want) {
					t.Errorf("the pull request conflict notice after the upgrade = %v, want %v, as main's daemon wrote it", got, want)
				}
				const queued = `select count(*)::text from outbox where kind = 'role_message' and issue = 'LEGION-712' and payload ? 'conflict'`
				if got := rowsAsText(t, store, queued); !slices.Equal(got, []string{"1"}) {
					t.Errorf("the queued conflict notice rows after the upgrade = %v, want the one main's daemon left, kept", got)
				}
				if version, err := store.SchemaVersion(ctx); err != nil || version != gateRunVersion {
					t.Errorf("schema version after upgrading main at 73fb109d = %d (%v), want %d", version, err, gateRunVersion)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at 2099ee27",
			newest: conflictNoticeVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #6133's daemon records on the run's step_starts row whom the owner-step of an
				// acceptance reached and when the run's last one ended (record's MarkOwnerStepTold,
				// MarkOwnerStepEnded), and queues owner-step notices that name the run they tell.
				for _, seed := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-713', 'LEGION-713', 'LEGION', 'accepting root', 'accepting', 2, 'needs_review', 'A', 7)`,
					`insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record,
						owner_told_launch, owner_told_session, owner_notice_ended_at)
						values ('LEGION-713', 'default', 'step', 5, 1, 'legion-legion-legion-713-architect', 'open', '2026-11-29T08:00:00Z',
							jsonb_build_object('generation', 2), 3, 'ses-713', '2026-11-29T09:00:00Z')`,
					`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
						values ('notice', 'LEGION-713', '{"kind":"owner-step","role":"acceptance","phase":"accepting","reason":"Accept LEGION-713.","ownerStep":{"task":"default","kind":"step","place":5,"starts":1}}', 0, now(), '')`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write an owner-step and its run's told columns as main's daemon at 2099ee27 did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const told = `select row(issue, owner_told_launch, owner_told_session, owner_notice_ended_at = '2026-11-29T09:00:00Z'::timestamptz)::text
					from step_starts where issue = 'LEGION-713'`
				if got, want := rowsAsText(t, store, told), []string{"(LEGION-713,3,ses-713,t)"}; !slices.Equal(got, want) {
					t.Errorf("the acceptance's run after the upgrade (issue, told launch, told session, notice ended at its moment) = %v, want %v, as main's daemon wrote it", got, want)
				}
				const queued = `select count(*)::text from outbox where kind = 'notice' and issue = 'LEGION-713' and payload->>'kind' = 'owner-step'`
				if got := rowsAsText(t, store, queued); !slices.Equal(got, []string{"1"}) {
					t.Errorf("the queued owner-step rows after the upgrade = %v, want the one main's daemon left, kept", got)
				}
				if version, err := store.SchemaVersion(ctx); err != nil || version != gateRunVersion {
					t.Errorf("schema version after upgrading main at 2099ee27 = %d (%v), want %d", version, err, gateRunVersion)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at a4e7a55b",
			newest: claimReviewLaunchVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #6377's claim write records the head a reviewer's launch was given and that
				// launch's generation (claims.review_launch_head and review_launch_generation,
				// store's upsertClaim); a row from before 20261130050204 holds null in both.
				for _, seed := range []string{
					`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, failure,
						launch_failures, prompt_failures, prompt_retires, uncertain_streak, review_launch_head, review_launch_generation)
						values ('legion-legion-legion-714-reviewer', 'legion', 'LEGION-714', 'LEGION-714', 'reviewer', 3, 'ses-714', '', 'idle', '',
							0, 0, 0, 0, 'sha-714', 3)`,
					`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, failure,
						launch_failures, prompt_failures, prompt_retires, uncertain_streak)
						values ('legion-legion-legion-714-implementer', 'legion', 'LEGION-714', 'LEGION-714', 'implementer', 2, 'ses-715', '', 'idle', '',
							0, 0, 0, 0)`,
				} {
					if _, err := store.pool.Exec(ctx, seed); err != nil {
						t.Fatalf("write a reviewer's launch head as main's daemon at a4e7a55b did: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				for _, want := range []struct {
					token      claim.Token
					head       string
					generation uint64
				}{
					{"legion-legion-legion-714-reviewer", "sha-714", 3},
					{"legion-legion-legion-714-implementer", "", 0},
				} {
					got, found, err := store.ReadClaim(ctx, want.token)
					if err != nil || !found {
						t.Fatalf("read claim %s after the upgrade: found %v, %v", want.token, found, err)
					}
					if got.ReviewLaunchHead != want.head || got.ReviewLaunchGeneration != want.generation {
						t.Errorf("claim %s after the upgrade records the launch head %q at %d, want %q at %d, as main's daemon wrote it",
							want.token, got.ReviewLaunchHead, got.ReviewLaunchGeneration, want.head, want.generation)
					}
				}
				if version, err := store.SchemaVersion(ctx); err != nil || version != gateRunVersion {
					t.Errorf("schema version after upgrading main at a4e7a55b = %d (%v), want %d", version, err, gateRunVersion)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at d85a26a3",
			newest: claimStartWorkVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, stackedCheckWaitsVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				// #6451's claim write records the work a workflow start brought the claim back for
				// (claims.start_phase and start_generation, store's upsertClaim); a row from before
				// 20261130114611 holds the empty phase and 0.
				if _, err := store.pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, failure,
					launch_failures, prompt_failures, prompt_retires, uncertain_streak, start_phase, start_generation)
					values ('legion-legion-legion-716-tester', 'legion', 'LEGION-716', 'LEGION-716', 'tester', 2, 'ses-716', '', 'launching', '',
						0, 0, 0, 0, 'testing', 1)`); err != nil {
					t.Fatalf("write a claim's start work as main's daemon at d85a26a3 did: %v", err)
				}
			},
			check: func(t *testing.T, store *Store) {
				got, found, err := store.ReadClaim(ctx, "legion-legion-legion-716-tester")
				if err != nil || !found {
					t.Fatalf("read the tester's claim after the upgrade: found %v, %v", found, err)
				}
				if got.Start.Phase != "testing" || got.Start.Generation != 1 {
					t.Errorf("the tester's claim after the upgrade records the start %+v, want testing of run 1, as main's daemon wrote it", got.Start)
				}
				if version, err := store.SchemaVersion(ctx); err != nil || version != gateRunVersion {
					t.Errorf("schema version after upgrading main at d85a26a3 = %d (%v), want %d", version, err, gateRunVersion)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at 5da5c22c",
			newest: controllerPublicationRevisionVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion, stackedCheckWaitsVersion},
			seed: func(t *testing.T, store *Store) {
				// The kinds this database's check admits include #6622's project_controller_publish,
				// which a daemon that writes Dispatch with its broker's credential queues at each
				// boot and at each mint or registration of its controller.
				queueKinds(t, store)
				if _, err := store.pool.Exec(ctx, `insert into controllers (project, capability_hash, generation, publication_revision)
					values ('legion', '\x00'::bytea, 3, 7)`); err != nil {
					t.Fatalf("write a controller's publication revision as main's daemon at 5da5c22c did: %v", err)
				}
			},
			check: func(t *testing.T, store *Store) {
				var pending int
				if err := store.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'project_controller_publish'`).Scan(&pending); err != nil || pending != 1 {
					t.Errorf("project_controller_publish rows after the upgrade = %d (%v), want the one main's daemon left", pending, err)
				}
				var revision int64
				if err := store.pool.QueryRow(ctx, `select publication_revision from controllers where project = 'legion'`).Scan(&revision); err != nil || revision != 7 {
					t.Errorf("the controller's publication revision after the upgrade = %d (%v), want 7, as main's daemon wrote it", revision, err)
				}
				if version, err := store.SchemaVersion(ctx); err != nil || version != gateRunVersion {
					t.Errorf("schema version after upgrading main at 5da5c22c = %d (%v), want %d", version, err, gateRunVersion)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at e95fb04f",
			newest: mergedNewWorkVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion},
			seed: func(t *testing.T, store *Store) {
				// This database admits #6610's three kinds before the upgrade.
				queueKinds(t, store)
				// #6610's schema holds an issue in verifying with its merge snapshot
				// (issues.merge_number to merged_at) and since when its close waits
				// (issues.close_wait_since).
				if _, err := store.pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
					merge_number, merge_sha, merge_base, merged_at, close_wait_since)
					values ('LEGION-731', 'LEGION-731', 'LEGION', 'merged root', 'verifying', 2, 'testing', 'A', 9,
						6610, 'c0ffee', 'main', '2026-12-01T22:00:00Z', '2026-12-01T22:00:00Z')`); err != nil {
					t.Fatalf("write an issue in verifying as main's schema at e95fb04f holds one: %v", err)
				}
			},
			check: func(t *testing.T, store *Store) {
				for _, kind := range verifyingOutboxKinds {
					var pending int
					if err := store.pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, string(kind)).Scan(&pending); err != nil || pending != 1 {
						t.Errorf("%s rows after the upgrade = %d (%v), want the one the database held", kind, pending, err)
					}
					if err := queueRowOfKind(store, string(kind)); err != nil {
						t.Errorf("queue a %s row after the upgrade: %v", kind, err)
					}
				}
				const waiting = `select row(key, phase, generation, merge_number, merge_sha, merge_base)::text from issues where key = 'LEGION-731'`
				if got, want := rowsAsText(t, store, waiting), []string{"(LEGION-731,verifying,2,6610,c0ffee,main)"}; !slices.Equal(got, want) {
					t.Errorf("the issue in verifying after the upgrade (key, phase, generation, merge number, commit, base) = %v, want %v, as the database held it", got, want)
				}
				if version, err := store.SchemaVersion(ctx); err != nil || version != gateRunVersion {
					t.Errorf("schema version after upgrading main at e95fb04f = %d (%v), want %d", version, err, gateRunVersion)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at fbf8cf6f",
			newest: branchRefusalsVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				execAll(t, store,
					doneByChecksIssue("LEGION-733", "LEGION-733", "reviewing", "in_progress", 2, 2),
					`insert into branch_refusals (issue, generation, row_id, branch_write, kind, reason, refused_at)
					 values ('LEGION-733', 2, 121, 'move', 'no-node-id', 'GitHub named none', now())`,
					`insert into design_news_told (issue, audience, agent, session, versions, told_at)
					 values ('LEGION-733', 'holder', 'reviewer', 'ses-reviewer', '{"spec":4}', now())`)
			},
			check: func(t *testing.T, store *Store) {
				const seeded = `select row(r.row_id, r.kind, n.agent, n.session, n.versions->>'spec')::text
					from branch_refusals r join design_news_told n using (issue) where r.issue = 'LEGION-733'`
				if got, want := rowsAsText(t, store, seeded), []string{"(121,no-node-id,reviewer,ses-reviewer,4)"}; !slices.Equal(got, want) {
					t.Errorf("main's branch refusal and per-agent baseline after upgrade = %q, want %q", got, want)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at cef0916a",
			newest: migrations.TaskCopies,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion},
			seed:   queueKinds,
			check: func(t *testing.T, store *Store) {
				var pending int
				if err := store.pool.QueryRow(ctx, `select count(*) from outbox where kind = 'task_branch'`).Scan(&pending); err != nil || pending != 1 {
					t.Errorf("task_branch rows after the upgrade = %d (%v), want the one main held", pending, err)
				}
				if err := queueRowOfKind(store, "task_branch"); err != nil {
					t.Errorf("queue task_branch after upgrading main at cef0916a: %v", err)
				}
				if version, err := store.SchemaVersion(ctx); err != nil || version != gateRunVersion {
					t.Errorf("schema version after upgrading main at cef0916a = %d (%v), want %d", version, err, gateRunVersion)
				}
				keepsMainsStateRows(t, store)
			},
		},
		{
			name:   "main at 576300b5",
			newest: pullRequestsByTaskVersion,
			lacks:  []int{holdsGateVersion, issueFactsVersion, claimsIssueVersion, declineWorkKeyVersion},
			seed: func(t *testing.T, store *Store) {
				queueKinds(t, store)
				for _, sql := range []string{
					`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
						values ('LEGION-732', 'LEGION-732', 'LEGION', 'two tasks', 'reviewing', 1, 'needs_review', 'A', 1)`,
					`insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts,
						blocked_attempts, check_runs, generation, snapshot, head_counted)
						values ('LEGION-732', 'acme/widgets', 41, 'legion/LEGION-732', 'head-41', now(), '[]', 0, 0, '[]', 0, '', ''),
						       ('LEGION-732', 'acme/widgets', 42, 'legion/LEGION-732.b', 'head-42', now(), '[]', 0, 0, '[]', 0, '', '')`,
					`insert into pull_request_settled_heads (issue, branch, kind, position, head, fence)
						values ('LEGION-732', 'legion/LEGION-732', 'pull_request', 0, 'head-41', '{"checkRuns": []}'::jsonb),
						       ('LEGION-732', 'legion/LEGION-732.b', 'pull_request', 0, 'head-42', '{"checkRuns": []}'::jsonb)`,
				} {
					if _, err := store.pool.Exec(ctx, sql); err != nil {
						t.Fatalf("seed main's task pull-request records: %v", err)
					}
				}
			},
			check: func(t *testing.T, store *Store) {
				const rows = `select row(p.branch, p.number, p.head_sha, h.head)::text
					from pull_requests p join pull_request_settled_heads h using (issue, branch)
					where p.issue = 'LEGION-732' order by p.branch`
				want := []string{"(legion/LEGION-732,41,head-41,head-41)", "(legion/LEGION-732.b,42,head-42,head-42)"}
				if got := rowsAsText(t, store, rows); !slices.Equal(got, want) {
					t.Errorf("pull requests and their settled heads after the upgrade = %v, want %v", got, want)
				}
				keepsMainsStateRows(t, store)
			},
		},
	} {
		// These historical releases did not yet have any of these migrations, even when the
		// migration sorts below their newest: main merged the slot binding (20261201135504) and the
		// retro beside the merge's two (20261201090000, 20261204085751) after every one of them.
		for _, version := range []int{slotsReadingVersion, outboxAwaitsPodVersion, retroBesideMergeVersion, slotBindingVersion, capPromptVersion} {
			if release.newest >= version {
				release.lacks = append(release.lacks, version)
			}
		}
		t.Run(release.name, func(t *testing.T) { upgradeFrom(t, release) })
	}
}
