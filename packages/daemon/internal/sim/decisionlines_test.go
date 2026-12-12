package sim

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// These tests write the daemon's conflict and delivery-rank decision lines in the format
// docs/site/src/content/docs/legion/running-legion.md gives them ("Read the conflict and
// delivery-rank decisions from the daemon's log"), read them with the raw reader into a window
// (readDecisionLines), and run what the reader read under legion-v26.134.1. Each puts the reads,
// the moves or the rank states and boots the reader read into the fixture window the frozen policy
// tests run (conflictWindow, fixtureWindow), whose work the run plays, so what the run decides
// turns on the reader's reading of those lines alone.

// decisionWalk is the line of phases the task of these lines walks.
const decisionWalk = `["implementing","testing","reviewing","accepting","retro","merging"]`

// rankReasonBoot is the reason the daemon's start writes its delivery rank unread for
// (record.RankReasonBoot): a reason other than no-route, which holds promotion.
const rankReasonBoot = "The daemon started and has read no decision since."

// readDecisionLines is the window the raw reader builds from log, the daemon's lines of a window of
// the fixtures' day from 08:00 to 20:00 under legion-v26.134.1 at its commit, whose engine writes a
// plan of several tasks' phase lines with the issue's own phase, in which Dispatch moves ACME-1,
// ACME-2 and ACME-3 to todo at 08:00: each the first entry of its run, generation 1.
func readDecisionLines(t *testing.T, log ...string) window.Window {
	t.Helper()
	manifest := raw.RawManifest{
		Format: raw.RawFormat, Project: "ACME", From: at(t, "08:00"), To: at(t, "20:00"), TickInterval: window.Duration(2 * time.Hour),
		Parts: []raw.RawPart{{Start: at(t, "08:00"), Release: "legion-v26.134.1", Rule: "legion-v26.134.1",
			Commit: "fca92741bccbcdcfc2028e90bc0b89a4b1fe72bf"}},
		Files: map[string]string{},
	}
	files := map[string]string{raw.RawLogFile: strings.Join(log, "\n") + "\n"}
	for i, key := range []string{"ACME-1", "ACME-2", "ACME-3"} {
		files[raw.RawEventsDir+"/"+key+".jsonl"] = fmt.Sprintf(`{"id":%d,"seq":1,"issue_key":%q,"project":"ACME","type":"issue.created",`+
			`"actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T08:00:00Z",`+
			`"payload":{"status":"todo","parent":"","labels":["legion"],"changed":["status","labels"]}}`+"\n", i+1, key)
	}
	return buildNativeHandoverFixtureWith(t, manifest, files, raw.BuildOptions{})
}

// daemonLine is one line of the daemon's log at clock of the fixtures' day: msg and attrs, its
// attributes in the order the daemon writes them.
func daemonLine(clock, msg, attrs string) string {
	if attrs != "" {
		attrs = "," + attrs
	}
	return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":%q%s}`, clock, msg, attrs)
}

// processStart and processReady are the first line of a daemon process at clock and the line of
// its readiness.
func processStart(clock string) string {
	return daemonLine(clock, "daemon: opening the store; a connection error that the next attempt can clear is tried again", "")
}

func processReady(clock string) string {
	return daemonLine(clock, "legion daemon started", `"project":"ACME","admissionCap":1`)
}

// mergeStateLine is the daemon's line of a CONFLICTING read of ACME-1's pull request at clock, which
// GitHub answered for the head h1 against the base commit c0.
func mergeStateLine(clock string) string {
	return daemonLine(clock, "workflow: GitHub's merge state of a pull request was read", fmt.Sprintf(
		`"issue":"ACME-1","repo":%q,"pullRequest":%d,"head":"h1","recordedHead":"h1","base":"main","baseSha":"c0",`+
			`"mergeable":"CONFLICTING","mergeState":"dirty","readAt":"2001-03-05T%sZ"`, conflictRepo, firstPull, clock))
}

