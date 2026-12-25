package catchup_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The projects and the identities of ENVOY_CONTROL of the apply rows.
const (
	applyP       = "PROJP"
	applyQ       = "PROJQ"
	applyUnnamed = "PROJZ"
	applyBefore  = "control-before-the-restore"
	applyAfter   = "control-after-the-restore"
)

// applyLine is a pass record's line for project, read with visibility at revision.
func applyLine(project string, visibility native.ProjectVisibility, revision uint64) listenerwire.CatchupPassProject {
	return listenerwire.CatchupPassProject{Project: project, Outcome: listenerwire.CatchupPassSucceeded, Visibility: visibility, VisibilityRevision: &revision}
}

// applyRecord is a pass record whose predecessor is the message at predecessor, with lines.
func applyRecord(predecessor uint64, lines ...listenerwire.CatchupPassProject) listenerwire.CatchupPassRecord {
	return listenerwire.CatchupPassRecord{PredecessorSeq: predecessor, Projects: lines}
}

// decided is what a replica's applied pass record decides of one project.
type decided struct {
	visibility native.ProjectVisibility
	verdict    catchup.PassVerdict
}

// One row of the state table of a replica's apply of a pass record: from a state, one record of an
// identity at a sequence under a floor, the result, the position after and what the state then
// decides of each project the row names.
type applyRow struct {
	name     string
	from     catchup.PassState
	identity string
	seq      uint64
	record   listenerwire.CatchupPassRecord
	floor    uint64
	result   catchup.PassApplyResult
	// identityAfter and seqAfter are the position after the apply.
	identityAfter string
	seqAfter      uint64
	decides       map[string]decided
}

// mustApply is from's apply of the record at seq of identity under floor, failing t unless its
// result is want.
func mustApply(t *testing.T, from catchup.PassState, identity string, seq uint64, record listenerwire.CatchupPassRecord, floor uint64, want catchup.PassApplyResult) catchup.PassState {
	t.Helper()
	next, result := from.Apply(identity, seq, record, floor)
	if result != want {
		t.Fatalf("the apply of the record at %d of %s answered %v, want %v", seq, identity, result, want)
	}
	return next
}

