package sim

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the conflict decisions of the spec's R2. A conflict with the base keeps its
// recorded time and outcome where the run's rule does not move the wait of the head. Where the
// rule moves it, git's merge of that head with the base the branch stands at then decides,
// where the window's collection holds that merge, and otherwise a model fitted on the window's
// own recorded conflicts decides. A conflict between two pull requests of one queue, or of one
// merge window, is decided the same way, from git's merge of the two heads. A run counts each
// kind of decision (ConflictReport).

// ConflictSource is how a run decided one conflict question.
type ConflictSource string

const (
	// FromRecord is a read the rule did not move: the head stands on the commit the record's
	// own read names and the base branch at the commit it names, so the record's outcome
	// stands, at the moment the record gave it.
	FromRecord ConflictSource = "kept-as-recorded"
	// FromGitBase is git's merge of the head with the base branch's commit in force at the
	// run's moment, which the window's verdicts hold.
	FromGitBase ConflictSource = "git-with-the-base"
	// FromGitHeads is git's merge of two pull requests' heads, which the window's pair
	// verdicts hold, or the paths git read of the two heads where they share none.
	FromGitHeads ConflictSource = "git-between-two-heads"
	// FromWindowModel is the model fitted on the window's own recorded conflicts.
	FromWindowModel ConflictSource = "the-window's-model"
	// FromOtherModel is the model the caller gave the run (Options.Conflicts), which R5's
	// forecast fits on the other windows.
	FromOtherModel ConflictSource = "the-other-windows-model"
)

// ConflictSources is every kind of decision, in the order a run's output counts them.
var ConflictSources = []ConflictSource{FromRecord, FromGitBase, FromGitHeads, FromWindowModel, FromOtherModel}

// Why git's verdicts could not answer a question, which sends it to the model: the record
// holds no pull request of the issue; the window holds no git reading of the head, of a commit
// of the base branch or of the other head; the base branch took a commit after the pull
// request's own merge; the merges the run's base holds are not the first of the merges git read
// the head against; and, for two heads, the paths git read of them share none, which is what
// the collection reads a pair by.
const (
	reasonNeverRan   = "never-ran"
	reasonMissing    = "missing"
	reasonAfterMerge = "after-merge"
	reasonOrder      = "order"
	reasonNoShare    = "no-shared-path"
)

// The words GitHub answers a read of a pull request's merge state with, as the daemon's log
// line holds them (the record's Mergeability and MergeState).
const (
	mergeableMergeable   = "MERGEABLE"
	mergeableConflicting = "CONFLICTING"
	mergeStateDirty      = "dirty"
)

// The words the window's recorded phase moves name a conflict by, as the reader writes them.
const (
	triggerConflict = "conflict"
	causeConflict   = "conflict"
)

// ConflictDecision is one conflict question a run answered: when, what of, the answer, and how
// it was reached.
type ConflictDecision struct {
	// At is the moment the conflict falls at in the run, and Recorded the moment of the read
	// the record holds, the zero time for a question between two heads, which no read of the
	// record answers. A conflict the rule did not move keeps the recorded moment (R2).
	At       time.Time `json:"at"`
	Recorded time.Time `json:"recorded,omitzero"`
	// Issue is the issue whose work the pull request is, Repo its repository.
	Issue string `json:"issue,omitempty"`
	Repo  string `json:"repo"`
	// PullRequest is the pull request whose merge the question is of, and With the pull
	// request its merge would add a conflict to, 0 for a read of a head against its base.
	PullRequest int `json:"pullRequest"`
	With        int `json:"with,omitempty"`
	// Head is the commit the pull request stood on, and Base the commit of the base branch it
	// was read against, "" for a question between two heads.
	Head string `json:"head,omitempty"`
	Base string `json:"base,omitempty"`
	// Phase is the phase the issue stood in when the run answered the question, "" for a
	// question between two heads, which is of no issue's phase.
	Phase phase.Phase `json:"phase,omitempty"`
	// Conflict is the answer and Source how the run reached it; Reason names what git's
	// verdicts lacked, for a question the model decided or the paths alone answered.
	Conflict bool           `json:"conflict"`
	Source   ConflictSource `json:"source"`
	Reason   string         `json:"reason,omitempty"`
}

// ConflictReport is what a run answered of the conflicts of R2: how many decisions of each kind
// it made, every kind named whether it reached it or not, and each decision in the order it
// made them.
type ConflictReport struct {
	Counts    map[ConflictSource]int `json:"counts"`
	Decisions []ConflictDecision     `json:"decisions,omitempty"`
}

// ConflictStretch is one observation the conflict model is fitted on: one stretch of an issue's
// recorded work in which its pull request stood on a head that could conflict with its base,
// with the phase it ended in, the merges the base branch took while it stood, whether any of
// those merges changes a path the head changes, whether the daemon came up inside it, and
// whether it ended in a conflict.
//
// It names no release part of a window and no day: a term of either carries to no other
// window, and R5's forecast fits this same model on the other windows (the owner's answer that
// the generator is fixed, not left broken).
type ConflictStretch struct {
	Phase    phase.Phase `json:"phase"`
	Merges   int         `json:"merges"`
	Shares   bool        `json:"shares"`
	Boot     bool        `json:"boot"`
	Conflict bool        `json:"conflict"`
}

