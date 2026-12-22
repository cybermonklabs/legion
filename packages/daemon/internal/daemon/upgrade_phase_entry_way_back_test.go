package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// reviewedHeadMigration is the version of 20261116234034_phase_reviewed_head, whose way back a
// rollback past the phase entry runs before the phase entry's own: a rollback runs the ways back
// of the migrations it goes past newest first.
const reviewedHeadMigration = 20261116234034

// rolledBackMigrations are the migrations whose ways back upgradeRecoveryReadsAnswer runs, each
// named by the end of its file's name and listed oldest first. Each way back deletes its own
// version row, so these are the migrations the recovery leaves unrecorded and the roll-forward
// applies a second time (upgradeRollForwardSweepsTheLostTask).
var rolledBackMigrations = []string{
	"_phase_entry.up.sql", "_phase_reviewed_head.up.sql", "_claim_session_agent.up.sql", "_task_held.up.sql",
	"_step_runs.up.sql", "_plan_run_generation_bounds.up.sql", "_phase_handoff_report.up.sql",
	"_core_runner.up.sql", "_no_round_count.up.sql", "_claim_suspension_removed.up.sql",
}

// unrecordedMigrations is the name of every embedded migration schema_version holds no row of,
// oldest first: the migrations the next Migrate applies.
func unrecordedMigrations(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("list the embedded migrations: %v", err)
	}
	rows, err := pool.Query(context.Background(), "select version from schema_version")
	if err != nil {
		t.Fatalf("read the versions schema_version records: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the versions schema_version records: %v", err)
	}
	var unrecorded []string
	for _, migration := range all {
		if !slices.Contains(versions, int64(migration.Version)) {
			unrecorded = append(unrecorded, migration.Name)
		}
	}
	return unrecorded
}

// namesRolledBack is whether names, oldest first, are the rolled-back migrations
// (rolledBackMigrations) and no others.
func namesRolledBack(names []string) bool {
	return slices.EqualFunc(names, rolledBackMigrations, strings.HasSuffix)
}

// headerWayBack is the way back the header of migration version carries (migrations.WayBack): the
// header's last paragraph, the one transaction an operator runs, read from the embedded migration,
// which is that file's bytes as the binary ships them. A header that carries none stops the test by
// name, because a check that ran nothing would pass while proving nothing.
func headerWayBack(t *testing.T, version int) string {
	t.Helper()
	block, err := migrations.WayBack(version)
	if err != nil {
		t.Fatalf("read the way back of migration %d: %v", version, err)
	}
	return block
}

