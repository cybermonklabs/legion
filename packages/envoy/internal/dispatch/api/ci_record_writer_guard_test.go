//go:build !race

// The guard is static, as lock_level_test.go's is and for the reason given there: it reads the
// module's source, so the race detector adds nothing to it.

package api

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// ciRecordTables are the tables of Dispatch's CI record and of its CI-lane intake (migration
// 20261219054623_ci_check_runs), which only the intake writes (INFRA-3663, plan-ci-from-events D1, D6).
var ciRecordTables = []string{"ci_check_runs", "ci_event_positions", "ci_event_projections", "ci_event_parked", "ci_event_gaps", "ci_event_held"}

// ciRecordWriters is where a write of each table may stand: the intake's apply and its handlers in
// package cievents write every one of them; the intake's own files in package delivery
// (ci_event_intake*.go) write its position, its parked rows, its gaps and its pending held claims.
// The operator purge command writes gap rows before purging; it never writes the record itself.
// The tables' own migration may write them. Nothing else may.
var ciRecordWriters = []struct {
	path   *regexp.Regexp
	tables []string
}{
	{regexp.MustCompile(`^internal/dispatch/cievents/[^/]+\.go$`), ciRecordTables},
	{regexp.MustCompile(`^internal/dispatch/delivery/ci_event_intake[^/]*\.go$`), []string{"ci_event_positions", "ci_event_parked", "ci_event_gaps", "ci_event_held"}},
	{regexp.MustCompile(`^cmd/dispatch/ci_purge\.go$`), []string{"ci_event_gaps"}},
	{regexp.MustCompile(`^internal/dispatch/store/migrations/20261219054623_ci_check_runs\.(up|down)\.sql$`), ciRecordTables},
}

// ciRecordWrite finds each write in a statement: an insert, an update, a delete, a merge, a copy or
// a truncate, with the table it names (a truncate's whole list of them), each name bare or quoted
// and with or without its schema.
var ciRecordWrite = regexp.MustCompile(`\b(?:insert into|update|delete from|merge into|copy|truncate)\s+(?:(?:table|only)\s+)*` +
	`(` + ciRecordName + `(?:\s*,\s*` + ciRecordName + `)*)`)

// ciRecordName is one table name as a statement spells it: an identifier, quoted or not, after an
// optional schema, quoted or not.
const ciRecordName = `(?:"?public"?\.)?"?[a-z_][a-z0-9_]*"?`

// ciRecordWritesIn is each table of ciRecordTables that statement writes (ciRecordWrite), or the
// table a statement that is nothing but its name stands for, as the identifier a pgx CopyFrom
// takes.
func ciRecordWritesIn(statement string) []string {
	var tables []string
	if slices.Contains(ciRecordTables, statement) {
		return []string{statement}
	}
	for _, match := range ciRecordWrite.FindAllStringSubmatch(statement, -1) {
		for _, name := range strings.Split(match[1], ",") {
			name = strings.ReplaceAll(strings.TrimSpace(name), `"`, "")
			if table := strings.TrimPrefix(name, "public."); slices.Contains(ciRecordTables, table) {
				tables = append(tables, table)
			}
		}
	}
	return tables
}