// ConflictPhase is the model's reading of one phase a stretch ended in: how many of the
// stretches it was fitted on ended in that phase, how many of those in a conflict, and the
// term the phase takes beside the base, nil for the base's own phase (conflictBase) and for a
// phase that takes none.
type ConflictPhase struct {
	Stretches int      `json:"stretches"`
	Conflicts int      `json:"conflicts"`
	Term      *float64 `json:"term,omitempty"`
}

// ConflictModel is the chance that a stretch ends in a conflict: a logistic model of the phase
// it ends in, the merges its base branch took while it stood (log2 of one and them), whether
// those merges change a path its head changes, and whether the daemon came up inside it,
// fitted by maximum likelihood (FitConflicts).
//
// A model fitted on stretches that all conflicted gives a chance of one, and one fitted on
// stretches where none did gives a chance of none; neither is fitted further, since the
// likelihood of such stretches rises only as a term runs to infinity.
type ConflictModel struct {
	// Stretches is how many stretches the model was fitted on and Conflicts how many of them
	// ended in a conflict.
	Stretches int `json:"stretches"`
	Conflicts int `json:"conflicts"`
	// Base is the term of a stretch of the base's phase with no merge, no shared path and no
	// boot; Merges the term on log2 of one and the merges; Shares and Boot the terms of a
	// stretch whose merges change a path of its head and of one the daemon came up inside,
	// each nil where the stretches identify none.
	Base   float64  `json:"base"`
	Merges float64  `json:"merges"`
	Shares *float64 `json:"shares,omitempty"`
	Boot   *float64 `json:"boot,omitempty"`
	// Phases is each phase the stretches ended in, with its own stretches, conflicts and term.
	Phases map[phase.Phase]ConflictPhase `json:"phases,omitempty"`
}

// ConflictLoop is one conflict loop of a window's record, which a decision of R2 that finds a
// conflict where the record held none adds to an issue's work: the lengths of the work
// segments the issue ran between the send-back and its return into the phase the send-back
// left, and the length of that returning segment. A draw takes one recorded loop whole, its
// turns and all, so the loop a run adds is a loop the record shows and not a length of its own.
type ConflictLoop struct {
	Rework []Duration `json:"rework,omitempty"`
	Return Duration   `json:"return"`
}

// ConflictCounts is how many conflicts a run decided, by the phase the issue stood in: what a
// run over seeds keeps of each seed (Report.ConflictPhases), so that a reader sees the
// conflicts of every seed and not of the first alone.
type ConflictCounts map[phase.Phase]int

// ByPhase is how many of the report's decisions answered a conflict, by the phase.
func (r ConflictReport) ByPhase() ConflictCounts {
	counts := ConflictCounts{}
	for _, decision := range r.Decisions {
		if decision.Conflict && decision.Phase != "" {
			counts[decision.Phase]++
		}
	}
	return counts
}

// Turns is how many work segments the loop took: its rework and the segment it returned in.
func (l ConflictLoop) Turns() int { return len(l.Rework) + 1 }

// Length is how long the whole loop took.
func (l ConflictLoop) Length() time.Duration {
	total := time.Duration(l.Return)
	for _, each := range l.Rework {
		total += time.Duration(each)
	}
	return total
}

// Duration is a time.Duration written in JSON as Go's duration text, so that a fitted model
// reads as the lengths a person can check.
type Duration time.Duration

// Duration is d as a time.Duration.
func (d Duration) Duration() time.Duration { return time.Duration(d) }

// MarshalText writes d as time.Duration.String does.
func (d Duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

// UnmarshalText reads text as time.ParseDuration does.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return fmt.Errorf("sim: read a length: %w", err)
	}
	*d = Duration(parsed)
	return nil
}

// conflictBase is the phase the model's base term stands for: merging, where every stretch that
// ends in a merge ends, so a window that merges anything holds stretches of the base.
const conflictBase = phase.Merging

// fitRidge is added to the diagonal of the information the fit inverts, so stretches that
// separate, or whose merges never vary, still give a step. It is far below the information of
// any term the stretches identify.
const fitRidge = 1e-9

// Chance is the chance that a stretch of the phase in, whose base branch took merges merges
// while it stood, which change a path of its head where shares says so and inside which the
// daemon came up where boot says so, ends in a conflict. A phase the model holds no term of
// reads the base's own chance.
func (m ConflictModel) Chance(in phase.Phase, merges int, shares, boot bool) float64 {
	switch {
	case m.Stretches == 0, m.Conflicts == 0:
		return 0
	case m.Conflicts == m.Stretches:
		return 1
	}
	eta := m.Base + m.Merges*math.Log2(1+float64(merges))
	if fit, read := m.Phases[in]; read && fit.Term != nil {
		eta += *fit.Term
	}
	if shares && m.Shares != nil {
		eta += *m.Shares
	}
	if boot && m.Boot != nil {
		eta += *m.Boot
	}
	return logistic(eta)
}

