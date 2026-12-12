package fit

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file fits every model of the spec's R5 on the windows a caller gives, reading the
// events inside each window's own span alone: a collected window holds reads before its start
// and after its end, and a segment, a stay or an ask the span does not hold whole belongs to
// another release's work.

// Fit fits the models on the windows given and answers them with their manifest: each window
// with its sha256 and span, the commit of the simulator that fitted them, and each model's
// parameters. It reads only the events inside each window's own span.
func Fit(windows []Window, commit string) Models {
	models := Models{Format: Format, Manifest: Manifest{Commit: commit}}
	segments := map[phase.Phase]map[string]*Outcome{}
	sendBacks := map[phase.Phase]*SendBacks{}
	checks := map[string]*Checks{}
	queues := map[queueKey]*Queue{}
	var stretches []sim.ConflictStretch

	for _, each := range windows {
		w := each.W
		models.Manifest.Windows = append(models.Manifest.Windows, Fitted{
			Name: each.Name, SHA256: each.SHA256, Project: w.Project, From: w.From, To: w.To,
		})
		// One reading of the window's send-backs serves its send-back chances, its conflict
		// stretches and its loops, so the fit reads the index of each branch once per window.
		moves := sim.ReadConflictMoves(w)
		for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
			iss := w.Issues[key]
			if iss.Project != w.Project {
				continue
			}
			fitSegments(w, iss, moves, segments, sendBacks)
			models.Answers = append(models.Answers, fitAnswers(w, iss)...)
		}
		for _, name := range slices.Sorted(maps.Keys(w.Repositories)) {
			fitRepository(w, name, checks, queues)
		}
		stretches = append(stretches, moves.Stretches()...)
		models.Loops = append(models.Loops, moves.Loops()...)
		models.Load = addLoad(models.Load, w)
	}
	models.Conflicts = sim.FitConflicts(stretches)
	models.Segments = orderedSegments(segments)
	models.SendBacks = orderedSendBacks(sendBacks)
	models.Checks = orderedChecks(checks)
	models.Queues = orderedQueues(queues)
	models.Load = rateLoad(models.Load)
	models.Manifest.Parameters = parametersOf(models)
	return models
}

// queueKey is one merge queue model: a repository, and whether it is of the entries of other
// projects, which are fitted apart.
type queueKey struct {
	repo  string
	other bool
}

// holdsSpan says whether the window's own span holds the whole of [from, to): a stretch that
// begins before the span or ends at or after its end belongs to the reach around it, which
// another release may have run.
func holdsSpan(w window.Window, from, to time.Time) bool {
	return !from.Before(w.From) && !to.IsZero() && to.Before(w.To)
}

// fitSegments reads the work segments of one issue the window's span holds whole into the
// lengths and the turns of their phase and outcome, and the send-back the record shows at the
// end of each, with the phase it moved the work back to, into the chances of that phase. moves
// says which send-backs of the window a conflicting head made (sim.ConflictMoves). A segment that
// a turn whose end the record cannot show may reach (sim.UnknownTurnIn) has no turns the record
// shows, so it gives no length and turns; its send-back is still the record's.
func fitSegments(w window.Window, iss *window.Issue, moves *sim.ConflictMoves, segments map[phase.Phase]map[string]*Outcome, sendBacks map[phase.Phase]*SendBacks) {
	for _, segment := range iss.Timeline.Segments {
		if !holdsSpan(w, segment.Start, segment.End) {
			continue
		}
		in := phase.Phase(segment.Phase)
		if sim.UnknownTurnIn(iss.Timeline.Turns, segment.Start, segment.End) == nil {
			byOutcome, held := segments[in]
			if !held {
				byOutcome = map[string]*Outcome{}
				segments[in] = byOutcome
			}
			group, held := byOutcome[segment.Outcome]
			if !held {
				group = &Outcome{Outcome: segment.Outcome}
				byOutcome[segment.Outcome] = group
			}
			group.Lengths = append(group.Lengths, sim.Duration(segment.End.Sub(segment.Start)))
			group.Turns = append(group.Turns, sim.TurnsIn(iss.Timeline.Turns, segment.Start, segment.End))
		}

		chance, held := sendBacks[in]
		if !held {
			chance = &SendBacks{Phase: in}
			sendBacks[in] = chance
		}
		chance.Segments++
		if move, sent := sentBackAt(iss, segment.End, moves); sent {
			addCause(&chance.Causes, move.Cause)
			addMove(&chance.Moves, move.Cause, phase.Phase(move.To))
		}
	}
}

