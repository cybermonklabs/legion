package store

import (
	"context"
	"math"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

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

var thisBranchsMigrationsAtOrBelowMainsNewest = []int{
	20261029120000, 20261029120100, 20261029120200, 20261029120300, 20261029120400,
	20261029120600, 20261029120700, 20261029120800, 20261029120900, 20261029121000,
	20261029121100, 20261029121200, 20261102003600, 20261105081500, 20261105183200,
	20261107095842, 20261108152000, 20261108190000, 20261109130413, 20261111045636, 20261111090000,
	20261111091500, 20261111181500,
}

const mainsNewestMigration = 20261111212544

const mainsKindCheck = `alter table outbox drop constraint if exists outbox_kind_check;
alter table outbox add constraint outbox_kind_check check (kind in (
  'dispatch_status', 'dispatch_message', 'notice', 'controller_notice', 'supervise', 'gate_seed',
  'linger_close', 'workspace_remove', 'merge_queue_publish', 'issue_branch', 'issue_suspend',
  'auto_merge_disable', 'ready_merge', 'check_wake', 'check_look', 'check_bound',
  'phase_ended', 'issue_bundle', 'issue_release', 'gated_steps_publish', 'claim_release',
  'hook_prompt', 'design_gates_publish'))`

var mainsOutboxKinds = []string{
	"dispatch_status", "dispatch_message", "notice", "controller_notice", "supervise", "gate_seed",
	"linger_close", "workspace_remove", "merge_queue_publish", "issue_branch", "issue_suspend",
	"auto_merge_disable", "ready_merge", "check_wake", "check_look", "check_bound",
	"phase_ended", "issue_bundle", "issue_release", "gated_steps_publish", "claim_release",
	"hook_prompt", "design_gates_publish",
}

func queueRowOfKind(store *Store, kind string) error {
	_, err := store.pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, 'LEGION-208', '{}', 0, now(), '')`, kind)
	return err
}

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
	for _, migration := range all {
		if migration.Version > mainsNewestMigration && !ours[migration.Version] {
			t.Fatalf("%s is above main's newest version %d and thisBranchsMigrations left it out, so this test upgrades a database no deployment has",
				migration.Name, mainsNewestMigration)
		}
	}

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

var thisBranchsMigrationsMainLacks = map[int]bool{
	mergedIntoIssueBaseVersion: true,

	migrations.OutboxKinds: true,

	20261115060739: true, 20261115121838: true, 20261126110259: true, stateEventsVersion: true, runRetrosVersion: true,
	dropMergeHoldsVersion:   true,
	branchRefusalsVersion:   true,
	slotBindingVersion:      true,
	20261201022639:          true,
	20261201022640:          true,
	retroBesideMergeVersion: true,
	doneByChecksVersion:     true,
	mergedNewWorkVersion:    true,
	migrations.TaskCopies:   true,
}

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
	kinds := []string{"step_record", "plan_record", "conflict_confirm", "merge_forward", "design_changes",
		"phase_ended", "pending_basis_seed", "reparent_seed"}
	for _, kind := range kinds {
		if _, err := store.pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION-208', '{}', 0, now(), '')`, kind); err != nil {
			t.Fatalf("queue the %s row the baseline's daemon writes: %v", kind, err)
		}
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the baseline database with a row of each of %v pending: %v", kinds, err)
	}
	for _, kind := range kinds {
		var pending int
		if err := store.pool.QueryRow(ctx, `select count(*) from outbox where kind = $1`, kind).Scan(&pending); err != nil {
			t.Fatalf("count the %s rows the upgrade left: %v", kind, err)
		}
		if pending != 1 {
			t.Fatalf("%s rows after the upgrade = %d, want the pending one kept", kind, pending)
		}
	}
}

type releaseDatabase struct {
	name        string
	newest      int
	lacks       []int
	through     int
	seed, check func(t *testing.T, store *Store)
}

func upgradeFrom(t *testing.T, release releaseDatabase) {
	t.Helper()
	ctx := context.Background()
	through := release.through
	if through == 0 {
		through = math.MaxInt
	}
	all := migrationsThrough(t, through)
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

	migrate := store.Migrate
	if release.through != 0 {
		migrate = func(ctx context.Context) (int, error) { return store.migrate(ctx, all) }
	}
	applied, err := migrate(ctx)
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
		t.Errorf("after the upgrade the store reports version %d (%v), want the newest migration in the upgrade, %d", version, err, newest)
	}
	if release.check != nil {
		release.check(t, store)
	}
}

const todaysMainsNewestMigration = 20261120055717

const thisBranchsClaimSessions = 20261116144907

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

const mainsAppliedSequence = 20261121170714

const basisSeedsVersion = 20261122154643

func TestTheDatabasesOfMainAndOfThisBranchAtTheMergeEachTakeWhatTheyLack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	queueMainsKinds := func(t *testing.T, store *Store) {
		kinds := admittedOutboxKinds(t, store)
		for _, kind := range kinds {
			if err := queueRowOfKind(store, kind); err != nil {
				t.Fatalf("queue the %s row main's kind check admits: %v", kind, err)
			}
		}
		t.Logf("main's database holds a row of each of the %d kinds its kind check admits", len(kinds))
	}
	const readmittedApprovalArtifactVersion = 20261122212816
	const claimSuspendedByControllerVersion = 20261115060739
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
			lacks:  []int{lookIDVersion},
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
			var bundleID int64
			upgradeFrom(t, releaseDatabase{
				name:    baseline.name,
				newest:  baseline.newest,
				lacks:   lacks,
				through: dropOutboxKindsVersion,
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
					if !baseline.dropped {
						if err := store.pool.QueryRow(t.Context(),
							`select id from outbox where kind = 'issue_bundle' and payload = '{}'::jsonb`).Scan(&bundleID); err != nil {
							t.Fatalf("read the queued issue_bundle with an empty payload: %v", err)
						}
					}
				},
				check: func(t *testing.T, store *Store) {
					kept := rowsAsText(t, store, `select kind from outbox order by kind collate "C"`)
					want := slices.DeleteFunc(slices.Sorted(slices.Values(seeded)), func(kind string) bool { return kind == "issue_bundle" })
					if !slices.Equal(kept, want) {
						t.Errorf("rows after the upgrade = %v, want every pending kind except the retired workspace check: %v", kept, want)
					}
					if !baseline.dropped {
						if got := rowsAsText(t, store, `select kind from outbox where id = $1`, bundleID); len(got) != 0 {
							t.Errorf("queued issue_bundle row %d after the upgrade = %v, want deletion without conversion", bundleID, got)
						}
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
