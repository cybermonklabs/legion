// Package fit fits the models of the spec's R5 on recorded windows and forecasts a held-out
// window from them.
//
// A fit reads the events inside each window's own span alone and writes the models with a
// manifest: each window it read with its sha256, the simulator's commit, and each model's
// parameters. A forecast runs the held-out window under the rule its
// parts name and the settings of its queues in force, taking from that window only its
// arrivals with their priorities and ranks, its dependencies, its queues' entries of other
// projects and the forward phases of each issue's work, and every length and outcome, each
// send-back and its rework among them, from the models (internal/sim's Lengths). It refuses
// models whose manifest names the held-out window, and it runs the window once more with its
// recorded lengths and outcomes, so that a reader sees which part of an error comes from the
// models and which from the rule. The document it writes is read by a person.
package fit

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Format is the version of the models file this package writes and reads: 2 since each
// segment holds its turns, by their offsets and lengths, and not only how many there were, and
// each phase's send-backs the phases their moves went to.
const Format = 2

// Window is one recorded window a fit reads or a forecast is of: the window itself, with the
// name and the sha256 of the file it was read from, which the manifest records.
type Window struct {
	Name   string
	SHA256 string
	W      window.Window
}

// Fitted is one window a fit read, as its manifest names it.
type Fitted struct {
	Name    string    `json:"name"`
	SHA256  string    `json:"sha256"`
	Project string    `json:"project"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
}

// Parameter is one parameter of one model, by the model's name and its own: what a reader of a
// fit checks, and what a forecast compares with the same parameter fitted on the held-out
// window alone to name the cause of a miss.
type Parameter struct {
	Model string  `json:"model"`
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// Manifest is what a fit read and under what: each window with its sha256 and span, the
// simulator's commit, and each model's parameters.
type Manifest struct {
	Windows    []Fitted    `json:"windows"`
	Commit     string      `json:"commit"`
	Parameters []Parameter `json:"parameters"`
}

// Holds says whether the manifest names the window, by its name or by its sha256.
func (m Manifest) Holds(each Window) (Fitted, bool) {
	for _, read := range m.Windows {
		if read.Name == each.Name || (read.SHA256 != "" && read.SHA256 == each.SHA256) {
			return read, true
		}
	}
	return Fitted{}, false
}

// Segments is the work segments of one phase the fit read, by the word the record ends each of
// them with: an empirical distribution, from which a draw takes one recorded segment whole,
// its turns and its outcome with it.
type Segments struct {
	Phase    phase.Phase `json:"phase"`
	Outcomes []Outcome   `json:"outcomes"`
}

// Outcome is the segments of one phase that the record ends with one word: the length of each,
// and each turn of a worker the record shows inside it, cut to the segment, by its offset from
// the segment's start and its length (sim.TurnsIn), in the order the turns start.
type Outcome struct {
	Outcome string           `json:"outcome"`
	Lengths []sim.Duration   `json:"lengths"`
	Turns   [][]sim.TurnSpan `json:"turns"`
}

// SendBacks is the chance of a send-back after a work segment of one phase, the cause it takes
// and the phase it moves the work back to: how many segments of the phase the fit read, how many
// of them each cause followed, and how many of the moves of each cause went to each phase.
type SendBacks struct {
	Phase    phase.Phase  `json:"phase"`
	Segments int          `json:"segments"`
	Causes   []CauseCount `json:"causes,omitempty"`
	Moves    []MoveCount  `json:"moves,omitempty"`
}

// CauseCount is one cause and how many times the fit read it.
type CauseCount struct {
	Cause string `json:"cause"`
	Count int    `json:"count"`
}

// MoveCount is how many times the fit read a send-back of one cause move the work back to one
// phase.
type MoveCount struct {
	Cause string      `json:"cause"`
	To    phase.Phase `json:"to"`
	Count int         `json:"count"`
}

// Checks is the checks of one repository's pull requests: the length of each and how many
// passed.
type Checks struct {
	Repo    string         `json:"repo"`
	Lengths []sim.Duration `json:"lengths,omitempty"`
	Passed  int            `json:"passed"`
	Failed  int            `json:"failed"`
}

// Queue is one repository's merge queue: the run of each group it built with its result, the
// length of each stay that merged and of each that was removed, the cause of each removal, and
// the time a removed pull request took to enter the queue again. Other says the model is of
// the entries of other projects, which are fitted apart.
type Queue struct {
	Repo    string         `json:"repo"`
	Other   bool           `json:"other,omitempty"`
	Groups  []GroupRun     `json:"groups,omitempty"`
	Merged  []sim.Duration `json:"merged,omitempty"`
	Removed []sim.Duration `json:"removed,omitempty"`
	Causes  []CauseCount   `json:"causes,omitempty"`
	ReEnter []sim.Duration `json:"reEnter,omitempty"`
}

// GroupRun is one run of one merge group: how long it ran and whether it failed.
type GroupRun struct {
	Length sim.Duration `json:"length"`
	Failed bool         `json:"failed,omitempty"`
}

// Load is the load models of the signals of R11 that move with the work in flight: the
// uncached input tokens for each minute of an issue in flight, and the memory guard's kills
// for each hour of an issue in flight, each fitted on the windows the fit read.
type Load struct {
	// Tokens is the uncached input tokens for each minute of an issue in flight, and
	// RecordedTokens and IssueHours what it was fitted on.
	Tokens         float64 `json:"tokens"`
	RecordedTokens int64   `json:"recordedTokens"`
	// Kills is the memory guard's kills for each hour of an issue in flight, and
	// RecordedKills how many the fit read.
	Kills         float64 `json:"kills"`
	RecordedKills int     `json:"recordedKills"`
	// IssueHours is the issue-hours in flight the rates were fitted over, and Hours the hours
	// of the windows' spans.
	IssueHours float64 `json:"issueHours"`
	Hours      float64 `json:"hours"`
}

// Models is what a fit answers: the manifest of the windows it read and each model fitted on
// them. It is a value that marshals to JSON and reads back as it was written.
type Models struct {
	Format    int                `json:"format"`
	Manifest  Manifest           `json:"manifest"`
	Segments  []Segments         `json:"segments,omitempty"`
	SendBacks []SendBacks        `json:"sendBacks,omitempty"`
	Checks    []Checks           `json:"checks,omitempty"`
	Queues    []Queue            `json:"queues,omitempty"`
	Answers   []sim.Duration     `json:"answers,omitempty"`
	Conflicts sim.ConflictModel  `json:"conflicts"`
	Loops     []sim.ConflictLoop `json:"loops,omitempty"`
	Load      Load               `json:"load"`
}
