package main

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestTheProofsBudgetFollowsTheMigrationsLongestBound(t *testing.T) {
	fill := func(bound string) string {
		return "set local lock_timeout = '" + bound + "';\nupdate things set kind = 'filled';\n"
	}
	t.Run("ten_seconds", func(t *testing.T) {
		judging := startAdded(t, "20261207180000_fill_at_10s.up.sql", fill("10s"), "")
		judging.awaitProof(t, "things")
		t.Parallel()
		result, _, _, _ := judging.finish(t)
		if !result.Report.passed() {
			t.Errorf("the fill at 10 s does not pass: %+v", result.Report)
		}
		proof := provenRetry(t, result, wantProof{relation: "things", kind: "r", holders: []string{holdAccessExclusive}, phase: phaseSQL, bound: 10 * time.Second,
			logged: milliseconds(pgmigrate.LockTimeout), budget: 40 * time.Second})
		if proof.Retry.Attempts != 3 && os.Getenv(productionBudgetVariable) != "1" {
			t.Errorf("the proof made %d attempts, want 3", proof.Retry.Attempts)
		}
	})
	t.Run("explicit_bound_without_existing_requests", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, sql, bound string
		}{
			{"new_table", "set local lock_timeout = '20s';\ncreate table made (id int);\n", "20s"},
			{"replaced_before_fill", "set local lock_timeout = '20s';\nset local lock_timeout = '500ms';\nupdate things set kind = 'filled';\n", "20s"},
			{"no_relation", "set local lock_timeout = '20s';\nselect 1;\n", "20s"},
			{"new_table_without_bound", "set local lock_timeout = '0';\ncreate table made (id int);\n", "0s"},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				result, _, _, _ := judgeAdded(t, "20261207190000_explicit_bound.up.sql", row.sql, "")
				if result.Report.passed() || len(result.Report.Failures) != 1 {
					t.Fatalf("the explicit bound %s passed %t with failures %q; want one bound refusal", row.bound, result.Report.passed(), result.Report.Failures)
				}
				if slices.ContainsFunc(result.Runs, func(r runResult) bool { return r.Options.ExpectRetries }) {
					t.Error("an explicit refused bound ran a retry proof")
				}
				for _, want := range []string{"lock_timeout", row.bound, "remedy: a lock_timeout of 10s or less"} {
					if !strings.Contains(result.Report.Failures[0], want) {
						t.Errorf("the bound refusal %q does not name %q", result.Report.Failures[0], want)
					}
				}
				if len(result.Runs) != 0 {
					t.Errorf("the refused bound started %d runs, want none", len(result.Runs))
				}
				for _, v := range result.Report.verdicts() {
					if v.Verdict.passed() {
						t.Errorf("the unexercised %s verdict passed: %+v", v.Rule, *v.Verdict)
					}
				}
			})
		}
		t.Run("new_table_at_limit", func(t *testing.T) {
			t.Parallel()
			result, _, _, _ := judgeAdded(t, "20261207190000_explicit_bound.up.sql",
				"set local lock_timeout = '10s';\ncreate table made (id int);\n", "")
			if !result.Report.passed() {
				t.Fatalf("a new table at the allowed bound failed: %+v", result.Report)
			}
			if slices.ContainsFunc(result.Runs, func(r runResult) bool { return r.Options.ExpectRetries }) {
				t.Error("a new table with no existing relation ran a retry proof")
			}
		})
	})
	for _, row := range []struct{ name, sql, bound string }{
		{"twenty_seconds", fill("20s"), "a lock_timeout of 20s"},
		{"no_bound", fill("0"), "a lock_timeout of 0s, which is no bound"},
		{"unknown", "select set_config('lock_timeout', '600ms', true);\nupdate things set kind = 'filled';\n", "an unknown lock_timeout"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			result, _, _, _ := judgeAdded(t, "20261207190000_fill.up.sql", row.sql, "")
			if slices.ContainsFunc(result.Runs, func(r runResult) bool { return r.Options.ExpectRetries }) {
				t.Error("the job ran a retry proof under the refused bound")
			}
			if result.Report.passed() || len(result.Report.Failures) != 1 {
				t.Fatalf("the failures are %q, passed %t; want one, the refused bound", result.Report.Failures, result.Report.passed())
			}
			for _, want := range []string{`"update things set kind = 'filled'`, row.bound, "remedy: a lock_timeout of 10s or less"} {
				if !strings.Contains(result.Report.Failures[0], want) {
					t.Errorf("the refusal %q does not name %s", result.Report.Failures[0], want)
				}
			}
			if len(result.Runs) != 0 {
				t.Errorf("the refused bound started %d runs, want none", len(result.Runs))
			}
			for _, v := range result.Report.verdicts() {
				if v.Verdict.passed() {
					t.Errorf("the unexercised %s verdict passed: %+v", v.Rule, *v.Verdict)
				}
			}
		})
	}
	t.Parallel()
}

func TestSettingAComputedSequenceDefaultDoesNotExecuteIt(t *testing.T) {
	judging := startAdded(t, "20261208160000_change_sequence_default.up.sql", "set local lock_timeout = '200ms';\nalter table things alter column id set default nextval(format('%s','alternate_default_seq')::regclass);\n",
		"create sequence alternate_default_seq;\n")
	t.Parallel()
	ctx := judgingContext(t)
	result, c, applied, added := judging.finish(t)
	if !result.Report.passed() {
		t.Fatal("a stored default was treated as executed")
	}
	if len(result.Selection.Kept) != 1 || result.Selection.Kept[0].Name != "things" {
		t.Errorf("the definition touches %+v, want only things", result.Selection.Kept)
	}
	conn, err := c.server.connect(ctx, applied)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var called bool
	var versions int
	if err := conn.QueryRow(ctx, "select is_called, (select count(*) from "+versionTable+" where version=$1 and applied_at is not null) from alternate_default_seq", added.Version).Scan(&called, &versions); err != nil {
		t.Fatal(err)
	}
	if called || versions != 1 {
		t.Errorf("default definition advanced sequence=%t, complete versions=%d; want false, 1", called, versions)
	}
}
