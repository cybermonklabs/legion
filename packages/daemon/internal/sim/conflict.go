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
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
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
	// FromRecord is a read the rule did not move: the head is the read's own and the base
	// branch stands at the commit the read names, so the record's outcome stands, at the
	// moment the record gave it.
	FromRecord ConflictSource = "kept-as-recorded"
	// FromGitBase is git's merge of the head with the base branch's commit in force at the
	// run's moment, which the window's verdicts hold.
	FromGitBase ConflictSource = "git-with-the-base"
	// FromGitHeads is git's merge of two pull requests' heads, which the window's pair
	// verdicts hold.
	FromGitHeads ConflictSource = "git-between-two-heads"
	// FromNoSharedPath is two heads that change no path in common, which are clean with no
	// merge: the collection merges a pair that shares a path alone.
	FromNoSharedPath ConflictSource = "no-path-in-common"
	// FromModel is the model fitted on recorded conflicts, which answers a question git
	// cannot: the window's own, or the one the caller gave (ConflictReport.Model).
	FromModel ConflictSource = "the-model"
)

// ConflictSources is every kind of decision, in the order a run's output counts them.
var ConflictSources = []ConflictSource{FromRecord, FromGitBase, FromGitHeads, FromNoSharedPath, FromModel}

// ConflictModelSource is the model a run drew the questions git could not answer from, which
// its output names once.
type ConflictModelSource string

const (
	// ModelOfWindow is the model fitted on the window's own recorded conflicts.
	ModelOfWindow ConflictModelSource = "the window's own"
	// ModelGiven is the model the caller gave the run (Options.Conflicts), which R5's forecast
	// fits on the other windows.
	ModelGiven ConflictModelSource = "the one the caller gave"
)

// Why git's verdicts could not answer a question, which sends it to the model: the record
// holds no pull request of the issue; the window holds no git reading of the head, of a commit
// of the base branch or of the other head; the base branch took a commit after the pull
// request's own merge; and the window holds no verdict of the head at the last commit of its
// chain that touches it at or before the base in force, a merge the collection did not make.
const (
	reasonNeverRan   = "never-ran"
	reasonMissing    = "missing"
	reasonAfterMerge = "after-merge"
	reasonNoVerdict  = "no-verdict"
)

// mergeStateDirty is the merge state GitHub answers for a head it could not merge, as the
// daemon's log line holds it (the record's MergeState). The words of the record's Mergeable are
// the window's own (window.MergeableMergeable, window.MergeableConflicting).
const mergeStateDirty = "dirty"

// ConflictDecision is one conflict question a run answered: when, what of, the answer, and how
// it was reached.
type ConflictDecision struct {
	// At is the moment the conflict falls at in the run, and Recorded the moment of the
	// record the work it stands for stood at: the read's own moment for a read of a merge
	// state, and the moment the asking pull request's head is read at for a question between
	// two heads, which is the moment its work had reached, or the run's own moment where the
	// run runs none of its work (R2). A conflict the rule did not move keeps the recorded
	// moment.
	At       time.Time `json:"at"`
	Recorded time.Time `json:"recorded,omitzero"`
	// Issue is the issue whose work the pull request is, Repo its repository.
	Issue string `json:"issue,omitempty"`
	Repo  string `json:"repo"`
	// PullRequest is the pull request whose merge the question is of, and With the pull
	// request its merge would add a conflict to, 0 for a read of a head against its base.
	PullRequest int `json:"pullRequest"`
	With        int `json:"with,omitempty"`
	// Head is the commit the pull request stood on, Base the commit of the base branch it was
	// read against, "" for a question between two heads, and WithHead the commit the pull
	// request With stood on, "" for a read of a head against its base.
	Head     string `json:"head,omitempty"`
	Base     string `json:"base,omitempty"`
	WithHead string `json:"withHead,omitempty"`
	// Phase is the phase the issue stood in when the run answered the question, "" for a
	// question between two heads, which is of no issue's phase.
	Phase phase.Phase `json:"phase,omitempty"`
	// Conflict is the answer and Source how the run reached it; Reason names what git's
	// verdicts lacked, for a question the model decided.
	Conflict bool           `json:"conflict"`
	Source   ConflictSource `json:"source"`
	Reason   string         `json:"reason,omitempty"`
	// Built says the decision answered a read of a merge state the window's reader built, and
	// not one the daemon's log held (window.MergeStateRead.Built).
	Built bool `json:"built,omitempty"`
}