// conflictRuleLine is the conflict rule's line at a read of ACME-1's pull request, logged at clock,
// of task ("" for a run with no plan rows) standing in at the step place of its line: the answer it
// names was for the head head and read at read, the head h1 stands confirmed conflicting, with the
// merge forward ask on record ("" for none), its checks have concluded, and the base requires ci,
// which nothing makes green.
func conflictRuleLine(clock, task string, in phase.Phase, place int, head, read, ask string) string {
	named, why := "", "none"
	if task != "" {
		named = fmt.Sprintf(`"task":%q,`, task)
	}
	if ask != "" {
		ask = `"mergeForward":` + ask + ","
	}
	if in == phase.Implementing {
		why = "required-check-not-green"
	}
	return daemonLine(clock, "workflow: the conflict rule was evaluated", fmt.Sprintf(
		`"site":"merge-state-read","project":"ACME","issue":"ACME-1","tree":"ACME-1","generation":1,%s"phase":%q,"heldForChildren":false,`+
			`"repo":%q,"pullRequest":%d,"state":"open","head":"h1","base":"main",`+
			`"read":{"head":%q,"base":"main","baseSha":"c0","readAt":"2001-03-05T%sZ"},"rules":{"required":["ci"],"strict":false},`+
			`"headChecks":"concluded","checkRuns":[],"statuses":[],"green":[],"conflictingHead":"h1",%s"stateReadAt":"2001-03-05T%sZ",`+
			`"line":%s,"place":{"kind":"step","position":%d},"treeLingers":false,"why":%q`,
		named, in, conflictRepo, firstPull, head, read, ask, read, decisionWalk, place, why))
}

// jsonKeys is keys as the daemon's JSON handler writes a list of them.
func jsonKeys(t *testing.T, keys []string) string {
	t.Helper()
	encoded, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// rankDecision is a stored decision of priority first, read at clock, whose one band, none, starts
// starting in that order, read for those issues waiting for a slot alone and no holder.
func rankDecision(t *testing.T, clock string, starting ...string) string {
	t.Helper()
	return fmt.Sprintf(`{"project":"ACME","rank_order":"priority_first","bands":[{"band":"none","returned":[],"starting":%s}],"first":%q,`+
		`"holders":[],"read_set":{"issues":{},"projects":{}},"hidden_inputs":false,"read_at":"2001-03-05T%sZ",`+
		`"requested_at":"2001-03-05T%sZ","waiting":%s,"returned":[]}`,
		jsonKeys(t, starting), starting[0], clock, clock, jsonKeys(t, slices.Sorted(slices.Values(starting))))
}

// rankTakenLine is the line of decision taken at clock.
func rankTakenLine(clock, decision string) string {
	return daemonLine(clock, "admission: a delivery rank decision was taken",
		fmt.Sprintf(`"project":"ACME","askId":1,"takenAt":"2001-03-05T%sZ","decision":%s`, clock, decision))
}

// rankUnreadLine is the line of the rank written unread at clock for reason, unread since since, for
// an answer set aside where setAside.
func rankUnreadLine(clock, reason, since string, setAside bool) string {
	ask := ""
	if setAside {
		ask = `"askId":2,`
	}
	return daemonLine(clock, "admission: the delivery rank is unread", fmt.Sprintf(
		`"project":"ACME",%s"at":"2001-03-05T%sZ","reason":%q,"since":"2001-03-05T%sZ","setAside":%t,"written":true`,
		ask, clock, reason, since, setAside))
}

// rankStartLine is the line of the rank state a daemon's start found at clock, of state, with the
// stored attributes that state names.
func rankStartLine(clock, state, stored string) string {
	return daemonLine(clock, "admission: the delivery rank state at the daemon's start",
		fmt.Sprintf(`"project":"ACME","at":"2001-03-05T%sZ","state":%q%s`, clock, state, stored))
}

// runConflictRead runs read, a read of ACME-1's pull request, in ACME-1's implementing from 10:00 to
// 12:00 under legion-v26.134.1, whose rank state is the native no-route state throughout and whose
// conflict loop is 45 minutes of rework and 15 of return.
func runConflictRead(t *testing.T, read window.MergeStateRead) (Result, error) {
	t.Helper()
	iss := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "12:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
	reads(iss, read)
	w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), "legion-v26.134.1")
	w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral native no-route state", Unread: frozenRankReasonNoRoute}}
	loops := []ConflictLoop{{Rework: []Duration{Duration(45 * time.Minute)}, Return: Duration(15 * time.Minute)}}
	return Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
}

