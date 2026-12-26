// The invariant of this module: **the loop keeps only what it can keep current.** A pass carries
// the issues whose change moment moved past its cursor, so anything derived from a fact the
// cursor cannot observe changing must be read inside the answer's snapshot, never stored.
//
// The example that makes it concrete: a prerequisite link is added and removed without ever
// touching its issue, so a bounded cursor would never carry that change and a stored `blocked`
// column would freeze — with nothing failing, and no figure saying so. It is read, not stored,
// for that reason (store.go's counts, notmerged.go, shouldmove.go).
//
// This belongs beside the code rather than in the module's architecture note because a note of
// this repository holds front matter only: `TestEveryNoteHoldsOnlyItsFrontMatter` reports
// "a note has front matter only" for any note with a body.
//
// Package activityoverview answers the Overview: for a set of issues at a cut, how many there
// are, how many are open, done, closed otherwise or of no known state, and what each of those
// figures may claim. The rules are the Activity app's, which this package replaces: a source that
// is not current never gives a complete figure; a figure whose source says nothing shows no number
// at all, so no zero is shown as a fact; each gap is stated once; and a row whose state is not
// known is never counted as one that is.
package activityoverview

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// State is what one source of a figure may say about itself.
type State string

const (
	// Complete is a source read through the cut with nothing missing before it.
	Complete State = "complete"
	// Partial is a source read, with a gap a figure must state: older data, or earlier rows
	// still loading.
	Partial State = "partial"
	// Unknown is a source that says nothing, so its figures show no number.
	Unknown State = "unknown"
)

// Source is the state of one source of the Overview for one read. Observed is the receipt cutoff
// it was read through. CompleteFrom, when set, is the first moment its rows are complete from,
// which a first fill leaves after the start a figure reads from.
type Source struct {
	// Missing is a source that prepared nothing a figure may read; Reason says why.
	Missing bool
	// Behind is a source whose rows are from an earlier pass than the one the read asked for.
	Behind bool
	// Reason is why the source is missing or behind, in the words a reader is shown.
	Reason       string
	Observed     time.Time
	CompleteFrom *time.Time
}

// Coverage is one figure's claim: what it may show, read through when, and the gap it states.
// Through is nil for an unknown figure, which shows no number and no time. Detail is nil only for
// a complete figure.
type Coverage struct {
	Source  string     `json:"source"`
	Through *time.Time `json:"through"`
	State   State      `json:"state"`
	Detail  *string    `json:"detail"`
}

// day is a gap's date, as a reader reads it.
const day = "2 Jan"

// moment is a gap's time, to the minute, in UTC.
func moment(at time.Time) string { return at.UTC().Format("2 Jan 15:04") + " UTC" }

// gap is what `data` must state about `source` for a figure whose rows start at `from` and end at
// the cut `to`: how old the data is, and from which moment it is complete when that is after
// `from`. A figure that reads every earlier row passes the zero time as `from`.
func gap(source Source, data string, from, to time.Time) string {
	if source.Missing {
		return fmt.Sprintf("%s is not ready: %s.", data, source.Reason)
	}
	var parts []string
	if source.Behind {
		parts = append(parts, fmt.Sprintf("%s is from %s: %s.", data, moment(source.Observed), source.Reason))
	}
	if at := source.CompleteFrom; at != nil && at.After(from) {
		if at.After(to) {
			parts = append(parts, fmt.Sprintf("%s is still loading: no day up to %s is complete yet.", data, moment(to)))
		} else {
			parts = append(parts, fmt.Sprintf("%s is complete only from %s; earlier rows are still loading.", data, at.UTC().Format(day)))
		}
	}
	return strings.Join(parts, " ")
}

// figure is one figure's claim from its sources. `unknown`, when it is not empty, is why the
// figure shows nothing at all. Every other gap makes it partial; no gap makes it complete. A
// complete or partial figure is read through the earliest of the cut and its sources' own times,
// so it never claims to be read through a moment later than any source behind it.
func figure(name string, to time.Time, sources []Source, unknown string, gaps []string) Coverage {
	if unknown != "" {
		return Coverage{Source: name, State: Unknown, Detail: &unknown}
	}
	// A figure states each gap once: two sources that say the same thing say it once.
	kept := make([]string, 0, len(gaps))
	for _, text := range gaps {
		if text != "" && !slices.Contains(kept, text) {
			kept = append(kept, text)
		}
	}
	through := to
	for _, source := range sources {
		if !source.Missing && source.Observed.Before(through) {
			through = source.Observed
		}
	}
	coverage := Coverage{Source: name, Through: &through, State: Complete}
	if len(kept) > 0 {
		detail := strings.Join(kept, " ")
		coverage.State = Partial
		coverage.Detail = &detail
	}
	return coverage
}

// missing is the words a figure shows when its source says nothing, and empty when it does not.
func missing(source Source, words string) string {
	if source.Missing {
		return words
	}
	return ""
}
