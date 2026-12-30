//go:build cgo

package main

import (
	"reflect"
	"strings"
	"testing"
)

func TestRollbackColumnReads(t *testing.T) {
	t.Parallel()
	sources := map[string]string{
		"store/columns.go": "package store\nconst fields = `select c.suspended_by, c.step_suspended from `\n",
		"store/reads.go": "package store\nconst read = fields + `claims c where c.token = $1`\n" +
			"const other = `select o.old_column from other o where o.kind = 'unused'`\n" +
			"const all = `select r.* from archive.records r`\n" +
			"// select unused from claims;\n",
		"store/reads_test.go": "package store\nconst testRead = `select unused from claims`\n",
		"record/v36_reads.go": "package record\n" +
			"const planTaskColumns = `plan_tasks.position, plan_tasks.join_reported, plan_tasks.join_return_to`\n" +
			"const planRead = `select ` + planTaskColumns + ` from plan_tasks where issue = $1`\n" +
			"const phaseRead = `select step_task, step_place from phases where issue = $1`\n" +
			"const attemptRead = `select place, starts from step_starts where issue = $1`\n" +
			"const pullRequestRead = `select forward_read from pull_requests where issue = $1`\n",
	}
	for _, tc := range []struct {
		name string
		sql  string
		want []string
	}{
		{
			name: "historical v35.5.0 suspension drops",
			sql:  "alter table public.claims drop column if exists suspended_by, drop step_suspended;",
			want: []string{"public.claims.suspended_by", "public.claims.step_suspended"},
		},
		{
			name: "historical v36.1.1 to main after retained history and GitHub read row migrations",
			sql: `alter table plan_tasks drop column position, drop column join_reported, drop column join_return_to;
alter table phases drop column step_task, drop column step_place;
alter table step_starts drop column place, drop column starts;
alter table pull_requests drop column if exists forward_read;`,
			want: []string{
				"public.plan_tasks.position", "public.plan_tasks.join_reported", "public.plan_tasks.join_return_to",
				"public.phases.step_task", "public.phases.step_place",
				"public.step_starts.place", "public.step_starts.starts", "public.pull_requests.forward_read",
			},
		},
		{
			name: "renames a column",
			sql:  `alter table "claims" rename column "suspended_by" to end_reason;`,
			want: []string{"public.claims.suspended_by"},
		},
		{
			name: "preserves wildcard reads on the correct schema",
			sql:  `alter table public.records drop column data; alter table archive.records drop column data;`,
			want: []string{"archive.records.data"},
		},
		{
			name: "adds columns and ignores SQL inside comments and data",
			sql: "-- alter table claims drop column suspended_by;\n" +
				"alter table claims add column extra text default 'alter table claims drop column step_suspended';",
		},
		{
			name: "ignores an unread column and an identically named column on another table",
			sql:  `alter table claims drop unused, drop old_column; alter table other drop suspended_by;`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changes, err := changesInMigration(tc.sql)
			if err != nil {
				t.Fatal(err)
			}
			reads, err := previousReads(sources, changes)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, change := range changes {
				if reads[change.column] != "" {
					got = append(got, change.column.String())
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("rollback errors = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMalformedMigrationIsAnError(t *testing.T) {
	t.Parallel()
	if _, err := changesInMigration("alter table claims drop column"); err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Fatalf("expected a PostgreSQL syntax error, got %v", err)
	}
}

func TestReleaseAllowances(t *testing.T) {
	t.Parallel()
	const migration = "20261225235301_claim_suspension_removed.up.sql"
	const decision = "dispatch://TEST-1/ask/01234567-89ab-cdef-0123-456789abcdef"
	const entry = `{"migration":"20261225235301_claim_suspension_removed.up.sql","previous":"legion-v35.5.0","candidate":"legion-v36.0.0","decision":"dispatch://TEST-1/ask/01234567-89ab-cdef-0123-456789abcdef"}`
	for _, tc := range []struct {
		name        string
		content     string
		migration   string
		previousRef string
		candidate   string
		want        string
		wantError   bool
	}{
		{"unlisted", `[]`, migration, "refs/tags/legion-v35.5.0", "legion-v36.0.0", "", false},
		{"accepted decision", "[" + entry + "]", migration, "refs/tags/legion-v35.5.0", "legion-v36.0.0", decision, false},
		{"other migration", "[" + entry + "]", "20261225235258_idle_release_removed.up.sql", "refs/tags/legion-v35.5.0", "legion-v36.0.0", "", false},
		{"other previous release", "[" + entry + "]", migration, "refs/tags/legion-v35.4.3", "legion-v36.0.0", "", false},
		{"other candidate release", "[" + entry + "]", migration, "refs/tags/legion-v35.5.0", "legion-v36.0.1", "", false},
		{"missing decision", "[" + strings.Replace(entry, decision, "", 1) + "]", migration, "refs/tags/legion-v35.5.0", "legion-v36.0.0", "", true},
		{"issue link is not a decision", "[" + strings.Replace(entry, decision, "dispatch://TEST-1", 1) + "]", migration, "refs/tags/legion-v35.5.0", "legion-v36.0.0", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accepted, err := parseAllowances([]byte(tc.content))
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "Dispatch decision URL") {
					t.Fatalf("want invalid decision URL error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := accepted.decisionFor(tc.migration, tc.previousRef, tc.candidate); got != tc.want {
				t.Errorf("decision = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAllowanceFieldNamesMustBeExactAndUnique(t *testing.T) {
	t.Parallel()
	const entry = `{"migration":"20261225235301_claim_suspension_removed.up.sql","previous":"legion-v35.5.0","candidate":"legion-v36.0.0","decision":"dispatch://TEST-1/ask/01234567-89ab-cdef-0123-456789abcdef"`
	for _, member := range []string{`"decision":null`, `"Decision":null`, `"migration":null`} {
		if _, err := parseAllowances([]byte("[" + entry + "," + member + "}]")); err == nil ||
			!strings.Contains(err.Error(), "unknown or repeated allowance field") {
			t.Errorf("%s: wanted an unknown or repeated member error, got %v", member, err)
		}
	}
}