// ConflictReport is what a run answered of the conflicts of R2: how many decisions of each kind
// it made, every kind named whether it reached it or not; the model it drew the questions git
// could not answer from; how many of its decisions answered a read of a merge state the
// daemon's log held and how many a read the reader built; each decision in the order it made
// them; and each read git could not answer, once.
type ConflictReport struct {
	Counts      map[ConflictSource]int `json:"counts"`
	Model       ConflictModelSource    `json:"model"`
	ReadsLogged int                    `json:"readsLogged"`
	ReadsBuilt  int                    `json:"readsBuilt"`
	Decisions   []ConflictDecision     `json:"decisions,omitempty"`
	Unanswered  []UnansweredRead       `json:"unanswered,omitempty"`
}

// UnansweredRead is one read of a merge state, or one question between two heads, that the
// window holds no verdict of git's for and the model decided: the pull request, the head the
// read names, the base commit it would have been merged with or the other pull request with
// its head, what the run's reading of the window's verdicts lacked, and what the window
// records of the input it lacks for it.
//
// A reader of a forecast weighs the model's share of its conflicts by these: a window whose
// repository has no clone names every head of that repository here, with the collection's own
// words for it, and one whose merge git failed to make names that failure with git's.
type UnansweredRead struct {
	Repo        string `json:"repo"`
	PullRequest int    `json:"pullRequest"`
	// With is the pull request whose merge the question is of beside this one, 0 for a read
	// of a merge state; Head the commit this pull request stood on, Base the commit of the
	// base branch it would have been merged with, and OtherHead the commit With stood on.
	With      int    `json:"with,omitempty"`
	Head      string `json:"head,omitempty"`
	Base      string `json:"base,omitempty"`
	OtherHead string `json:"otherHead,omitempty"`
	// Reason is what the run's reading of the window's verdicts lacked
	// (ConflictDecision.Reason), and Lacks and Detail the reason and the words the window
	// records of the input it lacks for that head or that pair, "" where it records none.
	Reason string `json:"reason"`
	Lacks  string `json:"lacks,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// ConflictStretch is one observation the conflict model is fitted on: one stretch of an issue's
// recorded work in which its pull request stood on a head that could conflict with its base,
// with the phase it ended in, the merges the base branch took while it stood, whether any of
// those merges changes a path the head changes, whether the daemon came up inside it, and
// whether it ended in a conflict.
//
// It names no release part of a window and no day: a term of either carries to no other
// window, and R5's forecast fits this same model on the other windows, so the model must hold
// for a window it was not fitted on.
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
// R5's forecast calls it on the stretches of the other windows, and a run on those of its own
// window: both read a window's stretches through ConflictMoves.Stretches, on the branch index
// the window's loops share.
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
// reach around it, which another release may have run. It reads the window once
// (ConflictMoves.Stretches).
func WindowStretches(w window.Window) []ConflictStretch {
	return ReadConflictMoves(w).Stretches()
}

// WindowLoops is every conflict loop of the window's own project, which a run draws the loop a
// decision adds from (ConflictLoop): one for each backward move a conflict made inside the
// window's own span, with the work segments the issue ran from that move until its return into
// the phase the move left. A loop the window's span does not hold whole is left out, as a fit
// reads that span alone (reading 10), and so is a move the issue never came back from. It reads
// the window once (ConflictMoves.Loops).
//
// R5's forecast fits the same loops on the other windows and gives them to its runs
// (Options.Loops); a run that is given none draws from the loops of its own window.
func WindowLoops(w window.Window) []ConflictLoop {
	return ReadConflictMoves(w).Loops()
}

// ConflictMoves reads which recorded send-backs a conflicting head made. It uses the same
// original git interpretation as runtime and conflict fitting (provedClean). Ordinary send-back
// fitting, the window's conflict stretches and loops (Stretches, Loops) and donor selection ask
// about many moves through it. It reads the native index of each branch once for all of them.
type ConflictMoves struct {
	w     window.Window
	bases baseIndexes
}

// ReadConflictMoves is the reading of the window w's send-backs (ConflictMoves).
func ReadConflictMoves(w window.Window) *ConflictMoves {
	return &ConflictMoves{w: w, bases: baseIndexes{repos: w.Repositories}}
}

// Stretches is the window's conflict stretches (WindowStretches). It reads each branch through
// the index that c's other questions use.
func (c *ConflictMoves) Stretches() []ConflictStretch {
	var out []ConflictStretch
	for _, key := range slices.Sorted(maps.Keys(c.w.Issues)) {
		iss := c.w.Issues[key]
		if iss.Project != c.w.Project {
			continue
		}
		out = append(out, issueStretches(c.w, &c.bases, iss)...)
	}
	return out
}

// Loops is the window's conflict loops (WindowLoops). It reads each branch through the index
// that c's other questions use.
func (c *ConflictMoves) Loops() []ConflictLoop {
	var out []ConflictLoop
	for _, key := range slices.Sorted(maps.Keys(c.w.Issues)) {
		iss := c.w.Issues[key]
		if iss.Project != c.w.Project {
			continue
		}
		out = append(out, issueLoops(c.w, c, iss)...)
	}
	return out
}

// Conflict says whether a conflicting head made this send-back. A conflict cause remains a
// conflict unless original git evidence disproves an eligible synthesized endpoint (provedClean).
// The reporting cause itself is unchanged.
func (c *ConflictMoves) Conflict(iss *window.Issue, move window.PhaseMove) bool {
	return raw.IsConflict(move.Cause) && !provedClean(c.w, &c.bases, iss, move)
}

// provedClean says whether git proves a clean merge for the original head and base of an
// ambiguous move. Such a move has the checks_red trigger and the cause
// raw.CauseRedChecksOrConflict. The reader built a read at the move from that cause. That Built
// read inferred a conflict. It did not observe the answer of GitHub. Only gitVerdict can disprove
// the inferred conflict. It reads git's verdict for the read's original head against the read's
// recorded branch and base. A clean verdict makes the move ordinary rework under its recorded
// cause. provedClean infers no more precise historical cause.
//
// Nothing else proves a clean merge. These cases leave the move the conflict that its cause may
// name:
//   - a move with another cause or another trigger
//   - a move with no Built read at its moment, such as a move whose answer the daemon's own
//     log holds
//   - a question that the window's verdicts cannot answer, because the window lacks a head, a
//     base commit or a verdict
func provedClean(w window.Window, bases *baseIndexes, iss *window.Issue, move window.PhaseMove) bool {
	if move.Cause != raw.CauseRedChecksOrConflict || raw.Trigger(move.Trigger) != raw.TriggerChecksRed {
		return false
	}
	at := slices.IndexFunc(iss.Timeline.MergeStateReads, func(read window.MergeStateRead) bool {
		return read.Built && read.At.Equal(move.At)
	})
	if at < 0 {
		return false
	}
	read := &iss.Timeline.MergeStateReads[at]
	name := cmp.Or(read.Repo, iss.Repo)
	repo := w.Repositories[name]
	pull := pullNumbered(repo, read.PullRequest)
	head := cmp.Or(read.HeadSHA, read.RecordedHead)
	if head == "" && pull != nil {
		head = pull.HeadAt(read.At)
	}
	index := bases.index(name, cmp.Or(read.Base, repo.BranchOf(pull)))
	if index == nil {
		return false
	}
	base := index.at(read.At)
	if read.BaseSHA != "" {
		base = index.placeOf(read.BaseSHA)
	}
	if base < 0 {
		return false
	}
	conflict, reason := gitVerdict(w, index, pull, head, base)
	return !conflict && reason == ""
}

// pullNumbered is the first pull request with that number in the repository. A run's own lookup
// reads it the same way (run.pullsByNumber). It is nil where the repository holds none.
func pullNumbered(repo *window.Repository, number int) *window.PullRequest {
	if repo == nil {
		return nil
	}
	for at := range repo.PullRequests {
		if repo.PullRequests[at].Number == number {
			return &repo.PullRequests[at]
		}
	}
	return nil
}

// issueLoops is the conflict loops of one issue's record: for each backward move a conflict
// made, the segments that began at or after it until the first that is of the phase the move
// left, which is the segment the issue returned in. moves decides which moves a conflict made
// (ConflictMoves).
func issueLoops(w window.Window, moves *ConflictMoves, iss *window.Issue) []ConflictLoop {
	segments := slices.Clone(iss.Timeline.Segments)
	slices.SortStableFunc(segments, func(a, b window.WorkSegment) int { return a.Start.Compare(b.Start) })
	var out []ConflictLoop
	for _, move := range iss.Timeline.Moves {
		from := phase.Phase(move.From)
		if !phase.MovesBack(from, phase.Phase(move.To)) || !moves.Conflict(iss, move) {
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

// issueStretches is the stretches of one issue's recorded work, each read from the end the
// reader gives it (raw.StretchEnds), which the reader of a window whose log holds no read of a
// merge state builds one read at: the phase the stretch stood in, what its pull request's own
// base branch did while it stood (window.Repository.BranchOf), and whether it ended in a
// conflict. A stretch ended in a conflict where a merger was asked inside it to merge the base
// forward (raw.StretchEnd.MergedForward). It also ended in a conflict where the move that ended
// it names one. That move does not count where git's verdicts prove that no conflicting head
// made it (provedClean). A stretch the window's own span does not hold whole is left out, as the
// fit reads that span alone.
func issueStretches(w window.Window, bases *baseIndexes, iss *window.Issue) []ConflictStretch {
	var out []ConflictStretch
	repo := w.Repositories[iss.Repo]
	for _, end := range raw.StretchEnds(iss) {
		if end.Opened.Before(w.From) || !end.Move.At.Before(w.To) {
			continue
		}
		pull := repo.PullAt(iss.Key, end.Move.At)
		head := ""
		if pull != nil {
			head = pull.HeadAt(end.Move.At)
		}
		merges, shares, boot := conflictFeatures(w, bases.index(iss.Repo, repo.BranchOf(pull)), pull, head, end.Opened, end.Move.At)
		out = append(out, ConflictStretch{
			Phase: phase.Phase(end.Phase), Merges: merges, Shares: shares, Boot: boot,
			Conflict: end.MergedForward || (end.Conflict && !provedClean(w, bases, iss, end.Move)),
		})
	}
	return out
}

// conflictFeatures is what the model reads of a stretch of the pull request pull, standing on
// head, from from to to: the merges the base branch, whose chain bases holds, took while it
// stood, the pull request's own among them left out; whether any of those merges changes a
// path the head changes; and whether the daemon came up inside it. A merge counts at the moment
// GitHub merged it.
func conflictFeatures(w window.Window, bases *baseIndex, pull *window.PullRequest, head string, from, to time.Time) (merges int, shares, boot bool) {
	paths := -1
	if read := headRead(pull, head); read != nil {
		paths = read.PathSet
	}
	own, number := "", 0
	if pull != nil {
		own, number = pull.MergeCommit, pull.Number
	}
	for _, place := range bases.between(from, to) {
		commit := &bases.repo.BaseCommits[place]
		if commit.SHA == own || (number > 0 && commit.PR == number) {
			continue
		}
		merges++
		shares = shares || w.PathSetSharesPath(commit.PathSet, paths)
	}
	for _, up := range w.Boots {
		boot = boot || up.At.After(from) && !up.At.After(to)
	}
	return merges, shares, boot
}

// conflicts is a run's conflict oracle: it answers each conflict question the run meets and
// keeps every answer, with how it was reached.
type conflicts struct {
	// model is the model a question git cannot answer is decided by, and from names which
	// model that is: the window's own recorded conflicts, or the caller's fit on the other
	// windows.
	model ConflictModel
	from  ConflictModelSource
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
	// clean holds, for each recorded move that the run's work asked about, whether git's
	// verdicts prove it clean (provedClean). The run reads each move once, however often its
	// work asks (run.cleanMove).
	clean map[*window.PhaseMove]bool
}

// pairKey is one question between two heads: the repository, the two pull requests in the
// order of their numbers, and the head each stood on, since a new head is a new question.
type pairKey struct {
	repo      string
	low, high int
	lowHead   string
	highHead  string
}

// newConflicts is the oracle of a run: it decides by the model given, which a forecast fits on
// the other windows, and by own, the model of the window's own recorded conflicts, where the
// caller gives none.
func newConflicts(given *ConflictModel, own ConflictModel, draw *rand.Rand) *conflicts {
	oracle := &conflicts{
		model: own, from: ModelOfWindow, draw: draw,
		asked: map[pairKey]bool{}, verdicts: map[pairKey]bool{}, read: map[string]bool{},
	}
	if given != nil {
		oracle.model, oracle.from = *given, ModelGiven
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
// every kind named whether the run reached it or not; the model the questions git could not
// answer were drawn from; how many decisions answered a read of a merge state the daemon's log
// held and how many a read the reader built (R2); each decision in order; and each read git
// could not answer, with what the window w records of the input it lacks for it.
func (c *conflicts) report(w window.Window) ConflictReport {
	counts := make(map[ConflictSource]int, len(ConflictSources))
	for _, source := range ConflictSources {
		counts[source] = 0
	}
	report := ConflictReport{Counts: counts, Model: c.from, Decisions: c.decisions}
	for _, decision := range c.decisions {
		counts[decision.Source]++
		switch {
		case decision.With != 0:
		case decision.Built:
			report.ReadsBuilt++
		default:
			report.ReadsLogged++
		}
	}
	report.Unanswered = unansweredReads(w, c.decisions)
	return report
}

// unansweredReads is each read of a merge state, and each question between two heads, that the
// decisions show the model answered for want of a verdict of git's, once however many
// decisions a run made of it, in the order the run first met them. A decision the model made
// where git's verdicts could have answered names no such want and is none of these: a run that
// draws every outcome from the models makes such decisions throughout (decideRead,
// addsConflict).
//
// Each one carries what the window records of the input it lacks: the collection writes a
// missing input for each head of a repository with no clone, for a head or a base commit the
// clone does not hold, for a merge git failed to make, for a pair past the bound it merges and
// for a merge its guard killed, under the subject the reader gives it (raw's Build). A read
// whose want the window records no input for — the merges the base branch took are not the
// ones git read, or the pull request's own merge stands among them — carries its reason alone.
func unansweredReads(w window.Window, decisions []ConflictDecision) []UnansweredRead {
	var reads []UnansweredRead
	seen := map[UnansweredRead]bool{}
	lacking := unreadableGit(w)
	for _, decision := range decisions {
		if decision.Source != FromModel || decision.Reason == "" {
			continue
		}
		read := UnansweredRead{
			Repo: decision.Repo, PullRequest: decision.PullRequest, With: decision.With,
			Head: decision.Head, Reason: decision.Reason,
		}
		if decision.With == 0 {
			read.Base = decision.Base
		} else {
			read.OtherHead = decision.WithHead
		}
		if seen[read] {
			continue
		}
		seen[read] = true
		for _, key := range unreadableKeys(decision) {
			if input, held := lacking[key]; held {
				read.Lacks, read.Detail = input.Reason, input.Detail
				break
			}
		}
		reads = append(reads, read)
	}
	return reads
}

// unreadableGit is each input of git the window lacks, by the subject the reader writes it
// under, folded to one case: a repository is named by the case GitHub gives it and a run reads
// the name its record holds.
func unreadableGit(w window.Window) map[string]window.UnreadableInput {
	lacking := make(map[string]window.UnreadableInput)
	for _, input := range w.Unreadable {
		if input.Kind != "git" && input.Kind != "git-pair" {
			continue
		}
		subject := strings.ToLower(input.Subject)
		if _, held := lacking[subject]; !held {
			lacking[subject] = input
		}
	}
	return lacking
}

// unreadableKeys is the subjects the window's reader writes the input a decision lacks under,
// the nearest first: a question between two heads is of the two pull requests in the order the
// collection merged them, the lower number first, and a read of a merge state is of the pull
// request and its head, or, for a base commit the clone does not hold, which belongs to no one
// pull request, of the repository itself.
func unreadableKeys(decision ConflictDecision) []string {
	name := strings.ToLower(decision.Repo)
	if decision.With != 0 {
		low, high := min(decision.PullRequest, decision.With), max(decision.PullRequest, decision.With)
		return []string{fmt.Sprintf("%s#%d+#%d", name, low, high)}
	}
	return []string{
		strings.ToLower(fmt.Sprintf("%s#%d@%s", name, decision.PullRequest, decision.Head)),
		name,
	}
}

// decideRead answers the recorded read of a pull request's merge state that the run's work has
// reached (R2): the record's own outcome where the rule moved the base of that read nowhere,
// git's verdict of the read's own head against the base the branch stands at now, and
// otherwise the model's draw. A run that takes its lengths and outcomes from the models asks
// the model alone: a conflict is an outcome, and R5 takes none of the held-out window's own
// (reading 5).
//
// The head is the read's own, which is the head the issue's work had reached when it read:
// the commit GitHub answered of, else the one the daemon recorded, and the commit the record
// shows at the read's own moment where it names neither. Only the base follows the run's
// clock, so a rule that moves the work reads the same head against another base. That base is
// a commit of the branch the read names, else of the pull request's own base branch
// (window.Repository.BranchOf), and never of another branch GitHub merged into later.
//
// The window's reader can build a read at a send-back whose cause tells red checks and a
// conflicting head no better apart. Such a read holds a guess from that cause, not an answer from
// GitHub. Git's verdicts can prove the read's own head clean at the base that the read names
// (provedClean). In that case, the read holds no outcome to keep. In a run that keeps the
// record's outcomes, git answers the read as git answers a read whose base the rule moved
// (run.cleanBuiltRead).
//
// It then acts on the issue's work where the answer differs from the work the issue stands to
// run (conflictWork), and answers whether that work moved, which asks for a pass. ending says
// the read is the one at the end of the piece under way (run.decideEndReads).
// back instead binds it to a send-back from a visit with no worker segment.
func (r *run) decideRead(iss *issueRun, read *window.MergeStateRead, ending bool, back *sendBackRead) bool {
	name := cmp.Or(read.Repo, iss.in.Repo)
	repo := r.w.Repositories[name]
	pull := r.pullOf(name, read.PullRequest)
	head := cmp.Or(read.HeadSHA, read.RecordedHead)
	if head == "" && pull != nil {
		head = pull.HeadAt(read.At)
	}
	bases := r.bases.index(name, cmp.Or(read.Base, repo.BranchOf(pull)))
	base := bases.at(r.now)
	decision := ConflictDecision{
		At: r.now, Recorded: read.At, Issue: iss.key, Repo: name, Built: read.Built,
		PullRequest: read.PullRequest, Head: head, Base: repo.BaseSHA(base), Phase: iss.standsAt(),
	}
	if back != nil {
		decision.Phase = back.phase
	}
	recordedBase := cmp.Or(read.BaseSHA, repo.BaseSHA(bases.at(read.At)))
	recorded, known := recordedOutcome(*read)
	if known && r.lengths == nil && r.cleanBuiltRead(iss.in, read) {
		known = false
	}
	switch conflict, reason := gitVerdict(r.w, bases, pull, head, base); {
	case r.lengths != nil:
		// A run that draws every outcome takes this answer from the model whatever git holds,
		// and names what git's verdicts lack all the same: that want is a fact of the window
		// and no outcome of it, and a forecast's reader weighs the model's share of its
		// conflicts by it (unansweredReads). A read git could have answered names none.
		decision.Reason = reason
		r.drawnConflict(iss, &decision, bases, pull)
	case known && decision.Base == recordedBase:
		// The head is the read's own whatever the rule did, so a base the branch stands at
		// now as it stood at the read is a wait the rule moved nowhere.
		decision.At, decision.Conflict, decision.Source = read.At, recorded, FromRecord
	case reason == "":
		decision.Conflict, decision.Source = conflict, FromGitBase
	default:
		decision.Reason = reason
		r.drawnConflict(iss, &decision, bases, pull)
	}
	r.conflicts.add(decision)
	return r.conflictWork(iss, read, decision, ending, back)
}

// cleanBuiltRead identifies a synthesized ambiguous endpoint disproved by its original native git
// verdict. The stored read stays untouched, including its original head, base and moment.
func (r *run) cleanBuiltRead(in *window.Issue, read *window.MergeStateRead) bool {
	if !read.Built {
		return false
	}
	for at := range in.Timeline.Moves {
		if move := &in.Timeline.Moves[at]; move.At.Equal(read.At) && r.cleanMove(in, move) {
			return true
		}
	}
	return false
}

// cleanMove says whether git's verdicts prove that no conflicting head made the move of the issue
// in (provedClean). A run reads each move once, however often its work asks (conflicts.clean).
// It reads the chains of the base branches from the run's own index (run.bases).
func (r *run) cleanMove(in *window.Issue, move *window.PhaseMove) bool {
	if move.Cause != raw.CauseRedChecksOrConflict {
		return false
	}
	clean, read := r.conflicts.clean[move]
	if !read {
		clean = provedClean(r.w, &r.bases, in, *move)
		if r.conflicts.clean == nil {
			r.conflicts.clean = map[*window.PhaseMove]bool{}
		}
		r.conflicts.clean[move] = clean
	}
	return clean
}

// drawnConflict answers the decision from the run's conflict model, read over the stretch of
// work the issue stands in and the branch whose chain bases holds.
func (r *run) drawnConflict(iss *issueRun, decision *ConflictDecision, bases *baseIndex, pull *window.PullRequest) {
	merges, shares, boot := conflictFeatures(r.w, bases, pull, decision.Head, iss.stretchFrom(r.now), r.now)
	decision.Source = FromModel
	decision.Conflict = r.conflicts.drawn(decision.Phase, merges, shares, boot)
}

// conflictWork is what a conflict decision does to the issue's work (R2): where the run
// answers clean and the work the read is of ends in a conflict loop the record shows, that
// loop — its send-back and the rework it caused — is dropped; where the run answers a conflict
// and the work holds no answer to it, a loop drawn from the fitted conflict loops is added,
// shaped by the rule's conflict path. An answer the work already agrees with moves nothing.
// ending says the read is at the piece's end; back binds a no-worker visit's read
// to its send-back. It answers whether the work moved.
func (r *run) conflictWork(iss *issueRun, read *window.MergeStateRead, decision ConflictDecision, ending bool, back *sendBackRead) bool {
	if r.shaped && r.rule.conflictByBaseRules {
		return r.frozenConflictReadWork(iss, read, decision, ending, back)
	}
	if decision.Conflict {
		if back != nil {
			return false // The read agrees with the send-back it belongs to.
		}
		return r.addConflictLoop(iss, ending, false)
	}
	return r.dropConflictLoop(iss, back)
}

// recordedOutcome is the answer GitHub gave the record's own read: a head it could not merge,
// or one whose merge state is dirty, conflicted; a head it could merge did not; and an answer
// of neither is no outcome to keep. A logged read holds the answer that GitHub gave. A Built read
// holds an answer that the reader inferred from its endpoint. decideRead checks the original
// evidence of an eligible Built read before it keeps that answer.
func recordedOutcome(read window.MergeStateRead) (conflict, known bool) {
	switch {
	case strings.EqualFold(read.Mergeable, window.MergeableConflicting), strings.EqualFold(read.MergeState, mergeStateDirty):
		return true, true
	case strings.EqualFold(read.Mergeable, window.MergeableMergeable):
		return false, true
	}
	return false, false
}

// gitVerdict is git's verdict of merging head with the base branch as it stands at base, from
// the verdicts the window holds, and the reason it holds none ("" for a verdict). bases holds
// the chain of the base branch.
//
// The verdict that answers is the one at T, the last commit of the head's chain at or before
// the base in force that changes a path the head changes: git's merge of the head with the
// base as it stands at T holds every earlier commit of the chain, and the base in force
// changes no path of the head since T, so that merge is the merge with the base in force,
// which the decision names. A head no commit of the chain touches merges clean with no merge
// at all.
//
// Where the window holds no verdict at T itself, the model decides: a merge the collection
// left to a resume, one a cap skipped before or after the merges it made, or any other gap
// leaves the question unanswered, and the verdict at an earlier touching base is the merge
// with a base the read does not stand at. The verdicts the window holds elsewhere are no
// answer to it, and none is given.
func gitVerdict(w window.Window, bases *baseIndex, pull *window.PullRequest, head string, last int) (bool, string) {
	if bases == nil || pull == nil {
		return false, reasonNeverRan
	}
	repo := bases.repo
	read := headRead(pull, head)
	if head == "" || read == nil || read.Tip == "" || read.MergeBase == "" || len(repo.BaseCommits) == 0 {
		return false, reasonMissing
	}
	touching, stop := bases.scanOf(read, pull).upTo(w, bases, read, last)
	if stop != "" {
		return false, stop
	}
	if touching < 0 {
		return false, ""
	}
	at := slices.IndexFunc(read.Verdicts, func(verdict window.HeadVerdict) bool { return verdict.Base == touching })
	if at < 0 {
		return false, reasonNoVerdict
	}
	return read.Verdicts[at].Conflict, ""
}

// chainScan is the walk of a branch's chain gitVerdict makes for one head read, kept so that each
// question of that read walks only the places no question before it reached: the walk goes from
// the first place of the chain after the read's merge base on, in the chain's order, past the pull
// request's own merge (own), and every place it walks is a fact of the window that no run changes.
type chainScan struct {
	// next is where in the chain (baseIndex.chain) the place the walk walks next stands, touching
	// each place walked whose commit changes a path the head changes, in order, and stop the first
	// place at which the walk stops with the reason why (stopReason), -1 where it has met none.
	own        int
	next       int
	touching   []int
	stop       int
	stopReason string
}

// scanOf is the walk of the chain for read, a head of pull.
func (b *baseIndex) scanOf(read *window.PRHead, pull *window.PullRequest) *chainScan {
	if scan, held := b.scans[read]; held {
		return scan
	}
	next, _ := slices.BinarySearch(b.chain, b.placeOf(read.MergeBase)+1)
	scan := &chainScan{own: b.ownPlace(pull), next: next, stop: -1}
	if b.scans == nil {
		b.scans = map[*window.PRHead]*chainScan{}
	}
	b.scans[read] = scan
	return scan
}

// upTo is the last place at or before last whose commit changes a path the head changes (-1
// for none), or the reason the walk to last stops: a commit whose paths git did not read, or
// one that touches the head after the pull request's own merge.
func (s *chainScan) upTo(w window.Window, bases *baseIndex, read *window.PRHead, last int) (int, string) {
	for s.stop < 0 && s.next < len(bases.chain) && bases.chain[s.next] <= last {
		at := bases.chain[s.next]
		commit := bases.repo.BaseCommits[at]
		switch {
		case at == s.own:
		case !pathSetRead(w, commit.PathSet):
			s.stop, s.stopReason = at, reasonMissing
		case !w.PathSetSharesPath(commit.PathSet, read.PathSet):
		case s.own >= 0 && at > s.own:
			s.stop, s.stopReason = at, reasonAfterMerge
		default:
			s.touching = append(s.touching, at)
		}
		if s.stop < 0 {
			s.next++
		}
	}
	if s.stop >= 0 && last >= s.stop {
		return -1, s.stopReason
	}
	if found, _ := slices.BinarySearch(s.touching, last+1); found > 0 {
		return s.touching[found-1], ""
	}
	return -1, ""
}

// addsConflict answers whether merging the pull request pull would add a conflict to the pull
// request to of the repository name, at at: git's merge of the two heads where the window holds
// it; a clean merge where git read the paths of both heads and they change no path in common,
// which is a kind of its own, since the collection merges a pair that shares a path alone; and
// otherwise the model's draw, reading the merge of the one as a merge of the other's base
// branch that shares a path with its head. A run that takes its lengths and outcomes from the
// models asks the model alone (reading 5).
//
// Each head is the one that pull request's own work has reached (run.workHead), so a rule that
// moves an issue's work moves the head of its pull request with it, and the decision stands at
// the moment of the record the asking pull request's head is read at (R2): the moment its work
// has reached, and the run's own moment for a pull request of another project or of an issue
// the run runs no work of, which has no such moment (run.workMoment).
//
// One pair of heads is asked once: a merge rule that asks it again, at this moment or a later
// one, gets the answer the run already gave.
func (r *run) addsConflict(name string, pull, to int, at time.Time) bool {
	one, other := r.pullOf(name, pull), r.pullOf(name, to)
	if one == nil || other == nil || pull == to {
		return false
	}
	moment := cmp.Or(r.workMoment(*one, at), at)
	head, otherHead := one.HeadAt(moment), r.workHead(*other, at)
	key := pairKey{repo: name, low: pull, high: to, lowHead: head, highHead: otherHead}
	if key.low > key.high {
		key = pairKey{repo: name, low: to, high: pull, lowHead: otherHead, highHead: head}
	}
	if answer, asked := r.conflicts.asked[key]; asked {
		return answer
	}
	decision := ConflictDecision{
		At: at, Recorded: moment, Issue: one.Issue, Repo: name,
		PullRequest: pull, With: to, Head: head, WithHead: otherHead, Source: FromGitHeads,
	}
	// Whether the window holds git's merge of the two heads is a fact of the window, which the
	// decision names for a reader to weigh the model's share by (unansweredReads). A run that
	// takes its outcomes from the models reads that and never the verdict itself: a forecast
	// takes no outcome of the window it is about (reading 5).
	git := r.lengths == nil
	verdict, held := false, false
	if head != "" && otherHead != "" {
		verdict, held = r.conflicts.verdict(r.w.Repositories[name], key)
	}
	noSharedPath := !held && sharesNoPath(r.w, headRead(one, head), headRead(other, otherHead))
	switch {
	case git && held:
		decision.Conflict = verdict
	case git && noSharedPath:
		decision.Source = FromNoSharedPath
	default:
		in := conflictBase
		if iss := r.issues[one.Issue]; iss != nil {
			in = iss.standsAt()
		}
		decision.Source = FromModel
		if !held && !noSharedPath {
			decision.Reason = reasonMissing
		}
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

// pathSetRead says whether the window holds the paths of that set: a set of -1, or one the
// window has no paths for, is a reading git did not give.
func pathSetRead(w window.Window, set int) bool {
	return set >= 0 && set < len(w.PathSets)
}
