package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var allWorkflowTriggers = []TriggerKind{
	TriggerGateOpened, TriggerPlannerCompleted, TriggerImplementationReady, TriggerTesterPassed,
	TriggerTesterFailed, TriggerReviewApproved, TriggerReviewRejected, TriggerStepPassed, TriggerStepFailed,
	TriggerRetroCompleted, TriggerPullRequestMerged, TriggerChecksPassed, TriggerSignOff, TriggerBackward,
}

var testLines = [][]phase.Phase{
	phase.Order,
	{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging},
	{phase.Planning, phase.Implementing, phase.Accepting, phase.Retro, phase.Merging},
	{phase.Implementing, phase.Retro, phase.Merging},
	{phase.Implementing, phase.Reviewing, phase.Testing, phase.Retro, phase.Merging},
	{phase.Implementing, phase.Accepting, phase.Reviewing, phase.Retro, phase.Merging},
	{phase.Implementing, phase.Planning, phase.Retro, phase.Merging},
	{phase.Implementing, phase.Step, phase.Retro, phase.Merging},
	{phase.Implementing, phase.Reviewing},
}

func todaysTable() []Row {
	rows := []Row{
		{From: phase.Admitted, Trigger: TriggerGateOpened, Guard: allow, To: phase.Planning, Effects: []EffectKind{EffectStart, EffectNotice}},
		{From: phase.Planning, Trigger: TriggerPlannerCompleted, Guard: allow, To: phase.Implementing, Effects: []EffectKind{EffectStart, EffectNotice}},
		{From: phase.Implementing, Trigger: TriggerImplementationReady, Guard: func(s Snapshot) bool { return s.HasOpenOrMergedPR }, To: phase.Testing, Effects: []EffectKind{EffectStart, EffectNotice}},
		{From: phase.Testing, Trigger: TriggerTesterPassed, Guard: allow, To: phase.Reviewing, Effects: []EffectKind{EffectStart, EffectNotice}},
		{From: phase.Testing, Trigger: TriggerTesterFailed, Guard: allow, To: phase.Implementing, Effects: []EffectKind{EffectStart, EffectNotice}},
		{From: phase.Reviewing, Trigger: TriggerReviewApproved, Guard: allow, To: phase.Accepting, Effects: []EffectKind{EffectNotice}},
		{From: phase.Accepting, Trigger: TriggerSignOff, Guard: allow, To: phase.Retro, Effects: []EffectKind{EffectStart, EffectNotice}},
		{From: phase.Reviewing, Trigger: TriggerReviewRejected, Guard: allow, To: phase.Implementing, Effects: []EffectKind{EffectStart, EffectNotice}},
		{From: phase.Retro, Trigger: TriggerRetroCompleted, Guard: allow, To: phase.Merging, Effects: []EffectKind{EffectStart, EffectNotice}},
		{From: phase.Merging, Trigger: TriggerPullRequestMerged, Guard: allow, To: phase.Verifying, Effects: []EffectKind{EffectNotice}},
		{From: phase.Verifying, Trigger: TriggerChecksPassed, Guard: allow, To: phase.Done, Effects: []EffectKind{EffectSuspend, EffectNotice, EffectLinger}},
	}
	for _, text := range phase.BackwardPairs() {
		from, to, _ := phase.ParsePair(text)
		rows = append(rows, Row{From: from, Trigger: TriggerBackward, Guard: allow, To: to, Effects: []EffectKind{EffectStart, EffectNotice}})
	}
	return rows
}

func TestAWalkWithNoPlanRowsMovesByTodaysTable(t *testing.T) {
	t.Parallel()
	want, got := todaysTable(), todaysWalk().table()
	if len(got) != len(want) {
		t.Fatalf("the table of a walk with no plan rows has %d rows, want today's %d", len(got), len(want))
	}
	snapshots := []Snapshot{{}, {HasOpenOrMergedPR: true}, {GateOpen: true}, {HasOpenOrMergedPR: true, GateOpen: true}}
	for i := range want {
		g, w := got[i], want[i]
		if g.From != w.From || g.Trigger != w.Trigger || g.To != w.To || !slices.Equal(g.Effects, w.Effects) {
			t.Fatalf("row %d = %s/%s -> %s %v, want today's %s/%s -> %s %v", i, g.From, g.Trigger, g.To, g.Effects, w.From, w.Trigger, w.To, w.Effects)
		}
		if g.Guard == nil {
			t.Fatalf("row %d (%s/%s) has no guard", i, g.From, g.Trigger)
		}
		for _, s := range snapshots {
			if g.Guard(s) != w.Guard(s) {
				t.Fatalf("row %d (%s/%s) guards %+v %t, today's %t", i, g.From, g.Trigger, s, g.Guard(s), w.Guard(s))
			}
		}
	}
}