// FitConflicts fits the conflict model to stretches by maximum likelihood: Newton-Raphson with
// step halving on the base, the merges term, the term of each phase that takes one, the shared
// path term and the boot term together, from zero, until a step gains less than 1e-12 of
// log-likelihood, with a ridge on the information it inverts. A phase, the shared path or the
// boot takes a term of its own only where both groups it sets apart hold a conflict and a
// stretch without one, so that no term runs off to infinity.
//
// R5's forecast calls it on the stretches of the other windows (WindowStretches of each), and a
// run on those of its own window.
func FitConflicts(stretches []ConflictStretch) ConflictModel {
	m := ConflictModel{Stretches: len(stretches), Phases: map[phase.Phase]ConflictPhase{}}
	var shares, sharesConflicts, boots, bootConflicts int
	for _, stretch := range stretches {
		fit := m.Phases[stretch.Phase]
		fit.Stretches++
		if stretch.Conflict {
			fit.Conflicts++
			m.Conflicts++
		}
		m.Phases[stretch.Phase] = fit
		if stretch.Shares {
			shares++
			if stretch.Conflict {
				sharesConflicts++
			}
		}
		if stretch.Boot {
			boots++
			if stretch.Conflict {
				bootConflicts++
			}
		}
	}
	if m.Conflicts == 0 || m.Conflicts == m.Stretches {
		return m
	}

	// The terms are the base, the merges term, then the term of each phase that takes one and
	// the terms of the shared path and the boot where they take one.
	termed := m.termedPhases()
	column := make(map[phase.Phase]int, len(termed))
	for _, in := range termed {
		column[in] = 2 + len(column)
	}
	k := 2 + len(column)
	sharesColumn, bootColumn := -1, -1
	if mixed(shares, sharesConflicts) && mixed(m.Stretches-shares, m.Conflicts-sharesConflicts) {
		sharesColumn, k = k, k+1
	}
	if mixed(boots, bootConflicts) && mixed(m.Stretches-boots, m.Conflicts-bootConflicts) {
		bootColumn, k = k, k+1
	}

	rows := make([][]float64, len(stretches))
	outcomes := make([]bool, len(stretches))
	for i, stretch := range stretches {
		row := make([]float64, k)
		row[0], row[1] = 1, math.Log2(1+float64(stretch.Merges))
		if at, takes := column[stretch.Phase]; takes {
			row[at] = 1
		}
		if stretch.Shares && sharesColumn >= 0 {
			row[sharesColumn] = 1
		}
		if stretch.Boot && bootColumn >= 0 {
			row[bootColumn] = 1
		}
		rows[i], outcomes[i] = row, stretch.Conflict
	}

	fitted := fitLogistic(rows, outcomes, k)
	m.Base, m.Merges = fitted[0], fitted[1]
	for in, at := range column {
		fit := m.Phases[in]
		term := fitted[at]
		fit.Term = &term
		m.Phases[in] = fit
	}
	if sharesColumn >= 0 {
		m.Shares = &fitted[sharesColumn]
	}
	if bootColumn >= 0 {
		m.Boot = &fitted[bootColumn]
	}
	return m
}

// termedPhases is the phases that take a term of their own in the fit, in the order of the
// workflow's phases: each but the base's whose stretches hold a conflict and a stretch without
// one, where the stretches no such term reads, which the base stands for, hold both as well.
func (m ConflictModel) termedPhases() []phase.Phase {
	order := func(in phase.Phase) int {
		if at := slices.Index(phase.Order, in); at >= 0 {
			return at
		}
		return len(phase.Order)
	}
	known := slices.SortedFunc(maps.Keys(m.Phases), func(a, b phase.Phase) int {
		if place := cmp.Compare(order(a), order(b)); place != 0 {
			return place
		}
		return cmp.Compare(a, b)
	})
	var termed []phase.Phase
	stretches, conflicts := m.Stretches, m.Conflicts
	for _, in := range known {
		fit := m.Phases[in]
		if in == conflictBase || !mixed(fit.Stretches, fit.Conflicts) {
			continue
		}
		termed = append(termed, in)
		stretches, conflicts = stretches-fit.Stretches, conflicts-fit.Conflicts
	}
	if !mixed(stretches, conflicts) {
		return nil
	}
	return termed
}

// mixed says whether stretches stretches, conflicts of them conflicts, hold a conflict and a
// stretch without one: the fit reads a term of their own from stretches that do alone.
func mixed(stretches, conflicts int) bool {
	return conflicts > 0 && conflicts < stretches
}