// onlyRead is the one read of ACME-1's pull request the reader read into w.
func onlyRead(t *testing.T, w window.Window) window.MergeStateRead {
	t.Helper()
	got := w.Issues["ACME-1"].Timeline.MergeStateReads
	if len(got) != 1 {
		t.Fatalf("the reader read %d reads of ACME-1's pull request, want the log's one: %+v", len(got), got)
	}
	return got[0]
}

// A confirmed conflict at a read of GitHub's merge state is decided from the conflict rule's line of
// that read: in implementing, at a concluded head whose base requires ci, which is not green, D asks
// a merge forward at the 10:15 read, so the issue reworks for 45 minutes and returns for 15, and is
// done at 11:15. The line names task-1, whose conflict state the read stands for only once the read
// names that task too. Without the line the read holds no conflict input, and the run refuses.
func TestARunDecidesAConfirmedConflictFromTheRuleLineOfItsRead(t *testing.T) {
	t.Parallel()
	log := []string{processStart("08:00:00"), processReady("08:00:02"), mergeStateLine("10:15:00"),
		conflictRuleLine("10:15:00.000001", "task-1", phase.Implementing, 1, "h1", "10:15:00", "")}
	got, err := runConflictRead(t, onlyRead(t, readDecisionLines(t, log...)))
	if err != nil {
		t.Fatalf("the run refused the read the rule line names: %v", err)
	}
	if !got.Issues["ACME-1"].Done.Equal(at(t, "11:15")) {
		t.Errorf("ACME-1 is done at %s, want 11:15: the merge forward asked at the 10:15 read", got.Issues["ACME-1"].Done.Format(time.TimeOnly))
	}
	if _, err := runConflictRead(t, onlyRead(t, readDecisionLines(t, log[:3]...))); err == nil || !strings.Contains(err.Error(), "missing-conflict-input") {
		t.Errorf("the run of the read with no rule line = %v, want a missing-conflict-input refusal", err)
	}
}

// A rule line whose answer names another head, or another read time, than the window's read is no
// line of that read: the read stays without the conflict input and its task, and the run refuses
// it, as it refuses a read no line names.
func TestARuleLineOfAnotherHeadOrReadTimeStaysUnmatched(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, head, read string }{
		{"another head", "h9", "10:15:00"},
		{"another read time", "h1", "10:16:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			read := onlyRead(t, readDecisionLines(t, processStart("08:00:00"), processReady("08:00:02"), mergeStateLine("10:15:00"),
				conflictRuleLine("10:15:00.000001", "task-1", phase.Implementing, 1, row.head, row.read, "")))
			if read.Conflict != nil || read.Task != "" {
				t.Errorf("the reader gave the read of h1 at 10:15 a line of %s at %s: task %q, conflict %+v", row.head, row.read, read.Task, read.Conflict)
			}
			if _, err := runConflictRead(t, read); err == nil || !strings.Contains(err.Error(), "missing-conflict-input") {
				t.Errorf("the run of the read = %v, want a missing-conflict-input refusal", err)
			}
		})
	}
}

