// Command mutants runs each wrong build of Verification's cf-want against its named test: it
// applies the mutant's exact replacements (each old text must occur once in its file), runs the
// test, records whether the test failed with its named predicate in the output, and restores the
// files. A mutant is caught only when the test fails and prints the predicate.
package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type replacement struct{ file, old, new string }

type mutant struct {
	name, pkg, test, predicate string
	edits                      []replacement
}

const (
	stmt   = "packages/envoy/internal/dispatch/indexupkeep/statement.go"
	worker = "packages/envoy/internal/dispatch/indexupkeep/worker.go"
	cycle  = "packages/envoy/internal/dispatch/indexupkeep/cycle.go"
	want   = "packages/envoy/internal/dispatch/store/index_upkeep_want.go"
	upkeep = "./internal/dispatch/indexupkeep"
	store  = "./internal/dispatch/store"
)

var mutants = []mutant{
	{"late-horizon-read", upkeep, "TestARebuildRecordsTheHorizonItReadBeforeItsReindex", "want at most", []replacement{{stmt,
		"\tend.took = &took\n",
		"\tvar late string\n\tif b.conn.QueryRow(finishing, \"select pg_snapshot_xmin(pg_current_snapshot())::text\").Scan(&late) == nil {\n\t\tend.horizon, _ = strconv.ParseUint(late, 10, 64)\n\t}\n\tend.took = &took\n"}}},
	{"greatest-horizon", store, "TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs", "two graphs with recorded horizons", []replacement{{want,
		"if i == 0 || *g.horizon < least {", "if i == 0 || *g.horizon > least {"}}},
	{"store-skips-missing-horizon", store, "TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs", "beside a graph the record holds no row of gives the clean horizon", []replacement{
		{want, "\t\tif g.horizon == nil {\n\t\t\treturn 0, false, nil\n\t\t}", "\t\tif g.horizon == nil {\n\t\t\tcontinue\n\t\t}"},
		{want, "if i == 0 || *g.horizon < least {", "if least == 0 || *g.horizon < least {"},
		{want, "for i, g := range graphs {", "for _, g := range graphs {"}}},
	{"oid-alone", store, "TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs", "naming another file node the clean horizon", []replacement{{want,
		"\n\t\tand u.rebuild_filenode = ic.relfilenode", ""}}},
	{"cancel-records-horizon", upkeep, "TestACancelledRebuildKeepsTheIndexsHorizon", "want it unchanged", []replacement{{stmt,
		"case OutcomeCancelled, OutcomeTerminated, OutcomeRestart:\n\t\trecordErr = errors.Join(u.clearRebuildStart(ctx, end.index),",
		"case OutcomeCancelled, OutcomeTerminated, OutcomeRestart:\n\t\trecordErr = errors.Join(u.exec(ctx, \"mutant\", \"update public.index_upkeep set rebuild_horizon = $2::text::xid8 where index_name = $1\", end.index, xidText(end.horizon)), u.clearRebuildStart(ctx, end.index),"}}},
	{"found-always-horizon", upkeep, "TestAFoundRebuildRecordsNoHorizon", "after a found completion the record holds the horizon", []replacement{
		{stmt, "if end.horizon != 0 && (end.outcome == OutcomeCompleted || end.newOID != 0 && end.newOID == oid) {", "if end.horizon != 0 {"},
		{stmt, "if end.outcome == OutcomeCompleted || filenode == end.newFilenode {", "if filenode != 0 {"}}},
	{"found-never-horizon", upkeep, "TestAFoundRebuildRecordsTheHorizonOfTheIndexAPassSawItBuild", "after a found completion of the index a pass saw it build", []replacement{
		{stmt, "if end.horizon != 0 && (end.outcome == OutcomeCompleted || end.newOID != 0 && end.newOID == oid) {", "if end.horizon != 0 && end.outcome == OutcomeCompleted {"}}},
	{"want-ignored", upkeep, "TestAWantGoesBeforeACyclesRebuildAndAlternatesWithIt", "the first pass after the want started", []replacement{{worker,
		"\tif want.table, want.step, err = u.wantedStep(ctx, catalog, indexes); err != nil {\n\t\treturn err\n\t}\n",
		"\tif want.table, want.step, err = u.wantedStep(ctx, catalog, indexes); err != nil {\n\t\treturn err\n\t}\n\twant = candidate{}\n"}}},
	{"want-not-held", upkeep, "TestAWantGoesBeforeACyclesRebuildAndAlternatesWithIt", "as what held the due cycle", []replacement{{worker,
		"if wanted && dueTable != \"\" && dueTable != c.table {", "if wanted && dueTable == \"\\x00\" && dueTable != c.table {"}}},
	{"want-cleared-early", upkeep, "TestAWantGoesBeforeACyclesRebuildAndAlternatesWithIt", "after the first of the wanted table's two rebuilds the wants read", []replacement{
		{cycle, "\t\tif index.Horizon == nil {\n\t\t\treturn 0, false\n\t\t}", "\t\tif index.Horizon == nil {\n\t\t\tcontinue\n\t\t}"},
		{cycle, "if i == 0 || *index.Horizon < horizon {", "if horizon == 0 || *index.Horizon < horizon {"},
		{cycle, "for i, index := range indexes {", "for _, index := range indexes {"}}},
	{"want-before-owed-cleanup", upkeep, "TestAnOwedCleanupGoesBeforeAWant", "the first pass started the cleanups", []replacement{{worker,
		"\t\tcandidates = append(candidates, cycle, want)\n\t} else {\n\t\tcandidates = append(candidates, want, cycle)\n",
		"\t\tcandidates = append([]candidate{cycle, want}, candidates...)\n\t} else {\n\t\tcandidates = append([]candidate{want, cycle}, candidates...)\n"}}},
	{"oldest-cleanup-only", upkeep, "TestEachOwedCleanupGoesFirst", "want the cleanup the later cycle owes alone", []replacement{{worker,
		"for _, c := range u.dueSteps(catalog, tables) {", "for _, c := range u.dueSteps(catalog, tables)[:min(1, len(u.dueSteps(catalog, tables)))] {"}}},
	{"no-turn", upkeep, "TestAStreamOfWantsCannotStarveADueCycle", "did not complete within eight passes", []replacement{{worker,
		"if r.state.cycleTurn || cut.applies {", "if cut.applies {"}}},
	{"alternate-past-half", upkeep, "TestWantsAlternateUntilHalfTheDeadlineThenWait", "past half the deadline the starts are", []replacement{{worker,
		"case CycleTakesEveryTurn(cycle.dueAt, now, deadline):", "case CycleTakesEveryTurn(cycle.dueAt, now, 1000*deadline):"}}},
	{"no-held-line", upkeep, "TestWantsAlternateUntilHalfTheDeadlineThenWait", "the want-held lines are", []replacement{{worker,
		"func (u *Upkeep) holdWant(ctx context.Context, want, cycle candidate, cut wantCut) error {\n",
		"func (u *Upkeep) holdWant(ctx context.Context, want, cycle candidate, cut wantCut) error {\n\tif want.table != \"\\x00\" {\n\t\treturn nil\n\t}\n"}}},
	{"window-from-last-rebuild", upkeep, "TestAWantedRebuildRestartsNoCycle", "after a wanted rebuild that ran past the restart window", []replacement{{worker,
		"StaleCycle(laterOf(*row.lastRebuildAt, otherEnded(name, tables)),", "StaleCycle(laterOf(*row.lastRebuildAt, nil),"}}},
	{"no-running-gate", upkeep, "TestAWantedRebuildRestartsNoCycle", "the pass during the wanted rebuild logged the restarts", []replacement{{worker,
		"if row.lastRebuildAt != nil && !running &&", "if row.lastRebuildAt != nil && (running || !running) &&"}}},
	{"window-counts-own-ends", upkeep, "TestACycleWhoseOwnCleanupIsCancelledStartsAgainPastTheWindow", "after the cycle's own cleanup was cancelled past the window", []replacement{{worker,
		"if name != table && row.statementEndedAt != nil", "if name != \"\\x00\" && row.statementEndedAt != nil"}}},
	{"room-ignores-remainder", upkeep, "TestAWantThatLeavesTheCycleNoRoomWaits", "want the cycle's rebuild", []replacement{{worker,
		"case !WantLeavesRoom(cycle.dueAt, now, deadline, cut.remaining, cut.taken):", "case !WantLeavesRoom(cycle.dueAt, now, deadline, 0, cut.taken):"}}},
	{"no-duration-record", upkeep, "TestARebuildAndACleanupRecordTheirDurations", "after the cycle the record holds the rebuild's duration", []replacement{
		{stmt, "\t\tif end.took != nil && recordErr == nil {\n\t\t\trecordErr = u.exec(ctx, \"record the duration of \"+end.index,", "\t\tif end.took == nil && recordErr == nil {\n\t\t\trecordErr = u.exec(ctx, \"record the duration of \"+end.index,"},
		{stmt, "\t\tif end.took != nil && recordErr == nil {\n\t\t\trecordErr = u.exec(ctx, \"record the duration of \"+end.table+\"'s cleanup\",", "\t\tif end.took == nil && recordErr == nil {\n\t\t\trecordErr = u.exec(ctx, \"record the duration of \"+end.table+\"'s cleanup\","}}},
	{"want-overwrites-refusal", upkeep, "TestARefusedCycleKeepsItsGuardAsWhatHeldIt", "want the disk guard", []replacement{{worker,
		"\t\t\theld = \"\"\n", "\t\t\theld = cycle.table\n"}}},
	{"equal-horizon-serves", upkeep, "TestAWantCommittedAfterTheHorizonReadSurvivesThatRebuild", "want the second want to stand", []replacement{{worker,
		"wanted_xid < $2::text::xid8", "wanted_xid <= $2::text::xid8"}}},
	{"priority-despite-older", upkeep, "TestAWantWaitsForAnOlderTransaction", "two rebuilds of the wanted index record one horizon", []replacement{{worker,
		"if chosen != \"\" || w.xid >= xmin {", "if chosen != \"\" || xmin == 0 {"}}},
	{"want-skips-guards", upkeep, "TestAWantedRebuildTakesTheRebuildGuards", "under the pause the pass started", []replacement{{worker,
		"\tif !admission.Admitted {\n", "\tif !admission.Admitted && step.WantedXID == 0 {\n"}}},
	{"want-takes-baseline", upkeep, "TestAWantedRebuildKeepsTheBaselineOutsideACycle", "want the baseline unchanged", []replacement{{stmt,
		"\tif !due {\n\t\treturn u.recordRebuild(", "\tif !due && end.index == \"\\x00\" {\n\t\treturn u.recordRebuild("}}},
	{"want-locks-table-row", upkeep, "TestAnOpenWantBlocksNoPassWrite", "did not finish within 30 s", []replacement{{want,
		"\t\treturn false, fmt.Errorf(\"want the index upkeep of %s: %w\", table, err)\n\t}\n\treturn true, nil\n",
		"\t\treturn false, fmt.Errorf(\"want the index upkeep of %s: %w\", table, err)\n\t}\n\t_, err = tx.Exec(ctx, \"update public.index_upkeep_tables set held = held where table_name = $1\", table)\n\treturn err == nil, err\n"}}},
}