// fitLogistic is the maximum-likelihood fit of a logistic model of k terms on rows, outcomes
// holding whether each row conflicted: Newton-Raphson from zero with step halving, stopping at
// a step that gains less than 1e-12 of log-likelihood, with fitRidge on the diagonal of the
// observed information.
func fitLogistic(rows [][]float64, outcomes []bool, k int) []float64 {
	eta := func(terms, row []float64) float64 {
		sum := 0.0
		for j, value := range row {
			if value != 0 {
				sum += terms[j] * value
			}
		}
		return sum
	}
	loglik := func(terms []float64) float64 {
		sum := 0.0
		for i, row := range rows {
			v := eta(terms, row)
			if outcomes[i] {
				sum += v
			}
			sum -= log1pExp(v)
		}
		return sum
	}
	// information writes the gradient of the log-likelihood at terms into g and the observed
	// information into h, a symmetric matrix of order k by rows, with the ridge on its
	// diagonal.
	information := func(terms, g, h []float64) {
		clear(g)
		clear(h)
		for i, row := range rows {
			chance := logistic(eta(terms, row))
			residual := -chance
			if outcomes[i] {
				residual = 1 - chance
			}
			weight := chance * (1 - chance)
			for a, value := range row {
				if value == 0 {
					continue
				}
				g[a] += residual * value
				for b := a; b < k; b++ {
					if row[b] != 0 {
						h[a*k+b] += weight * value * row[b]
					}
				}
			}
		}
		for a := range k {
			for b := range a {
				h[a*k+b] = h[b*k+a]
			}
			h[a*k+a] += fitRidge
		}
	}

	terms, next, step := make([]float64, k), make([]float64, k), make([]float64, k)
	g, h, l := make([]float64, k), make([]float64, k*k), make([]float64, k*k)
	best := loglik(terms)
	for range 1000 {
		information(terms, g, h)
		cholesky(h, l, k)
		choleskySolve(l, k, g, step)
		gained, scale := best, 1.0
		for range 60 {
			for j := range terms {
				next[j] = terms[j] + scale*step[j]
			}
			if gained = loglik(next); gained >= best {
				break
			}
			scale /= 2
		}
		if gained < best {
			break
		}
		gain := gained - best
		copy(terms, next)
		best = gained
		if gain < 1e-12 {
			break
		}
	}
	return terms
}

// logistic is 1 / (1 + e^-x).
func logistic(x float64) float64 {
	if x >= 0 {
		return 1 / (1 + math.Exp(-x))
	}
	e := math.Exp(x)
	return e / (1 + e)
}

// log1pExp is log(1 + e^x), without overflow.
func log1pExp(x float64) float64 {
	if x > 0 {
		return x + math.Log1p(math.Exp(-x))
	}
	return math.Log1p(math.Exp(x))
}

// cholesky writes into l, by rows, the lower Cholesky factor of h, a symmetric matrix of order
// k that the fit's ridge keeps positive definite. A pivot at or below zero, which rounding
// alone can leave on such a matrix, is taken as the ridge.
func cholesky(h, l []float64, k int) {
	clear(l)
	for i := range k {
		for j := range i + 1 {
			sum := h[i*k+j]
			for at := range j {
				sum -= l[i*k+at] * l[j*k+at]
			}
			if i == j {
				if sum <= 0 {
					sum = fitRidge
				}
				l[i*k+j] = math.Sqrt(sum)
				continue
			}
			l[i*k+j] = sum / l[j*k+j]
		}
	}
}

// choleskySolve writes into z the solution of h z = g, l being the lower Cholesky factor of h.
func choleskySolve(l []float64, k int, g, z []float64) {
	y := make([]float64, k)
	for i := range k {
		sum := g[i]
		for j := range i {
			sum -= l[i*k+j] * y[j]
		}
		y[i] = sum / l[i*k+i]
	}
	for i := k - 1; i >= 0; i-- {
		sum := y[i]
		for j := i + 1; j < k; j++ {
			sum -= l[j*k+i] * z[j]
		}
		z[i] = sum / l[i*k+i]
	}
}

// WindowStretches is every stretch of the window's own project the conflict model is fitted on:
// one for each stretch of an issue's recorded work that began at or after the window's start
// and ended before its end, so a fit reads the window's own span alone and no stretch of the
// reach around it, which another release may have run.
func WindowStretches(w window.Window) []ConflictStretch {
	var out []ConflictStretch
	for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
		iss := w.Issues[key]
		if iss.Project != w.Project {
			continue
		}
		out = append(out, issueStretches(w, iss)...)
	}
	return out
}

// WindowLoops is every conflict loop of the window's own project, which a run draws the loop a
// decision adds from (ConflictLoop): one for each backward move a conflict made inside the
// window's own span, with the work segments the issue ran from that move until its return into
// the phase the move left. A loop the window's span does not hold whole is left out, as a fit
// reads that span alone (reading 10), and so is a move the issue never came back from.
//
// R5's forecast fits the same loops on the other windows and gives them to its runs
// (Options.Loops); a run that is given none draws from the loops of its own window.
func WindowLoops(w window.Window) []ConflictLoop {
	var out []ConflictLoop
	for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
		iss := w.Issues[key]
		if iss.Project != w.Project {
			continue
		}
		out = append(out, issueLoops(w, iss)...)
	}
	return out
}

// issueLoops is the conflict loops of one issue's record: for each backward move a conflict
// made, the segments that began at or after it until the first that is of the phase the move
// left, which is the segment the issue returned in.
func issueLoops(w window.Window, iss *window.Issue) []ConflictLoop {
	segments := slices.Clone(iss.Timeline.Segments)
	slices.SortStableFunc(segments, func(a, b window.WorkSegment) int { return a.Start.Compare(b.Start) })
	var out []ConflictLoop
	for _, move := range iss.Timeline.Moves {
		from := phase.Phase(move.From)
		if !isConflict(move.Cause) || !phase.MovesBack(from, phase.Phase(move.To)) {
			continue
		}
		if loop, whole := recordedLoop(w, segments, from, move.At); whole {
			out = append(out, loop)
		}
	}
	return out
}

