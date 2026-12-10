package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheTasksTheReleaseBeforeRefusesAreListedForItsProjectAlone(t *testing.T) {
	t.Parallel()
	r := newRefusedRig(t)
	js := testnats.JetStream(t)
	todo, tested := "todo", workflow.PhaseStatus(phase.Testing)
	stopped := &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
	for _, f := range []issueFixture{
		{key: "ACME-1", recorded: true, at: phase.Testing, status: tested, generation: 1, label: true},
		{key: "ACME-2", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-26", parent: "ACME-2", status: todo, label: true},
		{key: "ACME-3", recorded: true, at: phase.Held, hold: stopped, status: tested, generation: 1, label: true},
		{key: "ACME-4", recorded: true, at: phase.Implementing, status: workflow.PhaseStatus(phase.Implementing), generation: 1, label: true},
		{key: "ACME-5", recorded: true, at: phase.Testing, status: tested, generation: 1, label: true},
		{key: "ACME-6", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "ACME-7", recorded: true, at: phase.Implementing, status: workflow.PhaseStatus(phase.Implementing), generation: 2, label: true},
		{key: "ACME-30", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-8", recorded: true, at: phase.Admitted, status: todo, generation: 2, label: true},
		{key: "ACME-21", parent: "ACME-8", recorded: true, at: phase.Admitted, status: todo, generation: 1},
		{key: "ACME-22", parent: "ACME-30", recorded: true, at: phase.Admitted, status: todo, generation: 1},
		{key: "ACME-9", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-10", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-11", recorded: true, at: phase.Held, hold: stopped, status: tested, generation: 1, label: true},
		{key: "ACME-12", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-13", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-14", recorded: true, at: phase.Held, hold: stopped, status: tested, generation: 1, label: true},
		{key: "ACME-15", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "ACME-16", parent: "ACME-30", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "ACME-17", recorded: true, at: phase.Admitted, status: todo, generation: 2, label: true},
		{key: "ACME-18", parent: "ACME-30", status: todo},
		{key: "ACME-19", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "ACME-20", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "ACME-23", recorded: true, at: phase.Admitted, status: "backlog", generation: 1, label: true},
		{key: "ACME-24", parent: "ACME-30", recorded: true, at: phase.Done, status: todo, generation: 1, label: true},
		{key: "ACME-25", recorded: true, at: phase.Admitted, status: "backlog", generation: 1, label: true},
		{key: "ACME-27", recorded: true, at: phase.Admitted, status: todo, generation: 1, label: true},
		{key: "DEMO-3", parent: "ACME-27", status: todo, label: true},
		{key: "ACME-29", recorded: true, at: phase.Admitted, status: "backlog", generation: 1},
		{key: "ACME-28", parent: "ACME-29", recorded: true, at: phase.Admitted, status: "icebox", generation: 1, label: true},
		{key: "ACME-32", status: "backlog"},
		{key: "ACME-31", parent: "ACME-32", status: "triage", label: true},
		{key: "ACME-34", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
		{key: "DEMO-1", recorded: true, at: phase.Testing, status: tested, generation: 1, label: true},
		{key: "DEMO-2", recorded: true, at: phase.Done, status: "done", generation: 1, label: true},
	} {
		r.issue(f)
	}
	at := record.ReportedPlace
	none := record.TaskPlace{}
	owner, defaults := record.PlanSourceOwner, record.PlanSourceDefault
	coder := []record.PlanRole{{Issue: "ACME-10", Generation: 1, Role: "coder", PlanVersion: 1, Type: plan.TypeImplementation, Prompt: "Write the code."}}
	for _, f := range []planFixture{
		{issue: "ACME-1", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskRunning, place: at(1), givers: []string{"ACME-1"}, minute: 1},
		{issue: "ACME-2", generation: 1, version: 1, source: owner, steps: "implementer:owner reviewer", state: record.TaskWaiting, place: none, givers: []string{"ACME-2"}, minute: 2},
		{issue: "ACME-3", generation: 1, version: 1, source: owner, steps: "implementer tester acceptance", state: record.TaskStopped, place: at(2), givers: []string{"ACME-3"}, minute: 3},
		{issue: "ACME-4", generation: 1, source: defaults, steps: "implementer tester reviewer acceptance:owner", state: record.TaskRunning, place: at(1), minute: 4},
		{issue: "ACME-5", generation: 1, source: defaults, steps: "tester", state: record.TaskRunning, place: at(1), minute: 5},
		{issue: "ACME-6", generation: 1, source: defaults, steps: "tester", state: record.TaskDone, place: none, minute: 6},
		{issue: "ACME-7", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-7"}, minute: 7},
		{issue: "ACME-7", generation: 2, source: defaults, steps: "implementer tester reviewer acceptance:owner", state: record.TaskRunning, place: at(1), minute: 8},
		{issue: "ACME-8", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-8"}, minute: 9},
		{issue: "ACME-8", generation: 2, version: 2, source: owner, steps: "implementer tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-21"}, minute: 10},
		{issue: "ACME-9", generation: 1, version: 1, source: owner, steps: "implementer reviewer acceptance:x", state: record.TaskWaiting, place: none, givers: []string{"ACME-9"}, minute: 11},
		{issue: "ACME-10", generation: 1, version: 1, source: owner, steps: "implementer coder", state: record.TaskWaiting, place: none, givers: []string{"ACME-10"}, minute: 12, roles: coder},
		{issue: "ACME-11", generation: 1, source: defaults, steps: "tester", state: record.TaskStopped, place: at(1), minute: 13},
		{issue: "ACME-12", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-12"}, minute: 14},
		{issue: "ACME-13", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-13"}, minute: 15},
		{issue: "ACME-14", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskStopped, place: at(1), givers: []string{"ACME-14"}, minute: 16},
		{issue: "ACME-15", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-22", "ACME-15"}, minute: 17},
		{issue: "ACME-16", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskDone, place: none, givers: []string{"ACME-16"}, minute: 19},
		{issue: "ACME-17", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskDone, place: none, givers: []string{"ACME-17"}, minute: 20},
		{issue: "ACME-18", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-18"}, minute: 21},
		{issue: "ACME-19", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskDone, place: none, givers: []string{"ACME-19"}, minute: 22},
		{issue: "ACME-20", generation: 1, version: 2, source: owner, earlier: "implementer:x reviewer:owner", steps: "implementer:z reviewer:owner", state: record.TaskDone, place: none, givers: []string{"ACME-20"}, minute: 23},
		{issue: "ACME-34", generation: 1, version: 1, source: owner, steps: "implementer reviewer", state: record.TaskDone, place: none, givers: []string{"ACME-34"}, minute: 24},
		{issue: "ACME-23", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-23"}, minute: 25},
		{issue: "ACME-24", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskLeft, place: none, givers: []string{"ACME-24"}, minute: 26},
		{issue: "ACME-25", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-25"}, minute: 27},
		{issue: "ACME-27", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-27"}, minute: 28},
		{issue: "ACME-28", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-28"}, minute: 29},
		{issue: "ACME-31", generation: 0, version: 1, source: owner, steps: "tester", state: record.TaskWaiting, place: none, givers: []string{"ACME-31"}, minute: 30},
		{issue: "DEMO-1", generation: 1, version: 1, source: owner, steps: "tester", state: record.TaskRunning, place: at(1), givers: []string{"DEMO-1"}, minute: 31},
		{issue: "DEMO-2", generation: 1, version: 2, source: owner, earlier: "implementer:x reviewer:owner", steps: "implementer:z reviewer:owner", state: record.TaskDone, place: none, givers: []string{"DEMO-2"}, minute: 32},
	} {
		r.plan(f)
	}
	r.group("ACME-12", "owner")
	r.group("ACME-13", "default")
	r.group("ACME-14", "default")
	r.openRetro("ACME-19", architectOf(t, "ACME-19"))
	// The later version names z over the earlier version's rows, where x's key holds the role's
	// name, so z takes the first numbered name (record.NameAgents): the retro after the close is
	// owed to that claim, not to the role's own.
	for _, key := range []string{"ACME-20", "DEMO-2"} {
		if z, want := r.agent(key, "z"), agentOf(t, key, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)); z != want {
			t.Fatalf("z of %s runs on %s, want %s", key, z, want)
		}
	}
	r.openRetro("ACME-20", r.agent("ACME-20", "z"))
	r.openRetro("ACME-34", r.agent("ACME-34", "implementer"))
	r.openRetro("DEMO-2", r.agent("DEMO-2", "z"))
	r.write("queued handover", func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow("ACME-23", record.PersonHandoverStatusWrite("todo", "backlog"), time.Now())
		if err != nil {
			return err
		}
		return r.records.Enqueue(ctx, tx, row)
	})

	one := func(issue, task, state, place, phase, status, step, reason string, generation int, own string, minute int, givers []string, group string) listedLine {
		tokens := make([]string, len(givers))
		for i, giver := range givers {
			tokens[i] = string(architectOf(t, giver))
		}
		return listedLine{issue: issue, task: task, state: state, place: place, at: phase, status: status, step: step, reason: reason, generation: int64(generation), own: own, givenAt: givenAt(minute).Format(time.RFC3339), givers: tokens, group: group}
	}
	both := func(issue, task, state, place, phase, status string, generation int, own string, minute int, givers []string, group string) []listedLine {
		return []listedLine{one(issue, task, state, place, phase, status, "", "no step implementer", generation, own, minute, givers, group), one(issue, task, state, place, phase, status, "1", "tester with no step implementer before it", generation, own, minute, givers, group)}
	}
	var expected []listedLine
	for _, lines := range [][]listedLine{
		both("ACME-1", "a", "running", "step 1", "testing", tested, 1, "1", 1, []string{"ACME-1"}, ""),
		both("ACME-12", "a", "waiting", "none", "admitted", todo, 0, "1", 14, []string{"ACME-12"}, "owner"),
		both("ACME-13", "a", "waiting", "none", "admitted", todo, 0, "1", 15, []string{"ACME-13"}, "default"),
		both("ACME-14", "a", "stopped", "step 1", "held", tested, 1, "1", 16, []string{"ACME-14"}, "default"),
		both("ACME-15", "a", "waiting", "none", "admitted", todo, 1, "1", 18, []string{"ACME-22", "ACME-15"}, ""),
		both("ACME-16", "a", "done", "none", "done", "done", 1, "1", 19, []string{"ACME-16"}, ""),
		both("ACME-17", "a", "done", "none", "admitted", todo, 1, "2", 20, []string{"ACME-17"}, ""),
		both("ACME-18", "a", "waiting", "none", "not recorded", "", 0, "", 21, []string{"ACME-18"}, ""),
		both("ACME-19", "a", "done", "none", "done", "done", 1, "1", 22, []string{"ACME-19"}, ""),
		{one("ACME-2", "a", "waiting", "none", "admitted", todo, "1", "implementer:owner, the key owner on a role but acceptance", 1, "1", 2, []string{"ACME-2"}, "")},
		{one("ACME-20", "a", "done", "none", "done", "done", "2", "reviewer:owner, the key owner on a role but acceptance", 1, "1", 23, []string{"ACME-20"}, "")},
		both("ACME-23", "a", "waiting", "none", "admitted", "backlog", 0, "1", 25, []string{"ACME-23"}, ""),
		both("ACME-24", "a", "left", "none", "done", todo, 1, "1", 26, []string{"ACME-24"}, ""),
		both("ACME-25", "a", "waiting", "none", "admitted", "backlog", 1, "1", 27, []string{"ACME-25"}, ""),
		both("ACME-27", "a", "waiting", "none", "admitted", todo, 1, "1", 28, []string{"ACME-27"}, ""),
		both("ACME-28", "a", "waiting", "none", "admitted", "icebox", 1, "1", 29, []string{"ACME-28"}, ""),
		{one("ACME-3", "a", "stopped", "step 2", "held", tested, "3", "acceptance with no key", 1, "1", 3, []string{"ACME-3"}, "")},
		both("ACME-31", "a", "waiting", "none", "not recorded", "", 0, "", 30, []string{"ACME-31"}, ""),
		both("ACME-5", "default", "running", "step 1", "testing", tested, 1, "1", 5, nil, ""),
		both("ACME-7", "a", "waiting", "none", "implementing", workflow.PhaseStatus(phase.Implementing), 0, "2", 7, []string{"ACME-7"}, ""),
		both("ACME-8", "a", "waiting", "none", "admitted", todo, 1, "2", 9, []string{"ACME-8"}, ""),
		{one("ACME-9", "a", "waiting", "none", "admitted", todo, "3", "acceptance:x, a key on acceptance but owner", 1, "1", 11, []string{"ACME-9"}, "")},
		{one("ACME-10", "a", "waiting", "none", "admitted", todo, "2", "coder of the type implementation after the step implementer", 1, "1", 12, []string{"ACME-10"}, "")},
		both("ACME-11", "default", "stopped", "step 1", "held", tested, 1, "1", 13, nil, ""),
	} {
		expected = append(expected, lines...)
	}
	render := func(lines []listedLine) []string {
		var out []string
		for _, line := range lines {
			out = append(out, line.String())
		}
		slices.Sort(out)
		return out
	}
	firstList := render(expected)
	assertLines(t, "list before a giver moves", r.list(), firstList)
	r.dispatch["ACME-21"].parent = "ACME-30"
	r.putRecord(*r.dispatch["ACME-21"], "ACME-30")
	assertLines(t, "list after its newer giver leaves its tree", r.list(), firstList)
	linesOf := func(issue string, selected ...string) []string {
		var lines []string
		for _, line := range r.listed() {
			if line.issue == issue {
				lines = append(lines, checkLine(issue, fmt.Sprint(line.generation), line.task, line.step, line.reason, selected...))
			}
		}
		if len(lines) == 0 {
			t.Fatalf("%s has no listed line", issue)
		}
		return lines
	}
	retroLine := func(issue string, selected ...string) []string {
		return []string{checkLine(issue, "1", "", "", "", selected...)}
	}
	sortedCheck := func(reads string, pending intakePending) []string {
		lines := r.check(reads, pending)
		slices.Sort(lines)
		return lines
	}
	in := r.newIntake(js)
	drained := r.drainRead(in)
	if drained != (intakePending{Store: "none"}) {
		t.Fatalf("idle drain = %+v", drained)
	}
	active := []string{"in_workflow", "record_status", "status", "label"}
	activeKeys := []string{"ACME-1", "ACME-2", "ACME-3", "ACME-5", "ACME-7", "ACME-8", "ACME-9", "ACME-10", "ACME-11", "ACME-12", "ACME-13", "ACME-14", "ACME-15", "ACME-17", "ACME-27"}
	var first []string
	for _, key := range activeKeys {
		first = append(first, linesOf(key, active...)...)
	}
	first = slices.Concat(first, linesOf("ACME-19", "open_retro"), linesOf("ACME-20", "open_retro"), retroLine("ACME-34", "open_retro"), linesOf("ACME-23", "label", "queued_write"), linesOf("ACME-24", "record_status", "status", "label"), linesOf("ACME-25", "label"), linesOf("ACME-28", "label"), linesOf("ACME-31", "label"), linesOf("ACME-18", "status"))
	slices.Sort(first)
	assertLines(t, "first check", sortedCheck(r.reads(), drained), first)
	var unread []string
	for _, key := range activeKeys {
		unread = append(unread, linesOf(key, "in_workflow", "record_status", "missing_key")...)
	}
	unread = slices.Concat(unread, linesOf("ACME-19", "missing_key", "open_retro"), linesOf("ACME-20", "missing_key", "open_retro"), retroLine("ACME-34", "open_retro"), linesOf("ACME-23", "missing_key", "queued_write"), linesOf("ACME-24", "record_status", "missing_key"), linesOf("ACME-16", "missing_key"), linesOf("ACME-18", "missing_key"), linesOf("ACME-25", "missing_key"), linesOf("ACME-28", "missing_key"), linesOf("ACME-31", "missing_key"))
	slices.Sort(unread)
	assertLines(t, "first check with no Dispatch reads", sortedCheck("[]", drained), unread)
	acts := r.acts(r.reads())
	wantActs := []act{{"ACME-26", "move to backlog"}, {"ACME-26", "take the label legion off"}}
	for _, key := range []string{"ACME-1", "ACME-10", "ACME-11", "ACME-12", "ACME-13", "ACME-14", "ACME-15", "ACME-17", "ACME-18", "ACME-2", "ACME-23", "ACME-24", "ACME-25", "ACME-27", "ACME-28", "ACME-3", "ACME-31", "ACME-5", "ACME-7", "ACME-8", "ACME-9"} {
		switch key {
		case "ACME-18":
			wantActs = append(wantActs, act{key, "move to backlog"})
		case "ACME-23", "ACME-25", "ACME-28", "ACME-31":
			wantActs = append(wantActs, act{key, "take the label legion off"})
		default:
			wantActs = append(wantActs, act{key, "move to backlog"}, act{key, "take the label legion off"})
		}
	}
	if !slices.Equal(acts, wantActs) {
		t.Fatalf("acts = %v, want %v", acts, wantActs)
	}
	demo := *r.dispatch["DEMO-3"]
	if refused := r.carryOut(acts, "ACME-18"); !slices.Equal(refused, []string{"ACME-27"}) {
		t.Fatalf("refused moves = %v, want ACME-27 with its foreign open child", refused)
	}
	for key, want := range map[string]issueFixture{"ACME-28": {status: "icebox"}, "ACME-31": {status: "triage"}, "ACME-23": {status: "backlog"}, "ACME-25": {status: "backlog"}, "ACME-27": {status: todo, label: true}, "ACME-18": {status: todo}, "ACME-26": {status: "backlog"}, "ACME-16": {status: "done", label: true}, "ACME-19": {status: "done", label: true}, "ACME-20": {status: "done", label: true}} {
		if got := r.dispatch[key]; got.status != want.status || got.label != want.label {
			t.Fatalf("after acts %s = %s,label %t, want %s,%t", key, got.status, got.label, want.status, want.label)
		}
	}
	if *r.dispatch["DEMO-3"] != demo {
		t.Fatal("acts changed the foreign project")
	}
	second := slices.Concat(linesOf("ACME-27", active...), linesOf("ACME-19", "open_retro"), linesOf("ACME-20", "open_retro"), retroLine("ACME-34", "open_retro"), linesOf("ACME-23", "queued_write"), linesOf("ACME-18", "status"))
	slices.Sort(second)
	assertLines(t, "second check", sortedCheck(r.reads(), r.drainRead(in)), second)
	r.moveStatus("DEMO-3", "done")
	if refused := r.carryOut(r.acts(r.reads()), "ACME-18"); len(refused) != 0 {
		t.Fatalf("moves still refused: %v", refused)
	}
	r.reportRetro("ACME-19", architectOf(t, "ACME-19"))
	r.reportRetro("ACME-20", r.agent("ACME-20", "z"))
	r.reportRetro("ACME-34", r.agent("ACME-34", "implementer"))
	r.exec(`delete from outbox where kind='dispatch_status' and issue='ACME-23'`)
	assertLines(t, "third check", sortedCheck(r.reads(), r.drainRead(in)), linesOf("ACME-18", "status"))
	r.carryOut(r.acts(r.reads()))
	if r.dispatch["ACME-18"].status != "backlog" {
		t.Fatal("held-back move was not carried out")
	}
	fourthReads := r.reads()
	assertLines(t, "fourth check", sortedCheck(fourthReads, r.drainRead(in)), nil)
	// This transformation is over the independent expected lines, not the SQL's output.
	fourth := slices.Clone(expected)
	for i := range fourth {
		switch fourth[i].issue {
		case "ACME-1", "ACME-2", "ACME-3", "ACME-5", "ACME-9", "ACME-10", "ACME-11", "ACME-14", "ACME-15", "ACME-24", "ACME-27":
			fourth[i].state, fourth[i].at, fourth[i].status = "left", "done", "backlog"
		case "ACME-7", "ACME-8", "ACME-12", "ACME-13", "ACME-17":
			fourth[i].at, fourth[i].status = "done", "backlog"
		}
	}
	assertLines(t, "fourth list retains all original generations and reasons", r.list(), render(fourth))
	var every []string
	for _, line := range r.listed() {
		every = append(every, checkLine(line.issue, fmt.Sprint(line.generation), line.task, line.step, line.reason, "intake_pending"))
	}
	slices.Sort(every)
	for _, run := range []struct {
		name             string
		undrain, redrain func(*refusedIntake)
	}{
		{"unpublished issue event", func(*refusedIntake) {
			r.exec(`insert into dispatch_fake.events (issue_key,payload) values ('ACME-1','{"type":"issue.updated"}')`)
		}, func(*refusedIntake) { r.exec(`update dispatch_fake.events set published_at=now()`) }},
		{"message not taken", func(in *refusedIntake) { in.publish(t, "ACME-1", "issue.updated"); in.waitCounts(t, 1, 0) }, func(in *refusedIntake) { in.take(t, true); in.waitCounts(t, 0, 0) }},
		{"message taken and not acknowledged", func(in *refusedIntake) {
			in.publish(t, "ACME-1", "issue.updated")
			in.take(t, false)
			in.waitCounts(t, 0, 1)
		}, func(in *refusedIntake) { *in = *r.newIntake(js) }},
		{"open give-up", func(*refusedIntake) {
			r.exec(`insert into intake_failures (project,consumer,subject,stream_seq,stored_at,payload,first_failed_at,updated_at,deliveries,given_up_at,give_up_reason) values ('ACME',$1,'notifications.dispatch.issue.ACME-1.issue.updated',1,now(),'{}',now(),now(),5,now(),'bound')`, dispatchConsumer)
		}, func(*refusedIntake) { r.exec(`update intake_failures set closed_at=now(),closed_how='applied'`) }},
		{"stored event after delivered sequence with zero counts", func(in *refusedIntake) {
			in.publish(t, "ACME-18", "issue.updated")
			in.waitCounts(t, 1, 0)
			in.fake.uncounted = true
		}, func(in *refusedIntake) { in.fake.uncounted = false; in.take(t, true); in.waitCounts(t, 0, 0) }},
		{"store lookup fails", func(in *refusedIntake) { in.fake.failStore = true }, func(in *refusedIntake) { in.fake.failStore = false }},
		{"unpublished project merge-holds document", func(*refusedIntake) {
			r.exec(`insert into dispatch_fake.artifacts (id,project_key,slug) values ('00000000-0000-0000-0000-000000000001','ACME','merge-holds-md')`)
			r.exec(`insert into dispatch_fake.events (artifact_id,project_key,payload) values ('00000000-0000-0000-0000-000000000001','ACME','{"type":"artifact.version"}')`)
		}, func(*refusedIntake) { r.exec(`update dispatch_fake.events set published_at=now()`) }},
	} {
		run.undrain(in)
		assertLines(t, "fourth check with "+run.name, sortedCheck(fourthReads, r.drainRead(in)), every)
		run.redrain(in)
		assertLines(t, "redrained after "+run.name, sortedCheck(fourthReads, r.drainRead(in)), nil)
	}
	empty := newRefusedRig(t)
	empty.issue(issueFixture{key: "ACME-40", recorded: true, at: phase.Reviewing, status: workflow.PhaseStatus(phase.Reviewing), generation: 1, label: true})
	empty.plan(planFixture{issue: "ACME-40", generation: 1, version: 2, source: owner, earlier: "implementer:x reviewer", steps: "implementer:z reviewer", state: record.TaskRunning, place: at(2), givers: []string{"ACME-40"}, minute: 40})
	if lines := empty.list(); len(lines) != 0 {
		t.Fatalf("empty inventory lists %v", lines)
	}
	emptyIntake := empty.newIntake(js)
	emptyIntake.publish(t, "ACME-40", "issue.updated")
	emptyIntake.waitCounts(t, 1, 0)
	assertLines(t, "empty list with pending close", empty.check("[]", empty.drainRead(emptyIntake)), []string{checkLine("", "", "", "", "", "intake_pending")})
	emptyIntake.take(t, true)
	emptyIntake.waitCounts(t, 0, 0)
	assertLines(t, "empty list after drain", empty.check("[]", empty.drainRead(emptyIntake)), nil)
}