// mergingEntryLine is the conflict state at ACME-1's move into merging, logged at clock, of task
// ("" for a run with no plan rows): the head h1 confirmed conflicting, and the implementer's ask of
// implementing on it, which merging does not owe.
func mergingEntryLine(clock, task string) string {
	named := ""
	if task != "" {
		named = fmt.Sprintf(`"task":%q,`, task)
	}
	return daemonLine(clock, "workflow: the conflict state at a phase entry", fmt.Sprintf(
		`"project":"ACME","issue":"ACME-1","tree":"ACME-1","generation":1,%s"phase":"merging","from":"testing","heldForChildren":false,`+
			`"repo":%q,"pullRequest":%d,"state":"open","head":"h1","base":"main","conflictingHead":"h1",`+
			`"mergeForward":{"head":"h1","base":"main","role":"implementer","phase":"implementing","why":"required-check-not-green",`+
			`"checks":["ci"],"askedAt":"2001-03-05T10:05:00Z","earlier":[],"withdrawn":false},"stateReadAt":"2001-03-05T10:15:00Z",`+
			`"line":%s,"place":{"kind":"merge"},"treeLingers":false`, named, conflictRepo, firstPull, decisionWalk))
}

// mergingEntryLog is the daemon's log up to ACME-1's move into merging at 11:00, whose line names no
// task: a confirmed CONFLICTING read at 10:15 in testing, and its rule line of task.
func mergingEntryLog(task string) []string {
	return []string{processStart("08:00:00"), processReady("08:00:02"), mergeStateLine("10:15:00"),
		conflictRuleLine("10:15:00.000001", task, phase.Testing, 2, "h1", "10:15:00", ""),
		daemonLine("11:00:00", "workflow: phase changed",
			`"issue":"ACME-1","tree":"ACME-1","from":"testing","to":"merging","trigger":"tester_passed","status":"in_progress"`)}
}

// runMergingEntry runs the reads and the 11:00 move into merging the reader read from log in
// ACME-1's testing from 10:00 to 11:00 and merging to 11:30 under legion-v26.134.1, whose rank state
// is the native no-route state throughout and whose conflict loop is 45 minutes of rework and 15 of
// return. It answers the move as the reader read it too.
func runMergingEntry(t *testing.T, log ...string) (window.PhaseMove, Result, error) {
	t.Helper()
	built := readDecisionLines(t, log...).Issues["ACME-1"]
	at11 := slices.IndexFunc(built.Timeline.Moves, func(m window.PhaseMove) bool { return m.At.Equal(at(t, "11:00")) })
	if at11 < 0 {
		t.Fatalf("the reader read no move of ACME-1 at 11:00: %+v", built.Timeline.Moves)
	}
	move := built.Timeline.Moves[at11]
	iss := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Testing, "10:00", "11:00"), work(t, phase.Merging, "11:00", "11:30"))
	iss.Repo = conflictRepo
	iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
	iss.Timeline.MergeStateReads = built.Timeline.MergeStateReads
	iss.Timeline.Moves = []window.PhaseMove{move}
	w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), "legion-v26.134.1")
	w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral native no-route state", Unread: frozenRankReasonNoRoute}}
	loops := []ConflictLoop{{Rework: []Duration{Duration(45 * time.Minute)}, Return: Duration(15 * time.Minute)}}
	got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1, Loops: loops})
	return move, got, err
}

// A phase entry acts on the conflict state its own line names: at ACME-1's move into merging at
// 11:00, the line holds h1 confirmed conflicting and the implementer's ask of implementing on it,
// which merging does not owe, so D asks the merger, and the merging that would end at 11:30 reworks
// and returns until 12:00. The run has no plan rows, so neither the lines nor the move name a task.
// Without the entry's line the run cannot tell what the entry does, and refuses.
func TestAPhaseEntryActsOnTheConflictStateOfItsLine(t *testing.T) {
	t.Parallel()
	_, got, err := runMergingEntry(t, append(mergingEntryLog(""), mergingEntryLine("11:00:00", ""))...)
	if err != nil {
		t.Fatalf("the run refused the entry its line names: %v", err)
	}
	if !got.Issues["ACME-1"].Done.Equal(at(t, "12:00")) {
		t.Errorf("ACME-1 is done at %s, want 12:00: the merger asked at the entry into merging", got.Issues["ACME-1"].Done.Format(time.TimeOnly))
	}
	if _, _, err := runMergingEntry(t, mergingEntryLog("")...); err == nil || !strings.Contains(err.Error(), "missing-conflict-input") {
		t.Errorf("the run of the entry with no line = %v, want a missing-conflict-input refusal", err)
	}
}