// recordedLoop is the loop the conflict at the moment back opened: the lengths of the segments
// from that moment until the issue returned into the phase in, and the length of the segment
// it returned in. It is whole only where the window's own span holds every one of them.
func recordedLoop(w window.Window, segments []window.WorkSegment, in phase.Phase, back time.Time) (ConflictLoop, bool) {
	loop := ConflictLoop{}
	for _, segment := range segments {
		switch {
		case segment.Start.Before(back):
			continue
		case segment.End.IsZero() || segment.Start.Before(w.From) || !segment.End.Before(w.To):
			return ConflictLoop{}, false
		}
		length := Duration(segment.End.Sub(segment.Start))
		if phase.Phase(segment.Phase) == in {
			loop.Return = length
			return loop, true
		}
		loop.Rework = append(loop.Rework, length)
	}
	return ConflictLoop{}, false
}

// issueStretches is the stretches of one issue's recorded work: a stretch opens when the issue
// enters a phase in which its head can conflict with its base (stretchPhase) and ends at the
// move that ends it (endsStretch); a hold inside it goes on with it, and a phase before testing
// breaks it.
func issueStretches(w window.Window, iss *window.Issue) []ConflictStretch {
	moves := slices.Clone(iss.Timeline.Moves)
	slices.SortStableFunc(moves, func(a, b window.PhaseMove) int { return a.At.Compare(b.At) })
	entered := time.Time{}
	for _, segment := range iss.Timeline.Segments {
		if entered.IsZero() || segment.Start.Before(entered) {
			entered = segment.Start
		}
	}
	var out []ConflictStretch
	open, in := time.Time{}, phase.Phase("")
	for _, move := range moves {
		from := phase.Phase(move.From)
		switch {
		case stretchPhase(from):
			if open.IsZero() {
				open = entered
			}
			in = from
		case from != phase.Held:
			open = time.Time{}
		}
		if !open.IsZero() && endsStretch(move) {
			if stretch, ended := recordedStretch(w, iss, in, open, move); ended {
				out = append(out, stretch)
			}
			open = time.Time{}
		}
		entered = move.At
	}
	return out
}

// stretchPhase says whether a stretch can end in p: a phase after implementing, in which the
// issue's pull request stands on a head that can conflict with its base.
func stretchPhase(p phase.Phase) bool {
	return slices.Index(phase.Order, p) > slices.Index(phase.Order, phase.Implementing)
}

// endsStretch says whether the move ends the stretch the issue stood in: the merge that closes
// it, a move the conflict trigger or a conflicting head made, any move back, and a move into a
// phase outside the stretch's that is not a hold.
func endsStretch(move window.PhaseMove) bool {
	from, to := phase.Phase(move.From), phase.Phase(move.To)
	switch {
	case to == phase.Done, move.Trigger == triggerConflict, isConflict(move.Cause):
		return true
	case phase.MovesBack(from, to):
		return true
	}
	return !stretchPhase(to) && to != phase.Held
}

// recordedStretch is the stretch of iss that stood in the phase in from open until the move
// that ended it, and whether the window's span holds it whole (the fit reads no other). It
// conflicted where the move that ended it names a conflict, or where a merger of it was asked
// inside it to merge the base forward onto a conflicting head.
func recordedStretch(w window.Window, iss *window.Issue, in phase.Phase, open time.Time, move window.PhaseMove) (ConflictStretch, bool) {
	if open.Before(w.From) || !move.At.Before(w.To) {
		return ConflictStretch{}, false
	}
	pull := recordedPull(w.Repositories[iss.Repo], iss.Key, move.At)
	head := ""
	if pull != nil {
		head = headAt(*pull, move.At)
	}
	merges, shares, boot := conflictFeatures(w, iss.Repo, pull, head, open, move.At)
	return ConflictStretch{
		Phase: in, Merges: merges, Shares: shares, Boot: boot,
		Conflict: move.Trigger == triggerConflict || isConflict(move.Cause) || mergedForward(iss, open, move.At),
	}, true
}

// mergedForward says whether a merger of the issue was asked to merge the base forward onto a
// conflicting head inside the stretch, which the record holds as a conflict of its own.
func mergedForward(iss *window.Issue, open, end time.Time) bool {
	return slices.ContainsFunc(iss.Timeline.MergeForwards, func(round window.MergeForwardRound) bool {
		return round.Phase == string(phase.Merging) && round.Start.After(open) && !round.Start.After(end)
	})
}

// recordedPull is the pull request of the issue key the record shows at at: the last of its
// pull requests of the repository opened by then, and its first where the record shows none
// opened.
func recordedPull(repo *window.Repository, key string, at time.Time) *window.PullRequest {
	if repo == nil || key == "" {
		return nil
	}
	var found, first *window.PullRequest
	for i := range repo.PullRequests {
		pull := &repo.PullRequests[i]
		if pull.Issue != key {
			continue
		}
		if first == nil {
			first = pull
		}
		if pull.Created.IsZero() || !pull.Created.After(at) {
			found = pull
		}
	}
	return cmp.Or(found, first)
}

