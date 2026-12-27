package cievidence

import "time"

// Order is how an incoming observation stands against the one the record holds of the same check
// run or status context. Arrival orders nothing: the order is the source's, so two writers that
// take the same observations in either order hold the same state.
type Order int

const (
	// Equal is no change: for an ordinary observation the record commits no version, takes no
	// sequence and publishes no revision. A read answer still commits a version of its own, which
	// records its read point, where it moves the run nowhere (CompareRun).
	Equal Order = iota
	// Older leaves the record as it is.
	Older
	// Newer replaces what the record holds.
	Newer
	// Unresolved says that neither settles the other: the run is unresolved, never passes, and the
	// record asks for a read (CompareRun). A status is never unresolved.
	Unresolved
)

func (o Order) String() string {
	switch o {
	case Equal:
		return "equal"
	case Older:
		return "older"
	case Newer:
		return "newer"
	default:
		return "unresolved"
	}
}

// CompareRun orders incoming, an observation or a read answer of one check run, against held, the
// state of that run the record holds, by the run's source:
//
//   - Status first: queued (and each other status before the start) before in progress before
//     completed, whether either is a read answer, so a delayed read of a run queued moves no
//     completed run back.
//   - An observation of the same status, conclusion and times is Equal, in any order, whatever
//     its other fields (App, slug, URL, output, suite, workflow event); where incoming is a read
//     answer, the record takes those fields from it, so a held run gets its fields that way. A
//     read answer always commits a version of its own, since it records its read point (ReadPoint);
//     Equal says only that it moves the run nowhere.
//   - Two completed observations that differ are Unresolved, unless one of them is a read answer:
//     a read answer settles a completed state the record took at or before its boundary (its
//     (Epoch, Seq) at most the read's (BoundaryEpoch, Boundary)), an unresolved one among them, so
//     it is Newer; a completed state taken after the boundary that differs from it leaves the run
//     Unresolved; an ordinary observation that differs from a read answer the record holds is a
//     stale one, Unresolved again, unless its own position (its Epoch and Seq, where it has one) is
//     at or before that read's boundary, an observation the read saw, so Older; and of two read
//     answers that differ, the later read is the newer.
//   - Two states before completion of the same status that differ (as only their start can): the
//     later start is the newer of two observations, and a read answer of the same status moves
//     nothing.
//
// A run of another id is no observation of held: the higher id is the newer run (NewestRunOfName).
func CompareRun(held, incoming CheckRun) Order {
	if held.ID != incoming.ID {
		return byNumber(held.ID, incoming.ID)
	}
	if order := byNumber(held.Status.rank(), incoming.Status.rank()); order != Equal {
		return order
	}
	if held.Status.rank() < RunCompleted.rank() {
		switch {
		case sameObservation(held, incoming):
			return Equal
		case held.Read != nil || incoming.Read != nil:
			return Older
		case incoming.StartedAt.After(held.StartedAt):
			return Newer
		case held.StartedAt.After(incoming.StartedAt):
			return Older
		case incoming.Status > held.Status:
			// Two statuses before the start, which GitHub's source does not order: the text
			// does, so either arrival gives one state.
			return Newer
		default:
			return Older
		}
	}
	switch {
	case held.Unresolved && incoming.Read != nil:
		return settledByRead(held, *incoming.Read)
	case sameObservation(held, incoming):
		return Equal
	case held.Read != nil && incoming.Read != nil:
		switch {
		case incoming.Read.ReadAt.After(held.Read.ReadAt):
			return Newer
		case held.Read.ReadAt.After(incoming.Read.ReadAt):
			return Older
		default:
			return Unresolved
		}
	case incoming.Read != nil:
		return settledByRead(held, *incoming.Read)
	case held.Read != nil && incoming.Seq > 0 && atOrBefore(incoming.Epoch, incoming.Seq, *held.Read):
		return Older
	default:
		return Unresolved
	}
}

// settledByRead is a completed read answer at read against held, a differing or unresolved
// completed state: Newer where the record took held at or before the read's boundary, else
// Unresolved, since held came after the read began.
func settledByRead(held CheckRun, read ReadPoint) Order {
	if atOrBefore(held.Epoch, held.Seq, read) {
		return Newer
	}
	return Unresolved
}

// atOrBefore reports whether the position (epoch, seq) is at or before read's boundary. Positions
// compare as (epoch, sequence) pairs, epoch first (CheckRun.Epoch), so a sequence of a stream
// created again is after every sequence of the stream before it.
func atOrBefore(epoch int64, seq uint64, read ReadPoint) bool {
	return epoch < read.BoundaryEpoch || epoch == read.BoundaryEpoch && seq <= read.Boundary
}

// sameObservation reports whether a and b are one observation of a run: the same status,
// conclusion and times. A time a held run does not know matches any.
func sameObservation(a, b CheckRun) bool {
	return a.Status == b.Status && a.Conclusion == b.Conclusion &&
		sameTime(a.StartedAt, b.StartedAt, a.Held, b.Held) && sameTime(a.CompletedAt, b.CompletedAt, a.Held, b.Held)
}

// sameTime reports whether at and bt are one time, or one of them is a time a held run does not
// know (zero).
func sameTime(at, bt time.Time, aHeld, bHeld bool) bool {
	return at.Equal(bt) || aHeld && at.IsZero() || bHeld && bt.IsZero()
}

// NewestRunOfName is the run of runs named name of the highest check-run id, the newest run of
// that name, whichever App made it; false where runs holds none of that name.
func NewestRunOfName(runs []CheckRun, name string) (CheckRun, bool) {
	var newest CheckRun
	found := false
	for _, run := range runs {
		if run.Name == name && (!found || run.ID > newest.ID) {
			newest, found = run, true
		}
	}
	return newest, found
}

// CompareStatus orders incoming against held, two statuses of one context: by GitHub's created_at,
// and at an equal created_at by GitHub's status id, so a newer pending status replaces an older
// success. That id tie-break is a source-order assumption, not verified by a captured pair of
// statuses with equal created_at. The same created_at, id and state is Equal, whatever the status's
// other fields. If one status id has two states, their text selects one consistently.
func CompareStatus(held, incoming Status) Order {
	switch {
	case incoming.CreatedAt.After(held.CreatedAt):
		return Newer
	case held.CreatedAt.After(incoming.CreatedAt):
		return Older
	case incoming.ID != held.ID:
		return byNumber(held.ID, incoming.ID)
	case incoming.State == held.State:
		return Equal
	case incoming.State > held.State:
		return Newer
	default:
		return Older
	}
}

// RevisionNewer reports whether incoming is newer than held, the revision of the same head a
// consumer holds: of a higher sequence. A revision of another head is never newer, since a
// sequence orders the revisions of one head alone.
func RevisionNewer(held, incoming Revision) bool {
	return held.Head() == incoming.Head() && incoming.Seq > held.Seq
}

// byNumber is incoming's order against held by number: the higher is the newer.
func byNumber[N int | int64](held, incoming N) Order {
	switch {
	case incoming > held:
		return Newer
	case incoming < held:
		return Older
	default:
		return Equal
	}
}
