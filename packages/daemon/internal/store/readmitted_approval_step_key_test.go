package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrationtest"
)

const (
	approvalStepKeyVersion = 20261230125723
	approvalStepKeyRelease = "the release that keeps an approval for each step"

	approvalKeyColumns = `select string_agg(a.attname, ',' order by k.n) from pg_index i
		cross join lateral unnest(i.indkey) with ordinality k(attnum, n)
		join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
		where i.indrelid = 'readmitted_approvals'::regclass and i.indisprimary`
	approvalKeyState = `select 'approval ' || row(issue, step, artifact, approved_version, latest_version, claimed_by, held_by_claim, held_by_delivery)::text from readmitted_approvals
		union all select 'mark ' || source || ' ' || event_id from processed_events
		union all select 'pending ' || claim_token || ' ' || kept_decisions::text from pending_task_deliveries
		union all select 'outbox ' || id || ' ' || payload::text from outbox
		union all select 'version ' || version from schema_version where version >= 20261229143831
		union all select 'key ' || (` + approvalKeyColumns + `) order by 1`
	approvalReleaseBeforesUpsert = `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ('LEGION-1', 'spec', 'artifact-spec', 2, 4) on conflict (issue) do update set step = excluded.step, artifact = excluded.artifact,
		approved_version = excluded.approved_version, latest_version = excluded.latest_version,
		claimed_by = null, held_by_claim = null, held_by_delivery = null`
)

func keptApprovalRowOf(root, step string) string {
	return fmt.Sprintf(`insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version)
		values ('%s', '%s', 'artifact-%s', 2, 3)`, root, step, step)
}

func processedMark(source, event, age string) string {
	return fmt.Sprintf(`insert into processed_events (source, event_id, processed_at) values ('%s', '%s', now() - interval '%s')`, source, event, age)
}

func forgottenApprovalOf(row int, root, step string, run int) []string {
	key := fmt.Sprintf("legion-outbox:%d", row)
	return []string{processedMark("kept-told", key, "1 hour"), processedMark("kept-forgotten-recorded", key, "1 hour"),
		processedMark("kept-forgotten", fmt.Sprintf("%s %s approval %s 2/3 run %d of artifact-%s", key, root, step, run, step), "1 hour")}
}

func publishedKey(row int, suffix, age string) string {
	return processedMark("outbox-notice-published", fmt.Sprintf("legion-outbox:%d%s", row, suffix), age)
}

func namedApproval(step string, approved, latest int) string {
	return fmt.Sprintf(`{"step":"%s","artifact":"artifact-%s","approved":%d,"latest":%d}`, step, step, approved, latest)
}

