package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// issueTablesVersion is the version of the migration this file tests,
// 20261222113925_core_issue_tables, which splits each project's obligation table into the tables of
// its issues and keeps the project's outage row.
const issueTablesVersion = 20261222113925

// obligationEntry is the JSON of one entry of an obligation table, as the composed step saves it
// (internal/core/daemon's Entry): a step obligation of subject at episode, joined to the outage item
// outage, 0 none.
func obligationEntry(subject string, episode, outage int64) string {
	return fmt.Sprintf(`{"ID": {"Kind": "step", "Subject": %q, "Episode": %d}, "Owner": "legion-legion-legion-1-architect",
		"Created": 1000, "WorkPoint": 2000, "AlertPoint": 3000, "OutagePoint": 4000, "Deadline": 5000,
		"WorkDue": true, "OwnerTold": true, "Alerted": true, "Outage": %d}`, subject, episode, outage)
}

// obligationID is the JSON of the identity of a step obligation of subject at episode.
func obligationID(subject string, episode int64) string {
	return fmt.Sprintf(`{"Kind": "step", "Subject": %q, "Episode": %d}`, subject, episode)
}

// highestRow is the JSON of a Highest row of a step obligation of subject at episode.
func highestRow(subject string, episode int64) string {
	return fmt.Sprintf(`{"Kind": "step", "Subject": %q, "Episode": %d}`, subject, episode)
}

// jsonText is body as PostgreSQL writes it back as jsonb text, so two documents compare as values.
func jsonText(t *testing.T, store *Store, body string) string {
	t.Helper()
	return rowsAsText(t, store, `select $1::jsonb::text`, body)[0]
}