// conflictFeatures is what the model reads of a stretch of the pull request pull, standing on
// head, from from to to: the merges the base branch took while it stood, the pull request's own
// among them left out; whether any of those merges changes a path the head changes; and whether
// the daemon came up inside it. A merge counts at the moment GitHub merged it.
func conflictFeatures(w window.Window, name string, pull *window.PullRequest, head string, from, to time.Time) (merges int, shares, boot bool) {
	paths := -1
	if read := headRead(pull, head); read != nil {
		paths = read.PathSet
	}
	own, number := "", 0
	if pull != nil {
		own, number = pull.MergeCommit, pull.Number
	}
	if repo := w.Repositories[name]; repo != nil {
		for _, commit := range repo.BaseCommits {
			switch {
			case commit.At.IsZero() || !commit.At.After(from) || !commit.At.Before(to):
			case commit.SHA == own || (number > 0 && commit.PR == number):
			default:
				merges++
				shares = shares || w.PathSetSharesPath(commit.PathSet, paths)
			}
		}
	}
	for _, up := range w.Boots {
		boot = boot || up.At.After(from) && !up.At.After(to)
	}
	return merges, shares, boot
}

// conflicts is a run's conflict oracle: it answers each conflict question the run meets and
// keeps every answer, with how it was reached.
type conflicts struct {
	// model is the model a question git cannot answer is decided by, and source names where it
	// came from: the window's own recorded conflicts, or the caller's fit on the other windows.
	model  ConflictModel
	source ConflictSource
	// draw is the run's stream of conflict draws, so a draw of a conflict moves no other draw.
	draw *rand.Rand
	// asked is the answer the oracle gave of each pair of heads, so that one pair of heads has
	// one answer however often a merge rule asks it.
	asked     map[pairKey]bool
	decisions []ConflictDecision
	// verdicts is git's recorded verdict of each pair of heads, by the pair's own key, and
	// read holds each repository whose record was read into it, so that one question reads
	// no whole record (conflicts.verdict).
	verdicts map[pairKey]bool
	read     map[string]bool
}

// pairKey is one question between two heads: the repository, the two pull requests in the
// order of their numbers, and the head each stood on, since a new head is a new question.
type pairKey struct {
	repo      string
	low, high int
	lowHead   string
	highHead  string
}

// fitWindow is the window's own conflict model and its conflict loops, which a run that is
// given neither of another window's runs under: the model fitted on the window's own recorded
// conflicts, and the loops of its own span. Each is read only where the caller gave none, and
// a run of every seed reads them once for all of its seeds (RunSeeds).
func fitWindow(w window.Window, opts Options) windowFit {
	fitted := windowFit{}
	if opts.Conflicts == nil {
		fitted.conflicts = FitConflicts(WindowStretches(w))
	}
	if len(opts.Loops) == 0 {
		fitted.loops = WindowLoops(w)
	}
	return fitted
}

// newConflicts is the oracle of a run: it decides by the model given, which a forecast fits on
// the other windows, and by own, the model of the window's own recorded conflicts, where the
// caller gives none.
func newConflicts(given *ConflictModel, own ConflictModel, draw *rand.Rand) *conflicts {
	oracle := &conflicts{
		model: own, source: FromWindowModel, draw: draw,
		asked: map[pairKey]bool{}, verdicts: map[pairKey]bool{}, read: map[string]bool{},
	}
	if given != nil {
		oracle.model, oracle.source = *given, FromOtherModel
	}
	return oracle
}

// add keeps a decision and answers it.
func (c *conflicts) add(decision ConflictDecision) bool {
	c.decisions = append(c.decisions, decision)
	return decision.Conflict
}

// drawn is the model's answer to a question git could not: the chance the model gives, drawn on
// the run's own stream. A chance of none and a chance of one draw nothing.
func (c *conflicts) drawn(in phase.Phase, merges int, shares, boot bool) bool {
	switch chance := c.model.Chance(in, merges, shares, boot); {
	case chance <= 0:
		return false
	case chance >= 1:
		return true
	default:
		return c.draw.Float64() < chance
	}
}

// report is the run's conflicts as its output gives them: the count of each kind of decision,
// every kind named whether the run reached it or not, and each decision in order.
func (c *conflicts) report() ConflictReport {
	counts := make(map[ConflictSource]int, len(ConflictSources))
	for _, source := range ConflictSources {
		counts[source] = 0
	}
	for _, decision := range c.decisions {
		counts[decision.Source]++
	}
	return ConflictReport{Counts: counts, Decisions: c.decisions}
}

// decideRead answers the recorded read of a pull request's merge state that the run's work has
// reached (R2): the record's own outcome where the rule moved neither the head nor the base,
// git's verdict of that head against the base the branch stands at now, and otherwise the
// model's draw. A run that takes its lengths and outcomes from the models asks the model
// alone: a conflict is an outcome, and R5 takes none of the held-out window's own (reading 5).
//
// It then acts on the issue's work where the answer differs from the work the issue stands to
// run (conflictWork), and answers whether that work moved, which asks for a pass.
func (r *run) decideRead(iss *issueRun, read *window.MergeStateRead) bool {
	name := cmp.Or(read.Repo, iss.in.Repo)
	repo := r.w.Repositories[name]
	pull := r.pullOf(name, read.PullRequest)
	head := ""
	if pull != nil {
		head = headAt(*pull, r.now)
	}
	base := baseAt(repo, r.now)
	decision := ConflictDecision{
		At: r.now, Recorded: read.At, Issue: iss.key, Repo: name,
		PullRequest: read.PullRequest, Head: head, Base: baseSHA(repo, base), Phase: iss.standsAt(),
	}
	recordedHead := cmp.Or(read.HeadSHA, read.RecordedHead)
	recordedBase := cmp.Or(read.BaseSHA, baseSHA(repo, baseAt(repo, read.At)))
	recorded, known := recordedOutcome(*read)
	switch conflict, reason := gitVerdict(r.w, repo, pull, head, base); {
	case r.lengths != nil:
		r.drawnConflict(iss, &decision, name, pull, head)
	case known && head == recordedHead && decision.Base == recordedBase:
		decision.At, decision.Conflict, decision.Source = read.At, recorded, FromRecord
	case reason == "":
		decision.Conflict, decision.Source = conflict, FromGitBase
	default:
		decision.Reason = reason
		r.drawnConflict(iss, &decision, name, pull, head)
	}
	r.conflicts.add(decision)
	return r.conflictWork(iss, decision.Conflict)
}

