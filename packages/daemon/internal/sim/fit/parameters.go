package fit

import (
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
)

// This file writes each model's parameters into the fit manifest: what a reader of a fit
// checks, and what a forecast compares with the same parameter fitted on the held-out window
// alone, to name the model whose fitted value differs most from that window's own.

// The names of the models, as the manifest and the forecast document give them.
const (
	modelSegments  = "the work segments"
	modelSendBacks = "the send-backs"
	modelChecks    = "the checks"
	modelQueue     = "the merge queue"
	modelOther     = "the merge queue of other projects"
	modelAnswers   = "the answers of a person"
	modelConflicts = "the conflicts"
	modelLoops     = "the conflict loops"
	modelLoad      = "the load of the signals"
)

// parametersOf is each model's parameters, in one fixed order.
func parametersOf(m Models) []Parameter {
	var out []Parameter
	add := func(model, name string, value float64) {
		out = append(out, Parameter{Model: model, Name: name, Value: value})
	}
	for _, each := range m.Segments {
		lengths, turns := []sim.Duration(nil), 0
		var worked, inTurn time.Duration
		for _, outcome := range each.Outcomes {
			lengths = append(lengths, outcome.Lengths...)
			for at, length := range outcome.Lengths {
				worked += length.Duration()
				if at >= len(outcome.Turns) {
					continue
				}
				turns += len(outcome.Turns[at])
				for _, stretch := range sim.Stretches(outcome.Turns[at]) {
					inTurn += stretch.For.Duration()
				}
			}
			add(modelSegments, fmt.Sprintf("%s ending %s: segments", each.Phase, outcomeWord(outcome.Outcome)), float64(len(outcome.Lengths)))
		}
		add(modelSegments, fmt.Sprintf("%s: segments", each.Phase), float64(len(lengths)))
		add(modelSegments, fmt.Sprintf("%s: mean minutes", each.Phase), meanMinutes(lengths))
		add(modelSegments, fmt.Sprintf("%s: mean turns a segment", each.Phase), share(float64(turns), float64(len(lengths))))
		add(modelSegments, fmt.Sprintf("%s: the share of its time a worker is in a turn", each.Phase), share(inTurn.Hours(), worked.Hours()))
	}
	for _, each := range m.SendBacks {
		sent := 0
		for _, cause := range each.Causes {
			sent += cause.Count
			add(modelSendBacks, fmt.Sprintf("%s by %s: chance", each.Phase, cause.Cause), share(float64(cause.Count), float64(each.Segments)))
			for _, move := range each.Moves {
				if move.Cause == cause.Cause {
					add(modelSendBacks, fmt.Sprintf("%s by %s: the share that moved to %s", each.Phase, cause.Cause, move.To),
						share(float64(move.Count), float64(cause.Count)))
				}
			}
		}
		add(modelSendBacks, fmt.Sprintf("%s: chance", each.Phase), share(float64(sent), float64(each.Segments)))
	}
	for _, each := range m.Checks {
		add(modelChecks, each.Repo+": checks", float64(each.Passed+each.Failed))
		add(modelChecks, each.Repo+": mean minutes", meanMinutes(each.Lengths))
		add(modelChecks, each.Repo+": the share that passed", share(float64(each.Passed), float64(each.Passed+each.Failed)))
	}
	for _, each := range m.Queues {
		model := modelQueue
		if each.Other {
			model = modelOther
		}
		stays := len(each.Merged) + len(each.Removed)
		add(model, each.Repo+": stays", float64(stays))
		add(model, each.Repo+": the share that merged", share(float64(len(each.Merged)), float64(stays)))
		add(model, each.Repo+": mean minutes of a stay that merged", meanMinutes(each.Merged))
		add(model, each.Repo+": mean minutes of a stay that was removed", meanMinutes(each.Removed))
		add(model, each.Repo+": mean minutes to enter again", meanMinutes(each.ReEnter))
		failed, lengths := 0, make([]sim.Duration, 0, len(each.Groups))
		for _, group := range each.Groups {
			lengths = append(lengths, group.Length)
			if group.Failed {
				failed++
			}
		}
		add(model, each.Repo+": groups", float64(len(each.Groups)))
		add(model, each.Repo+": mean minutes of a group's run", meanMinutes(lengths))
		add(model, each.Repo+": the share of groups that failed", share(float64(failed), float64(len(each.Groups))))
		for _, cause := range each.Causes {
			add(model, fmt.Sprintf("%s: removals by %s", each.Repo, cause.Cause), float64(cause.Count))
		}
	}
	add(modelAnswers, "answers", float64(len(m.Answers)))
	add(modelAnswers, "mean minutes", meanMinutes(m.Answers))
	add(modelConflicts, "stretches", float64(m.Conflicts.Stretches))
	add(modelConflicts, "stretches that conflicted", float64(m.Conflicts.Conflicts))
	add(modelConflicts, "the base term", m.Conflicts.Base)
	add(modelConflicts, "the term on the merges of the base branch", m.Conflicts.Merges)
	loopTurns, loopLengths := 0, make([]sim.Duration, 0, len(m.Loops))
	for _, loop := range m.Loops {
		loopTurns += loop.Turns()
		loopLengths = append(loopLengths, sim.Duration(loop.Length()))
	}
	add(modelLoops, "loops", float64(len(m.Loops)))
	add(modelLoops, "mean minutes", meanMinutes(loopLengths))
	add(modelLoops, "mean turns a loop", share(float64(loopTurns), float64(len(m.Loops))))
	if len(m.Load.Incomplete) == 0 {
		add(modelLoad, "uncached input tokens for each minute of an issue in flight", m.Load.Tokens)
		add(modelLoad, "kills for each hour of an issue in flight", m.Load.Kills)
		add(modelLoad, "issue-hours in flight", m.Load.IssueHours)
	}
	return out
}

// outcomeWord is the word a segment's outcome is named by, and "no word" for a segment the
// record ends with none.
func outcomeWord(outcome string) string {
	if outcome == "" {
		return "no word"
	}
	return outcome
}

// meanMinutes is the mean of the lengths in minutes, and 0 for none.
func meanMinutes(lengths []sim.Duration) float64 {
	total := 0.0
	for _, each := range lengths {
		total += each.Duration().Minutes()
	}
	return share(total, float64(len(lengths)))
}

// share is part over whole, and 0 for a whole of none.
func share(part, whole float64) float64 {
	if whole == 0 {
		return 0
	}
	return part / whole
}
