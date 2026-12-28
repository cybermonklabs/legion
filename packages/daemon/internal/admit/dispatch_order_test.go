package admit

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func assertMirrorHoldsNoBlockerKeys(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var lists []string
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select column_name from information_schema.columns
			where table_schema = current_schema() and table_name = 'dispatch_issues' and data_type = 'ARRAY' order by column_name`)
		if err != nil {
			t.Fatalf("read the list columns of the Dispatch copy: %v", err)
		}
		if lists, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("read the list columns of the Dispatch copy: %v", err)
		}
	})
	if !slices.Equal(lists, []string{"labels"}) {
		t.Fatalf("the Dispatch copy holds the list columns %v, want labels alone: the daemon keeps Dispatch's eligible answer, not a copy of an issue's blockers", lists)
	}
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

	applyAsTheDaemon(t, pool, admission, "dispatch", "the-order", intake.RankOrder{Project: testProject, Seq: 1, Revision: 1,
		Keys: []string{placedFirst, lowerKey}}, engineStub{})
	observedTick(t, pool, admission, "the-pass")

	assertSlots(t, pool, []record.Slot{{Issue: placedFirst, Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{lowerKey})
}

func TestDispatchsEligibilityDecidesWhetherAStartingIssueTakesASlot(t *testing.T) {
	t.Parallel()
	const (
		judged   = "LEGION-1"
		ready    = "LEGION-2"
		finished = "LEGION-9"
	)
	readyIssue := intake.IssueStatus{Key: ready, Project: testProject, Status: "todo", Seq: 1, Eligible: new(true)}
	finishedIssue := intake.IssueStatus{Key: finished, Project: testProject, Status: "done", Seq: 1, Eligible: new(true)}
	passedForItsWait := passRecord{Slots: 1, Cap: 2,
		Given:  []record.SlotGiven{{Issue: ready, Kind: record.LineQueuedRoot.String()}},
		Passed: []record.SlotPassed{{Issue: judged, Kind: record.LineQueuedRoot.String(), Place: 1, Reason: record.PassedWaits}}}
	for _, tc := range []struct {
		name     string
		observed intake.IssueStatus
		holders  []string
		moved    passRecord
	}{
		{name: "not eligible passes it for its wait, whatever another issue's own row says",
			observed: intake.IssueStatus{Key: judged, Project: testProject, Status: "todo", Seq: 1, Eligible: new(false)},
			holders:  []string{ready}, moved: passedForItsWait},
		{name: "eligible admits it",
			observed: intake.IssueStatus{Key: judged, Project: testProject, Status: "todo", Seq: 1, Eligible: new(true)},
			holders:  []string{judged, ready},
			moved: passRecord{Slots: 2, Cap: 2, Given: []record.SlotGiven{
				{Issue: judged, Kind: record.LineQueuedRoot.String()}, {Issue: ready, Kind: record.LineQueuedRoot.String()}}}},
		{name: "an eligibility Dispatch has not reported passes it for its wait",
			observed: intake.IssueStatus{Key: judged, Project: testProject, Status: "todo", Seq: 1},
			holders:  []string{ready}, moved: passedForItsWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			admission := newAdmission(t, 2, slog.New(slog.NewJSONHandler(&logged, nil)))
			if tc.observed.Eligible == nil {
				seedWaiting(t, pool, judged, "a", withNoDispatchAnswer())
			} else {
				seedWaiting(t, pool, judged, "a")
			}
			seedWaiting(t, pool, ready, "b")

			observedTick(t, pool, admission, "the-pass", tc.observed, readyIssue, finishedIssue)

			assertRowHolders(t, pool, tc.holders...)
			if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, []passRecord{tc.moved}) {
				t.Fatalf("the record lines of the pass = %+v, want %+v: Dispatch's report of whether %s is eligible alone decides whether it "+
					"waits, and with no report it waits for one (R48)", got, tc.moved, judged)
			}
			assertMirrorHoldsNoBlockerKeys(t, pool)
		})
	}

	t.Run("an issue the copy of Dispatch holds no row of passes it for its wait, as one Dispatch has not reported", func(t *testing.T) {
		pool := migratedPool(t)
		var logged bytes.Buffer
		admission := newAdmission(t, 2, slog.New(slog.NewJSONHandler(&logged, nil)))
		putIssue(t, pool, record.Issue{Key: judged, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: judged, Tree: judged, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "a", HandedOver: true},
			withNoDispatchAnswer())
		seedWaiting(t, pool, ready, "b")

		observedTick(t, pool, admission, "the-pass", readyIssue, finishedIssue)

		if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, []passRecord{passedForItsWait}) {
			t.Fatalf("the record lines of the pass = %+v, want %+v: admission needs current eligibility (R48), and with no row of %s "+
				"the daemon holds no answer from Dispatch, so %s waits for one as it does for an eligibility Dispatch has not reported",
				got, passedForItsWait, judged, judged)
		}
		assertRowHolders(t, pool, ready)
	})

	t.Run("an issue the committed order placed before Dispatch reported it waits until an event reports it eligible", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seedWaiting(t, pool, judged, "a", withNoDispatchAnswer())
		applyAsTheDaemon(t, pool, admission, "dispatch", "the-order", intake.RankOrder{Project: testProject, Seq: 1, Revision: 1,
			Keys: []string{judged}}, engineStub{})
		observedTick(t, pool, admission, "the-first-pass")
		assertSlots(t, pool, nil)
		assertWaiting(t, pool, []string{judged})

		applyMirrored(t, pool, admission, "reported", intake.DispatchIssue{Key: judged, ResolvedRepo: "acme/widgets", Seq: 2,
			Type: "issue.updated", Status: "todo", Title: judged, Rank: "a", HandedOver: handed, Eligible: new(true)},
			engineStub{})
		observedTick(t, pool, admission, "the-second-pass")
		assertSlots(t, pool, []record.Slot{{Issue: judged, Index: 0, AdmittedAt: fixedNow}})
		assertWaiting(t, pool, nil)
	})
}

func TestABlockedIssueFirstInDispatchsOrderHidesNothingBehindIt(t *testing.T) {
	t.Parallel()
	const (
		blocked  = "LEGION-5"
		behind   = "LEGION-6"
		unplaced = "LEGION-1"
	)
	for _, tc := range []struct {
		name    string
		reading record.DispatchReading
	}{
		{name: "not eligible", reading: record.DispatchReading{Key: blocked, Project: testProject, Seq: 1,
			Status: record.Carry("todo"), Parent: record.Carry(""), Eligible: record.Carry(false)}},
		{name: "its eligibility not reported", reading: record.DispatchReading{Key: blocked, Project: testProject, Seq: 1,
			Status: record.Carry("todo"), Parent: record.Carry("")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			admission := newAdmission(t, 2, slog.New(slog.NewJSONHandler(&logged, nil)))
			for _, key := range []string{blocked, behind, unplaced} {
				if key == blocked && !tc.reading.Eligible.Carried {
					seedWaiting(t, pool, key, key, withNoDispatchAnswer())
					continue
				}
				seedWaiting(t, pool, key, key)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutDispatchIssue(context.Background(), tx, tc.reading); err != nil {
					t.Fatalf("seed the mirror of %s: %v", blocked, err)
				}
			})
			seedMirror(t, pool, behind, "todo")
			seedMirror(t, pool, unplaced, "todo")

			seedOrder(t, pool, testProject, 1, blocked, behind)
			observedTick(t, pool, admission, "the-pass")

			assertRowHolders(t, pool, behind, unplaced)
			want := passRecord{Slots: 2, Cap: 2,
				Given:  []record.SlotGiven{{Issue: behind, Kind: record.LineQueuedRoot.String()}, {Issue: unplaced, Kind: record.LineQueuedRoot.String()}},
				Passed: []record.SlotPassed{{Issue: blocked, Kind: record.LineQueuedRoot.String(), Place: 1, Reason: record.PassedWaits}}}
			if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, []passRecord{want}) {
				t.Fatalf("the record lines of the pass = %+v, want %+v: %s, first in Dispatch's order, waits for Dispatch's eligibility and is passed; %s behind it takes a slot, and %s, which the order does not place, takes the next one after the placed issues although its key is lower",
					got, want, blocked, behind, unplaced)
			}
		})
	}
}