func pendingTaskNaming(root, kept string) []string {
	token := "legion-legion-" + strings.ToLower(root) + "-architect"
	return []string{fmt.Sprintf(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
			values ('%s', 'legion', '%s', '%s', 'architect', 1, 'ses', '', 'ready', 0, 0, 0, 0, '{}')`, token, root, root),
		fmt.Sprintf(`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase, kept_decisions)
			values ('%s', 'outbox:77', 'a person approved a version', now(), 1, 'implementing', '%s')`, token, kept)}
}

func queuedStartNaming(id int, root, kept string) string {
	return stopMarkOutbox(id, "supervise", root, fmt.Sprintf(`{"op":"start","tree":"%s","role":"architect","generation":5,"kept":%s}`, root, kept))
}

func queuedCatchUpNaming(id int, root, kept string) string {
	return stopMarkOutbox(id, "notice", root, fmt.Sprintf(`{"kind":"catch-up","role":"architect","reason":"r","catch_up":{"generation":5,"kept":%s}}`, kept))
}

func together(groups ...any) []string {
	var statements []string
	for _, group := range groups {
		switch group := group.(type) {
		case string:
			statements = append(statements, group)
		case []string:
			statements = append(statements, group...)
		}
	}
	return statements
}

func approvalStepKeyUpgradeKeepsCustody(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, approvalStepKeyVersion-1)
	execAll(t, store, approvalStepKeyIssues, `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
		values ('LEGION-3', 'LEGION-3', 'LEGION', 'a root whose approval is of the retired step', 'implementing', 5, 5, 'in_progress', 'C', 1),
		('LEGION-4', 'LEGION-4', 'LEGION', 'a root that records no run of its own', 'implementing', 4, 0, 'in_progress', 'D', 1),
		('LEGION-5', 'LEGION-5', 'LEGION', 'a root in a next change of its run', 'implementing', 7, 6, 'in_progress', 'E', 1)`,
		keptApprovalRowOf("LEGION-1", "spec"), keptApprovalRowOf("LEGION-2", "criteria"), keptApprovalRowOf("LEGION-3", "decisions"),
		keptApprovalRowOf("LEGION-4", "spec"), keptApprovalRowOf("LEGION-5", "criteria"),
		queuedCatchUpNaming(12, "LEGION-1", namedApproval("spec", 2, 3)),
		`update readmitted_approvals set claimed_by = 12 where issue = 'LEGION-1'`,
		`update readmitted_approvals set held_by_claim = 'legion-legion-legion-2-architect', held_by_delivery = 'outbox:3' where issue = 'LEGION-2'`)
	const rows = `select row(issue, step, artifact, approved_version, latest_version, claimed_by, held_by_claim, held_by_delivery)::text from readmitted_approvals where step <> 'decisions' order by issue`
	before := rowsAsText(t, store, rows)
	if applied := migrateThrough(t, store, approvalStepKeyVersion); applied != 1 {
		t.Fatalf("migrate through the approval's step key applied %d migrations, want this one", applied)
	}
	if got := rowsAsText(t, store, rows); !reflect.DeepEqual(got, before) {
		t.Fatalf("the approvals after the upgrade = %q, want each as it was with its custody: %q", got, before)
	}
	if got, want := rowsAsText(t, store, approvalKeyColumns), []string{"issue,step"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the key after the upgrade = %v, want %v", got, want)
	}
	if left := rowsAsText(t, store, `select issue from readmitted_approvals where step = 'decisions'`); len(left) != 0 {
		t.Fatalf("approvals of the retired step after the upgrade = %q, want none: they would stop a restored approval of their root on the older key", left)
	}
	if got, want := rowsAsText(t, store, `select event_id from processed_events where source = 'kept-approval-owed' order by event_id`),
		[]string{"LEGION-1 spec 5", "LEGION-2 criteria 5", "LEGION-4 spec 4", "LEGION-5 criteria 6"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the approvals that a run is recorded to owe after the upgrade = %q, want one for each stored approval: %q", got, want)
	}
	execAll(t, store, keptApprovalRowOf("LEGION-1", "criteria"))
	if _, err := store.Pool().Exec(t.Context(), keptApprovalRowOf("LEGION-1", "criteria")); err == nil {
		t.Fatal("a second approval of one step was taken, want the key to refuse it")
	}
	records := record.NewStore()
	change := func(what string, write func(ctx context.Context, tx pgx.Tx) error) {
		if err := Transact(t.Context(), store.Pool(), write); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	criteria := record.KeptApproval{Step: record.DesignStepCriteria, Artifact: "artifact-criteria", Approved: 2, Latest: 3}
	change("owe the criteria's approval again to the root whose row was of the retired step", func(ctx context.Context, tx pgx.Tx) error {
		return records.OweApprovalAgain(ctx, tx, "LEGION-3", criteria)
	})
	if got, want := rowsAsText(t, store, `select step from readmitted_approvals where issue = 'LEGION-3'`), []string{"criteria"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the approvals of the root whose row was of the retired step = %q, want the restored one: %q", got, want)
	}
	change("tell the approval stored before the upgrade, then keep and tell the other step's in the same run", func(ctx context.Context, tx pgx.Tx) error {
		spec := record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 2, Latest: 3}
		root, err := records.Issue(ctx, tx, "LEGION-5")
		if err != nil {
			return err
		}
		if _, err := records.ForgetKeptDecisions(ctx, tx, root.Key, record.KeptDecisions{KeptApproval: criteria}, 0); err != nil {
			return err
		}
		if err := records.KeepReadmittedApproval(ctx, tx, root.Key, spec); err != nil {
			return err
		}
		if err := record.MarkApprovalsOwed(ctx, tx, records, *root); err != nil {
			return err
		}
		_, err = records.ForgetKeptDecisions(ctx, tx, root.Key, record.KeptDecisions{KeptApproval: spec}, 0)
		return err
	})
	if left := rowsAsText(t, store, `select step from readmitted_approvals where issue = 'LEGION-5'`); len(left) != 0 {
		t.Fatalf("the approvals of the root that was told both = %q, want none", left)
	}
	execAll(t, store, `delete from readmitted_approvals where issue in ('LEGION-1', 'LEGION-2')`)
	_, err := store.Pool().Exec(t.Context(), migrationtest.WaysBackAsOne(t, approvalStepKeyVersion, keptForgottenVersion))
	refusedNaming(t, "both ways back, where the approval of one step was stored before the upgrade and both were told since", err,
		[]string{"LEGION-5", "criteria", "spec"})
}

func approvalStepKeyUpgradeGivesATaskWhatItNames(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, approvalStepKeyVersion-1)
	var want, owed []string
	for i, tc := range []struct {
		name  string
		kept  string
		seed  []string
		wants []string
	}{
		{"the task was taken back", namedApproval("criteria", 2, 3), nil, []string{"criteria artifact-criteria 2/3 held"}},
		{"it names neither a step nor a document", `{"approved":2,"latest":3}`, nil, []string{"spec  2/3 held"}},
		{"its turn began", namedApproval("spec", 2, 3), []string{`update pending_task_deliveries set confirmed_at = now() where claim_token = $token`}, nil},
		{"the admission of its own run decided", namedApproval("spec", 2, 3), []string{`insert into processed_events (source, event_id) values ('kept-approval-decided', $root || ' spec 5')`},
			[]string{"spec artifact-spec 2/3 held"}},
		{"a later admission decided", namedApproval("spec", 2, 3), []string{`insert into processed_events (source, event_id) values ('kept-approval-decided', $root || ' spec 6')`}, nil},
		{"a later admission decided on the other step", namedApproval("spec", 2, 3), []string{`insert into processed_events (source, event_id) values ('kept-approval-decided', $root || ' criteria 6')`},
			[]string{"spec artifact-spec 2/3 held"}},
		{"a task launch took it over", namedApproval("spec", 2, 3), []string{`update pending_task_deliveries set generation = 0 where claim_token = $token`}, nil},
		{"the step has a row", namedApproval("spec", 1, 3), []string{`insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version) values ($root, 'spec', 'artifact-spec', 2, 3)`},
			[]string{"spec artifact-spec 2/3"}},
		{"the other step has a row", namedApproval("spec", 2, 3), []string{`insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version) values ($root, 'criteria', 'artifact-criteria', 2, 3)`},
			[]string{"criteria artifact-criteria 2/3", "spec artifact-spec 2/3 held"}},
		{"it names the retired step", namedApproval("decisions", 2, 3), nil, nil},
		{"it names a decision alone", `{"decisions":[]}`, nil, nil},
		{"it is of another role", namedApproval("spec", 2, 3), []string{`update claims set role = 'implementer' where token = $token`}, nil},
	} {
		root := fmt.Sprintf("LEGION-%d", 11+i)
		fill := strings.NewReplacer("$token", "'legion-legion-"+strings.ToLower(root)+"-architect'", "$root", "'"+root+"'")
		execAll(t, store, fmt.Sprintf(`insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
			values ('%s', '%s', 'LEGION', '%s', 'implementing', 6, 5, 'in_progress', '%d', 1)`, root, root, tc.name, i))
		execAll(t, store, pendingTaskNaming(root, tc.kept)...)
		execAll(t, store, fill.Replace(`update pending_task_deliveries set generation = 5 where claim_token = $token`))
		for _, statement := range tc.seed {
			execAll(t, store, fill.Replace(statement))
		}
		for _, row := range tc.wants {
			want = append(want, root+" "+tc.name+": "+row)
			owed = append(owed, root+" "+strings.Fields(row)[0]+" 5")
		}
	}
	if applied := migrateThrough(t, store, approvalStepKeyVersion); applied != 1 {
		t.Fatalf("migrate through the approval's step key applied %d migrations, want this one", applied)
	}
	if got := rowsAsText(t, store, `select owner.key || ' ' || owner.title || ': ' || kept.step || ' ' || kept.artifact || ' ' || kept.approved_version || '/' || kept.latest_version ||
		case when kept.held_by_claim is null then '' when kept.held_by_delivery = 'outbox:77' and kept.held_by_claim = 'legion-legion-' || lower(owner.key) || '-architect' then ' held' else ' held by another' end
		from readmitted_approvals kept join issues owner on owner.key = kept.issue order by owner.key, kept.step`); !reflect.DeepEqual(got, want) {
		t.Errorf("the approvals after the upgrade are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := rowsAsText(t, store, `select event_id from processed_events where source = 'kept-approval-owed' order by event_id`); !reflect.DeepEqual(got, owed) {
		t.Errorf("the approvals that a run is recorded to owe after the upgrade = %q, want one for each row: %q", got, owed)
	}
}

func bothWaysBackRunAsOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seed    []string
		refused []string
	}{
		{name: "the present run owed one step", seed: together(keptApprovalRowOf("LEGION-1", "spec"), processedMark("kept-approval-owed", "LEGION-1 spec 5", "1 hour"))},
		{name: "an earlier run owed both steps", seed: together(processedMark("kept-approval-owed", "LEGION-1 criteria 4", "30 days"),
			processedMark("kept-approval-owed", "LEGION-1 spec 4", "30 days"), processedMark("kept-approval-owed", "LEGION-1 spec 5", "1 hour"))},
		{name: "the present run owed both steps, and each was read 30 days ago", seed: together(processedMark("kept-approval-owed", "LEGION-1 criteria 5", "30 days"),
			processedMark("kept-approval-owed", "LEGION-1 spec 5", "30 days")), refused: []string{"LEGION-1", "criteria", "spec"}},
		{name: "the present run owed both steps, and one is stored", seed: together(keptApprovalRowOf("LEGION-1", "spec"),
			processedMark("kept-approval-owed", "LEGION-1 criteria 5", "30 days"), processedMark("kept-approval-owed", "LEGION-1 spec 5", "30 days")),
			refused: []string{"LEGION-1", "criteria", "spec"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := emptyStore(t)
			migrateThrough(t, store, approvalStepKeyVersion)
			execAll(t, store, approvalStepKeyIssues)
			execAll(t, store, tc.seed...)
			before := rowsAsText(t, store, approvalKeyState)
			_, err := store.Pool().Exec(t.Context(), migrationtest.WaysBackAsOne(t, approvalStepKeyVersion, keptForgottenVersion))
			if len(tc.refused) == 0 {
				if err != nil {
					t.Fatalf("both ways back = %v, want them to run", err)
				}
				if got, want := rowsAsText(t, store, approvalKeyColumns), []string{"issue"}; !reflect.DeepEqual(got, want) {
					t.Fatalf("the key after both ways back = %v, want %v", got, want)
				}
				return
			}
			refusedNaming(t, "both ways back", err, tc.refused)
			if got := rowsAsText(t, store, approvalKeyState); !reflect.DeepEqual(got, before) {
				t.Fatalf("the store after the refusal = %q, want it unchanged by either way back: %q", got, before)
			}
			execAll(t, store, wayBackOf(t, approvalStepKeyVersion, approvalStepKeyRelease))
			if left := rowsAsText(t, store, `select event_id from processed_events where source = 'kept-approval-owed'`); len(left) < 2 {
				t.Fatalf("the records after the ordinary way back = %q, want both kept for the way back of the release before", left)
			}
		})
	}
}

func refusedNaming(t *testing.T, what string, err error, names []string) {
	t.Helper()
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != "P0001" {
		t.Fatalf("%s = %v, want a refusal by its own check", what, err)
	}
	for _, name := range names {
		if !strings.Contains(refusal.Message, name) {
			t.Errorf("the refusal %q does not name %s", refusal.Message, name)
		}
	}
}

const approvalStepKeyIssues = `insert into issues (key, tree, project, title, phase, generation, tree_generation, status, rank, last_dispatch_seq)
	values ('LEGION-1', 'LEGION-1', 'LEGION', 'a root', 'implementing', 5, 5, 'in_progress', 'A', 1),
	('LEGION-2', 'LEGION-2', 'LEGION', 'another root', 'implementing', 5, 5, 'in_progress', 'B', 1)`

func TestBothApprovalStepsAndTheirWayBackKeepWhatIsOwed(t *testing.T) {
	t.Parallel()
	t.Run("the upgrade keeps each row and its custody", approvalStepKeyUpgradeKeepsCustody)
	t.Run("the upgrade gives a task the approval that it names", approvalStepKeyUpgradeGivesATaskWhatItNames)
	t.Run("a task holds and tells the approval of its own step", aTaskHoldsAndTellsTheApprovalOfItsOwnStep)
	t.Run("a task does not tell what the task before it held", aTaskOfOneStepDoesNotTellTheApprovalThatTheTaskBeforeItHeld)
	t.Run("a task leaves the approval of a document it does not name", aTaskLeavesTheApprovalOfADocumentItDoesNotName)
	t.Run("a message of one step leaves the other step", anApprovalOfOneStepLeavesTheOtherSteps)
	t.Run("a hold is of one task and one approval", aHoldIsOfOneTaskAndOneApproval)
	t.Run("both ways back run as one, or neither does", bothWaysBackRunAsOne)
	criteria, spec := keptApprovalRowOf("LEGION-1", "criteria"), keptApprovalRowOf("LEGION-1", "spec")
	toldCriteria, toldSpec := forgottenApprovalOf(1, "LEGION-1", "criteria", 5), forgottenApprovalOf(12, "LEGION-1", "spec", 5)
	toldInTheRunBefore := forgottenApprovalOf(1, "LEGION-1", "criteria", 4)
	held := func(delivery string) string {
		return fmt.Sprintf(`update readmitted_approvals set held_by_claim = 'legion-legion-legion-1-architect', held_by_delivery = '%s'`, delivery)
	}
	timed := func(row int, age string) string { return publishedKey(row, ":1798557368012786", age) }
	for _, tc := range []struct {
		name    string
		seed    []string
		refused []string
	}{
		{name: "one step", seed: together(spec)},
		{name: "one step of each of two roots", seed: together(spec, keptApprovalRowOf("LEGION-2", "criteria"))},
		{name: "two rows", seed: together(criteria, spec), refused: []string{"LEGION-1", "criteria", "spec"}},
		{name: "two rows, one held and one claimed", seed: together(criteria, spec,
			queuedCatchUpNaming(9, "LEGION-1", namedApproval("criteria", 2, 3)),
			`update readmitted_approvals set claimed_by = 9 where step = 'criteria'`,
			`update readmitted_approvals set held_by_claim = 'legion-legion-legion-1-architect', held_by_delivery = 'outbox:3' where step = 'spec'`),
			refused: []string{"LEGION-1", "criteria", "spec"}},
		{name: "a row and a told approval", seed: together(spec, toldCriteria, timed(1, "6 days 23 hours")), refused: []string{"LEGION-1", "criteria", "legion-outbox:1"}},
		{name: "a row and a told approval of a root that is done", seed: together(spec, toldCriteria, timed(1, "1 hour"),
			`update issues set status = 'done', phase = 'done' where key = 'LEGION-1'`), refused: []string{"LEGION-1", "criteria", "legion-outbox:1"}},
		{name: "two told approvals and no row", seed: together(toldCriteria, toldSpec, timed(1, "1 hour"), timed(12, "1 hour")),
			refused: []string{"LEGION-1", "legion-outbox:1", "legion-outbox:12"}},
		{name: "a row and a told approval of the same step", seed: together(spec, forgottenApprovalOf(1, "LEGION-1", "spec", 5), timed(1, "1 hour"))},
		{name: "a row and a told approval of another root", seed: together(spec, forgottenApprovalOf(1, "LEGION-2", "criteria", 5), timed(1, "1 hour"))},
		{name: "the told approval's message ended unread", seed: together(spec, toldCriteria, timed(1, "1 hour"), processedMark("kept-unread", "legion-outbox:1", "1 minute"))},
		{name: "an earlier run was told a step, and no admission decided on it since", seed: together(spec, toldInTheRunBefore, timed(1, "1 hour")),
			refused: []string{"LEGION-1", "criteria", "legion-outbox:1"}},
		{name: "an admission decided on the told step since", seed: together(spec, toldInTheRunBefore, timed(1, "1 hour"),
			processedMark("kept-approval-decided", "LEGION-1 criteria 5", "1 minute"))},
		{name: "an admission decided on the other step since", seed: together(spec, toldInTheRunBefore, timed(1, "1 hour"),
			processedMark("kept-approval-decided", "LEGION-1 spec 5", "1 minute")), refused: []string{"legion-outbox:1"}},
		{name: "the admission of the message's own run decided", seed: together(spec, toldCriteria, timed(1, "1 hour"),
			processedMark("kept-approval-decided", "LEGION-1 criteria 5", "2 hours")), refused: []string{"legion-outbox:1"}},
		{name: "the publication's key is no longer kept", seed: together(spec, toldCriteria, timed(1, "7 days 1 hour"))},
		{name: "a later attempt's key is still kept", seed: together(spec, toldCriteria, timed(1, "8 days"),
			publishedKey(1, ":1798557368012786:r1", "1 hour")), refused: []string{"legion-outbox:1"}},
		{name: "only the key of row 12 is kept, and the message is of row 1", seed: together(spec, toldCriteria, timed(12, "1 hour"))},
		{name: "a bare key has no age limit", seed: together(spec, toldCriteria, publishedKey(1, "", "30 days")), refused: []string{"legion-outbox:1"}},
		{name: "a message that an earlier release told, with a row", seed: together(spec, processedMark("kept-told", "legion-outbox:1", "1 hour"), timed(1, "1 hour"))},
		{name: "a pending task names the other step at the same versions", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("criteria", 2, 3))),
			refused: []string{"LEGION-1", "criteria", "outbox:77"}},
		{name: "a queued start names the other step at the same versions", seed: together(spec, queuedStartNaming(81, "LEGION-1", namedApproval("criteria", 2, 3))),
			refused: []string{"LEGION-1", "criteria", "81"}},
		{name: "a queued catch-up names the other step at the same versions", seed: together(spec, queuedCatchUpNaming(82, "LEGION-1", namedApproval("criteria", 2, 3))),
			refused: []string{"LEGION-1", "criteria", "82"}},
		{name: "a pending task names another document of the same step", seed: together(spec, pendingTaskNaming("LEGION-1",
			`{"step":"spec","artifact":"artifact-replaced","approved":2,"latest":3}`)), refused: []string{"LEGION-1", "artifact-replaced", "outbox:77"}},
		{name: "a pending task names the stored approval itself", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("spec", 2, 3)))},
		{name: "a task whose turn began names an approval that is stored no more", seed: together(pendingTaskNaming("LEGION-1", namedApproval("spec", 2, 3)),
			`update pending_task_deliveries set confirmed_at = now()`)},
		{name: "a pending task names no document, and the stored approval has one", seed: together(spec, pendingTaskNaming("LEGION-1", `{"approved":2,"latest":3}`)),
			refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a pending task names a document, and the stored approval has none", seed: together(spec, `update readmitted_approvals set artifact = ''`,
			pendingTaskNaming("LEGION-1", namedApproval("spec", 2, 3))), refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a pending task and the stored approval are both of a release before the steps and documents", seed: together(spec,
			`update readmitted_approvals set artifact = ''`, pendingTaskNaming("LEGION-1", `{"approved":2,"latest":3}`))},
		{name: "a pending task of that release, and the stored approval is the criteria's", seed: together(criteria,
			`update readmitted_approvals set artifact = ''`, pendingTaskNaming("LEGION-1", `{"approved":2,"latest":3}`)), refused: []string{"LEGION-1", "criteria", "outbox:77"}},
		{name: "a confirmed task names the other step at the versions of a told approval", seed: together(toldSpec, timed(12, "1 hour"),
			pendingTaskNaming("LEGION-1", namedApproval("criteria", 2, 3)), `update pending_task_deliveries set confirmed_at = now()`),
			refused: []string{"LEGION-1", "criteria", "legion-outbox:12", "outbox:77"}},
		{name: "a pending task names another document of a told step", seed: together(toldSpec, timed(12, "1 hour"), pendingTaskNaming("LEGION-1",
			`{"step":"spec","artifact":"artifact-replaced","approved":2,"latest":3}`)), refused: []string{"LEGION-1", "artifact-replaced", "outbox:77"}},
		{name: "a pending task names the told approval itself", seed: together(toldSpec, timed(12, "1 hour"), pendingTaskNaming("LEGION-1", namedApproval("spec", 2, 3)))},
		{name: "a pending task names the other step at other versions than a told approval", seed: together(toldSpec, timed(12, "1 hour"),
			pendingTaskNaming("LEGION-1", namedApproval("criteria", 4, 6)))},
		{name: "a pending task names the other step at the versions of a told approval that cannot come back", seed: together(toldSpec, timed(12, "7 days 1 hour"),
			pendingTaskNaming("LEGION-1", namedApproval("criteria", 2, 3)))},
		{name: "a pending task names the other step at other versions", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("criteria", 4, 6)))},
		{name: "a task holds the approval and names it", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("spec", 2, 3)), held("outbox:77"))},
		{name: "a task of a release before the steps and documents holds the approval and names it", seed: together(spec, `update readmitted_approvals set artifact = ''`,
			pendingTaskNaming("LEGION-1", `{"approved":2,"latest":3}`), held("outbox:77"))},
		{name: "a task that a task launch took over holds the approval and names it", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("spec", 2, 3)),
			held("outbox:77"), `update pending_task_deliveries set generation = 0`), refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a task holds the approval and names a decision alone", seed: together(spec, pendingTaskNaming("LEGION-1", `{"decisions":[{"ref":"dispatch://LEGION-1/ask/1"}]}`),
			held("outbox:77")), refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a task holds the approval and names nothing", seed: together(spec, pendingTaskNaming("LEGION-1", `{}`), held("outbox:77")),
			refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a task holds the approval and names the other step at other versions", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("criteria", 4, 6)),
			held("outbox:77")), refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a task holds the approval and names another document at other versions", seed: together(spec, pendingTaskNaming("LEGION-1",
			`{"step":"spec","artifact":"artifact-replaced","approved":4,"latest":6}`), held("outbox:77")), refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a task holds the approval and names an older approval of its document", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("spec", 1, 3)),
			held("outbox:77")), refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a task holds the approval and names it below another latest version", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("spec", 2, 4)),
			held("outbox:77")), refused: []string{"LEGION-1", "artifact-spec", "outbox:77"}},
		{name: "a task that is gone holds the approval", seed: together(spec, pendingTaskNaming("LEGION-1", namedApproval("spec", 2, 3)), held("outbox:76")),
			refused: []string{"LEGION-1", "artifact-spec", "outbox:76"}},
		{name: "a pending task of another root names the other step", seed: together(spec, pendingTaskNaming("LEGION-2", namedApproval("criteria", 2, 3)))},
	} {
		t.Run("the way back: "+tc.name, func(t *testing.T) {
			t.Parallel()
			store := emptyStore(t)
			migrateThrough(t, store, approvalStepKeyVersion)
			execAll(t, store, approvalStepKeyIssues)
			execAll(t, store, tc.seed...)
			before := rowsAsText(t, store, approvalKeyState)
			_, err := store.Pool().Exec(t.Context(), wayBackOf(t, approvalStepKeyVersion, approvalStepKeyRelease))
			if len(tc.refused) > 0 {
				refusedNaming(t, "the way back", err, tc.refused)
				if got := rowsAsText(t, store, approvalKeyState); !reflect.DeepEqual(got, before) {
					t.Fatalf("the store after the refusal = %q, want it unchanged: %q", got, before)
				}
				return
			}
			if err != nil {
				t.Fatalf("the way back = %v, want it to run", err)
			}
			if got, want := rowsAsText(t, store, approvalKeyColumns), []string{"issue"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the key after the way back = %v, want %v", got, want)
			}
			execAll(t, store, approvalReleaseBeforesUpsert, wayBackOf(t, approvalStepKeyVersion, approvalStepKeyRelease))
			if applied := migrateThrough(t, store, approvalStepKeyVersion); applied != 1 {
				t.Fatalf("the roll forward applied %d migrations, want this one", applied)
			}
			if got, want := rowsAsText(t, store, approvalKeyColumns), []string{"issue,step"}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the key after the roll forward = %v, want %v", got, want)
			}
		})
	}
}