// drawnConflict answers the decision from the run's conflict model, read over the stretch of
// work the issue stands in.
func (r *run) drawnConflict(iss *issueRun, decision *ConflictDecision, name string, pull *window.PullRequest, head string) {
	merges, shares, boot := conflictFeatures(r.w, name, pull, head, iss.stretchFrom(r.now), r.now)
	decision.Source = r.conflicts.source
	decision.Conflict = r.conflicts.drawn(decision.Phase, merges, shares, boot)
}

// conflictWork is what a conflict decision does to the issue's work (R2): where the run
// answers clean and the work the issue stands to run holds a conflict loop, that loop — its
// send-back and the rework it caused — is dropped; where the run answers a conflict and the
// work holds none, a loop drawn from the fitted conflict loops is added, shaped by the rule's
// conflict path. An answer the work already agrees with moves nothing. It answers whether the
// work moved.
func (r *run) conflictWork(iss *issueRun, conflict bool) bool {
	if conflict {
		return r.addConflictLoop(iss)
	}
	return r.dropConflictLoop(iss)
}

// recordedOutcome is the answer GitHub gave the record's own read: a head it could not merge,
// or one whose merge state is dirty, conflicted; a head it could merge did not; and an answer
// of neither is no outcome to keep.
func recordedOutcome(read window.MergeStateRead) (conflict, known bool) {
	switch {
	case strings.EqualFold(read.Mergeable, mergeableConflicting), strings.EqualFold(read.MergeState, mergeStateDirty):
		return true, true
	case strings.EqualFold(read.Mergeable, mergeableMergeable):
		return false, true
	}
	return false, false
}

// gitVerdict is git's verdict of merging head with the base branch as it stands at base, from
// the verdicts the window holds, and the reason it holds none ("" for a verdict).
//
// The window holds one verdict of the head at each commit after its merge base that changes a
// path the head changes, oldest first, so the verdicts answer where the merges the base holds
// now are the first n of them: the verdict at the nth, and a clean merge at none (the prefix
// test of the record's own git reading).
func gitVerdict(w window.Window, repo *window.Repository, pull *window.PullRequest, head string, last int) (bool, string) {
	if repo == nil || pull == nil {
		return false, reasonNeverRan
	}
	read := headRead(pull, head)
	if head == "" || read == nil || read.Tip == "" || read.MergeBase == "" || len(repo.BaseCommits) == 0 {
		return false, reasonMissing
	}
	from := slices.IndexFunc(repo.BaseCommits, func(commit window.BaseCommit) bool { return commit.SHA == read.MergeBase })
	own := slices.IndexFunc(repo.BaseCommits, func(commit window.BaseCommit) bool {
		return pull.MergeCommit != "" && commit.SHA == pull.MergeCommit || pull.Number > 0 && commit.PR == pull.Number
	})
	var touching []int
	for at := from + 1; at <= last; at++ {
		commit := repo.BaseCommits[at]
		if at == own {
			continue
		}
		if !pathSetRead(w, commit.PathSet) {
			return false, reasonMissing
		}
		if !w.PathSetSharesPath(commit.PathSet, read.PathSet) {
			continue
		}
		if own >= 0 && at > own {
			return false, reasonAfterMerge
		}
		touching = append(touching, at)
	}
	if len(touching) > len(read.Verdicts) {
		return false, reasonOrder
	}
	for i, at := range touching {
		if read.Verdicts[i].Base != at {
			return false, reasonOrder
		}
	}
	if len(touching) == 0 {
		return false, ""
	}
	return read.Verdicts[len(touching)-1].Conflict, ""
}