// upgradeRecoveryReadsAnswer is the way back the migration's header names, as far as a test
// without the old binary can take it: the recovery block run with the daemon stopped, and then
// the record read as the release before this one reads it, and as the roll-forward after that
// rollback reads it.
//
// The block is not written out here. It is read from the migration's header at run time
// (headerWayBack, through migrations.WayBack) and sent as the one transaction an operator runs:
// begin, the eleven statements and commit, in a single exec. Several commands in one string are
// what the extended protocol refuses, so the exec names the simple protocol a psql run uses
// (pgx.QueryExecModeSimpleProtocol). Running the operator's own artifact is the point of reading it
// rather than copying it: the eleven have one source, so a header edited without this test is a
// failing check rather than a wrong procedure found at a rollback, with the daemon stopped and the
// store half-migrated. What stands outside the transaction is psql's ON_ERROR_STOP alone, and a
// pool runs no shell.
//
// The three reads copied below are commit fbe970ee's, the release that declared contract 85:
// its claim read (internal/store/claims.go, claimSelect), which joins the pending delivery and
// is the one read that names both dropped columns of the claim side; its phases read
// (internal/record/store.go, Postgres.Phases); and the delivery read its retirement makes
// (RetireDelivery). The release this rollback targets is a later one, contract 87 at commit
// 0b297211, which is the release docs/kubernetes/pinning-a-release-that-drops-what-a-running-pod-still-uses.md tells an operator to roll back to, and two
// of these three copies are not word for word what that release reads. Its claimSelect names,
// past every column copied here, c.last_turn_start, c.last_turn_end, c.last_death_cause,
// c.last_start_failure, c.last_ready, c.turn_outcomes, c.abandoned_session, c.leak_check_cause
// and d.prompted; its phases read names pass and names no merge_note; and its
// record.SuperviseRequest carries FreshSession besides (preEntrySuperviseRequest below). The
// recovery answers for that release all the same, and that is why these copies stand: every one
// of those columns is added by a migration that release carries and fbe970ee does not —
// cybermonklabs/legion#2539's 20261029120000_phase_pass, 20261029120100_claim_turn_times,
// 20261029121000_claim_death_and_start_causes, 20261029121100_claim_turn_outcomes and
// 20261029121200_claim_abandoned_session, and cybermonklabs/legion#3939's
// 20261112180548_claim_leak_check_cause — this way back adds, drops and strips nothing of
// theirs, and what it does touch, the three assignment columns and the two payload keys, both
// releases read alike. The delivery read stands word for word at both commits, and at
// e90c078559, the commit that declared contract 68. The claim read copied here names
// c.failure_cause, c.failed_at and c.pending_cause, the columns cybermonklabs/legion#3662
// added: migration 20261111212544 adds those three and this way back leaves them alone too. The
// copy leaves out two columns both releases read, the two marks of how a claim's update answer
// was given: the later migration 20261113110610 drops them, and the way back its header carries
// adds them back before an older image runs. This way back adds, drops and strips nothing of
// theirs either.
// Each read must answer a row, and the columns the recovery brought back must read as the empty
// string their default leaves, which is the whole reason the header can say the older daemon's
// fence compares nothing and refuses none of the completions in flight.
//
// The fourth statement is the strip of this release's own payload keys, and what it leaves is
// read the same way: every supervise payload still in the outbox is decoded strictly, with
// DisallowUnknownFields, the decoder the release an operator comes back to builds, against
// preEntrySuperviseRequest, the request shape fbe970ee declares. That shape is the stricter of
// the two, knowing one field fewer than 0b297211's, so a payload it accepts the release an
// operator comes back to accepts as well. A key that release's decoder does not know refuses the
// row, and its record.Postgres.RoleRuns decodes every supervise row of the issues an admission
// pass reads, so one such row would retry for ever and fail every pass of its issue besides.
//
// The last seven statements are the re-arm: the six entry columns dropped and this migration's
// version row deleted. Neither is owed to the older daemon — it reads none of those columns, and
// its own embedded set holds no migration of this version — and both are owed to the
// roll-forward, which has to run this file again. What this reads back is what makes that run
// possible: none of the six columns standing on the three tables the migration adds them to, and
// no row of 20261111225552 in schema_version with every other version row left where it was,
// since store.apply decides each migration on its own row. A way back that put the six columns
// back to zero instead would leave this migration recorded, so it would never run again, and a
// role whose task that daemon lost inside the rollback window would read 0 against 0: level,
// owed nothing and swept nothing. What the re-armed migration makes of the token that daemon kept
// current is the next helper's
// (upgradeRollForwardSweepsTheLostTask).
//
// What this cannot show is that daemon running: no binary of it is here to boot against the
// recovered schema, so that it then mints a fresh token at each role's next start is not
// asserted, and neither is the decode this copies — what the copy shows is that the payloads the
// strip leaves carry no key outside the shape they are judged against.
func upgradeRecoveryReadsAnswer(t *testing.T, pool *store.Pool, token claim.Token, issue string) {
	t.Helper()
	ctx := context.Background()
	// Restore the earlier row and payload shapes before the frozen decoder reads them. These
	// selected shape conversions are part of this fixture, not a complete release inventory.
	allMigrations, err := migrations.All()
	if err != nil {
		t.Fatalf("list the embedded migrations: %v", err)
	}
	// Run the selected ways back newest first. The frozen readers below need suspended_by,
	// round counts and last_handoff, and predate the core's queued start keys.
	for i := len(rolledBackMigrations) - 1; i >= 2; i-- {
		suffix := rolledBackMigrations[i]
		var found string
		for _, migration := range allMigrations {
			if strings.HasSuffix(migration.Name, suffix) {
				found = headerWayBack(t, migration.Version)
				break
			}
		}
		if found == "" {
			t.Fatalf("no embedded migration ends %s", suffix)
		}
		if _, err := pool.Exec(ctx, found, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back of %s: %v", suffix, err)
		}
	}
	if _, err := pool.Exec(ctx, headerWayBack(t, reviewedHeadMigration), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back of migration %d as the one transaction an operator runs: %v", reviewedHeadMigration, err)
	}
	recovery := headerWayBack(t, phaseEntryMigration)
	if _, err := pool.Exec(ctx, recovery, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back of migration %d as the one transaction an operator runs: %v\nthe block is:\n%s",
			phaseEntryMigration, err, recovery)
	}

	const claimSelect = `select c.token, c.project, c.tree, c.issue, c.role, c.generation, c.tree_epoch, c.session,
	c.session_file, c.locator, c.state, c.failure, c.failure_cause, c.failed_at, c.pending_cause,
	c.launch_failures, c.deaths, c.prompt_failures, c.prompt_retires,
	c.boot_token_hash, c.capability_hash, c.uncertain_streak, c.last_start_row, c.serving_generation,
	c.serving_assignment, c.serving_check_look, c.serving_check_opened_at,
	c.agent_secrets_enrollment, c.agent_secrets_enrollment_incarnation, c.suspended_by,
	c.plugin_contract, c.plugin_relaunch_for, c.delivered_rows,
	c.update_round, c.update_reasons, c.update_opened_at, c.update_tasked_at, c.update_signalled_at,
	c.update_head, c.update_told_at,
	c.update_left_round, c.provider_error_run, c.death_charged,
	c.step_at, c.turn_started_at, c.step_tool, c.step_call_id, c.step_args_bytes,
	c.step_args_hash, c.step_started_at, c.step_ended_at,
	d.delivery_id, d.task, d.phase, d.generation, d.assignment, d.check_look, d.check_opened_at,
	d.queued_at, d.delivered_at, d.marked_by, d.confirmed_at, d.interrupted, d.out_of_memory,
	d.send_failures, d.last_send_failure_at, d.last_send_error,
	d.kept_decisions, d.provider_error_retries, d.provider_error_note
	from claims c left join pending_task_deliveries d on d.claim_token = c.token`
	const phasesSelect = `select issue, role, claim, handoff_commit, handoff_record, handoff_version, rounds, conflict_rounds, backward_moves, cap_told, verdict, summary, last_handoff, decision, completed_at, merge_note, assignment from phases
		where issue = $1 order by role`
	const deliverySelect = "select delivery_id from pending_task_deliveries where claim_token = $1"

	for _, read := range []struct {
		what  string
		query string
		arg   any
		// empty names the columns the recovery brought back, which every row of the recovered
		// schema carries at the default's empty string.
		empty []string
	}{
		{what: "the claim read", query: claimSelect + " where c.token = $1", arg: string(token),
			empty: []string{"serving_assignment", "assignment"}},
		{what: "the phases read", query: phasesSelect, arg: issue, empty: []string{"assignment"}},
		{what: "the pending delivery read", query: deliverySelect, arg: string(token)},
	} {
		rows, err := pool.Query(ctx, read.query, read.arg)
		if err != nil {
			t.Fatalf("%s of the release before this one, after the recovery: %v", read.what, err)
		}
		// The field names are taken before the rows are read: pgx hands them out on the open
		// Rows, and the collect below closes it.
		fields := append([]pgconn.FieldDescription(nil), rows.FieldDescriptions()...)
		values, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
		if err != nil {
			t.Fatalf("%s of the release before this one, after the recovery: %v", read.what, err)
		}
		if len(values) != 1 {
			t.Fatalf("%s of the release before this one answered %d rows, want 1: the recovery is what lets that daemon read this record at all",
				read.what, len(values))
		}
		for _, name := range read.empty {
			held, ok := columnOf(fields, values[0], name)
			if !ok {
				t.Fatalf("%s names no column %s: the recovery statements are what bring it back", read.what, name)
			}
			if held != "" {
				t.Fatalf("%s reads %s = %q, want the empty string: the recovery adds the column with that default on every row, which is why the older daemon's fence compares nothing",
					read.what, name, held)
			}
		}
	}

	// Every supervise payload the strip left, decoded as the release before this one decodes one.
	// A row it refuses is a row that retries for ever on that release, and an admission pass of
	// its issue that fails with it, so each must decode and the outbox must hold rows to decode:
	// the starts the sweep wrote and the start UPGRADE-807 owed, which ran but was never finished.
	rows, err := pool.Query(ctx, "select id, payload from outbox where kind = 'supervise' order by id")
	if err != nil {
		t.Fatalf("read the supervise rows the recovery left: %v", err)
	}
	payloads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct {
		id      int64
		payload []byte
	}, error) {
		var held struct {
			id      int64
			payload []byte
		}
		err := row.Scan(&held.id, &held.payload)
		return held, err
	})
	if err != nil {
		t.Fatalf("read the supervise rows the recovery left: %v", err)
	}
	if len(payloads) == 0 {
		t.Fatal("the record holds no supervise row after the recovery, want the starts of the upgrade's own shapes: a decode of nothing shows nothing")
	}
	for _, held := range payloads {
		decoder := json.NewDecoder(bytes.NewReader(held.payload))
		decoder.DisallowUnknownFields()
		var request preEntrySuperviseRequest
		if err := decoder.Decode(&request); err != nil {
			t.Fatalf("the release before this one decodes outbox row %d, %s, as %v; want it decoded: a payload it refuses is a row that retries for ever, and every admission pass of its issue fails with it (record.Postgres.RoleRuns)",
				held.id, held.payload, err)
		}
	}

	// What the re-arm leaves, which is the whole of what lets the roll-forward run this file
	// again: none of the six columns the migration's first statements add, since `add column` on a
	// column that already stands fails, and no version row of its own.
	for _, gone := range []struct{ table, column string }{
		{table: "phases", column: "entry"},
		{table: "phases", column: "entry_task"},
		{table: "phases", column: "entry_raised_at"},
		{table: "claims", column: "given_entry"},
		{table: "claims", column: "served_entry"},
		{table: "pending_task_deliveries", column: "entry"},
	} {
		var standing bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from information_schema.columns
			where table_schema = current_schema() and table_name = $1 and column_name = $2)`,
			gone.table, gone.column).Scan(&standing); err != nil {
			t.Fatalf("read whether %s.%s stands after the recovery: %v", gone.table, gone.column, err)
		}
		if standing {
			t.Fatalf("the recovery left %s.%s standing, want it dropped: the roll-forward runs this migration again from its first statement, which adds that column",
				gone.table, gone.column)
		}
	}
	var armed int
	if err := pool.QueryRow(ctx, "select count(*) from schema_version where version = $1::bigint", phaseEntryMigration).Scan(&armed); err != nil {
		t.Fatalf("read whether the phase entry migration is still recorded: %v", err)
	}
	if armed != 0 {
		t.Fatalf("schema_version holds %d rows of the phase entry migration after the recovery, want none: its row is what store.apply reads to decide the migration is taken, and the roll-forward has to run it again", armed)
	}
	// Each way back deletes its own version row and no other, so the migrations left unrecorded
	// are exactly those whose ways back ran, and the roll-forward applies them all again.
	if unrecorded := unrecordedMigrations(t, pool); !namesRolledBack(unrecorded) {
		t.Fatalf("schema_version holds no row of %v after the recovery, want exactly the migrations whose ways back ran, %v: each way back deletes its own version row",
			unrecorded, rolledBackMigrations)
	}
}

// upgradeRollForwardSweepsTheLostTask is the roll-forward that follows the way back: the newer
// image comes back, Migrate runs this migration a second time because the way back deleted its
// version row, and the daemon's ordinary sweep runs over what the second fill left.
//
// The role it is read on is one whose task the older daemon lost while it ran, which is the
// window the re-arm exists for. The shape written here is a start finished without acting: that
// daemon handed the role its phase's work and minted the token onto the phases row, and the row
// that carried the task ended without delivering it, leaving no start row behind and a claim that
// was never given the work. That is the one of the two shapes this test can write faithfully —
// the other, a later transition's start written over the row an issue already owes, leaves a row
// the fill stamps, and the stamped row is what starts the role, so the sweep is not what sends
// it (the first half's seventh and tenth shapes read that path). It is written in that release's
// own SQL, a phases row carrying an assignment and a claim serving none, because this release's
// writers name the entry columns the way back has dropped.
//
// What the second run reads is the record that daemon kept current: the token on the phases row.
// The fill numbers the role entry 1 and finds no start row to take a task from, so the record
// holds no task of that entry and the sweep sends the line the daemon composes for a worker
// already in its phase (workflow's Engine.ResumeTask, through Engine.SendOwedEntry), at entry 1.
//
// The control is this same half under the zeroing way back: the six entry columns left standing
// at zero and this migration's version row left where it is. Migrate then applies nothing, the
// role's entry and its claim both read 0, and the sweep sends it nothing at all, because a role
// level at zero is owed nothing (workflow.OwedEntry) and admit's owedEntryRoles selects by that
// same answer. Leaving the delete alone out of the way back is no control at all: the six drops
// still run, so the read of entry and entry_task below fails for a column that does not exist
// before anything is swept. That is why the way back drops the six columns and deletes the row
// together, rather than zeroing the columns.
//
// The ten shapes of the first half are left level by the same run: the recovery brought their
// assignment columns back empty on every row, so every statement of the second fill passes over
// them and the sweep writes no start for any of them, which is what the count of every other
// issue's start rows reads.
func upgradeRollForwardSweepsTheLostTask(t *testing.T, st *store.Store, w *workflowRuntime, root record.Issue) {
	t.Helper()
	ctx := context.Background()
	pool := st.Pool()
	const key = "UPGRADE-811"
	project, err := claim.ProjectToken(upgradeProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	parent := root.Key
	issue := record.Issue{Key: key, Tree: root.Key, Parent: &parent, Project: upgradeProject,
		Title: "the role whose start finished without acting while the older image ran", Phase: phase.Testing,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: key,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, dispatch_status, rank,
			last_dispatch_seq, repo, default_branch, github_repo)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1, $11, $12, $13)`,
			issue.Key, issue.Tree, parent, issue.Project, issue.Title, string(issue.Phase), int64(issue.Generation),
			issue.Status, issue.DispatchStatus, issue.Rank, issue.Repo, issue.DefaultBranch, issue.GitHubRepo); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 10, AdmittedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("record the issue the older daemon admitted after the rollback: %v", err)
	}
	// The phases row and the claim as that release writes them: the token it minted at the
	// transition stands on the row, and the claim serves none, because the start that would have
	// given it the work finished without acting. No outbox row stands beside them for the same
	// reason, so the second fill finds the role a task nowhere.
	if _, err := pool.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, assignment)
		values ($1, 'tester', $2, '', 0, '', $3)`, key, string(token), "a-811-minted-after-the-rollback"); err != nil {
		t.Fatalf("record the phases row the older daemon left on %s: %v", key, err)
	}
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, capability_hash,
		serving_generation, serving_assignment, suspended_by)
		values ($1, $2, $3, $4, 'tester', 1, 'ses-811', '', $5, 0, 0, 0, 0, $6, 1, '', '')`,
		string(token), project, root.Key, key, string(supervise.StateReady), []byte("capability-"+key)); err != nil {
		t.Fatalf("record the claim the older daemon left on %s: %v", key, err)
	}

	applied, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("roll forward onto the record the older daemon left: %v", err)
	}
	// The recovery left exactly the rolled-back migrations unrecorded (upgradeRecoveryReadsAnswer),
	// so the roll-forward applies those and leaves no migration unrecorded.
	if unrecorded := unrecordedMigrations(t, pool); applied != len(rolledBackMigrations) || len(unrecorded) != 0 {
		t.Fatalf("the roll-forward applied %d migrations and left %v unrecorded, want the %d rolled back, %v, run a second time and none left: each way back deletes its version row",
			applied, unrecorded, len(rolledBackMigrations), rolledBackMigrations)
	}
	var entry int64
	var entryTask string
	if err := pool.QueryRow(ctx, "select entry, entry_task from phases where issue = $1 and role = 'tester'",
		key).Scan(&entry, &entryTask); err != nil {
		t.Fatalf("read the phases row of %s after the roll-forward: %v", key, err)
	}
	if entry != 1 || entryTask != "" {
		t.Fatalf("the phases row of %s = entry %d carrying %q, want entry 1 carrying no task: the second fill reads the token that daemon minted, and the role owes no start to take a task from",
			key, entry, entryTask)
	}
	var given, served int64
	if err := pool.QueryRow(ctx, "select given_entry, served_entry from claims where token = $1",
		string(token)).Scan(&given, &served); err != nil {
		t.Fatalf("read the claim of %s after the roll-forward: %v", key, err)
	}
	if given != 0 || served != 0 {
		t.Fatalf("the claim of %s was given entry %d and served entry %d, want 0 and 0: it serves no token, so the fill counts it as holding none of that entry's work",
			key, given, served)
	}
	if err := w.openUncountedRuns(ctx); err != nil {
		t.Fatalf("open the uncounted runs of the rolled-forward record at boot: %v", err)
	}

	elsewhere := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'supervise'
			and payload->>'op' = 'start' and issue <> $1`, key).Scan(&n); err != nil {
			t.Fatalf("count the start rows of every other issue: %v", err)
		}
		return n
	}
	before := elsewhere()
	// On a hold mark of its own, as workflowRuntime.run starts the sweep
	// (pg.Worker(running, pg.ClassSupervise)), so the pool's guard sees it as in production.
	w.applyEntrySweep(pg.Worker(ctx, pg.ClassSupervise), time.Now().Add(time.Hour))
	starts := sweptStarts(t, pool, key)
	if len(starts) != 1 {
		t.Fatalf("the sweep after the roll-forward sent %s %+v, want the one start of entry 1: a role whose task that daemon lost is what the re-arm exists to send again",
			key, starts)
	}
	want := sweptStart{id: starts[0].id, role: claim.RoleTester, task: resumeTaskOf(t, pool, w.engine, key), entry: 1}
	if starts[0] != want {
		t.Fatalf("the start the sweep sent %s = %+v, want %+v: the record holds no task of that entry, so what is sent is the line the daemon composes for a worker already in its phase",
			key, starts[0], want)
	}
	if after := elsewhere(); after != before {
		t.Fatalf("the sweep after the roll-forward wrote %d start rows elsewhere, want none beyond the %d standing: the recovery brought the assignment columns back empty, so the second fill passes over every shape of the first half and each stays level",
			after-before, before)
	}
}

// preEntrySuperviseRequest is record.SuperviseRequest as commit fbe970ee declares it, an earlier
// release than the one this rollback targets: every field of this release's shape but the three
// added since — Entry and ResendEntry, which this release adds, and FreshSession, which
// cybermonklabs/legion#2539 added at a4c0ff99 and which 0b297211, the contract 87 release an
// operator comes back to, declares as well. It is a copy because neither release's own type is
// in the tree. Judging the payloads the strip leaves by this shape answers for 0b297211 too:
// that release's decoder knows every key this struct knows and freshSession besides, so a
// payload this one accepts it accepts.
type preEntrySuperviseRequest struct {
	Op            record.SuperviseOp    `json:"op"`
	Tree          string                `json:"tree"`
	Role          claim.Role            `json:"role"`
	Task          string                `json:"task,omitempty"`
	Kept          *record.KeptDecisions `json:"kept,omitempty"`
	Generation    uint64                `json:"generation"`
	Phase         phase.Phase           `json:"phase,omitempty"`
	Assignment    string                `json:"assignment,omitempty"`
	ResumeTask    bool                  `json:"resumeTask,omitempty"`
	RuleResume    bool                  `json:"ruleResume,omitempty"`
	NeedsSlot     bool                  `json:"needsSlot,omitempty"`
	Relaunch      bool                  `json:"relaunch,omitempty"`
	Linger        uint64                `json:"linger,omitempty"`
	Reason        string                `json:"reason,omitempty"`
	CheckLook     int                   `json:"checkLook,omitempty"`
	CheckOpenedAt time.Time             `json:"checkOpenedAt,omitzero"`
}

// columnOf is the value of the named column of one read row, as a string, and false where the read
// names no such column.
func columnOf(fields []pgconn.FieldDescription, values []any, name string) (string, bool) {
	for i, field := range fields {
		if field.Name != name || i >= len(values) {
			continue
		}
		held, ok := values[i].(string)
		if !ok {
			return fmt.Sprintf("%v", values[i]), true
		}
		return held, true
	}
	return "", false
}