// The migration 20261222113925_core_issue_tables splits each project table into the tables of its
// issues, and its way back joins them again. The project LEGION's table holds the entries of two
// issues, LEGION-1 and LEGION-2, interleaved, two of them in the open outage item 3, one of each
// issue, and the Highest rows of three issues, LEGION-3's an obligation that ended; the project
// ACME's holds no obligation. The migration gives each issue named by an entry or a Highest row a
// table holding its entries and Highest rows in their order, the project table's counter and now,
// and gives each project the outage row of its open item, its last item, the identities of the
// item's obligations in entry order and its counter; and it drops the project table's now. The way
// back gives back each project table the release before reads, the entries and the Highest rows of
// its issues grouped issue by issue, each in its order, and its now the latest of its issues', 0 for
// ACME, which has none, and removes the issue tables and the version row; nothing else of the
// database changes. The migration again gives back what it gave the first time.
func TestTheIssueTablesMigrationSplitsEachProjectTableAndItsWayBackJoinsThem(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, issueTablesVersion-1)
	const a1, b1, a2, c1 = "LEGION-1/t/1/implementer/1", "LEGION-2/t/1/implementer/1", "LEGION-1/u/1/tester/1", "LEGION-3/t/1/implementer/1"
	legion := `{"Table": {"Entries": [` + obligationEntry(a1, 11, 3) + `, ` + obligationEntry(b1, 12, 3) + `, ` + obligationEntry(a2, 13, 0) + `],
		"Highest": [` + highestRow(a1, 11) + `, ` + highestRow(c1, 5) + `, ` + highestRow(b1, 12) + `, ` + highestRow(a2, 13) + `],
		"Outage": 3, "LastOutage": 3, "LastEffect": 40}, "Issues": null}`
	acme := `{"Table": {"Entries": null, "Highest": null, "Outage": 0, "LastOutage": 2, "LastEffect": 9}, "Issues": null}`
	for _, seed := range []string{
		fmt.Sprintf(`insert into core_obligation_tables (core, project, now, state) values ('workflow', 'LEGION', 5000, '%s'), ('workflow', 'ACME', 7000, '%s')`,
			legion, acme),
		fmt.Sprintf(`insert into core_live_obligations (core, project, issue, generation, kind, subject, episode) values
			('workflow', 'LEGION', 'LEGION-1', 1, 'step', '%s', 11), ('workflow', 'LEGION', 'LEGION-2', 1, 'step', '%s', 12),
			('workflow', 'LEGION', 'LEGION-1', 1, 'step', '%s', 13)`, a1, b1, a2),
		`insert into core_outage_origins (core, project, item, issue) values ('workflow', 'LEGION', 3, 'LEGION-1')`,
	} {
		if _, err := st.Pool().Exec(t.Context(), seed); err != nil {
			t.Fatalf("seed the project tables as the release before left them: %v", err)
		}
	}
	before := databaseState(t, st)

	if applied := migrateThrough(t, st, issueTablesVersion); applied != 1 {
		t.Fatalf("the migration up applied %d migrations, want %d alone", applied, issueTablesVersion)
	}
	issueTables := `select project || ' ' || issue || ' ' || now || ' ' || state::text from core_issue_tables where core = 'workflow' order by project, issue`
	want := []string{
		"LEGION LEGION-1 5000 " + jsonText(t, st, `{"Entries": [`+obligationEntry(a1, 11, 3)+`, `+obligationEntry(a2, 13, 0)+`],
			"Highest": [`+highestRow(a1, 11)+`, `+highestRow(a2, 13)+`], "LastEffect": 40}`),
		"LEGION LEGION-2 5000 " + jsonText(t, st, `{"Entries": [`+obligationEntry(b1, 12, 3)+`], "Highest": [`+highestRow(b1, 12)+`], "LastEffect": 40}`),
		"LEGION LEGION-3 5000 " + jsonText(t, st, `{"Entries": null, "Highest": [`+highestRow(c1, 5)+`], "LastEffect": 40}`),
	}
	if got := rowsAsText(t, st, issueTables); !slices.Equal(got, want) {
		t.Fatalf("the issue tables after the migration are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	outageRows := `select project || ' ' || state::text from core_obligation_tables where core = 'workflow' order by project`
	want = []string{
		"ACME " + jsonText(t, st, `{"Item": 0, "LastItem": 2, "Members": null, "LastEffect": 9}`),
		"LEGION " + jsonText(t, st, `{"Item": 3, "LastItem": 3, "Members": [`+obligationID(a1, 11)+`, `+obligationID(b1, 12)+`], "LastEffect": 40}`),
	}
	if got := rowsAsText(t, st, outageRows); !slices.Equal(got, want) {
		t.Fatalf("the outage rows after the migration are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'core_obligation_tables' and column_name = 'now'`); len(got) != 0 {
		t.Fatalf("core_obligation_tables keeps the column %v after the migration, want no now", got)
	}
	after := databaseState(t, st)

	if err := runWayBack(t, st, wayBackOf(t, issueTablesVersion, "the split of the obligation table per issue")); err != nil {
		t.Fatalf("run the way back of %d: %v", issueTablesVersion, err)
	}
	extra, missing := shapeDiff(databaseState(t, st), before)
	if other := slices.DeleteFunc(append(slices.Clone(extra), missing...), func(line string) bool {
		return strings.HasPrefix(line, "row core_obligation_tables ")
	}); len(other) != 0 {
		t.Fatalf("after the way back the database differs from the one before the migration but in its project tables:\n%s", strings.Join(other, "\n"))
	}
	projectTables := `select project || ' ' || now || ' ' || state::text from core_obligation_tables where core = 'workflow' order by project`
	want = []string{
		"ACME 0 " + jsonText(t, st, acme),
		"LEGION 5000 " + jsonText(t, st, `{"Table": {"Entries": [`+obligationEntry(a1, 11, 3)+`, `+obligationEntry(a2, 13, 0)+`, `+obligationEntry(b1, 12, 3)+`],
			"Highest": [`+highestRow(a1, 11)+`, `+highestRow(a2, 13)+`, `+highestRow(b1, 12)+`, `+highestRow(c1, 5)+`],
			"Outage": 3, "LastOutage": 3, "LastEffect": 40}, "Issues": null}`),
	}
	if got := rowsAsText(t, st, projectTables); !slices.Equal(got, want) {
		t.Fatalf("the project tables after the way back are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if applied := migrateThrough(t, st, issueTablesVersion); applied != 1 {
		t.Fatalf("the migration up again applied %d migrations, want %d alone", applied, issueTablesVersion)
	}
	if extra, missing := shapeDiff(databaseState(t, st), after); len(extra)+len(missing) != 0 {
		t.Fatalf("after the migration up again the database holds\n%s\nit did not after the first, and lacks\n%s",
			strings.Join(extra, "\n"), strings.Join(missing, "\n"))
	}
}

// The way back of 20261222113925_core_issue_tables starts the project table's counter at the
// greatest of the outage row's and every issue table's, so the release before mints above every id
// this release minted: LEGION's outage row counts 42, and its issues' tables 45 and 30, so the
// project table counts 45; and its now is the latest of the issue tables', 200. The control is the
// way back that takes the least of the outage row's counter and the issues' greatest in place of
// the greatest, which gives 42, below an id this release minted, and which the check must report.
func TestTheIssueTablesWayBackStartsTheProjectCounterAboveEveryIssues(t *testing.T) {
	t.Parallel()
	block := wayBackOf(t, issueTablesVersion, "the split of the obligation table per issue")
	const greatest = "greatest((t.state->>'LastEffect')::bigint, "
	if !strings.Contains(block, greatest) {
		t.Fatalf("the way back of %d holds no %q to plant the control's fault in:\n%s", issueTablesVersion, greatest, block)
	}
	// counted is the counter and the now LEGION's project table holds after wayBack.
	counted := func(t *testing.T, wayBack string) []string {
		t.Helper()
		st := emptyStore(t)
		migrateThrough(t, st, issueTablesVersion)
		for _, seed := range []string{
			`insert into core_obligation_tables (core, project, state) values ('workflow', 'LEGION', '{"Item": 0, "LastItem": 1, "Members": null, "LastEffect": 42}')`,
			`insert into core_issue_tables (core, project, issue, now, state) values
				('workflow', 'LEGION', 'LEGION-1', 100, '{"Entries": null, "Highest": null, "LastEffect": 45}'),
				('workflow', 'LEGION', 'LEGION-2', 200, '{"Entries": null, "Highest": null, "LastEffect": 30}')`,
		} {
			if _, err := st.Pool().Exec(t.Context(), seed); err != nil {
				t.Fatalf("seed the tables of LEGION: %v", err)
			}
		}
		if err := runWayBack(t, st, wayBack); err != nil {
			t.Fatalf("run the way back: %v", err)
		}
		return rowsAsText(t, st, `select (state->'Table'->>'LastEffect') || ' ' || now from core_obligation_tables where core = 'workflow' and project = 'LEGION'`)
	}
	want := []string{"45 200"}
	t.Run("the way back", func(t *testing.T) {
		t.Parallel()
		if got := counted(t, block); !slices.Equal(got, want) {
			t.Fatalf("the way back left LEGION's project table counting and at %v; want %v", got, want)
		}
	})
	t.Run("control: a way back that takes the least counter", func(t *testing.T) {
		t.Parallel()
		got := counted(t, strings.Replace(block, greatest, "least((t.state->>'LastEffect')::bigint, ", 1))
		if slices.Equal(got, want) || !slices.Equal(got, []string{"42 200"}) {
			t.Fatalf("the control left LEGION's project table counting and at %v; want 42 200, which the check of %v reports", got, want)
		}
		t.Logf("the check reports the control's project table counting and at %v, not %v", got, want)
	})
}

func TestTheIssueTablesMigrationSplitsTheBackfilledProjectRow(t *testing.T) {
	t.Parallel()
	const highWaterVersion, backfillVersion = 20261222072933, 20261222073043
	for _, tc := range []struct {
		name         string
		backfillLast bool
		want         string
	}{
		{name: "control: backfill after the split leaves the old shape", backfillLast: true, want: "missing/40"},
		{name: "embedded order preserves the counter in the outage row", want: "40/missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := emptyStore(t)
			migrateThrough(t, st, min(backfillVersion, issueTablesVersion)-1)
			execAll(t, st, `insert into core_events (core, subject, key, at, source_at, effects)
				values ('workflow', 'LEGION-1', 'point:LEGION:40', 1, 1, '[]')`)
			if tc.backfillLast {
				applyVersion(t, st, highWaterVersion)
				applyVersion(t, st, issueTablesVersion)
				applyVersion(t, st, backfillVersion)
			} else {
				migrateThrough(t, st, max(backfillVersion, issueTablesVersion))
			}
			got := rowsAsText(t, st, `select coalesce(state->>'LastEffect', 'missing') || '/' ||
				coalesce(state #>> '{Table,LastEffect}', 'missing')
				from core_obligation_tables where core = 'workflow' and project = 'LEGION'`)
			if !slices.Equal(got, []string{tc.want}) {
				t.Fatalf("outage/old project counter = %v, want %s", got, tc.want)
			}
		})
	}
}
