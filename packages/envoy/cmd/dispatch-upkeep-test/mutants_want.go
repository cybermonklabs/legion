package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The files cf-want's wrong builds change beside those of mutants.go, relative to
// packages/envoy/internal.
const (
	upkeepRecord = "dispatch/indexupkeep/record.go"
	storeWant    = "dispatch/store/index_upkeep_want.go"
)

// The packages, relative to packages/envoy, whose tests judge cf-want's wrong builds.
const (
	upkeepPackage = "./internal/dispatch/indexupkeep"
	storePackage  = "./internal/dispatch/store"
)

// wantWrongBuild is one wrong build of cf-want and the Go test that must fail on it: test of
// package pkg, whose output holds predicate. A subtest's predicate is its own "--- FAIL:" line.
type wantWrongBuild struct {
	wrongBuild
	pkg, test, predicate string
}

// wantWrongBuilds are cf-want's wrong builds, each named as Verification's negative control names
// it; --mode want-mutants runs each one's test against its overlay.
var wantWrongBuilds = []wantWrongBuild{
	// The horizon is read after the REINDEX, not before it.
	{wrongBuild{"late-horizon-read", []substitution{{upkeepStatement,
		"\tend.took = &took\n",
		"\tvar late string\n\tif b.conn.QueryRow(finishing, \"select pg_snapshot_xmin(pg_current_snapshot())::text\").Scan(&late) == nil {\n\t\tend.horizon, _ = strconv.ParseUint(late, 10, 64)\n\t}\n\tend.took = &took\n"}}},
		upkeepPackage, "TestARebuildRecordsTheHorizonItReadBeforeItsReindex", "want at most"},
	// The clean horizon is the greatest of the graphs' horizons.
	{wrongBuild{"greatest-horizon", []substitution{{storeWant,
		"if i == 0 || *g.horizon < least {", "if i == 0 || *g.horizon > least {"}}},
		storePackage, "TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs", "two graphs with recorded horizons"},
	// The clean horizon skips a graph with no horizon or no record row.
	{wrongBuild{"store-skips-missing-horizon", []substitution{
		{storeWant, "\t\tif g.horizon == nil {\n\t\t\treturn 0, false, nil\n\t\t}", "\t\tif g.horizon == nil {\n\t\t\tcontinue\n\t\t}"},
		{storeWant, "if i == 0 || *g.horizon < least {", "if least == 0 || *g.horizon < least {"},
		{storeWant, "for i, g := range graphs {", "for _, g := range graphs {"}}},
		storePackage, "TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs", "beside a graph the record holds no row of gives the clean horizon"},
	// A horizon matches its index by OID alone.
	{wrongBuild{"oid-alone", []substitution{{storeWant, "\n\t\tand u.rebuild_filenode = ic.relfilenode", ""}}},
		storePackage, "TestTheCleanHorizonIsTheLeastHorizonOfTheTablesGraphs", "naming another file node the clean horizon"},
	// A cancelled rebuild records the horizon its start read.
	{wrongBuild{"cancel-records-horizon", []substitution{{upkeepStatement,
		"\t\trecordErr = u.hold(ctx, end.table, \"cancelled\", time.Now(), &end.started,\n\t\t\tmap[string]any{\"statement\": StatementRebuild, \"index\": end.index, \"outcome\": end.outcome})\n",
		"\t\trecordErr = errors.Join(u.exec(ctx, \"mutant\", \"update public.index_upkeep set rebuild_horizon = $2::text::xid8 where index_name = $1\", end.index, xidText(end.horizon)), u.hold(ctx, end.table, \"cancelled\", time.Now(), &end.started,\n\t\t\tmap[string]any{\"statement\": StatementRebuild, \"index\": end.index, \"outcome\": end.outcome}))\n"}}},
		upkeepPackage, "TestACancelledRebuildKeepsTheIndexsHorizon", "want it unchanged"},
	// Every found completion records the horizon its start read.
	{wrongBuild{"found-always-horizon", []substitution{
		{upkeepStatement, "if end.horizon != 0 && (end.outcome == OutcomeCompleted || end.newOID != 0 && end.newOID == oid) {", "if end.horizon != 0 {"},
		{upkeepStatement, "if end.outcome == OutcomeCompleted || filenode == end.newFilenode {", "if filenode != 0 {"}}},
		upkeepPackage, "TestAFoundRebuildRecordsNoHorizon", "after a found completion the record holds the horizon"},
	// No found completion records a horizon.
	{wrongBuild{"found-never-horizon", []substitution{{upkeepStatement,
		"if end.horizon != 0 && (end.outcome == OutcomeCompleted || end.newOID != 0 && end.newOID == oid) {",
		"if end.horizon != 0 && end.outcome == OutcomeCompleted {"}}},
		upkeepPackage, "TestAFoundRebuildRecordsTheHorizonOfTheIndexAPassSawItBuild", "after a found completion of the index a pass saw it build"},
	// A want gives no rebuild priority.
	{wrongBuild{"want-ignored", []substitution{{upkeepWorker,
		"\tif want.table, want.step, err = u.wantedStep(ctx, catalog, indexes); err != nil {\n\t\treturn err\n\t}\n",
		"\tif want.table, want.step, err = u.wantedStep(ctx, catalog, indexes); err != nil {\n\t\treturn err\n\t}\n\twant = candidate{}\n"}}},
		upkeepPackage, "TestAWantGoesBeforeACyclesRebuildAndAlternatesWithIt", "the first pass after the want started"},
	// A wanted rebuild records no hold of the due cycle.
	{wrongBuild{"want-not-held", []substitution{{upkeepWorker,
		"if wanted && dueTable != \"\" && dueTable != c.table {", "if wanted && dueTable == \"\\x00\" && dueTable != c.table {"}}},
		upkeepPackage, "TestAWantGoesBeforeACyclesRebuildAndAlternatesWithIt", "as what held the due cycle"},
	// The clean horizon skips a graph with no horizon, so the want is deleted early.
	{wrongBuild{"want-cleared-early", []substitution{
		{upkeepCycle, "\t\tif index.Horizon == nil {\n\t\t\treturn 0, false\n\t\t}", "\t\tif index.Horizon == nil {\n\t\t\tcontinue\n\t\t}"},
		{upkeepCycle, "if i == 0 || *index.Horizon < horizon {", "if horizon == 0 || *index.Horizon < horizon {"},
		{upkeepCycle, "for i, index := range indexes {", "for _, index := range indexes {"}}},
		upkeepPackage, "TestAWantGoesBeforeACyclesRebuildAndAlternatesWithIt", "after the first of the wanted table's two rebuilds the wants read"},
	// A want goes before an owed cleanup.
	{wrongBuild{"want-before-owed-cleanup", []substitution{{upkeepWorker,
		"\t\tcandidates = append(candidates, cycle, want)\n\t} else {\n\t\tcandidates = append(candidates, want, cycle)\n",
		"\t\tcandidates = append([]candidate{cycle, want}, candidates...)\n\t} else {\n\t\tcandidates = append([]candidate{want, cycle}, candidates...)\n"}}},
		upkeepPackage, "TestAnOwedCleanupGoesBeforeAWant", "the first pass started the cleanups"},
	// Only the cycle due longest has its owed cleanup tried.
	{wrongBuild{"oldest-cleanup-only", []substitution{{upkeepWorker,
		"for _, c := range u.dueSteps(catalog, tables) {", "for _, c := range u.dueSteps(catalog, tables)[:min(1, len(u.dueSteps(catalog, tables)))] {"}}},
		upkeepPackage, "TestEachOwedCleanupGoesFirst", "want the cleanup the later cycle owes alone"},
	// No turn: a want always goes before the cycle's rebuild.
	{wrongBuild{"no-turn", []substitution{{upkeepWorker, "if r.state.cycleTurn || cut.applies {", "if cut.applies {"}}},
		upkeepPackage, "TestAStreamOfWantsCannotStarveADueCycle", "did not complete within eight passes"},
	// The turns alternate past half the deadline.
	{wrongBuild{"alternate-past-half", []substitution{{upkeepWorker,
		"case CycleTakesEveryTurn(cycle.dueAt, now, deadline):", "case CycleTakesEveryTurn(cycle.dueAt, now, 1000*deadline):"}}},
		upkeepPackage, "TestWantsAlternateUntilHalfTheDeadlineThenWait", "past half the deadline the starts are"},
	// No want-held line.
	{wrongBuild{"no-held-line", []substitution{{upkeepWorker,
		"func (u *Upkeep) holdWant(ctx context.Context, want, cycle candidate, cut wantCut) error {\n",
		"func (u *Upkeep) holdWant(ctx context.Context, want, cycle candidate, cut wantCut) error {\n\tif want.table != \"\\x00\" {\n\t\treturn nil\n\t}\n"}}},
		upkeepPackage, "TestWantsAlternateUntilHalfTheDeadlineThenWait", "the want-held lines are"},
	// The restart window runs from the cycle's last rebuild alone.
	{wrongBuild{"window-from-last-rebuild", []substitution{{upkeepWorker,
		"StaleCycle(laterOf(*row.lastRebuildAt, otherEnded(name, tables)),", "StaleCycle(laterOf(*row.lastRebuildAt, nil),"}}},
		upkeepPackage, "TestAWantedRebuildRestartsNoCycle", "after a wanted rebuild that ran past the restart window"},
	// A cycle starts again while another table's start is undecided.
	{wrongBuild{"no-running-gate", []substitution{{upkeepWorker,
		"if row.lastRebuildAt != nil && !running &&", "if row.lastRebuildAt != nil && (running || !running) &&"}}},
		upkeepPackage, "TestAWantedRebuildRestartsNoCycle", "the pass during the wanted rebuild logged the restarts"},
	// The window also runs from the cycle's own statements.
	{wrongBuild{"window-counts-own-ends", []substitution{{upkeepWorker,
		"if name != table && row.statementEndedAt != nil", "if name != \"\\x00\" && row.statementEndedAt != nil"}}},
		upkeepPackage, "TestACycleWhoseOwnCleanupIsCancelledStartsAgainPastTheWindow", "after the cycle's own cleanup was cancelled past the window"},
	// The room cut leaves the cycle's remainder out.
	{wrongBuild{"room-ignores-remainder", []substitution{{upkeepWorker,
		"case !WantLeavesRoom(cycle.dueAt, now, deadline, cut.remaining, cut.taken):", "case !WantLeavesRoom(cycle.dueAt, now, deadline, 0, cut.taken):"}}},
		upkeepPackage, "TestAWantThatLeavesTheCycleNoRoomWaits", "--- FAIL: TestAWantThatLeavesTheCycleNoRoomWaits/no_room "},
	// A statement of the cycle with no recorded duration counts at a fixed 2,100 s.
	{wrongBuild{"fixed-fallback", []substitution{
		{upkeepCycle, "\t\tif s == nil {\n\t\t\treturn 0, false\n\t\t}\n", "\t\tif s == nil {\n\t\t\tsum += 2100 * time.Second\n\t\t\tcontinue\n\t\t}\n"},
		{upkeepWorker, "\tcase cut.unrecorded != \"\":\n\t\tcut.applies, cut.reason = true, \"unrecorded\"\n", ""}}},
		upkeepPackage, "TestAWantThatLeavesTheCycleNoRoomWaits", "--- FAIL: TestAWantThatLeavesTheCycleNoRoomWaits/unrecorded "},
	// The want's own rebuild with no recorded duration counts as 0.
	{wrongBuild{"want-unrecorded-free", []substitution{{upkeepWorker, "\tnote(wanted, string(StatementRebuild)+\" \"+want.step.Target)\n", ""}}},
		upkeepPackage, "TestAWantThatLeavesTheCycleNoRoomWaits", "--- FAIL: TestAWantThatLeavesTheCycleNoRoomWaits/the_want_unrecorded "},
	// The remainder counts the graphs the cycle has rebuilt.
	{wrongBuild{"counts-rebuilt", []substitution{{upkeepWorker,
		"\tfor _, graph := range catalog[cycle.table].graphs {\n\t\tif slices.Contains(row.rebuilt, graph.qualified()) {\n\t\t\tcontinue\n\t\t}\n",
		"\tfor _, graph := range catalog[cycle.table].graphs {\n"}}},
		upkeepPackage, "TestAWantThatLeavesTheCycleNoRoomWaits", "--- FAIL: TestAWantThatLeavesTheCycleNoRoomWaits/rebuilt "},
	// A want of the head cycle's own table meets the cut.
	{wrongBuild{"own-table-cut", []substitution{{upkeepWorker,
		"\tif want.table == cycle.table && !slices.Contains(row.rebuilt, want.step.Target) {\n\t\treturn wantCut{}\n\t}\n", ""}}},
		upkeepPackage, "TestAWantThatLeavesTheCycleNoRoomWaits", "--- FAIL: TestAWantThatLeavesTheCycleNoRoomWaits/the_cycle's_own_table "},
	// No completed statement records its duration.
	{wrongBuild{"no-duration-record", []substitution{
		{upkeepStatement, "+recordedSeconds+`\n\t\t\twhere index_name = $1`", "+recordedSeconds+`\n\t\t\twhere index_name = $1 and false`"},
		{upkeepStatement, "recordedSeconds+` where table_name = $1`", "recordedSeconds+` where table_name = $1 and false`"}}},
		upkeepPackage, "TestARebuildAndACleanupRecordTheirDurations", "want its end line's"},
	// A seen duration is recorded in milliseconds.
	{wrongBuild{"records-milliseconds", []substitution{{upkeepStatement, "\tseconds := took.Seconds()\n", "\tseconds := float64(took.Milliseconds())\n"}}},
		upkeepPackage, "TestARebuildAndACleanupRecordTheirDurations", "want its end line's"},
	// A completion a later pass found records no duration.
	{wrongBuild{"found-no-duration", []substitution{{upkeepStatement,
		"`coalesce($2::float8, extract(epoch from clock_timestamp() - $3::timestamptz)::float8)`",
		"`coalesce($2::float8, case when $3::timestamptz is null then 0 end)`"}}},
		upkeepPackage, "TestAFoundCompletionNamesBothOIDsAndAnUnknownDuration", "after the found completion the record holds the duration"},
	{wrongBuild{"found-cleanup-no-duration", []substitution{{upkeepStatement,
		"`coalesce($2::float8, extract(epoch from clock_timestamp() - $3::timestamptz)::float8)`",
		"`coalesce($2::float8, case when $3::timestamptz is null then 0 end)`"}}},
		upkeepPackage, "TestACleanupOutlivesItsWorkerAndIsFoundCompleted", "after the found completion the record holds the cleanup's duration"},
	// A pass decides starts from the record it read before the key check, and a completion in a due
	// cycle is recorded by its index's name alone: either guard alone keeps one end from being
	// recorded twice.
	{wrongBuild{"stale-record", []substitution{
		{upkeepWorker,
			"\tif tables, err = u.readTables(ctx); err != nil {\n\t\treturn err\n\t}\n\tif indexes, err = u.readIndexes(ctx); err != nil {\n\t\treturn err\n\t}\n\trunning, err := u.decideStarts(",
			"\trunning, err := u.decideStarts("},
		{upkeepRecord, "rebuild_started_at = $9`", "$9::timestamptz is not null`"}}},
		upkeepPackage, "TestAStartEndedAfterThePassReadTheRecordIsNotDecidedAgain", "want one, completed, from its own process"},
	// A pass goes on to start after it decided a start whose backend ran at its catalog read.
	{wrongBuild{"stale-catalog", []substitution{{upkeepWorker,
		"if err != nil || running || runningAtRead {", "if err != nil || running || runningAtRead && false {"}}},
		upkeepPackage, "TestAWantedRebuildEndedAfterThePassReadTheCatalogIsNotStartedAgain", "want the first alone"},
	// An end clears a start by its index's name alone.
	{wrongBuild{"end-claims-by-name", []substitution{{upkeepRecord,
		"where index_name = $1 and rebuild_started_at = $2`, index, started)", "where index_name = $1 and $2::timestamptz is not null`, index, started)"}}},
		upkeepPackage, "TestAnEndThatAnotherDecidedIsNeitherRecordedNorLoggedAgain", "writes and logs nothing; after a"},
	{wrongBuild{"completion-claims-by-name", []substitution{{upkeepRecord,
		"where index_name = $1 and rebuild_started_at = $5`", "where index_name = $1 and $5::timestamptz is not null`"}}},
		upkeepPackage, "TestAnEndThatAnotherDecidedIsNeitherRecordedNorLoggedAgain", "writes and logs nothing; after a completed end it logged"},
	{wrongBuild{"rebaseline-claims-by-name", []substitution{{upkeepRecord,
		"rebuild_started_at = $9`", "$9::timestamptz is not null`"}}},
		upkeepPackage, "TestAnEndThatAnotherDecidedIsNeitherRecordedNorLoggedAgain", "writes and logs nothing; after a completed end in a due cycle"},
	{wrongBuild{"cleanup-end-claims-by-name", []substitution{{upkeepRecord,
		"cleanup_started_at = $2`,\n\t\ttable, started)", "$2::timestamptz is not null`,\n\t\ttable, started)"}}},
		upkeepPackage, "TestAnEndThatAnotherDecidedIsNeitherRecordedNorLoggedAgain", "writes and logs nothing; after a"},
	{wrongBuild{"cleanup-completion-claims-by-name", []substitution{{upkeepRecord,
		"cleanup_started_at = $2`, table, started)", "$2::timestamptz is not null`, table, started)"}}},
		upkeepPackage, "TestAnEndThatAnotherDecidedIsNeitherRecordedNorLoggedAgain", "writes and logs nothing; after a completed end"},
	// The record of a want overwrites a refusal of the cycle's rebuild.
	{wrongBuild{"want-overwrites-refusal", []substitution{{upkeepWorker, "\t\t\theld = \"\"\n", "\t\t\theld = cycle.table\n"}}},
		upkeepPackage, "TestARefusedCycleKeepsItsGuardAsWhatHeldIt", "want the disk guard"},
	// A clean horizon equal to a want's transaction ID serves it.
	{wrongBuild{"equal-horizon-serves", []substitution{{upkeepWorker, "wanted_xid < $2::text::xid8", "wanted_xid <= $2::text::xid8"}}},
		upkeepPackage, "TestAWantCommittedAfterTheHorizonReadSurvivesThatRebuild", "want the second want to stand"},
	// A want has priority while a transaction older than it is open.
	{wrongBuild{"priority-despite-older", []substitution{{upkeepWorker, "if chosen != \"\" || w.xid >= xmin {", "if chosen != \"\" || xmin == 0 {"}}},
		upkeepPackage, "TestAWantWaitsForAnOlderTransaction", "two rebuilds of the wanted index record one horizon"},
	// A wanted rebuild skips the guards.
	{wrongBuild{"want-skips-guards", []substitution{{upkeepWorker, "\tif !admission.Admitted {\n", "\tif !admission.Admitted && step.WantedXID == 0 {\n"}}},
		upkeepPackage, "TestAWantedRebuildTakesTheRebuildGuards", "under the pause the pass started"},
	// A wanted rebuild outside a due cycle takes a new baseline.
	{wrongBuild{"want-takes-baseline", []substitution{{upkeepStatement,
		"\tif !due {\n\t\treturn u.recordRebuild(", "\tif !due && end.index == \"\\x00\" {\n\t\treturn u.recordRebuild("}}},
		upkeepPackage, "TestAWantedRebuildKeepsTheBaselineOutsideACycle", "want the baseline unchanged"},
	// A want also writes its table's row of index_upkeep_tables.
	{wrongBuild{"want-locks-table-row", []substitution{{storeWant,
		"\t\treturn false, fmt.Errorf(\"want the index upkeep of %s: %w\", table, err)\n\t}\n\treturn true, nil\n",
		"\t\treturn false, fmt.Errorf(\"want the index upkeep of %s: %w\", table, err)\n\t}\n\t_, err = tx.Exec(ctx, \"update public.index_upkeep_tables set held = held where table_name = $1\", table)\n\treturn err == nil, err\n"}}},
		upkeepPackage, "TestAnOpenWantBlocksNoPassWrite", "did not finish within 30 s"},
}

