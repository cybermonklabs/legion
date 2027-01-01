package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func applyPhaseEntryMigration(t *testing.T, st *store.Store) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("list the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == phaseEntryMigration })
	if at < 0 {
		t.Fatalf("no embedded phase entry migration %d", phaseEntryMigration)
	}
	if applied, err := st.PG().Migrate(t.Context(), all[at:at+1]); err != nil || applied != 1 {
		t.Fatalf("apply the historical phase entry migration: applied %d, error %v, want one application", applied, err)
	}
}

func upgradeRecoveryReadsAnswer(t *testing.T, pool *store.Pool, token claim.Token, issue string) {
	t.Helper()
	ctx := t.Context()
	type row struct {
		id      int64
		issue   string
		payload string
	}
	superviseRows := func(stripEntry bool) []row {
		t.Helper()
		rows, err := pool.Query(ctx, `select id, issue,
			(case when $1::boolean then payload - 'entry' - 'resendEntry' else payload end)::text
			from outbox where kind = 'supervise' order by id`, stripEntry)
		if err != nil {
			t.Fatalf("read the supervise rows around the rollback: %v", err)
		}
		held, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var entry row
			err := r.Scan(&entry.id, &entry.issue, &entry.payload)
			return entry, err
		})
		if err != nil {
			t.Fatalf("read the supervise rows around the rollback: %v", err)
		}
		return held
	}
	wantRows := superviseRows(true)
	if len(wantRows) == 0 {
		t.Fatal("the historical fixture holds no supervise rows before the rollback")
	}
	recordedVersions := func(withoutEntry bool) []int64 {
		t.Helper()
		rows, err := pool.Query(ctx, `select version::bigint from schema_version
			where not $1::boolean or version <> $2::bigint order by version`, withoutEntry, phaseEntryMigration)
		if err != nil {
			t.Fatalf("read the schema versions around the rollback: %v", err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("read the schema versions around the rollback: %v", err)
		}
		return held
	}
	wantVersions := recordedVersions(true)

	recovery, err := migrations.WayBack(phaseEntryMigration)
	if err != nil {
		t.Fatalf("read the way back of the phase entry migration: %v", err)
	}
	if _, err := pool.Exec(ctx, recovery, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back of the phase entry migration: %v", err)
	}

	for _, oldRead := range []struct {
		query string
		arg   string
	}{
		{`select serving_assignment from claims where token = $1`, string(token)},
		{`select assignment from phases where issue = $1 and role = 'tester'`, issue},
		{`select assignment from pending_task_deliveries where claim_token = $1`, string(token)},
	} {
		var assignment string
		if err := pool.QueryRow(ctx, oldRead.query, oldRead.arg).Scan(&assignment); err != nil || assignment != "" {
			t.Fatalf("the predecessor read %q for %s returned assignment %q, error %v; want an empty assignment", oldRead.query, oldRead.arg, assignment, err)
		}
	}

	payloads := superviseRows(false)
	if !slices.Equal(payloads, wantRows) {
		t.Fatalf("the rollback left supervise rows %+v, want the original rows with only the entry fields removed: %+v", payloads, wantRows)
	}
	for _, held := range payloads {
		decoder := json.NewDecoder(strings.NewReader(held.payload))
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
	if got := recordedVersions(false); !slices.Equal(got, wantVersions) {
		t.Fatalf("the rollback left %v recorded, want %v with only the phase entry version removed", got, wantVersions)
	}
}

func upgradeRollForwardRetainsTheNewClaimEntry(t *testing.T, st *store.Store, w *workflowRuntime, root record.Issue) {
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
	issue.LastDispatchSeq = 1
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := putPreEntryIssue(ctx, tx, issue); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 10, $2)`, key, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatalf("record the issue the older daemon admitted after the rollback: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, rounds, verdict, assignment)
		values ($1, 'tester', $2, '', 0, '', $3)`, key, string(token), "a-811-minted-after-the-rollback"); err != nil {
		t.Fatalf("record the phases row the older daemon left on %s: %v", key, err)
	}
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, capability_hash,
		serving_generation, serving_assignment)
		values ($1, $2, $3, $4, 'tester', 1, 'ses-811', '', $5, 0, 0, 0, 0, $6, 1, '')`,
		string(token), project, root.Key, key, string(supervise.StateReady), []byte("capability-"+key)); err != nil {
		t.Fatalf("record the claim the older daemon left on %s: %v", key, err)
	}

	applied, err := st.Migrate(ctx)
	if want := 1 + migrationsAbove(t); err != nil || applied != want {
		t.Fatalf("roll forward onto the record the older daemon left: applied %d, error %v, want %d applications", applied, err, want)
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
	var before int64
	if err := pool.QueryRow(ctx, "select coalesce(max(id), 0) from outbox").Scan(&before); err != nil {
		t.Fatalf("read the last outbox row before admission: %v", err)
	}
	applyFactPass(t, pool, key, "roll-forward-pass", w.handlers...)
	if starts := sweptStarts(t, pool, key); len(starts) != 0 {
		t.Fatalf("the pass after the roll-forward sent %s %+v, want no positional start", key, starts)
	}
	var added int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where id > $1 and kind = 'supervise'
		and payload->>'op' = 'start'`, before).Scan(&added); err != nil {
		t.Fatalf("count the starts written after the roll-forward: %v", err)
	}
	if added != 0 {
		t.Fatalf("the pass after the roll-forward wrote %d start rows, want none", added)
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
