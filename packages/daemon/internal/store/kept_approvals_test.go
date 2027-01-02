package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	keptApprovalsVersion = 20270102021500

	keptApprovalsIssues = `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'a root', 'implementing', 5, 5, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-2', 'LEGION', 'another root', 'implementing', 5, 5, 'in_progress', 'B', 1)`

	approvalOfTheReleaseBefore = `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ('LEGION-1', '%s', 'artifact-%[1]s', %d, %d) on conflict (issue) do update set step = excluded.step, artifact = excluded.artifact,
		approved_version = excluded.approved_version, latest_version = excluded.latest_version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null`
)

func approvalRows(t *testing.T, st *Store, table, root string) []string {
	t.Helper()
	return rowsAsText(t, st, `select step || ' ' || approved_version || '/' || latest_version || coalesce(' claimed by ' || claimed_by, '') ||
		coalesce(' held by ' || held_by_delivery, '') from `+table+` where issue = $1 order by step`, root)
}

func keptApprovalOf(root, step string, approved, latest int) string {
	return fmt.Sprintf(`insert into kept_approvals (issue, step, artifact, approved_version, latest_version, generation)
		values ('%s', '%s', 'artifact-%s', %d, %d, 5)`, root, step, step, approved, latest)
}

func (s *Store) startsThisRelease(t *testing.T) []string {
	t.Helper()
	var owed []string
	if _, err := s.RecordWorkflowBoot(t.Context(), "LEGION", time.Now(), func(ctx context.Context, tx pgx.Tx) (err error) {
		owed, err = record.TakeOverKeptApprovals(ctx, tx, "LEGION")
		return err
	}); err != nil {
		t.Fatalf("start this release: %v", err)
	}
	return owed
}

func (s *Store) startsTheReleaseBefore(t *testing.T) {
	t.Helper()
	if _, err := s.RecordBoot(t.Context(), "LEGION", time.Now()); err != nil {
		t.Fatalf("start the release before: %v", err)
	}
}

func requireApprovals(t *testing.T, st *Store, table, root, when string, want ...string) {
	t.Helper()
	if got := approvalRows(t, st, table, root); !slices.Equal(got, want) {
		t.Fatalf("%s, %s holds %q for %s, want %q", when, table, got, root, want)
	}
}

func TestBothApprovalStepsAndTheirWayBackKeepWhatIsOwed(t *testing.T) {
	t.Parallel()
	t.Run("the migration gives way to a writer of both tables", theMigrationGivesWayToAWriterOfBothTables)
	t.Run("a task holds and tells the approval of its own step", aTaskHoldsAndTellsTheApprovalOfItsOwnStep)
	t.Run("a task does not tell what the task before it held", aTaskOfOneStepDoesNotTellTheApprovalThatTheTaskBeforeItHeld)
	t.Run("a task leaves the approval of a document it does not name", aTaskLeavesTheApprovalOfADocumentItDoesNotName)
	t.Run("a message of one step leaves the other step", anApprovalOfOneStepLeavesTheOtherSteps)
	t.Run("a hold is of one task and one approval", aHoldIsOfOneTaskAndOneApproval)
	t.Run("the release before finds one approval of each root", theReleaseBeforeFindsOneApprovalOfEachRoot)
	t.Run("two writers of one root leave the spec's approval to the release before", twoWritersOfOneRootLeaveTheSpecs)
	t.Run("what the release before keeps after a way back stands", whatTheReleaseBeforeKeepsAfterAWayBackStands)
	t.Run("this release takes over what the release before kept", thisReleaseTakesOverWhatTheReleaseBeforeKept)
}

func theMigrationGivesWayToAWriterOfBothTables(t *testing.T) {
	t.Parallel()
	notice := stopMarkOutbox(12, "notice", "LEGION-1", `{"kind":"catch-up","role":"architect","reason":"r"}`)
	const root = `update issues set title = 'told' where key = 'LEGION-1'`
	for _, tc := range []struct{ name, first, second string }{
		{"outbox first", notice, root},
		{"issues first", root, notice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			migrateThrough(t, st, keptApprovalsVersion-1)
			execAll(t, st, keptApprovalsIssues)
			writer, err := st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
			if _, err := writer.Exec(t.Context(), tc.first); err != nil {
				t.Fatal(err)
			}
			through := migrationsThrough(t, keptApprovalsVersion)
			migrated := make(chan error, 1)
			go func() {
				_, err := st.pool.pg.Migrate(t.Context(), through)
				migrated <- err
			}()
			untilBlockedBy(t, st, writer, "the migration to wait for the writer")
			if _, err := writer.Exec(t.Context(), tc.second); err != nil {
				t.Fatalf("the writer's second table: %v", err)
			}
			if err := writer.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the migration to end", migrated); err != nil {
				t.Fatalf("migrate beside a writer: %v", err)
			}
			requireApprovals(t, st, "kept_approvals", "LEGION-1", "after the migration")
		})
	}
}