func TestTheTableHasOneRowOfTheMergeIntoVerifying(t *testing.T) {
	t.Parallel()
	for _, line := range testLines {
		table := TableOf(line)
		chosen := func(from phase.Phase, trigger TriggerKind, snapshot Snapshot) (phase.Phase, int) {
			var to phase.Phase
			rows := 0
			for _, row := range table {
				if row.From != from || row.Trigger != trigger {
					continue
				}
				rows++
				if to == "" && row.Guard(snapshot) {
					to = row.To
				}
			}
			return to, rows
		}
		if slices.Contains(line, phase.Merging) {
			if to, rows := chosen(phase.Merging, TriggerPullRequestMerged, Snapshot{Phase: phase.Merging}); to != phase.Verifying || rows != 1 {
				t.Fatalf("line %v: a merge moves to %q over %d merge rows, want verifying over one", line, to, rows)
			}
			if to, rows := chosen(phase.Verifying, TriggerChecksPassed, Snapshot{Phase: phase.Verifying}); to != phase.Done || rows != 1 {
				t.Fatalf("line %v: the checks' pass moves verifying to %q over %d rows, want done over one", line, to, rows)
			}
		}
		for _, row := range table {
			if row.From == phase.Verifying && row.Trigger != TriggerChecksPassed {
				t.Fatalf("line %v: verifying moves on %s to %s, want only the checks' pass out of it", line, row.Trigger, row.To)
			}
		}
	}
}

func TestTheLastStepOfALineThatDoesNotMergeMovesToDone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		line    []phase.Phase
		trigger TriggerKind
	}{
		{[]phase.Phase{phase.Implementing, phase.Reviewing}, TriggerReviewApproved},
		{[]phase.Phase{phase.Implementing}, TriggerImplementationReady},
	} {
		last := len(tc.line)
		var done []Row
		for _, row := range TableOf(tc.line) {
			if row.From == phase.Retro || row.From == phase.Merging || row.From == phase.Verifying {
				t.Fatalf("the table of %v holds the row %s/%s -> %s, out of a phase the line does not walk", tc.line, row.From, row.Trigger, row.To)
			}
			if row.To == phase.Done {
				done = append(done, row)
			}
		}
		if len(done) != 1 || done[0].From != tc.line[last-1] || done[0].Trigger != tc.trigger {
			t.Fatalf("the rows of %v into done = %+v, want the one pass of its last step", tc.line, done)
		}
	}
	merges := TableOf([]phase.Phase{phase.Implementing, phase.Retro, phase.Merging})
	var into []phase.Phase
	for _, row := range merges {
		if row.Trigger == TriggerRetroCompleted || row.Trigger == TriggerPullRequestMerged {
			into = append(into, row.To)
		}
	}
	if !slices.Equal(into, []phase.Phase{phase.Merging, phase.Verifying}) {
		t.Fatalf("the retro's and the merge's rows of a line that merges move into %v, want merging, then verifying", into)
	}
}

func TestEveryLineHasARowForEachPhaseAndTrigger(t *testing.T) {
	t.Parallel()
	for _, line := range testLines {
		if err := validateTable(line, TableOf(line)); err != nil {
			t.Errorf("line %v: %v", line, err)
		}
	}
}