// sentBackAt is the backward phase move with a cause the record shows at the moment ends, and
// whether it shows one; a move a conflicting head made is none: a forecast draws every conflict
// through the conflict model of R2, which its run asks at each read of a merge state, so a
// conflict counted here too would be drawn twice. moves decides which moves a conflicting head
// made (sim.ConflictMoves). Git's verdicts can prove that no conflicting head made a checks_red
// move with the cause red_checks_or_conflict. Such a move is an ordinary send-back. It keeps the
// cause that the record gives it.
func sentBackAt(iss *window.Issue, ends time.Time, moves *sim.ConflictMoves) (window.PhaseMove, bool) {
	for _, move := range iss.Timeline.Moves {
		if move.Cause == "" || !move.At.Equal(ends) || moves.Conflict(iss, move) {
			continue
		}
		if phase.MovesBack(phase.Phase(move.From), phase.Phase(move.To)) {
			return move, true
		}
	}
	return window.PhaseMove{}, false
}

// addMove counts one more move back of the cause to the phase to among moves, in the order the
// moves were first read.
func addMove(moves *[]MoveCount, cause string, to phase.Phase) {
	for at := range *moves {
		if (*moves)[at].Cause == cause && (*moves)[at].To == to {
			(*moves)[at].Count++
			return
		}
	}
	*moves = append(*moves, MoveCount{Cause: cause, To: to, Count: 1})
}

// addCause counts one more of the cause among counts, in the order the causes were first read.
func addCause(counts *[]CauseCount, cause string) { addCauses(counts, cause, 1) }

// addCauses counts count more of the cause among counts.
func addCauses(counts *[]CauseCount, cause string, count int) {
	for at := range *counts {
		if (*counts)[at].Cause == cause {
			(*counts)[at].Count += count
			return
		}
	}
	*counts = append(*counts, CauseCount{Cause: cause, Count: count})
}

// fitAnswers is the time a person took to answer each ask of the issue the window's span holds
// whole.
func fitAnswers(w window.Window, iss *window.Issue) []sim.Duration {
	var answers []sim.Duration
	for _, ask := range iss.Asks {
		if holdsSpan(w, ask.Opened, ask.Answered) {
			answers = append(answers, sim.Duration(ask.Answered.Sub(ask.Opened)))
		}
	}
	return answers
}

// fitRepository reads one repository's checks and merge queue: the length and the result of
// each check of a pull request, the run of each merge group, the length of each stay with its
// outcome, the cause of each removal, and the time a removed pull request took to enter again.
func fitRepository(w window.Window, name string, checks map[string]*Checks, queues map[queueKey]*Queue) {
	repo := w.Repositories[name]
	check, held := checks[name]
	if !held {
		check = &Checks{Repo: name}
		checks[name] = check
	}
	for _, pull := range repo.PullRequests {
		for _, run := range pull.Checks {
			if !holdsSpan(w, run.Started, run.Ended) {
				continue
			}
			check.Lengths = append(check.Lengths, sim.Duration(run.Ended.Sub(run.Started)))
			if run.Conclusion == "success" {
				check.Passed++
			} else {
				check.Failed++
			}
		}
	}
	for _, other := range []bool{false, true} {
		key := queueKey{repo: name, other: other}
		queue, held := queues[key]
		if !held {
			queue = &Queue{Repo: name, Other: other}
			queues[key] = queue
		}
		if !other {
			for _, group := range repo.MergeGroups {
				if !holdsSpan(w, group.Start, group.End) {
					continue
				}
				queue.Groups = append(queue.Groups, GroupRun{
					Length: sim.Duration(group.End.Sub(group.Start)),
					Failed: group.Conclusion != "" && group.Conclusion != "success",
				})
			}
		}
		for _, pull := range repo.PullRequests {
			if pull.OtherProject != other {
				continue
			}
			fitStays(w, pull, queue)
		}
	}
}

// fitStays reads each stay of one pull request the window's span holds whole: its length under
// the outcome it ended in, the cause of a removal, and the time it took to enter again after
// one.
func fitStays(w window.Window, pull window.PullRequest, queue *Queue) {
	last := time.Time{}
	for _, stay := range pull.QueueStays {
		if !holdsSpan(w, stay.Entered, stay.Exited) {
			last = time.Time{}
			continue
		}
		length := sim.Duration(stay.Exited.Sub(stay.Entered))
		if stay.Merged {
			queue.Merged = append(queue.Merged, length)
		} else {
			queue.Removed = append(queue.Removed, length)
			addCause(&queue.Causes, stay.ExitCause)
		}
		if !last.IsZero() {
			queue.ReEnter = append(queue.ReEnter, sim.Duration(stay.Entered.Sub(last)))
		}
		last = time.Time{}
		if !stay.Merged {
			last = stay.Exited
		}
	}
}