// A move whose phase line names no task, as a plan of one task's does, is of an unknown task where
// its entry line does not pair with it. The 10:15 read holds task t1's conflict state, h1 confirmed
// conflicting, which an entry into merging acts on; the entry line of t1 written at another commit
// moment than the 11:00 move's pairs with nothing, so the move keeps no task and no entry, and the
// run cannot tell what the entry does: it refuses, as it refuses a move with no line, rather than
// read the move as of the unnamed task, which holds no state, and do nothing.
func TestAnUnpairedEntryOfAMoveThatNamesNoTaskRefuses(t *testing.T) {
	t.Parallel()
	move, _, err := runMergingEntry(t, append(mergingEntryLog("t1"), mergingEntryLine("11:00:00.5", "t1"))...)
	if move.ConflictEntry != nil || move.Task != "" {
		t.Fatalf("the entry line of another commit moment paired with the 11:00 move: task %q, entry %+v", move.Task, move.ConflictEntry)
	}
	if err == nil || !strings.Contains(err.Error(), "conflict-entry") || !strings.Contains(err.Error(), "missing-conflict-input") {
		t.Errorf("the run of the unpaired entry = %v, want a conflict-entry missing-conflict-input refusal", err)
	}
}

// askOfAccepting is the implementer's ask of accepting, on record for h1, which accepting owes.
const askOfAccepting = `{"head":"h1","base":"main","role":"implementer","phase":"accepting","why":"base-requires-current",` +
	`"checks":[],"askedAt":"2001-03-05T10:05:00Z","earlier":[],"withdrawn":false}`

// taskMoveLine is ACME-1's phase line at clock from from into to, by trigger: of task, with the
// issue's own phase beside it, as a plan of several tasks writes it, or naming no task where task
// is "", as a plan of one task writes it.
func taskMoveLine(clock, task, from, to, trigger string) string {
	if task == "" {
		return daemonLine(clock, "workflow: phase changed", fmt.Sprintf(
			`"issue":"ACME-1","tree":"ACME-1","from":%q,"to":%q,"trigger":%q,"status":"in_progress"`, from, to, trigger))
	}
	return daemonLine(clock, "workflow: phase changed", fmt.Sprintf(
		`"issue":"ACME-1","tree":"ACME-1","task":%q,"from":%q,"to":%q,"trigger":%q,"status":"in_progress","issuePhase":%q`,
		task, from, to, trigger, to))
}

// runTaskEntries runs the reads and the moves at 10:30 and 11:00 the reader read from log in
// ACME-1's testing from 10:00 to 11:00 and then to 12:00 under legion-v26.134.1, whose rank
// state is the native no-route state throughout. It answers the two moves as the reader read them
// too.
func runTaskEntries(t *testing.T, then phase.Phase, log ...string) ([]window.PhaseMove, Result, error) {
	t.Helper()
	built := readDecisionLines(t, log...).Issues["ACME-1"]
	var moves []window.PhaseMove
	for _, clock := range []string{"10:30", "11:00"} {
		found := slices.IndexFunc(built.Timeline.Moves, func(m window.PhaseMove) bool { return m.At.Equal(at(t, clock)) })
		if found < 0 {
			t.Fatalf("the reader read no move of ACME-1 at %s: %+v", clock, built.Timeline.Moves)
		}
		moves = append(moves, built.Timeline.Moves[found])
	}
	iss := fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Testing, "10:00", "11:00"), work(t, then, "11:00", "12:00"))
	iss.Repo = conflictRepo
	iss.Timeline.Entries = []window.Entry{{At: at(t, "10:00"), Tree: "ACME-1", Generation: 1}}
	iss.Timeline.MergeStateReads = built.Timeline.MergeStateReads
	iss.Timeline.Moves = moves
	w := recordedBy(withPulls(conflictWindow(t, 1, iss), pull(firstPull, iss.Key, []window.PRHead{readHead(t, "h1")})), "legion-v26.134.1")
	w.RankReads = []window.RankRead{{From: w.From, Evidence: "neutral native no-route state", Unread: frozenRankReasonNoRoute}}
	got, err := Run(w, Options{Admission: "legion-v26.134.1", Merge: "recorded", Priority: "rank", Seed: 1})
	return moves, got, err
}