// A replica takes each copy of one identity of ENVOY_CONTROL in order, by the copies' sequences in
// that stream, and keeps, for each project, the highest visibility revision it applied: one row for
// each input of the state table of the apply, a copy in order, a predecessor gap, a lower revision,
// a line with no visibility, a copy at or below the floor and a copy of another identity, beside
// the first copy a replica reads and a copy it applied already. A copy in order is applied; one
// whose predecessor is not the position is held; a line below the project's highest revision
// decides nothing of it (stale); a line with no visibility, or none of its revision, leaves it
// unknown; a copy at or below the floor leaves every project unknown and raises no highest
// revision; and a copy of another identity starts the position again at it, whatever its sequence,
// keeping every highest revision.
func TestApplyPassTakesEachRecordInOrderAndKeepsTheHighestRevision(t *testing.T) {
	applied := mustApply(t, catchup.PassState{}, applyBefore, 10, applyRecord(4,
		applyLine(applyP, native.ProjectVisibilityPrivate, 20), applyLine(applyQ, native.ProjectVisibilityPublic, 15)), 0, catchup.PassRestarted)
	floored := mustApply(t, applied, applyAfter, 7, applyRecord(3, applyLine(applyP, native.ProjectVisibilityPublic, 25)), 9, catchup.PassRestarted)
	failed := listenerwire.CatchupPassProject{Project: applyP, Outcome: listenerwire.CatchupPassFailed}
	unrevised := listenerwire.CatchupPassProject{Project: applyP, Outcome: listenerwire.CatchupPassSucceeded, Visibility: native.ProjectVisibilityPublic}
	for _, row := range []applyRow{
		{
			name: "the first record a replica reads starts its position", from: catchup.PassState{},
			identity: applyBefore, seq: 10, record: applyRecord(4, applyLine(applyP, native.ProjectVisibilityPrivate, 20), applyLine(applyQ, native.ProjectVisibilityPublic, 15)),
			result: catchup.PassRestarted, identityAfter: applyBefore, seqAfter: 10,
			decides: map[string]decided{
				applyP:       {native.ProjectVisibilityPrivate, catchup.PassDecided},
				applyQ:       {native.ProjectVisibilityPublic, catchup.PassDecided},
				applyUnnamed: {native.ProjectVisibilityUnknown, catchup.PassDecided},
			},
		},
		{
			name: "a record in order is applied", from: applied,
			identity: applyBefore, seq: 12, record: applyRecord(10, applyLine(applyP, native.ProjectVisibilityPrivate, 21)),
			result: catchup.PassInOrder, identityAfter: applyBefore, seqAfter: 12,
			decides: map[string]decided{
				applyP: {native.ProjectVisibilityPrivate, catchup.PassDecided},
				applyQ: {native.ProjectVisibilityUnknown, catchup.PassDecided},
			},
		},
		{
			name: "a record whose predecessor is missing is held", from: applied,
			identity: applyBefore, seq: 14, record: applyRecord(12, applyLine(applyP, native.ProjectVisibilityPublic, 30)),
			result: catchup.PassHeld, identityAfter: applyBefore, seqAfter: 10,
			decides: map[string]decided{applyP: {native.ProjectVisibilityPrivate, catchup.PassDecided}},
		},
		{
			name: "a line below the project's highest revision decides nothing of it", from: applied,
			identity: applyBefore, seq: 12, record: applyRecord(10, applyLine(applyP, native.ProjectVisibilityPublic, 19), applyLine(applyQ, native.ProjectVisibilityPublic, 15)),
			result: catchup.PassInOrder, identityAfter: applyBefore, seqAfter: 12,
			decides: map[string]decided{
				applyP: {native.ProjectVisibilityUnknown, catchup.PassStale},
				applyQ: {native.ProjectVisibilityPublic, catchup.PassDecided},
			},
		},
		{
			name: "a line with no visibility leaves the project unknown", from: applied,
			identity: applyBefore, seq: 12, record: applyRecord(10, failed),
			result: catchup.PassInOrder, identityAfter: applyBefore, seqAfter: 12,
			decides: map[string]decided{applyP: {native.ProjectVisibilityUnknown, catchup.PassUnknown}},
		},
		{
			name: "a line with a visibility and no revision leaves the project unknown", from: applied,
			identity: applyBefore, seq: 12, record: applyRecord(10, unrevised),
			result: catchup.PassInOrder, identityAfter: applyBefore, seqAfter: 12,
			decides: map[string]decided{applyP: {native.ProjectVisibilityUnknown, catchup.PassUnknown}},
		},
		{
			name: "a record at or below the floor decides nothing", from: applied,
			identity: applyAfter, seq: 7, record: applyRecord(3, applyLine(applyP, native.ProjectVisibilityPublic, 25)), floor: 9,
			result: catchup.PassRestarted, identityAfter: applyAfter, seqAfter: 7,
			decides: map[string]decided{
				applyP:       {native.ProjectVisibilityUnknown, catchup.PassUnknown},
				applyUnnamed: {native.ProjectVisibilityUnknown, catchup.PassUnknown},
			},
		},
		{
			name: "a record in order at the floor decides nothing", from: floored,
			identity: applyAfter, seq: 9, record: applyRecord(7, applyLine(applyP, native.ProjectVisibilityPublic, 26)), floor: 9,
			result: catchup.PassInOrder, identityAfter: applyAfter, seqAfter: 9,
			decides: map[string]decided{applyP: {native.ProjectVisibilityUnknown, catchup.PassUnknown}},
		},
		{
			name: "a record above the floor decides by the highest revision no record at or below it raised", from: floored,
			identity: applyAfter, seq: 11, record: applyRecord(7, applyLine(applyP, native.ProjectVisibilityPublic, 22)), floor: 9,
			result: catchup.PassInOrder, identityAfter: applyAfter, seqAfter: 11,
			decides: map[string]decided{applyP: {native.ProjectVisibilityPublic, catchup.PassDecided}},
		},
		{
			name: "a record of another identity starts the position again and keeps the highest revisions", from: applied,
			identity: applyAfter, seq: 6, record: applyRecord(5, applyLine(applyP, native.ProjectVisibilityPublic, 19), applyLine(applyQ, native.ProjectVisibilityPrivate, 16)),
			result: catchup.PassRestarted, identityAfter: applyAfter, seqAfter: 6,
			decides: map[string]decided{
				applyP: {native.ProjectVisibilityUnknown, catchup.PassStale},
				applyQ: {native.ProjectVisibilityPrivate, catchup.PassDecided},
			},
		},
		{
			name: "a record at or below the position is behind it", from: applied,
			identity: applyBefore, seq: 8, record: applyRecord(4, applyLine(applyP, native.ProjectVisibilityPublic, 30)),
			result: catchup.PassBehind, identityAfter: applyBefore, seqAfter: 10,
			decides: map[string]decided{applyP: {native.ProjectVisibilityPrivate, catchup.PassDecided}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			next, result := row.from.Apply(row.identity, row.seq, row.record, row.floor)
			if result != row.result {
				t.Errorf("the apply answered %v, want %v", result, row.result)
			}
			if identity, seq := next.Position(); identity != row.identityAfter || seq != row.seqAfter {
				t.Errorf("the position after the apply is %d of %q, want %d of %q", seq, identity, row.seqAfter, row.identityAfter)
			}
			for project, want := range row.decides {
				if visibility, verdict := next.Visibility(project); visibility != want.visibility || verdict != want.verdict {
					t.Errorf("the state after the apply decides %s %q (%v), want %q (%v)", project, visibility, verdict, want.visibility, want.verdict)
				}
			}
		})
	}
}