func TestBackwardRowsOfEachLineAreItsOwnPairs(t *testing.T) {
	t.Parallel()
	for _, line := range testLines {
		var want []string
		for at, from := range line {
			for _, to := range line[:at] {
				want = append(want, phase.Pair(from, to))
			}
		}
		if len(want) == 0 {
			t.Fatalf("line %v has no backward pair to compare: the control read nothing", line)
		}
		if keepsTodaysOrder(line) {
			var fromPhase []string
			for _, pair := range phase.BackwardPairs() {
				if from, to, _ := phase.ParsePair(pair); slices.Contains(line, from) && slices.Contains(line, to) {
					fromPhase = append(fromPhase, pair)
				}
			}
			if !slices.Equal(want, fromPhase) {
				t.Fatalf("line %v keeps today's order, and its pairs %v are not its pairs of phase.BackwardPairs %v", line, want, fromPhase)
			}
		}
		var fromTrigger []string
		for _, row := range TableOf(line) {
			pair := phase.Pair(row.From, row.To)
			if row.Trigger == TriggerBackward {
				fromTrigger = append(fromTrigger, pair)
			}
			if returnsWork(row.Trigger) && !slices.Contains(want, pair) {
				t.Fatalf("line %v: the %s row %s moves the work to no phase before it on the line, want one of %v", line, row.Trigger, pair, want)
			}
		}
		if !slices.Equal(fromTrigger, want) {
			t.Fatalf("line %v: %s rows = %v, want %v", line, TriggerBackward, fromTrigger, want)
		}
	}
}

func keepsTodaysOrder(line []phase.Phase) bool {
	last := -1
	for _, p := range line {
		at := slices.Index(phase.Order, p)
		if at <= last {
			return false
		}
		last = at
	}
	return true
}

func TestTheTableOfALineInAnyOrderGoesBackByTheLine(t *testing.T) {
	t.Parallel()
	rowsOf := func(line []phase.Phase, trigger TriggerKind) []string {
		var pairs []string
		for _, row := range TableOf(line) {
			if row.Trigger == trigger {
				pairs = append(pairs, phase.Pair(row.From, row.To))
			}
		}
		return pairs
	}
	reviewFirst := []phase.Phase{phase.Implementing, phase.Reviewing, phase.Testing, phase.Retro, phase.Merging}
	want := []string{"reviewing-implementing", "testing-implementing", "testing-reviewing", "retro-implementing", "retro-reviewing",
		"retro-testing", "merging-implementing", "merging-reviewing", "merging-testing", "merging-retro"}
	backward := rowsOf(reviewFirst, TriggerBackward)
	if !slices.Equal(backward, want) {
		t.Fatalf("the backward rows of %v = %v, want %v", reviewFirst, backward, want)
	}
	if today := rowsOf(phase.Order, TriggerBackward); !slices.Contains(today, "reviewing-testing") || slices.Contains(today, "testing-reviewing") {
		t.Fatalf("control: the backward rows of today's line %v = %v, want reviewing-testing and no testing-reviewing", phase.Order, today)
	}
	if approved := rowsOf(reviewFirst, TriggerReviewApproved); !slices.Equal(approved, []string{"reviewing-testing"}) {
		t.Fatalf("review_approved of %v = %v, want reviewing-testing", reviewFirst, approved)
	}
	plannerAfter := []phase.Phase{phase.Implementing, phase.Planning, phase.Retro, phase.Merging}
	if completed := rowsOf(plannerAfter, TriggerPlannerCompleted); !slices.Equal(completed, []string{"planning-retro"}) {
		t.Fatalf("planner_completed of %v = %v, want planning-retro", plannerAfter, completed)
	}
	if !slices.Contains(rowsOf(plannerAfter, TriggerBackward), "planning-implementing") {
		t.Fatalf("the table of %v has no backward row planning-implementing: %v", plannerAfter, rowsOf(plannerAfter, TriggerBackward))
	}
}