// An implementing entry acts only on its own task's pull request. Task a's 10:10 read holds h1
// confirmed conflicting and the implementer's ask of accepting on it; the implementing move at
// 10:30 is task b's, whose phase line names it, and no entry line pairs with it, so the move keeps
// task b and leaves task a's ask standing. When task a then enters accepting at 11:00, also with no
// entry line, the ask that accepting owes makes the entry one the run cannot read, and it refuses.
// Task a's own implementing entry clears that ask instead, and the run goes on to done at 12:00.
func TestAnotherTasksImplementingEntryKeepsATasksAsk(t *testing.T) {
	t.Parallel()
	log := func(implementing string) []string {
		return []string{processStart("08:00:00"), processReady("08:00:02"), mergeStateLine("10:10:00"),
			conflictRuleLine("10:10:00.000001", "a", phase.Testing, 2, "h1", "10:10:00", askOfAccepting),
			taskMoveLine("10:30:00", implementing, "admitted", "implementing", "gate_opened"),
			taskMoveLine("11:00:00", "a", "testing", "accepting", "tester_passed")}
	}
	moves, _, err := runTaskEntries(t, phase.Accepting, log("b")...)
	if err == nil || !strings.Contains(err.Error(), "conflict-entry") || !strings.Contains(err.Error(), "missing-conflict-input") {
		t.Errorf("the run after task b's implementing entry = %v, want task a's entry into accepting, whose ask stands, refused with conflict-entry missing-conflict-input", err)
	}
	if moves[0].Task != "b" || moves[1].Task != "a" {
		t.Errorf("the reader read the moves of tasks %q and %q, want b and a, as their phase lines name them", moves[0].Task, moves[1].Task)
	}
	if _, got, err := runTaskEntries(t, phase.Accepting, log("a")...); err != nil || !got.Issues["ACME-1"].Done.Equal(at(t, "12:00")) {
		t.Errorf("the run after task a's own implementing entry = %+v, %v, want its ask cleared and ACME-1 done at 12:00", got.Issues["ACME-1"], err)
	}
}

// A move whose phase line names no task cannot stand for a task the held state names: task a's
// 10:10 read holds h1 confirmed conflicting and the implementer's ask of accepting, and the
// implementing move at 10:30 names no task and has no entry line. The run neither takes task a's
// pull request as the entry's nor clears its ask: it refuses the implementing entry.
func TestAnImplementingMoveThatNamesNoTaskRefusesWhereANamedTaskHoldsAnAsk(t *testing.T) {
	t.Parallel()
	_, _, err := runTaskEntries(t, phase.Accepting, processStart("08:00:00"), processReady("08:00:02"), mergeStateLine("10:10:00"),
		conflictRuleLine("10:10:00.000001", "a", phase.Testing, 2, "h1", "10:10:00", askOfAccepting),
		taskMoveLine("10:30:00", "", "testing", "implementing", "tester_failed"),
		taskMoveLine("11:00:00", "", "implementing", "accepting", "implementation_ready"))
	if err == nil || !strings.Contains(err.Error(), "conflict-entry") || !strings.Contains(err.Error(), "missing-conflict-input") ||
		!strings.Contains(err.Error(), "implementing entry") {
		t.Errorf("the run of the implementing move that names no task = %v, want its entry refused with conflict-entry missing-conflict-input", err)
	}
}