// TestARepairIsWrittenOnlyThroughTheLane holds Dispatch's CI record to its one writer, the CI-lane
// intake (plan-ci-from-events R1 and D1): a repair or backfill answer reaches the record only as a
// lane message the intake applies, never through a write of its own. It scans every statement of
// every non-test Go file of the module, as TestOnlyTheBrokerInsertsEvents does (string literals and
// chains of literals and package-level constants), and every migration, and refuses each write of a
// table of ciRecordTables that ciRecordWriters does not allow there. Test sources seed these tables
// on purpose and are outside it. So that a scan grown blind does not pass by seeing nothing, it also
// requires a write of each table where its writers stand.
func TestARepairIsWrittenOnlyThroughTheLane(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	type site struct{ path, statement string }
	var sites []site
	for _, source := range sources {
		rel := strings.TrimPrefix(filepath.ToSlash(source.path), moduleRoot+"/")
		for _, statement := range sqlStatements(source.file, constants) {
			sites = append(sites, site{rel, statement})
		}
	}
	migrations, err := filepath.Glob(filepath.Join(moduleRoot, "internal", "dispatch", "store", "migrations", "*.sql"))
	if err != nil || len(migrations) == 0 {
		t.Fatalf("list the migrations: %d files, %v", len(migrations), err)
	}
	for _, path := range migrations {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for line := range strings.Lines(string(text)) {
			if code, _, _ := strings.Cut(line, "--"); strings.TrimSpace(code) != "" {
				lines = append(lines, code)
			}
		}
		statement := sqlWhitespace.ReplaceAllString(strings.ToLower(strings.Join(lines, " ")), " ")
		sites = append(sites, site{strings.TrimPrefix(filepath.ToSlash(path), moduleRoot+"/"), statement})
	}

	seen := map[string]bool{}
	var offences []string
	for _, s := range sites {
		for _, table := range ciRecordWritesIn(s.statement) {
			allowed := false
			for _, writer := range ciRecordWriters {
				if writer.path.MatchString(s.path) && slices.Contains(writer.tables, table) {
					allowed = true
				}
			}
			if !allowed {
				offences = append(offences, s.path+" writes "+table+": "+s.statement)
				continue
			}
			if !strings.HasSuffix(s.path, ".sql") {
				seen[table] = true
			}
		}
	}
	if len(offences) > 0 {
		t.Errorf("only the CI-lane intake writes Dispatch's CI record; the operator purge command also writes "+
			"gap rows before purging. These statements write outside those places:\n\t%s\n"+
			"Publish the answer on the CI lane as a repair message (internal/dispatch/lanerepair) and let the "+
			"intake apply it: a write of its own would skip the order, the claim and the facts the intake keeps.",
			strings.Join(offences, "\n\t"))
	}
	for _, table := range ciRecordTables {
		if !seen[table] {
			t.Errorf("the scan finds no write of %s where its writers stand: if the write moved or was written "+
				"around a value this scan cannot resolve, this guard now passes by seeing nothing", table)
		}
	}
}

// TestTheCIRecordWriterGuardSeesAPlantedWriter is the guard's control: a write it must refuse, in
// each shape it reads, and the writes it must allow.
func TestTheCIRecordWriterGuardSeesAPlantedWriter(t *testing.T) {
	t.Parallel()
	for statement, want := range map[string][]string{
		"update ci_check_runs set gone = true where check_run_id = $1":                                       {"ci_check_runs"},
		"insert into public.ci_event_parked (stream_epoch) values ($1)":                                      {"ci_event_parked"},
		"delete from ci_event_gaps where stream_epoch = $1":                                                  {"ci_event_gaps"},
		"truncate table ci_event_positions, ci_event_projections":                                            {"ci_event_positions", "ci_event_projections"},
		"copy ci_check_runs from stdin":                                                                      {"ci_check_runs"},
		"merge into ci_check_runs using src on false when not matched then insert (check_run_id) values (1)": {"ci_check_runs"},
		`update "ci_check_runs" set gone = true`:                                                             {"ci_check_runs"},
		`insert into public."ci_event_gaps" (stream_epoch) values ($1)`:                                      {"ci_event_gaps"},
		`delete from "public"."ci_event_parked" where stream_epoch = $1`:                                     {"ci_event_parked"},
		`truncate "ci_event_positions", public."ci_event_projections"`:                                       {"ci_event_positions", "ci_event_projections"},
		`merge into "ci_check_runs_archive" using src on false when matched then delete`:                     nil,
		"ci_check_runs": {"ci_check_runs"},
		"select * from ci_check_runs where check_run_id = $1 for update":                           nil,
		"insert into ci_check_runs_archive (x) values (1)":                                         nil,
		"ci_check_runs is the record of check runs":                                                nil,
		"insert into applied_deliveries (delivery_id) values ($1) on conflict do update set x = 1": nil,
	} {
		if got := ciRecordWritesIn(statement); !slices.Equal(got, want) {
			t.Errorf("%q writes %v, want %v", statement, got, want)
		}
	}
}