func main() {
	root, err := os.Getwd()
	if err != nil {
		fail(err)
	}
	only := map[string]bool{}
	for _, name := range os.Args[1:] {
		only[name] = true
	}
	caught, total := 0, 0
	for _, m := range mutants {
		if len(only) > 0 && !only[m.name] {
			continue
		}
		total++
		if run(root, m) {
			caught++
		}
	}
	fmt.Printf("MUTANTS caught %d of %d\n", caught, total)
	if caught != total || total == 0 {
		os.Exit(1)
	}
}

// run applies m, runs its test, restores the files and reports whether m was caught. With
// MUTANTS_COMPILE_ONLY=1 it only compiles the mutated package's test binary and reports whether
// that compiles.
func run(root string, m mutant) bool {
	saved := map[string][]byte{}
	for _, e := range m.edits {
		path := filepath.Join(root, e.file)
		current, err := os.ReadFile(path)
		if err != nil {
			fail(err)
		}
		if _, ok := saved[path]; !ok {
			saved[path] = current
		}
		if n := bytes.Count(current, []byte(e.old)); n != 1 {
			restore(saved)
			fmt.Printf("MUTANT %s: NOT APPLIED, its old text occurs %d times in %s\n", m.name, n, e.file)
			return false
		}
		if err := os.WriteFile(path, bytes.Replace(current, []byte(e.old), []byte(e.new), 1), 0o644); err != nil {
			fail(err)
		}
	}
	defer restore(saved)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	args := []string{"test", "-vet=off", "-count=1", "-p", "1", "-timeout", "14m", "-run", "^" + m.test + "$", m.pkg, "-v"}
	compileOnly := os.Getenv("MUTANTS_COMPILE_ONLY") == "1"
	if compileOnly {
		args = []string{"test", "-vet=off", "-c", "-o", os.DevNull, m.pkg}
	}
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = filepath.Join(root, "packages/envoy")
	out, err := cmd.CombinedOutput()
	if compileOnly {
		fmt.Printf("MUTANT %s: compiles %t\n%s", m.name, err == nil, out)
		return err == nil
	}
	failed := err != nil
	shown := strings.Contains(string(out), m.predicate)
	verdict := "MISSED"
	switch {
	case failed && shown:
		verdict = "CAUGHT"
	case failed:
		verdict = "FAILED ELSEWHERE"
	}
	fmt.Printf("MUTANT %s: %s (test %s, predicate %q)\n", m.name, verdict, m.test, m.predicate)
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, m.predicate) || strings.HasPrefix(strings.TrimSpace(line), "--- ") || strings.HasPrefix(line, "FAIL") ||
			strings.HasPrefix(line, "ok") || strings.Contains(line, ".go:") && strings.Contains(line, "_test.go") {
			fmt.Println("    " + line)
		}
	}
	return verdict == "CAUGHT"
}

func restore(saved map[string][]byte) {
	for path, body := range saved {
		if err := os.WriteFile(path, body, 0o644); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "mutants:", err)
	os.Exit(2)
}