// wantBuilds is each of wantWrongBuilds as --mode mutants writes it.
func wantBuilds() []wrongBuild {
	builds := make([]wrongBuild, len(wantWrongBuilds))
	for i, w := range wantWrongBuilds {
		builds[i] = w.wrongBuild
	}
	return builds
}

// afterMutants runs cf-want's wrong builds (runWantMutants) once --mode want-mutants has written
// every wrong build's overlay under output, as --mode mutants does; --mode mutants stops there.
func afterMutants(mode, root, output string) int {
	if mode != "want-mutants" {
		return 0
	}
	return runWantMutants(root, output)
}

// runWantMutants runs each cf-want wrong build's named test with go test -overlay of the overlay
// writeMutants wrote under output, alone and uncached, against the test database the environment
// names. A wrong build is caught only where its test fails and the output holds a "--- FAIL" line and
// its predicate; a build that does not compile is not caught. It writes each test's output to
// output/<name>/test.log and the check's verdict to output/want-verdict.json, and answers 0 only
// where every wrong build is caught.
func runWantMutants(root, output string) int {
	root, err := resolved(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	caught := 0
	verdicts := map[string]string{}
	for _, w := range wantWrongBuilds {
		directory := filepath.Join(output, w.name)
		test := exec.Command("go", "test", "-overlay", filepath.Join(directory, "overlay.json"), "-vet=off", "-count=1", "-p", "1",
			"-timeout", "14m", "-run", "^"+w.test+"$", "-v", w.pkg)
		test.Dir = filepath.Join(root, "packages/envoy")
		out, err := test.CombinedOutput()
		if writeErr := os.WriteFile(filepath.Join(directory, "test.log"), out, 0600); writeErr != nil {
			fmt.Fprintln(os.Stderr, writeErr)
			return 1
		}
		verdict := "missed"
		switch text := string(out); {
		case err != nil && strings.Contains(text, "--- FAIL") && strings.Contains(text, w.predicate):
			verdict = "caught"
			caught++
		case err != nil:
			verdict = "failed elsewhere"
		}
		verdicts[w.name] = verdict
		say("want_mutant=%s verdict=%q test=%s predicate=%q", w.name, verdict, w.test, w.predicate)
	}
	pass := caught == len(wantWrongBuilds)
	if _, err := writeJSON(filepath.Join(output, "want-verdict.json"), map[string]any{"check": "cf-want", "pass": pass,
		"wrong_builds": len(wantWrongBuilds), "wrong_builds_rejected": caught, "verdicts": verdicts}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if !pass {
		return 1
	}
	return 0
}