func TestTwoPlacesThatRunAsStepAreTwoRows(t *testing.T) {
	t.Parallel()
	line := []phase.Phase{phase.Implementing, phase.Step, phase.Step, phase.Retro, phase.Merging}
	step := func(n int) record.TaskPlace { return record.TaskPlace{Kind: record.PlaceStep, Position: n} }
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	targets := func(rows []Row, trigger TriggerKind, from record.TaskPlace) []record.TaskPlace {
		var to []record.TaskPlace
		for _, row := range rows {
			if row.Trigger == trigger && row.FromPlace == from {
				to = append(to, row.ToPlace)
			}
		}
		return to
	}
	stored, plain := StoredTableOf(line), TableOf(line)
	for _, tc := range []struct {
		name    string
		rows    []Row
		trigger TriggerKind
		from    record.TaskPlace
		want    []record.TaskPlace
	}{
		{"TableOf: step 2 passes to step 3", plain, TriggerStepPassed, step(2), []record.TaskPlace{step(3)}},
		{"TableOf: step 3 passes to the retro", plain, TriggerStepPassed, step(3), []record.TaskPlace{retro}},
		{"StoredTableOf: step 2 passes to step 3", stored, TriggerStepPassed, step(2), []record.TaskPlace{step(3)}},
		{"StoredTableOf: step 3 passes to the retro", stored, TriggerStepPassed, step(3), []record.TaskPlace{retro}},
		{"StoredTableOf: step 3 fails to step 1 and to step 2", stored, TriggerStepFailed, step(3), []record.TaskPlace{step(1), step(2)}},
		{"StoredTableOf: step 2 fails to step 1 alone", stored, TriggerStepFailed, step(2), []record.TaskPlace{step(1)}},
		{"StoredTableOf: step 3 moves back to step 1 and to step 2", stored, TriggerBackward, step(3), []record.TaskPlace{step(1), step(2)}},
	} {
		if got := targets(tc.rows, tc.trigger, tc.from); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %s from %+v goes to %+v, want %+v", tc.name, tc.trigger, tc.from, got, tc.want)
		}
	}
}

func validateTable(line []phase.Phase, rows []Row) error {
	for _, current := range phase.All {
		for _, trigger := range allWorkflowTriggers {
			hasRow := false
			for _, row := range rows {
				if row.From != current || row.Trigger != trigger {
					continue
				}
				hasRow = true
				if row.To == "" || row.Guard == nil || len(row.Effects) == 0 {
					return fmt.Errorf("%s/%s is not a complete transition row", current, trigger)
				}
				if want, ok := wantTarget(line, current, trigger); ok && row.To != want {
					return fmt.Errorf("%s/%s moves to %s, want %s", current, trigger, row.To, want)
				}
			}
			if workflowTransitionRequired(line, current, trigger) {
				if !hasRow {
					return fmt.Errorf("%s/%s is missing a transition row", current, trigger)
				}
				continue
			}
			if hasRow {
				return fmt.Errorf("%s/%s has a row where %q says it is ignored", current, trigger, namedIgnore(current, trigger))
			}
			if namedIgnore(current, trigger) == "" {
				return fmt.Errorf("%s/%s has neither a row nor a named ignore", current, trigger)
			}
		}
	}
	for _, from := range phase.All {
		for _, to := range requiredBackwardTargets(line, from) {
			if !hasBackwardRow(rows, from, to) {
				return fmt.Errorf("%s/backward -> %s is missing a transition row", from, to)
			}
		}
	}
	for _, row := range rows {
		if !workflowTransitionRequired(line, row.From, row.Trigger) {
			return fmt.Errorf("%s/%s is not a declared transition", row.From, row.Trigger)
		}
		if row.Trigger == TriggerBackward && !containsPhase(requiredBackwardTargets(line, row.From), row.To) {
			return fmt.Errorf("%s/backward -> %s is not a declared backward edge", row.From, row.To)
		}
	}
	return nil
}

func hasBackwardRow(rows []Row, from, to phase.Phase) bool {
	for _, row := range rows {
		if row.From == from && row.Trigger == TriggerBackward && row.To == to {
			return true
		}
	}
	return false
}

