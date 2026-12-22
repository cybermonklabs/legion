package catchup_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The projects and the identities of ENVOY_NOTIFICATIONS of the apply rows.
const (
	applyP       = "PROJP"
	applyQ       = "PROJQ"
	applyUnnamed = "PROJZ"
	applyBefore  = "notifications-before-the-restore"
	applyAfter   = "notifications-after-the-restore"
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

// A replica takes each pass record of one identity of ENVOY_NOTIFICATIONS in order and keeps, for
// each project, the highest visibility revision it applied: one row for each input of the state
// table of the apply, a record in order, a predecessor gap, a lower revision, a line with no
// visibility, a record at or below the floor and a record of another identity, beside the first
// record a replica reads and a record it applied already. A record in order is applied; one whose
// predecessor is not the position is held; a line below the project's highest revision decides
// nothing of it (stale); a line with no visibility, or none of its revision, leaves it unknown; a
// record at or below the floor decides nothing of any project and raises no highest revision; and
// a record of another identity starts the position again at it, whatever its sequence, keeping
// every highest revision.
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
				applyP:       {native.ProjectVisibilityUnknown, catchup.PassStale},
				applyUnnamed: {native.ProjectVisibilityUnknown, catchup.PassStale},
			},
		},
		{
			name: "a record in order at the floor decides nothing", from: floored,
			identity: applyAfter, seq: 9, record: applyRecord(7, applyLine(applyP, native.ProjectVisibilityPublic, 26)), floor: 9,
			result: catchup.PassInOrder, identityAfter: applyAfter, seqAfter: 9,
			decides: map[string]decided{applyP: {native.ProjectVisibilityUnknown, catchup.PassStale}},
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