// addsConflict answers whether merging the pull request pull would add a conflict to the pull
// request to of the repository name, at at: git's merge of the two heads where the window holds
// it; a clean merge where git read the paths of both heads and they share none, which is what
// the collection merges a pair by; and otherwise the model's draw, reading the merge of the one
// as a merge of the other's base branch that shares a path with its head. A run that takes its
// lengths and outcomes from the models asks the model alone (reading 5).
//
// One pair of heads is asked once: a merge rule that asks it again, at this moment or a later
// one, gets the answer the run already gave.
func (r *run) addsConflict(name string, pull, to int, at time.Time) bool {
	one, other := r.pullOf(name, pull), r.pullOf(name, to)
	if one == nil || other == nil || pull == to {
		return false
	}
	head, otherHead := headAt(*one, at), headAt(*other, at)
	key := pairKey{repo: name, low: pull, high: to, lowHead: head, highHead: otherHead}
	if key.low > key.high {
		key = pairKey{repo: name, low: to, high: pull, lowHead: otherHead, highHead: head}
	}
	if answer, asked := r.conflicts.asked[key]; asked {
		return answer
	}
	decision := ConflictDecision{
		At: at, Issue: one.Issue, Repo: name, PullRequest: pull, With: to, Head: head, Source: FromGitHeads,
	}
	// A run that takes its outcomes from the models reads no verdict of this window's own.
	git := r.lengths == nil
	verdict, held := false, false
	if git && head != "" && otherHead != "" {
		verdict, held = r.conflicts.verdict(r.w.Repositories[name], key)
	}
	switch {
	case git && held:
		decision.Conflict = verdict
	case git && sharesNoPath(r.w, headRead(one, head), headRead(other, otherHead)):
		decision.Reason = reasonNoShare
	default:
		in := conflictBase
		if iss := r.issues[one.Issue]; iss != nil {
			in = iss.standsAt()
		}
		decision.Reason, decision.Source = reasonMissing, r.conflicts.source
		decision.Conflict = r.conflicts.drawn(in, 1, true, false)
	}
	r.conflicts.asked[key] = decision.Conflict
	return r.conflicts.add(decision)
}

// verdict is git's verdict of merging the two heads the key stands for, and whether the
// repository's record holds one. The record's verdicts are read into the oracle's own at the
// first question of a repository, so that one question reads no whole record.
func (c *conflicts) verdict(repo *window.Repository, key pairKey) (bool, bool) {
	if !c.read[key.repo] {
		c.read[key.repo] = true
		c.keepVerdicts(key.repo, repo)
	}
	answer, held := c.verdicts[key]
	return answer, held
}

// keepVerdicts reads one repository's recorded pair verdicts into the oracle's own, by the key
// of the pair each is of: the first verdict the record holds of a pair, as a walk of the
// record in its own order answers with. A verdict of a pull request against itself answers no
// question, since a run asks of two.
func (c *conflicts) keepVerdicts(name string, repo *window.Repository) {
	if repo == nil {
		return
	}
	sha := func(place int) string {
		if place < 0 || place >= len(repo.HeadSHAs) {
			return ""
		}
		return repo.HeadSHAs[place]
	}
	for _, verdict := range repo.PairVerdicts {
		if verdict.PR1 == verdict.PR2 {
			continue
		}
		key := pairKey{repo: name, low: verdict.PR1, high: verdict.PR2,
			lowHead: sha(verdict.Head1), highHead: sha(verdict.Head2)}
		if key.low > key.high {
			key = pairKey{repo: name, low: verdict.PR2, high: verdict.PR1,
				lowHead: sha(verdict.Head2), highHead: sha(verdict.Head1)}
		}
		if _, held := c.verdicts[key]; !held {
			c.verdicts[key] = verdict.Conflict
		}
	}
}

// sharesNoPath says whether git read the paths of both heads and they share none, so that
// merging the one adds no conflict to the other (the collection merges a pair that shares a
// path alone).
func sharesNoPath(w window.Window, one, other *window.PRHead) bool {
	if one == nil || other == nil || !pathSetRead(w, one.PathSet) || !pathSetRead(w, other.PathSet) {
		return false
	}
	return !w.PathSetSharesPath(one.PathSet, other.PathSet)
}

// repoConflicts is the run's oracle as a merge rule reads it over one repository.
type repoConflicts struct {
	run  *run
	repo string
}

// Adds answers the merge rule's question through the run's oracle.
func (c repoConflicts) Adds(pull, to int, at time.Time) bool {
	return c.run.addsConflict(c.repo, pull, to, at)
}

// pullOf is the pull request of that number in the repository name, nil where the window holds
// none (run.pullsByNumber).
func (r *run) pullOf(name string, number int) *window.PullRequest {
	return r.pullsByNumber[name][number]
}

// headRead is the pull request's head of that commit, nil for a commit it holds none of.
func headRead(pull *window.PullRequest, sha string) *window.PRHead {
	if pull == nil || sha == "" {
		return nil
	}
	for i := range pull.Heads {
		if pull.Heads[i].SHA == sha {
			return &pull.Heads[i]
		}
	}
	return nil
}

// baseAt is the place in the repository's chain of the first-parent commit of the base branch
// that GitHub had merged by at, -1 where it had merged none: the last commit of the record's
// chain whose merge falls at or before at.
// GitHub's merge time, not the committer's, is what the base stands at (the reading of the
// window's merges).
func baseAt(repo *window.Repository, at time.Time) int {
	found := -1
	if repo == nil {
		return found
	}
	for i := range repo.BaseCommits {
		commit := &repo.BaseCommits[i]
		if commit.At.IsZero() || commit.At.After(at) {
			continue
		}
		if found < 0 || !commit.At.Before(repo.BaseCommits[found].At) {
			found = i
		}
	}
	return found
}

// baseSHA is the commit at that place of the repository's chain, "" for a place it has none at.
func baseSHA(repo *window.Repository, place int) string {
	if repo == nil || place < 0 || place >= len(repo.BaseCommits) {
		return ""
	}
	return repo.BaseCommits[place].SHA
}

// pathSetRead says whether the window holds the paths of that set: a set of -1, or one the
// window has no paths for, is a reading git did not give.
func pathSetRead(w window.Window, set int) bool {
	return set >= 0 && set < len(w.PathSets)
}