func workflowTransitionRequired(line []phase.Phase, from phase.Phase, trigger TriggerKind) bool {
	in := func(p phase.Phase) bool { return from == p && slices.Contains(line, p) }
	switch trigger {
	case TriggerGateOpened:
		return from == phase.Admitted
	case TriggerPlannerCompleted:
		return in(phase.Planning)
	case TriggerImplementationReady:
		return in(phase.Implementing)
	case TriggerTesterPassed, TriggerTesterFailed:
		return in(phase.Testing)
	case TriggerReviewApproved, TriggerReviewRejected:
		return in(phase.Reviewing)
	case TriggerStepPassed, TriggerStepFailed:
		return in(phase.Step)
	case TriggerRetroCompleted:
		return in(phase.Retro)
	case TriggerPullRequestMerged:
		return in(phase.Merging)
	case TriggerChecksPassed:
		return from == phase.Verifying && slices.Contains(line, phase.Merging)
	case TriggerSignOff:
		return in(phase.Accepting)
	case TriggerBackward:
		return len(requiredBackwardTargets(line, from)) != 0
	default:
		return false
	}
}

func wantTarget(line []phase.Phase, from phase.Phase, trigger TriggerKind) (phase.Phase, bool) {
	switch trigger {
	case TriggerGateOpened:
		return line[0], true
	case TriggerTesterFailed, TriggerReviewRejected, TriggerStepFailed:
		return phase.Implementing, true
	case TriggerPullRequestMerged:
		return phase.Verifying, true
	case TriggerChecksPassed:
		return phase.Done, true
	case TriggerBackward:
		return "", false
	}
	at := slices.Index(line, from)
	if at < 0 || at+1 >= len(line) {
		return "", false
	}
	return line[at+1], true
}

func requiredBackwardTargets(line []phase.Phase, from phase.Phase) []phase.Phase {
	if at := slices.Index(line, from); at > 0 {
		return line[:at]
	}
	return nil
}

func containsPhase(phases []phase.Phase, wanted phase.Phase) bool {
	for _, candidate := range phases {
		if candidate == wanted {
			return true
		}
	}
	return false
}

func namedIgnore(current phase.Phase, trigger TriggerKind) string {
	if current == phase.AwaitingChildren {
		return awaitingChildrenIgnores[trigger]
	}
	return fmt.Sprintf("%s does not advance %s", trigger, current)
}

var awaitingChildrenIgnores = map[TriggerKind]string{
	TriggerGateOpened:          "a parent in awaiting_children has started its phases, so no gate's opening starts its first",
	TriggerPlannerCompleted:    "the planner's completion of a phase the wait stopped is refused, HANDOFF_NOT_CURRENT_PHASE",
	TriggerImplementationReady: "the implementer's completion of a phase the wait stopped is refused, HANDOFF_NOT_CURRENT_PHASE; a push of its moves the head and nothing else",
	TriggerTesterPassed:        "the tester's completion of a phase the wait stopped is refused, HANDOFF_NOT_CURRENT_PHASE",
	TriggerTesterFailed:        "the tester's completion of a phase the wait stopped is refused, HANDOFF_NOT_CURRENT_PHASE",
	TriggerReviewApproved:      "a review GitHub records during the wait is recorded and starts no phase",
	TriggerReviewRejected:      "a review GitHub records during the wait is recorded and starts no phase",
	TriggerStepPassed:          "the completion of a step of a role the issue's plan defines, of a phase the wait stopped, is refused, HANDOFF_NOT_CURRENT_PHASE",
	TriggerStepFailed:          "the completion of a step of a role the issue's plan defines, of a phase the wait stopped, is refused, HANDOFF_NOT_CURRENT_PHASE",
	TriggerRetroCompleted:      "no retro runs before the parent is accepted, after its children",
	TriggerPullRequestMerged:   "a merge during the wait is recorded on the pull request and read at the return",
	TriggerChecksPassed:        "the checks' pass closes only an issue in verifying (judgeClose), and a parent in awaiting_children never stands there",
	TriggerSignOff:             "sign_off on a parent in awaiting_children is refused, WAITING_ON_CHILDREN",
	TriggerBackward:            "request_backward_move on a parent in awaiting_children is refused, WAITING_ON_CHILDREN",
}

func TestEveryTriggerInAwaitingChildrenIsANamedIgnore(t *testing.T) {
	t.Parallel()
	for _, row := range Table {
		if row.From == phase.AwaitingChildren {
			t.Errorf("the table holds a row out of awaiting_children (%s -> %s), want none: only the admission pass's return leaves it", row.Trigger, row.To)
		}
	}
}