// noPullRequestEntryLine is the conflict state at ACME-1's entry, logged at clock, of task, from from
// into in, where task has no pull request while another task of the issue has one: the line names
// none of the pull request's keys.
func noPullRequestEntryLine(clock, task string, in, from phase.Phase) string {
	return daemonLine(clock, "workflow: the conflict state at a phase entry", fmt.Sprintf(
		`"project":"ACME","issue":"ACME-1","tree":"ACME-1","generation":1,"task":%q,"phase":%q,"from":%q,"heldForChildren":false,`+
			`"line":%s,"treeLingers":false`, task, in, from, decisionWalk))
}

// An entry whose task has no pull request, while another task of the issue has one, is the
// daemon's no-op: it reads only the entered task's pull request, and returns where there is none.
// A CONFLICTING read of task a's pull request at 10:10 that no rule line names leaves a's state
// unknown; task b's moves into implementing at 10:30 and into merging at 11:00 each pair with an
// entry line that names no pull request, so neither entry acts on a's state nor refuses for it, and
// the run goes on to done at 12:00. Without those entry lines the moves' entries are unknown, and
// the run refuses the implementing one.
func TestAnEntryOfATaskWithNoPullRequestActsOnNothing(t *testing.T) {
	t.Parallel()
	moved := []string{processStart("08:00:00"), processReady("08:00:02"), mergeStateLine("10:10:00"),
		taskMoveLine("10:30:00", "b", "admitted", "implementing", "gate_opened"),
		taskMoveLine("11:00:00", "b", "implementing", "merging", "retro_completed")}
	entered := append(slices.Clone(moved), noPullRequestEntryLine("10:30:00", "b", phase.Implementing, "admitted"),
		noPullRequestEntryLine("11:00:00", "b", phase.Merging, "implementing"))
	moves, got, err := runTaskEntries(t, phase.Merging, entered...)
	if err != nil || !got.Issues["ACME-1"].Done.Equal(at(t, "12:00")) {
		t.Errorf("the run of task b's entries with no pull request = %+v, %v, want no refusal and ACME-1 done at 12:00", got.Issues["ACME-1"], err)
	}
	for _, move := range moves {
		if move.Task != "b" || move.ConflictEntry == nil || !move.ConflictEntry.NoPullRequest {
			t.Errorf("the reader read the move at %s as task %q with entry %+v, want task b's entry of no pull request",
				move.At.Format(time.TimeOnly), move.Task, move.ConflictEntry)
		}
	}
	if _, _, err := runTaskEntries(t, phase.Merging, moved...); err == nil || !strings.Contains(err.Error(), "conflict-entry") ||
		!strings.Contains(err.Error(), "missing-conflict-input") {
		t.Errorf("the run of task b's moves with no entry line = %v, want a conflict-entry missing-conflict-input refusal", err)
	}
}

// runRankStates runs, under legion-v26.134.1 at a cap of one, three issues that each reach todo at
// 10:00 and plan for an hour, ranked ACME-1 first and ACME-3 last on the board, in a window that
// holds the delivery-rank states and the daemon's boots the reader read from log.
func runRankStates(t *testing.T, log ...string) (Result, error) {
	t.Helper()
	built := readDecisionLines(t, log...)
	w := fixtureWindow(t, 1,
		ranked(t, fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Planning, "10:00", "11:00")), "a"),
		ranked(t, fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "11:00")), "m"),
		ranked(t, fixtureIssue(t, "ACME-3", "10:00", work(t, phase.Planning, "10:00", "11:00")), "z"))
	w.RankReads, w.Boots = built.RankReads, built.Boots
	return Run(w, Options{Admission: "legion-v26.134.1+cap=1", Merge: "recorded", Priority: "rank", Seed: 1})
}

