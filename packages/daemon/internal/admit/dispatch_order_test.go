package admit

import (
	"bytes"
	"log/slog"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func mirroredTick(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string, observed ...intake.IssueStatus) {
	t.Helper()
	applyAsTheDaemon(t, pool, admission, "controller", eventID, intake.ControllerTick{Observed: observed}, engineStub{})
}

func dispatchOrder(t *testing.T, pool *pgxpool.Pool, admission *Admission, revision int64, keys ...string) {
	t.Helper()
	applyAsTheDaemon(t, pool, admission, "dispatch", "the-order", intake.RankOrder{Project: testProject, Seq: revision,
		Revision: revision, Keys: keys}, engineStub{})
}

func TestTheSlotGoesToTheIssueDispatchsOrderPlacesFirst(t *testing.T) {
	t.Parallel()
	const (
		lowerKey    = "LEGION-1"
		placedFirst = "LEGION-2"
	)
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedWaiting(t, pool, lowerKey, "a")
	seedMirror(t, pool, lowerKey, "todo")
	seedWaiting(t, pool, placedFirst, "b")
	seedMirror(t, pool, placedFirst, "todo")

	dispatchOrder(t, pool, admission, 1, placedFirst, lowerKey)
	mirroredTick(t, pool, admission, "the-pass")

	assertSlots(t, pool, []record.Slot{{Issue: placedFirst, Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{lowerKey})
}

func TestDispatchsUnmetBlockersDecideWhetherAStartingIssueTakesASlot(t *testing.T) {
	t.Parallel()
	const (
		judged  = "LEGION-1"
		ready   = "LEGION-2"
		blocker = "LEGION-9"
	)
	readyIssue := intake.IssueStatus{Key: ready, Project: testProject, Status: "todo", Seq: 1, Unmet: []string{}, UnmetKnown: true}
	finishedBlocker := intake.IssueStatus{Key: blocker, Project: testProject, Status: "done", Seq: 1, Unmet: []string{}, UnmetKnown: true}
	passedForItsWait := passRecord{Slots: 1, Cap: 2,
		Given:  []record.SlotGiven{{Issue: ready, Kind: record.LineQueuedRoot.String()}},
		Passed: []record.SlotPassed{{Issue: judged, Kind: record.LineQueuedRoot.String(), Place: 1, Reason: record.PassedWaits}}}
	for _, tc := range []struct {
		name    string
		judged  intake.IssueStatus
		holders []string
		record  passRecord
	}{
		{name: "an unmet blocker passes it for its wait, whatever the blocker's own row says",
			judged:  intake.IssueStatus{Key: judged, Project: testProject, Status: "todo", Seq: 1, Unmet: []string{blocker}, UnmetKnown: true},
			holders: []string{ready}, record: passedForItsWait},
		{name: "no unmet blocker admits it",
			judged:  intake.IssueStatus{Key: judged, Project: testProject, Status: "todo", Seq: 1, Unmet: []string{}, UnmetKnown: true},
			holders: []string{judged, ready},
			record: passRecord{Slots: 2, Cap: 2, Given: []record.SlotGiven{
				{Issue: judged, Kind: record.LineQueuedRoot.String()}, {Issue: ready, Kind: record.LineQueuedRoot.String()}}}},
		{name: "unmet blockers Dispatch has not reported pass it for its wait",
			judged:  intake.IssueStatus{Key: judged, Project: testProject, Status: "todo", Seq: 1},
			holders: []string{ready}, record: passedForItsWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			admission := newAdmission(t, 2, slog.New(slog.NewJSONHandler(&logged, nil)))
			seedWaiting(t, pool, judged, "a")
			seedWaiting(t, pool, ready, "b")

			mirroredTick(t, pool, admission, "the-pass", tc.judged, readyIssue, finishedBlocker)

			assertRowHolders(t, pool, tc.holders...)
			if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, []passRecord{tc.record}) {
				t.Fatalf("the record lines of the pass = %+v, want %+v: Dispatch's report of %s's unmet blockers alone decides whether it waits",
					got, tc.record, judged)
			}
		})
	}
}

func TestABlockedIssueFirstInDispatchsOrderHidesNothingBehindIt(t *testing.T) {
	t.Parallel()
	const (
		blocked  = "LEGION-5"
		behind   = "LEGION-6"
		unplaced = "LEGION-1"
		blocker  = "LEGION-9"
	)
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 2, slog.New(slog.NewJSONHandler(&logged, nil)))
	for _, key := range []string{blocked, behind, unplaced} {
		seedWaiting(t, pool, key, key)
	}
	seedMirror(t, pool, blocked, "todo", blocker)
	seedMirror(t, pool, behind, "todo")
	seedMirror(t, pool, unplaced, "todo")

	dispatchOrder(t, pool, admission, 1, blocked, behind)
	mirroredTick(t, pool, admission, "the-pass")

	assertRowHolders(t, pool, behind, unplaced)
	want := passRecord{Slots: 2, Cap: 2,
		Given: []record.SlotGiven{{Issue: behind, Kind: record.LineQueuedRoot.String()}, {Issue: unplaced, Kind: record.LineQueuedRoot.String()}},
		Passed: []record.SlotPassed{{Issue: blocked, Kind: record.LineQueuedRoot.String(), Place: 1, Reason: record.PassedWaits}}}
	if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, []passRecord{want}) {
		t.Fatalf("the record lines of the pass = %+v, want %+v: %s, first in Dispatch's order, waits on %s and is passed; %s behind it takes a slot, and %s, which the order does not place, takes the next one after the placed issues although its key is lower",
			got, want, blocked, blocker, behind, unplaced)
	}
}
