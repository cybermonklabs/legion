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

const reviewedHeadMigration = 20261116234034

var rolledBackMigrations = []string{
	"_phase_entry.up.sql", "_phase_reviewed_head.up.sql", "_claim_session_agent.up.sql", "_task_held.up.sql",
	"_step_runs.up.sql", "_plan_run_generation_bounds.up.sql", "_phase_handoff_report.up.sql",
	"_core_runner.up.sql", "_no_round_count.up.sql", "_delivery_envoy_event.up.sql", "_claim_prompt_counts_removed.up.sql",
	"_claim_suspension_removed.up.sql",
}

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

func namesRolledBack(names []string) bool {
	return slices.EqualFunc(names, rolledBackMigrations, strings.HasSuffix)
}

const envoyEventMigration = 20261221162418

const claimPromptCountsRemovedMigration = 20261224093705

func headerWayBack(t *testing.T, version int) string {
	t.Helper()
	block, err := migrations.WayBack(version)
	if err != nil {
		t.Fatalf("read the way back of migration %d: %v", version, err)
	}
	return block
}

func upgradeRecoveryReadsAnswer(t *testing.T, pool *store.Pool, token claim.Token, issue string) {
	t.Helper()
	ctx := context.Background()
	allMigrations, err := migrations.All()
	if err != nil {
		t.Fatalf("list the embedded migrations: %v", err)
	}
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
	if unrecorded := unrecordedMigrations(t, pool); !namesRolledBack(unrecorded) {
		t.Fatalf("schema_version holds no row of %v after the recovery, want exactly the migrations whose ways back ran, %v: each way back deletes its own version row",
			unrecorded, rolledBackMigrations)
	}
}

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