// The delivery-rank state a run reads comes from the daemon's rank lines, and each of them changes
// it. The decision taken at 09:30 starts ACME-3 first at 10:00. The no-route unread line at 10:30
// leaves the frozen board order, which starts ACME-1 when ACME-3 is done at 11:00. The daemon's
// start at 11:30 names that stored state and writes the rank unread for its boot, which holds
// ACME-2 when ACME-1 is done at 12:00. A second start at 12:30 finds that boot's unread state
// stored and writes no unread line, so its start line alone holds ACME-2 on, until the decision
// taken at 13:00 starts it.
func TestEachRankLineChangesTheRunsRankState(t *testing.T) {
	t.Parallel()
	first := rankDecision(t, "09:30:00", "ACME-3", "ACME-1", "ACME-2")
	stored := func(reason string) string {
		return fmt.Sprintf(`,"decision":%s,"unread":{"reason":%q,"since":"2001-03-05T10:30:00Z"}`, first, reason)
	}
	got, err := runRankStates(t,
		processStart("08:00:00"), rankStartLine("08:00:01", "none", ""), rankUnreadLine("08:00:01.1", rankReasonBoot, "08:00:01.1", false),
		processReady("08:00:02"),
		rankTakenLine("09:30:00", first),
		rankUnreadLine("10:30:00", frozenRankReasonNoRoute, "10:30:00", true),
		processStart("11:30:00"), rankStartLine("11:30:01", "unread", stored(frozenRankReasonNoRoute)),
		rankUnreadLine("11:30:01.1", rankReasonBoot, "10:30:00", false), processReady("11:30:02"),
		processStart("12:30:00"), rankStartLine("12:30:01", "unread", stored(rankReasonBoot)), processReady("12:30:02"),
		rankTakenLine("13:00:00", rankDecision(t, "13:00:00", "ACME-2")))
	if err != nil {
		t.Fatalf("the run refused the rank states the lines name: %v", err)
	}
	requireIssues(t, got, map[string]IssueResult{
		"ACME-3": ran(t, "10:00", []string{"10:00-11:00"}, "11:00"),
		"ACME-1": ran(t, "11:00", []string{"11:00-12:00"}, "12:00"),
		"ACME-2": ran(t, "13:00", []string{"13:00-14:00"}, "14:00"),
	})
}

// An instant the daemon's rank lines do not reach stays without a rank state, and a run that needs
// one there refuses with missing-rank-state: an instant before the first process whose build writes
// the lines, whose start names a decision an earlier process took and logged no line of; and an
// instant under a later process of a build that writes none, which ends the state the earlier
// process's lines left standing.
func TestARankStateNoLineReachesStaysMissing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		log  func(t *testing.T) []string
	}{
		{"before the process that writes the lines", func(t *testing.T) []string {
			return []string{processStart("08:00:00"), processReady("08:00:02"),
				processStart("10:30:00"), rankStartLine("10:30:01", "decision", `,"decision":`+rankDecision(t, "09:00:00", "ACME-1")),
				rankUnreadLine("10:30:01.1", rankReasonBoot, "10:30:01.1", false), processReady("10:30:02")}
		}},
		{"under a later process that writes none", func(t *testing.T) []string {
			return []string{processStart("08:00:00"), rankStartLine("08:00:01", "none", ""),
				rankUnreadLine("08:00:01.1", rankReasonBoot, "08:00:01.1", false), processReady("08:00:02"),
				rankTakenLine("09:30:00", rankDecision(t, "09:30:00", "ACME-1")),
				processStart("09:45:00"), processReady("09:45:02")}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if _, err := runRankStates(t, row.log(t)...); err == nil || !strings.Contains(err.Error(), "missing-rank-state") {
				t.Errorf("the run of ACME-1, due at 10:00, = %v, want a missing-rank-state refusal", err)
			}
		})
	}
}
