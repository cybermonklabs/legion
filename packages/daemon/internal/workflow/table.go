package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type TriggerKind string

const (
	TriggerGateOpened          TriggerKind = "gate_opened"
	TriggerPlannerCompleted    TriggerKind = "planner_completed"
	TriggerImplementationReady TriggerKind = "implementation_ready"
	TriggerTesterPassed        TriggerKind = "tester_passed"
	TriggerTesterFailed        TriggerKind = "tester_failed"
	TriggerReviewApproved      TriggerKind = "review_approved"
	TriggerReviewRejected      TriggerKind = "review_rejected"
	TriggerStepPassed          TriggerKind = "step_passed"
	TriggerStepFailed          TriggerKind = "step_failed"
	TriggerRetroCompleted      TriggerKind = "retro_completed"
	TriggerPullRequestMerged   TriggerKind = "pull_request_merged"
	TriggerChecksPassed        TriggerKind = "checks_passed"
	TriggerSignOff             TriggerKind = "sign_off"
	TriggerBackward            TriggerKind = "backward"
)

type EffectKind string

const (
	EffectSuspend EffectKind = "suspend"
	EffectStart   EffectKind = "start"
	EffectNotice  EffectKind = "notice"
	EffectLinger  EffectKind = "linger"
)

type Snapshot struct {
	Phase             phase.Phase
	HasOpenOrMergedPR bool
	GateOpen          bool
}

type Row struct {
	From      phase.Phase
	Trigger   TriggerKind
	Guard     func(Snapshot) bool
	To        phase.Phase
	FromPlace record.TaskPlace
	ToPlace   record.TaskPlace
	Effects   []EffectKind
}

func allow(Snapshot) bool { return true }

func hasOpenOrMergedPR(s Snapshot) bool { return s.HasOpenOrMergedPR }

var Table = TableOf(phase.Order)

var stepRows = []struct {
	from    phase.Phase
	trigger TriggerKind
	guard   func(Snapshot) bool
	to      phase.Phase
}{
	{phase.Planning, TriggerPlannerCompleted, allow, ""},
	{phase.Implementing, TriggerImplementationReady, hasOpenOrMergedPR, ""},
	{phase.Testing, TriggerTesterPassed, allow, ""},
	{phase.Testing, TriggerTesterFailed, allow, phase.Implementing},
	{phase.Reviewing, TriggerReviewApproved, allow, ""},
	{phase.Accepting, TriggerSignOff, allow, ""},
	{phase.Reviewing, TriggerReviewRejected, allow, phase.Implementing},
	{phase.Step, TriggerStepPassed, allow, ""},
	{phase.Step, TriggerStepFailed, allow, phase.Implementing},
	{phase.Retro, TriggerRetroCompleted, allow, ""},
}

func TableOf(line []phase.Phase) []Row {
	rows := []Row{{From: phase.Admitted, Trigger: TriggerGateOpened, Guard: allow, To: line[0], ToPlace: placeAt(line, 0),
		Effects: effectsInto(line[0])}}
	for _, step := range stepRows {
		for at, from := range line {
			if from != step.from {
				continue
			}
			if step.to == "" && at+1 == len(line) {
				here := placeAt(line, at)
				rows = append(rows, Row{From: from, Trigger: step.trigger, Guard: step.guard, To: phase.Done, FromPlace: here,
					ToPlace: here, Effects: []EffectKind{EffectNotice}})
				continue
			}
			next := at + 1
			if step.to != "" {
				if next = slices.Index(line[:at], step.to); next < 0 {
					continue
				}
			}
			to := line[next]
			rows = append(rows, Row{From: from, Trigger: step.trigger, Guard: step.guard, To: to, FromPlace: placeAt(line, at),
				ToPlace: placeAt(line, next), Effects: effectsInto(to)})
		}
	}
	if slices.Contains(line, phase.Merging) {
		merge := record.TaskPlace{Kind: record.PlaceMerge}
		rows = append(rows,
			Row{From: phase.Merging, Trigger: TriggerPullRequestMerged, Guard: allow, To: phase.Verifying,
				FromPlace: merge, ToPlace: merge, Effects: []EffectKind{EffectNotice}},
			Row{From: phase.Verifying, Trigger: TriggerChecksPassed, Guard: allow, To: phase.Done,
				FromPlace: merge, ToPlace: merge, Effects: []EffectKind{EffectSuspend, EffectNotice, EffectLinger}})
	}
	return append(rows, backwardRows(line)...)
}

func StoredTableOf(line []phase.Phase) []Row {
	table := TableOf(line)
	type move struct {
		from, to record.TaskPlace
		trigger  TriggerKind
	}
	held := make(map[move]bool, len(table))
	for _, row := range table {
		held[move{row.FromPlace, row.ToPlace, row.Trigger}] = true
	}
	rows := table
	for at, from := range line {
		fromPlace := placeAt(line, at)
		if fromPlace.Kind != record.PlaceStep {
			continue
		}
		for _, step := range stepRows {
			if step.from != from || step.to == "" {
				continue
			}
			for back := range at {
				to := placeAt(line, back)
				if held[move{fromPlace, to, step.trigger}] {
					continue
				}
				rows = append(rows, Row{From: from, Trigger: step.trigger, Guard: step.guard, To: line[back], FromPlace: fromPlace,
					ToPlace: to, Effects: effectsInto(line[back])})
			}
		}
	}
	return rows
}

func placeAt(line []phase.Phase, at int) record.TaskPlace {
	switch line[at] {
	case phase.Retro:
		return record.TaskPlace{Kind: record.PlaceRetro}
	case phase.Merging:
		return record.TaskPlace{Kind: record.PlaceMerge}
	}
	return record.TaskPlace{Kind: record.PlaceStep, Position: at + 1}
}

func effectsInto(to phase.Phase) []EffectKind {
	if to == phase.Accepting {
		return []EffectKind{EffectNotice}
	}
	return []EffectKind{EffectStart, EffectNotice}
}

func backwardRows(line []phase.Phase) []Row {
	rows := make([]Row, 0, len(line)*(len(line)-1)/2)
	for at, from := range line {
		for back, to := range line[:at] {
			rows = append(rows, Row{From: from, Trigger: TriggerBackward, Guard: allow, To: to, FromPlace: placeAt(line, at),
				ToPlace: placeAt(line, back), Effects: []EffectKind{EffectStart, EffectNotice}})
		}
	}
	return rows
}

func PhaseStatus(to phase.Phase) string {
	return phaseStatus[to]
}

var phaseStatus = map[phase.Phase]string{
	phase.Admitted:         "",
	phase.AwaitingPerson:   "",
	phase.AwaitingChildren: "in_progress",
	phase.Planning:         "in_progress",
	phase.Implementing:     "in_progress",
	phase.Testing:          "testing",
	phase.Reviewing:        "needs_review",
	phase.Step:             "in_progress",
	phase.Accepting:        "needs_review",
	phase.Retro:            "retro",
	phase.Merging:          "retro",
	phase.Verifying:        "testing",
	phase.Done:             "done",
	phase.Held:             "",
}