// The identities of ENVOY_NOTIFICATIONS of the decision rows: the one the request's own leader read
// gives, and one before a restore.
const (
	decideNotifications = "notifications-now"
	decideEarlier       = "notifications-before-the-restore"
)

// decideFreshness is R1's and R9's 60 seconds.
const decideFreshness = 60 * time.Second

// covering is a copy of a pass computed under ENVOY_CONTROL's identity control and
// ENVOY_NOTIFICATIONS's identity notifications, whose covered stored time is coveredAt, with lines.
func covering(control, notifications string, coveredAt time.Time, lines ...listenerwire.CatchupPassProject) listenerwire.CatchupPassRecord {
	return listenerwire.CatchupPassRecord{Projects: lines, ControlStreamID: control, NotificationsStreamID: notifications, CoveredSeq: 1, CoveredAt: coveredAt}
}

// A replica's applied copy decides only while both identities that it names are current and its
// covered stored time is at most 60 seconds before the newest message of ENVOY_NOTIFICATIONS; the
// decision takes no time of when the copy landed. Each copy is the first a replica applies under
// ENVOY_CONTROL's identity applyAfter, above the floor 9 or at or below it. A copy that decides
// nothing names its cause, the first in R9's order that holds: control_empty with no copy, identity
// for a copy that names another identity of either store or lies at or below the floor, stale for a
// covered stored time more than 60 seconds old. Joined with the copy's line for a project, a line
// that names no visibility gives no_line, a line below the project's highest revision stale, and a
// copy at or below the floor whose covered stored time is also too old identity; and firstCause gives,
// of each pair of causes, the one earlier in R9's order.
func TestACopyDecidesOnlyUnderBothIdentitiesAndByItsCoveredTime(t *testing.T) {
	newest := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	public := applyLine(applyP, native.ProjectVisibilityPublic, 20)
	first := func(seq uint64, record listenerwire.CatchupPassRecord) catchup.PassState {
		t.Helper()
		return mustApply(t, catchup.PassState{}, applyAfter, seq, record, 9, catchup.PassRestarted)
	}
	for _, row := range []struct {
		name    string
		state   catchup.PassState
		decides bool
		cause   catchup.WaitCause
	}{
		{"a copy covered 59 seconds before the newest message decides", first(12, covering(applyAfter, decideNotifications, newest.Add(-59*time.Second), public)), true, ""},
		{"a copy covered 60 seconds before the newest message decides", first(12, covering(applyAfter, decideNotifications, newest.Add(-60*time.Second), public)), true, ""},
		{"a copy covered 61 seconds before the newest message is stale", first(12, covering(applyAfter, decideNotifications, newest.Add(-61*time.Second), public)), false, catchup.CauseStale},
		{"a copy that names an earlier identity of ENVOY_CONTROL decides nothing", first(12, covering(applyBefore, decideNotifications, newest, public)), false, catchup.CauseIdentity},
		{"a copy that names an earlier identity of ENVOY_NOTIFICATIONS decides nothing", first(12, covering(applyAfter, decideEarlier, newest, public)), false, catchup.CauseIdentity},
		{"a copy at the floor decides nothing", first(9, covering(applyAfter, decideNotifications, newest, public)), false, catchup.CauseIdentity},
		{"a copy below the floor decides nothing", first(7, covering(applyAfter, decideNotifications, newest, public)), false, catchup.CauseIdentity},
		{"a copy of an earlier identity covered 61 seconds before is an identity wait", first(12, covering(applyAfter, decideEarlier, newest.Add(-61*time.Second), public)), false, catchup.CauseIdentity},
		{"no copy decides nothing", catchup.PassState{}, false, catchup.CauseControlEmpty},
	} {
		t.Run(row.name, func(t *testing.T) {
			if decides, cause := row.state.Decides(decideNotifications, newest, decideFreshness); decides != row.decides || cause != row.cause {
				t.Errorf("the copy decides %t with cause %q, want %t with cause %q", decides, cause, row.decides, row.cause)
			}
		})
	}

	fresh := newest.Add(-10 * time.Second)
	failed := listenerwire.CatchupPassProject{Project: applyP, Outcome: listenerwire.CatchupPassFailed}
	highest := first(12, covering(applyAfter, decideNotifications, fresh, public))
	for _, row := range []struct {
		name       string
		state      catchup.PassState
		visibility native.ProjectVisibility
		verdict    catchup.PassVerdict
		cause      catchup.WaitCause
	}{
		{"a fresh copy decides its line's visibility", highest, native.ProjectVisibilityPublic, catchup.PassDecided, ""},
		{"a fresh copy with no line for the project decides it not public", first(12, covering(applyAfter, decideNotifications, fresh)), native.ProjectVisibilityUnknown, catchup.PassDecided, ""},
		{"a line that names no visibility is no_line", first(12, covering(applyAfter, decideNotifications, fresh, failed)), native.ProjectVisibilityUnknown, catchup.PassUnknown, catchup.CauseNoLine},
		{"a line below the project's highest revision is stale", mustApply(t, highest, applyAfter, 14, listenerwire.CatchupPassRecord{
			PredecessorSeq: 12, Projects: []listenerwire.CatchupPassProject{applyLine(applyP, native.ProjectVisibilityPublic, 19)},
			ControlStreamID: applyAfter, NotificationsStreamID: decideNotifications, CoveredSeq: 1, CoveredAt: fresh,
		}, 9, catchup.PassInOrder), native.ProjectVisibilityUnknown, catchup.PassStale, catchup.CauseStale},
		{"a copy covered 61 seconds before leaves its line's visibility unknown", first(12, covering(applyAfter, decideNotifications, newest.Add(-61*time.Second), public)), native.ProjectVisibilityUnknown, catchup.PassUnknown, catchup.CauseStale},
		{"a copy of an earlier identity of ENVOY_NOTIFICATIONS leaves its line's visibility unknown", first(12, covering(applyAfter, decideEarlier, fresh, public)), native.ProjectVisibilityUnknown, catchup.PassUnknown, catchup.CauseIdentity},
		{"a copy of an earlier identity whose line names no visibility is an identity wait", first(12, covering(applyAfter, decideEarlier, fresh, failed)), native.ProjectVisibilityUnknown, catchup.PassUnknown, catchup.CauseIdentity},
		{"a fresh copy at the floor under both current identities leaves its line's visibility unknown", first(9, covering(applyAfter, decideNotifications, fresh, public)), native.ProjectVisibilityUnknown, catchup.PassUnknown, catchup.CauseIdentity},
		{"a copy at the floor covered 61 seconds before leaves the visibility unknown under cause identity", first(9, covering(applyAfter, decideNotifications, newest.Add(-61*time.Second), public)), native.ProjectVisibilityUnknown, catchup.PassUnknown, catchup.CauseIdentity},
		{"no copy is a control_empty wait", catchup.PassState{}, native.ProjectVisibilityUnknown, catchup.PassUnknown, catchup.CauseControlEmpty},
	} {
		t.Run(row.name, func(t *testing.T) {
			visibility, verdict, cause := row.state.Decide(applyP, decideNotifications, newest, decideFreshness)
			if visibility != row.visibility || verdict != row.verdict || cause != row.cause {
				t.Errorf("the copy decides %s %q (%v) with cause %q, want %q (%v) with cause %q", applyP, visibility, verdict, cause, row.visibility, row.verdict, row.cause)
			}
		})
	}

	order := []catchup.WaitCause{catchup.CauseControlEmpty, catchup.CauseIdentity, catchup.CauseStale, catchup.CauseNoLine}
	for i, earlier := range order {
		for _, later := range order[i+1:] {
			for _, pair := range [][2]catchup.WaitCause{{earlier, later}, {later, earlier}} {
				if got := catchup.FirstCause(pair[0], pair[1]); got != earlier {
					t.Errorf("firstCause(%q, %q) = %q, want %q", pair[0], pair[1], got, earlier)
				}
			}
		}
	}
}