// recordedLoad is what one window's record holds of the signals that move with the work in
// flight: the uncached input tokens of the minutes inside the window's own span, and the
// memory guard's kills inside it.
func recordedLoad(w window.Window) (tokens int64, kills int) {
	in := window.Span{From: w.From, To: w.To}
	for _, minute := range w.Signals.Provider {
		if in.Holds(minute.Minute) {
			tokens += minute.Uncached
		}
	}
	for _, kill := range w.Signals.Kills {
		if in.Holds(kill.At) {
			kills++
		}
	}
	return tokens, kills
}

// addLoad adds one window's record of the signals that move with the work in flight to the
// totals the load models are fitted from: the uncached input tokens of the minutes inside the
// span, the kills inside it, the issue-hours in flight the record shows, and the span's hours.
func addLoad(load sim.LoadModel, w window.Window) sim.LoadModel {
	tokens, kills := recordedLoad(w)
	load.RecordedTokens += tokens
	load.RecordedKills += kills
	card := sim.Score(w)
	load.IssueHours += card.InFlight.Hours
	for _, gap := range card.Incomplete {
		if slices.Contains(gap.Measures, "inFlight") {
			gap.Measures = []string{"load.issueHours", "load.tokens", "load.kills"}
			load.Incomplete = append(load.Incomplete, gap)
		}
	}
	load.Hours += w.To.Sub(w.From).Hours()
	return load
}

// rateLoad is the load models' rates: the uncached input tokens for each minute of an issue in
// flight and the kills for each hour of one. A fit over no issue-hour in flight gives no rate,
// which forecasts no load.
func rateLoad(load sim.LoadModel) sim.LoadModel {
	if len(load.Incomplete) > 0 || load.IssueHours <= 0 {
		return load
	}
	load.Tokens = float64(load.RecordedTokens) / (load.IssueHours * 60)
	load.Kills = float64(load.RecordedKills) / load.IssueHours
	return load
}

// orderedSegments is the segments by phase in the workflow's own order, each phase's outcomes
// by name, so that one set of windows gives one fit.
func orderedSegments(segments map[phase.Phase]map[string]*Outcome) []Segments {
	var out []Segments
	for _, in := range orderedPhases(slices.Collect(maps.Keys(segments))) {
		each := Segments{Phase: in}
		for _, name := range slices.Sorted(maps.Keys(segments[in])) {
			each.Outcomes = append(each.Outcomes, *segments[in][name])
		}
		out = append(out, each)
	}
	return out
}

// orderedSendBacks is the send-back chances by phase in the workflow's own order.
func orderedSendBacks(sendBacks map[phase.Phase]*SendBacks) []SendBacks {
	var out []SendBacks
	for _, in := range orderedPhases(slices.Collect(maps.Keys(sendBacks))) {
		out = append(out, *sendBacks[in])
	}
	return out
}

// orderedPhases is the phases in the workflow's own order, and by name for a phase the
// workflow does not hold.
func orderedPhases(phases []phase.Phase) []phase.Phase {
	slices.SortFunc(phases, func(a, b phase.Phase) int {
		at, bt := slices.Index(phase.Order, a), slices.Index(phase.Order, b)
		if at != bt {
			return at - bt
		}
		return strings.Compare(string(a), string(b))
	})
	return phases
}

// orderedChecks is the checks by repository, in the order of their names.
func orderedChecks(checks map[string]*Checks) []Checks {
	var out []Checks
	for _, name := range slices.Sorted(maps.Keys(checks)) {
		out = append(out, *checks[name])
	}
	return out
}

// orderedQueues is the merge queue models by repository, each project's own before the entries
// of other projects.
func orderedQueues(queues map[queueKey]*Queue) []Queue {
	keys := slices.Collect(maps.Keys(queues))
	slices.SortFunc(keys, func(a, b queueKey) int {
		if a.repo != b.repo {
			return strings.Compare(a.repo, b.repo)
		}
		switch {
		case a.other == b.other:
			return 0
		case a.other:
			return 1
		}
		return -1
	})
	out := make([]Queue, 0, len(keys))
	for _, key := range keys {
		out = append(out, *queues[key])
	}
	return out
}
