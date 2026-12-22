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

// LEGION's entries and Highest rows are interleaved across issues. The split keeps their
// order within each issue and the project's entry order in Members. The way back groups
// the arrays by issue and takes the highest issue clock, so the second split orders Members
// by issue and gives each issue that clock. ACME and EMPTY have no issues and roll back to 0.
func TestTheIssueTablesMigrationSplitsEachProjectTableAndItsWayBackJoinsThem(t *testing.T) {
	t.Parallel()
	const a1, b1, a2, c1, d1 = "LEGION-1/t/1/implementer/1", "LEGION-2", "LEGION-1/u/1/tester/1",
		"LEGION-3/t/1/implementer/1", "LEGION-4/t/1/reviewer/1"
	entryA1, entryB1, entryA2, entryD1 := obligationEntry(a1, 11, 3), obligationEntry(b1, 12, 3), obligationEntry(a2, 13, 0), obligationEntry(d1, 17, 0)
	highestA1, highestB1, highestA2, highestC1 := highestRow(a1, 11), highestRow(b1, 12), highestRow(a2, 13), highestRow(c1, 5)
	// LEGION-3 has only Highest, and LEGION-4 has only Entries. Neither absent array is [].
	legion := `{"Table": {"Entries": [` + entryA2 + `, ` + entryB1 + `, ` + entryD1 + `, ` + entryA1 + `],
		"Highest": [` + highestA2 + `, ` + highestC1 + `, ` + highestB1 + `, ` + highestA1 + `],
		"Outage": 3, "LastOutage": 3, "LastEffect": 40}, "Issues": null}`
	acme := `{"Table": {"Entries": null, "Highest": null, "Outage": 0, "LastOutage": 2, "LastEffect": 9}, "Issues": null}`

	block := wayBackOf(t, issueTablesVersion, "the split of the obligation table per issue")
	const highestAggregation = `'Highest', (select jsonb_agg(x.h order by i.issue, x.n) from core_issue_tables i,
      jsonb_array_elements(coalesce(nullif(i.state->'Highest', 'null'), '[]')) with ordinality x (h, n)
      where i.core = t.core and i.project = t.project),`
	broken := strings.Replace(block, highestAggregation, "'Highest', null,", 1)
	if broken == block {
		t.Fatal("the way back has no Highest aggregation to remove for the control")
	}
	// The data checks below compare the transformed rows. Compare everything else against
	// snapshots, including the schema, versions and rows the split must not change.
	otherState := func(t *testing.T, st *Store) []string {
		t.Helper()
		return slices.DeleteFunc(databaseState(t, st), func(line string) bool {
			return strings.HasPrefix(line, "row core_obligation_tables ") || strings.HasPrefix(line, "row core_issue_tables ")
		})
	}
	compareOtherState := func(t *testing.T, stage string, got, want []string) {
		t.Helper()
		if extra, missing := shapeDiff(got, want); len(extra)+len(missing) != 0 {
			t.Fatalf("%s, the database also holds %q and lacks %q", stage, extra, missing)
		}
	}
	for _, tc := range []struct {
		name, wayBack string
		dropsHighest  bool
	}{
		{name: "control: way back drops Highest", wayBack: broken, dropsHighest: true},
		{name: "real way back", wayBack: block},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := emptyStore(t)
			migrateThrough(t, st, issueTablesVersion-1)
			execAll(t, st, fmt.Sprintf(`insert into core_obligation_tables (core, project, now, state) values
				('workflow', 'LEGION', 5000, '%s'), ('workflow', 'ACME', 7000, '%s'), ('workflow', 'EMPTY', 8000, '{}')`, legion, acme),
				fmt.Sprintf(`insert into core_live_obligations (core, project, issue, generation, kind, subject, episode) values
					('workflow', 'LEGION', 'LEGION-1', 1, 'step', '%s', 11), ('workflow', 'LEGION', 'LEGION-2', 1, 'step', '%s', 12),
					('workflow', 'LEGION', 'LEGION-1', 1, 'step', '%s', 13), ('workflow', 'LEGION', 'LEGION-4', 1, 'step', '%s', 17)`, a1, b1, a2, d1),
				`insert into core_outage_origins (core, project, item, issue) values ('workflow', 'LEGION', 3, 'LEGION-1')`)
			before := otherState(t, st)

			if applied := migrateThrough(t, st, issueTablesVersion); applied != 1 {
				t.Fatalf("the split applied %d migrations, want %d alone", applied, issueTablesVersion)
			}
			checkSplitRows := func(clock int, members string) {
				t.Helper()
				const issueTables = `select project || ' ' || issue || ' ' || now || ' ' || state::text
					from core_issue_tables where core = 'workflow' order by project, issue`
				wantIssues := []string{
					fmt.Sprintf("LEGION LEGION-1 %d ", clock) + jsonText(t, st, `{"Entries": [`+entryA2+`, `+entryA1+`],
						"Highest": [`+highestA2+`, `+highestA1+`], "LastEffect": 40}`),
					fmt.Sprintf("LEGION LEGION-2 %d ", clock) + jsonText(t, st, `{"Entries": [`+entryB1+`], "Highest": [`+highestB1+`], "LastEffect": 40}`),
					fmt.Sprintf("LEGION LEGION-3 %d ", clock) + jsonText(t, st, `{"Entries": null, "Highest": [`+highestC1+`], "LastEffect": 40}`),
					fmt.Sprintf("LEGION LEGION-4 %d ", clock) + jsonText(t, st, `{"Entries": [`+entryD1+`], "Highest": null, "LastEffect": 40}`),
				}
				gotIssues := rowsAsText(t, st, issueTables)
				if !slices.Equal(gotIssues, wantIssues) {
					t.Fatalf("split issue tables:\n%s\nwant:\n%s", strings.Join(gotIssues, "\n"), strings.Join(wantIssues, "\n"))
				}
				const outageRows = `select project || ' ' || state::text from core_obligation_tables where core = 'workflow' order by project`
				wantOutages := []string{
					"ACME " + jsonText(t, st, `{"Item": 0, "LastItem": 2, "Members": null, "LastEffect": 9}`),
					"EMPTY " + jsonText(t, st, `{"Item": 0, "LastItem": 0, "Members": null, "LastEffect": 0}`),
					"LEGION " + jsonText(t, st, `{"Item": 3, "LastItem": 3, "Members": `+members+`, "LastEffect": 40}`),
				}
				gotOutages := rowsAsText(t, st, outageRows)
				if !slices.Equal(gotOutages, wantOutages) {
					t.Fatalf("split outage rows:\n%s\nwant:\n%s", strings.Join(gotOutages, "\n"), strings.Join(wantOutages, "\n"))
				}
				t.Logf("converted issue tables (clock %d):\n%s\nconverted outage rows:\n%s",
					clock, strings.Join(gotIssues, "\n"), strings.Join(gotOutages, "\n"))
			}
			checkSplitRows(5000, `[`+obligationID(b1, 12)+`, `+obligationID(a1, 11)+`]`)
			if got := rowsAsText(t, st, `select column_name::text from information_schema.columns
				where table_schema = current_schema() and table_name = 'core_obligation_tables' and column_name = 'now'`); len(got) != 0 {
				t.Fatalf("the split left core_obligation_tables.now: %v", got)
			}
			after := otherState(t, st)
			execAll(t, st, `update core_issue_tables set now = case issue when 'LEGION-1' then 6000 when 'LEGION-2' then 9000 else 7000 end
				where core = 'workflow' and project = 'LEGION'`)

			if err := runWayBack(t, st, tc.wayBack); err != nil {
				t.Fatalf("run the way back of %d: %v", issueTablesVersion, err)
			}
			compareOtherState(t, "after the way back", otherState(t, st), before)
			projectRows := func(highest string) []string {
				return []string{
					"ACME 0 " + jsonText(t, st, acme),
					"EMPTY 0 " + jsonText(t, st, `{"Table": {"Entries": null, "Highest": null, "Outage": 0, "LastOutage": 0, "LastEffect": 0}, "Issues": null}`),
					"LEGION 9000 " + jsonText(t, st, `{"Table": {"Entries": [`+entryA2+`, `+entryA1+`, `+entryB1+`, `+entryD1+`],
						"Highest": `+highest+`, "Outage": 3, "LastOutage": 3, "LastEffect": 40}, "Issues": null}`),
				}
			}
			want := projectRows(`[` + highestA2 + `, ` + highestA1 + `, ` + highestB1 + `, ` + highestC1 + `]`)
			got := rowsAsText(t, st, `select project || ' ' || now || ' ' || state::text
				from core_obligation_tables where core = 'workflow' order by project`)
			if tc.dropsHighest {
				if slices.Equal(got, want) || !slices.Equal(got, projectRows("null")) {
					t.Fatalf("the broken way back must differ only by losing LEGION's Highest rows; got:\n%s", strings.Join(got, "\n"))
				}
				t.Log("the project row comparison caught the missing Highest rows")
				return
			}
			if !slices.Equal(got, want) {
				t.Fatalf("project tables after the way back:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}

			if applied := migrateThrough(t, st, issueTablesVersion); applied != 1 {
				t.Fatalf("the second split applied %d migrations, want %d alone", applied, issueTablesVersion)
			}
			checkSplitRows(9000, `[`+obligationID(a1, 11)+`, `+obligationID(b1, 12)+`]`)
			compareOtherState(t, "after the second split", otherState(t, st), after)
		})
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
		{name: "control: backfill after the split leaves the old shape", backfillLast: true, want: `{"Table": {"LastEffect": 40}}`},
		{name: "embedded order preserves the counter in the outage row", want: `{"Item": 0, "LastItem": 0, "Members": null, "LastEffect": 40}`},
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
			got := rowsAsText(t, st, `select project || ' ' || state::text from core_obligation_tables
				where core = 'workflow' order by project`)
			want := []string{"LEGION " + jsonText(t, st, tc.want)}
			if !slices.Equal(got, want) {
				t.Fatalf("backfilled project and state = %q, want %q", got, want)
			}
			t.Logf("backfilled project and state: %s", got[0])
		})
	}
}