func untilBlockedBy(t *testing.T, st *Store, holder pgx.Tx, what string) {
	t.Helper()
	var pid int
	if err := holder.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, what, func() bool {
		var waits bool
		if err := st.Pool().QueryRow(t.Context(), "select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))", pid).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
}

func theReleaseBeforeFindsOneApprovalOfEachRoot(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, keptApprovalsVersion-1)
	execAll(t, st, keptApprovalsIssues, fmt.Sprintf(approvalOfTheReleaseBefore, "criteria", 2, 3))
	if applied := migrateThrough(t, st, keptApprovalsVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want this one", applied)
	}
	requireApprovals(t, st, "readmitted_approvals", "LEGION-1", "after the migration", "criteria 2/3")
	requireApprovals(t, st, "kept_approvals", "LEGION-1", "after the migration")
	execAll(t, st, fmt.Sprintf(approvalOfTheReleaseBefore, "criteria", 3, 4))
	st.startsThisRelease(t)
	requireApprovals(t, st, "kept_approvals", "LEGION-1", "at the first start of this release", "criteria 3/4")

	for _, step := range []struct {
		when, write string
		want        []string
	}{
		{"once both approvals are owed", keptApprovalOf("LEGION-1", "spec", 5, 6), []string{"spec 5/6"}},
		{"once one statement writes both", `update kept_approvals set held_by_claim = 'an architect', held_by_delivery = 'its task ' || step where issue = 'LEGION-1'`,
			[]string{"spec 5/6 held by its task spec"}},
		{"once the criteria's approval is told", `delete from kept_approvals where issue = 'LEGION-1' and step = 'criteria'`, []string{"spec 5/6 held by its task spec"}},
		{"once the criteria's is owed again and the spec's is told", `with again as (` + keptApprovalOf("LEGION-1", "criteria", 3, 4) + `)
			delete from kept_approvals where issue = 'LEGION-1' and step = 'spec'`, []string{"criteria 3/4"}},
		{"once both are told", `delete from kept_approvals where issue = 'LEGION-1'`, nil},
	} {
		execAll(t, st, step.write)
		requireApprovals(t, st, "readmitted_approvals", "LEGION-1", step.when, step.want...)
	}

	execAll(t, st, keptApprovalOf("LEGION-2", "criteria", 2, 3), keptApprovalOf("LEGION-2", "spec", 2, 3), `delete from issues where key = 'LEGION-2'`)
	requireApprovals(t, st, "readmitted_approvals", "LEGION-2", "once the root is deleted")
	requireApprovals(t, st, "kept_approvals", "LEGION-2", "once the root is deleted")
}

func twoWritersOfOneRootLeaveTheSpecs(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, keptApprovalsVersion)
	execAll(t, st, keptApprovalsIssues)
	first, err := st.Pool().BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Rollback(context.Background()) })
	if _, err := first.Exec(t.Context(), keptApprovalOf("LEGION-1", "spec", 5, 6)); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() {
		_, err := st.Pool().Exec(t.Context(), keptApprovalOf("LEGION-1", "criteria", 2, 3))
		second <- err
	}()
	untilBlockedBy(t, st, first, "the second writer to wait for the first")
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second writer to end", second); err != nil {
		t.Fatal(err)
	}
	requireApprovals(t, st, "readmitted_approvals", "LEGION-1", "once two writers kept both approvals at the same time", "spec 5/6")
}

func whatTheReleaseBeforeKeepsAfterAWayBackStands(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, keptApprovalsVersion)
	execAll(t, st, keptApprovalsIssues, keptApprovalOf("LEGION-1", "criteria", 2, 3), keptApprovalOf("LEGION-1", "spec", 2, 3),
		stopMarkOutbox(12, "notice", "LEGION-1", `{"kind":"catch-up","role":"architect","reason":"r"}`),
		`update kept_approvals set claimed_by = 12 where step = 'spec'`)
	st.startsThisRelease(t)
	requireApprovals(t, st, "readmitted_approvals", "LEGION-1", "while a reminder claims the spec's approval", "spec 2/3 claimed by 12")

	st.startsTheReleaseBefore(t)
	execAll(t, st, fmt.Sprintf(approvalOfTheReleaseBefore, "spec", 4, 5), `delete from outbox where id = 12`)
	requireApprovals(t, st, "readmitted_approvals", "LEGION-1", "once the release before kept a newer approval and deleted the reminder's row", "spec 4/5")

	if owed := st.startsThisRelease(t); !slices.Equal(owed, []string{"LEGION-1"}) {
		t.Fatalf("the roots that are owed an approval no message names are %q, want LEGION-1", owed)
	}
	requireApprovals(t, st, "kept_approvals", "LEGION-1", "once this release runs again", "criteria 2/3", "spec 4/5")
	requireApprovals(t, st, "readmitted_approvals", "LEGION-1", "once this release runs again", "spec 4/5")
}