// A replica's applied copy decides only as its newest read of the copies found ENVOY_CONTROL: a
// fresh copy under both current identities, applied at 12 under applyAfter, decides where that read
// found it, or found 11 below it under the same identity; it decides nothing, control_empty, where
// that read found no copy, under its identity or under the identity of ENVOY_CONTROL restored
// empty; identity where that read found a copy under another identity; and stale where that read
// found 13 above it, which the replica holds until it reads the copies between.
func TestACopyDecidesOnlyAsTheNewestReadOfTheCopiesFoundIt(t *testing.T) {
	newest := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	applied := mustApply(t, catchup.PassState{}, applyAfter, 12, covering(applyAfter, decideNotifications, newest, applyLine(applyP, native.ProjectVisibilityPublic, 20)), 9, catchup.PassRestarted)
	for _, row := range []struct {
		name     string
		identity string
		tip      uint64
		decides  bool
		cause    catchup.WaitCause
	}{
		{"the copy the newest read found decides", applyAfter, 12, true, ""},
		{"a copy above the one the newest read found decides", applyAfter, 11, true, ""},
		{"a newest read that found no copy decides nothing", applyAfter, 0, false, catchup.CauseControlEmpty},
		{"a newest read of ENVOY_CONTROL restored empty decides nothing", applyBefore, 0, false, catchup.CauseControlEmpty},
		{"a newest read under another identity of ENVOY_CONTROL decides nothing", applyBefore, 12, false, catchup.CauseIdentity},
		{"a copy below a held copy that the newest read found decides nothing", applyAfter, 13, false, catchup.CauseStale},
	} {
		t.Run(row.name, func(t *testing.T) {
			if decides, cause := applied.DecidesAfterRead(row.identity, row.tip, decideNotifications, newest, decideFreshness); decides != row.decides || cause != row.cause {
				t.Errorf("after a read that found %d of %s, the copy decides %t with cause %q, want %t with cause %q", row.tip, row.identity, decides, cause, row.decides, row.cause)
			}
		})
	}
}