func thisReleaseTakesOverWhatTheReleaseBeforeKept(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, keptApprovalsVersion)
	approval := func(step string, approved int) string {
		return fmt.Sprintf(`{"step":"%s","artifact":"artifact-%s","approved":%d,"latest":3}`, step, step, approved)
	}
	old := func(step string, approved int) string {
		return fmt.Sprintf(`insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version) values ($root, '%s', 'artifact-spec', %d, 3)`, step, approved)
	}
	decided := func(event string) string {
		return `insert into processed_events (source, event_id) values ('kept-approval-decided', $root || ' ` + event + `')`
	}
	kept := func(step string, generation int) string {
		return fmt.Sprintf(`insert into kept_approvals (issue, step, artifact, approved_version, latest_version, generation) values ($root, '%s', 'artifact-spec', 1, 2, %d)`, step, generation)
	}
	gate := func(columns, values string) string {
		return `insert into design_gates (issue, step, artifact_id, latest_version, ` + columns + `) values ($root, 'spec', 'artifact-spec', 3, ` + values + `)`
	}
	const toldByTheReleaseBefore, ofRunSix = `delete from readmitted_approvals where issue = $root`, `update pending_task_deliveries set generation = 6 where claim_token = $token`
	const held, aTaskTakenBack = " held by outbox:77", "a task was taken back"
	var want, free []string
	var takenBack string
	for i, tc := range []struct {
		name, names string
		seed        []string
		wants       []string
	}{
		{name: "the old table has the criteria's", seed: []string{old("criteria", 2)}, wants: []string{"criteria 2/3"}},
		{name: "the old table has the retired step's", seed: []string{old("decisions", 2)}},
		{name: "both tables have the spec's, and they differ", seed: []string{kept("spec", 5),
			`update readmitted_approvals set latest_version = 3 where issue = $root`}, wants: []string{"spec 1/3"}},
		{name: aTaskTakenBack, names: approval("criteria", 2), wants: []string{"criteria 2/3" + held}},
		{name: "a task names neither a step nor a document", names: `{"approved":2,"latest":3}`, wants: []string{"spec 2/3" + held}},
		{name: "a task's turn began", names: approval("spec", 2), seed: []string{`update pending_task_deliveries set confirmed_at = now() where claim_token = $token`}},
		{name: "the admission of the task's own run decided", names: approval("spec", 2), seed: []string{decided("spec 5")}, wants: []string{"spec 2/3" + held}},
		{name: "a later admission decided", names: approval("spec", 2), seed: []string{decided("spec 6")}},
		{name: "a later admission decided on the other step", names: approval("spec", 2), seed: []string{decided("criteria 6")}, wants: []string{"spec 2/3" + held}},
		{name: "a task launch took the task over", names: approval("spec", 2), seed: []string{`update pending_task_deliveries set generation = 0 where claim_token = $token`}},
		{name: "a task names a step that has a row", names: approval("spec", 1), seed: []string{old("spec", 2)}, wants: []string{"spec 2/3"}},
		{name: "a task names the other step", names: approval("spec", 2), seed: []string{old("criteria", 2)}, wants: []string{"criteria 2/3", "spec 2/3" + held}},
		{name: "a later admission kept a newer approval that a task taken back names", names: approval("spec", 2), wants: []string{"spec 2/3" + held},
			seed: []string{kept("spec", 5), toldByTheReleaseBefore, decided("spec 6"), ofRunSix}},
		{name: "a later admission kept a newer approval, and the release before told it",
			seed: []string{kept("spec", 5), toldByTheReleaseBefore, decided("spec 6"), gate("approved_version", "2")}},
		{name: "a person approved a newer version, and no admission decided since", seed: []string{kept("spec", 5), gate("approved_version", "2")}},
		{name: "a later admission dropped the approval", seed: []string{kept("spec", 5), toldByTheReleaseBefore, decided("spec 6")}},
		{name: "a later admission dropped the approval, and the new gate shows none", seed: []string{kept("spec", 5), toldByTheReleaseBefore, decided("spec 6"), gate("approved_version", "null")}},
		{name: "the gate shows no approval, and no admission decided since", seed: []string{kept("spec", 5), gate("approved_version", "null")}, wants: []string{"spec 1/2"}},
		{name: "a later admission kept the same approval", seed: []string{kept("spec", 5), decided("spec 6")}, wants: []string{"spec 1/2"}},
		{name: "a later admission decided on the other step alone and kept it", seed: []string{kept("spec", 5), toldByTheReleaseBefore, old("criteria", 2), decided("criteria 6")},
			wants: []string{"criteria 2/3", "spec 1/2"}},
		{name: "a later admission kept the other step's, and the gate still shows this one", wants: []string{"criteria 2/3", "spec 1/2"},
			seed: []string{kept("spec", 5), toldByTheReleaseBefore, old("criteria", 2), decided("criteria 6"), decided("spec 6"), gate("approved_version", "1")}},
		{name: "a later admission kept the other step's, and the gate on a basis still shows this one", wants: []string{"criteria 2/3", "spec 1/2"},
			seed: []string{kept("spec", 5), toldByTheReleaseBefore, old("criteria", 2), decided("criteria 6"), decided("spec 6"), gate("approved_version, kept_person_version", "3, 1")}},
		{name: "the gate shows that version of another document", seed: []string{kept("spec", 5), gate("approved_version", "1"), `update design_gates set artifact_id = 'another' where issue = $root`}},
		{name: "the release before told the approval, and no admission decided since", seed: []string{kept("spec", 5), toldByTheReleaseBefore, decided("spec 5")}, wants: []string{"spec 1/2"}},
		{name: "a task names the retired step", names: approval("decisions", 2)},
		{name: "a task names a decision alone", names: `{"decisions":[]}`},
		{name: "a task of another role names it", names: approval("spec", 2), seed: []string{`update claims set role = 'implementer' where token = $token`}},
		{name: "a root of another project", names: approval("spec", 2), seed: []string{old("criteria", 2), `update issues set project = 'OTHER' where key = $root`}},
	} {
		root := fmt.Sprintf("LEGION-%d", 11+i)
		if tc.name == aTaskTakenBack {
			takenBack = root
		}
		token := "legion-legion-" + strings.ToLower(root) + "-architect"
		fill := strings.NewReplacer("$token", "'"+token+"'", "$root", "'"+root+"'")
		execAll(t, st, fmt.Sprintf(`insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
			values ('%s', '%s', 'LEGION', '%s', 'implementing', 6, 5, 'in_progress', '%d', 1)`, root, root, strings.ReplaceAll(tc.name, "'", "''"), i))
		if tc.names != "" {
			execAll(t, st, fmt.Sprintf(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
					launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
					values ('%s', 'legion', '%s', '%s', 'architect', 1, 'ses', '', 'ready', 0, 0, 0, 0, '{}')`, token, root, root),
				fmt.Sprintf(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, kept_decisions)
					values ('%s', 'outbox:77', 'a person approved a version', now(), 5, 'implementing', '%s')`, token, tc.names))
		}
		for _, statement := range tc.seed {
			execAll(t, st, fill.Replace(statement))
		}
		waits := false
		for _, row := range tc.wants {
			want = append(want, root+" "+tc.name+": "+row)
			waits = waits || !strings.HasSuffix(row, held)
		}
		if waits {
			free = append(free, root)
		}
	}
	state := func() []string {
		return rowsAsText(t, st, `select owner.key || ' ' || owner.title || ': ' || kept.step || ' ' || kept.approved_version || '/' || kept.latest_version ||
			coalesce(' held by ' || kept.held_by_delivery, '') from kept_approvals kept join issues owner on owner.key = kept.issue order by owner.key, kept.step`)
	}
	st.startsTheReleaseBefore(t)
	if got := st.startsThisRelease(t); !slices.Equal(got, free) {
		t.Errorf("the roots that are owed an approval no message names are %q, want %q", got, free)
	}
	if got := state(); !slices.Equal(got, want) {
		t.Errorf("the approvals after the takeover are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	both := func() []string {
		return rowsAsText(t, st, `select (to_jsonb(kept) - 'generation')::text from kept_approvals kept union all select to_jsonb(old)::text from readmitted_approvals old order by 1`)
	}
	before := both()
	st.startsThisRelease(t)
	if after := both(); !slices.Equal(after, before) {
		t.Errorf("a second start of this release left\n%s\nwant no change:\n%s", strings.Join(after, "\n"), strings.Join(before, "\n"))
	}
	execAll(t, st, `delete from kept_approvals where issue = '`+takenBack+`'`)
	st.startsThisRelease(t)
	requireApprovals(t, st, "kept_approvals", takenBack, "once this release deleted what the task names and started again")
	st.startsTheReleaseBefore(t)
	st.startsThisRelease(t)
	requireApprovals(t, st, "kept_approvals", takenBack, "once the release before has run", "criteria 2/3"+held)
}
