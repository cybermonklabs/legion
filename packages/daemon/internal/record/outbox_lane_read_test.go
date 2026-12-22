package record

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// probeUnknownKind is a kind no build declares, as a row a newer build wrote reads to this one.
const probeUnknownKind OutboxKind = "probe_unknown_kind"

// probeLane is a stored lane no build runs, as a row a newer build wrote on a lane of its own
// reads to this one.
const probeLane OutboxLane = "probe-lane"

// plantOutboxRow writes one row by SQL, as a build that knows kinds and lanes this one does not
// writes it, and answers its id. Lane "" leaves the column null, as a build before the stored lane
// writes every row.
func plantOutboxRow(t *testing.T, tx pgx.Tx, issue string, kind OutboxKind, lane OutboxLane, nextAt time.Time) int64 {
	t.Helper()
	var stored *string
	if lane != "" {
		stored = new(string(lane))
	}
	var id int64
	must(t, tx.QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lane)
		values ($1, $2, '{}', 0, $3, '', $4) returning id`, string(kind), issue, nextAt, stored).Scan(&id))
	return id
}

// listedRow is one row DueRows lists, as these tests compare it: its id and its stored lane.
type listedRow struct {
	ID   int64
	Lane OutboxLane
}

// listedOn is what DueRows lists of issue on lane, less the kinds of except, at now, in the list's
// order.
func listedOn(t *testing.T, tx pgx.Tx, issue string, lane OutboxLane, except []OutboxKind, now time.Time) []listedRow {
	t.Helper()
	rows, err := NewStore().DueRows(t.Context(), tx, "LEGION", issue, lane, except, now)
	must(t, err)
	listed := make([]listedRow, len(rows))
	for i, row := range rows {
		listed[i] = listedRow{ID: row.ID, Lane: row.Lane}
	}
	return listed
}

// everyLaneAnd is each lane this build runs, LaneKindUnknown, and more.
func everyLaneAnd(more ...OutboxLane) []OutboxLane {
	return append(append(OutboxLanes(), LaneKindUnknown), more...)
}

// A row whose kind this build does not know, stored on the board lane, is listed by the board lane
// of its issue and by no other lane of that issue, LaneKindUnknown included, so it waits at the
// head of the lane its writer put it on. A row whose stored lane this build does not run is listed
// by that lane alone, whatever its kind: a lane the build does not run lists no row by kind. The
// kinds a lane excepts are left out whatever lane they store, and NextDue reads the stored lane as
// DueRows does.
func TestALaneListsARowOfAKindTheBuildDoesNotKnowByItsStoredLane(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	const issue, later = "LEGION-1", "LEGION-2"
	inTx(t, st, func(tx pgx.Tx) {
		unknown := listedRow{ID: plantOutboxRow(t, tx, issue, probeUnknownKind, LaneBoard, now), Lane: LaneBoard}
		stranger := listedRow{ID: plantOutboxRow(t, tx, issue, OutboxKindNotice, probeLane, now), Lane: probeLane}
		publish := listedRow{ID: plantOutboxRow(t, tx, issue, OutboxKindProjectControllerPublish, LaneBoard, now), Lane: LaneBoard}
		want := map[OutboxLane][]listedRow{
			"":        {unknown, stranger, publish},
			LaneBoard: {unknown, publish},
			probeLane: {stranger},
		}
		for _, lane := range everyLaneAnd(probeLane, "") {
			if got := listedOn(t, tx, issue, lane, nil, now); !slices.Equal(got, want[lane]) {
				t.Errorf("DueRows(%s, lane %q) = %+v, want %+v", issue, lane, got, want[lane])
			}
		}
		if got := listedOn(t, tx, issue, LaneBoard, []OutboxKind{OutboxKindProjectControllerPublish}, now); !slices.Equal(got, []listedRow{unknown}) {
			t.Errorf("DueRows(%s, board less project_controller_publish) = %+v, want %+v", issue, got, []listedRow{unknown})
		}

		plantOutboxRow(t, tx, later, probeUnknownKind, LaneBoard, now.Add(time.Minute))
		plantOutboxRow(t, tx, later, OutboxKindNotice, probeLane, now.Add(2*time.Minute))
		for _, lane := range everyLaneAnd(probeLane, "") {
			at, ok, err := NewStore().NextDue(t.Context(), tx, later, lane, nil, now)
			must(t, err)
			var wantAt time.Time
			switch lane {
			case "", LaneBoard:
				wantAt = now.Add(time.Minute)
			case probeLane:
				wantAt = now.Add(2 * time.Minute)
			}
			if ok != !wantAt.IsZero() || !at.Equal(wantAt) {
				t.Errorf("NextDue(%s, lane %q) = %s, %t, want %s", later, lane, at, ok, wantAt)
			}
		}
	})
}

// A row with no stored lane, written by a build before the column, takes the lane of its kind: a
// notice is listed by the board lane. One whose kind this build does not know is listed by its
// issue's LaneKindUnknown alone and holds no lane this build runs. UnfinishedLanes answers each
// row's effective lane, the stored lanes this build does not run and LaneKindUnknown included, so
// the runner starts a lane for every row the outbox holds.
func TestARowWithNoStoredLaneTakesTheLaneOfItsKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		row  OutboxRow
		want OutboxLane
	}{
		{OutboxRow{Kind: OutboxKindNotice}, LaneBoard},
		{OutboxRow{Kind: probeUnknownKind}, LaneKindUnknown},
		{OutboxRow{Kind: OutboxKindNotice, Lane: LaneLifecycle}, LaneLifecycle},
		{OutboxRow{Kind: probeUnknownKind, Lane: LaneBoard}, LaneBoard},
		{OutboxRow{Kind: OutboxKindNotice, Lane: probeLane}, probeLane},
	} {
		if got := EffectiveLane(tc.row); got != tc.want {
			t.Errorf("EffectiveLane(kind %s, stored lane %q) = %q, want %q", tc.row.Kind, tc.row.Lane, got, tc.want)
		}
	}

	st := migratedStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	const issue, stored = "LEGION-1", "LEGION-2"
	inTx(t, st, func(tx pgx.Tx) {
		notice := listedRow{ID: plantOutboxRow(t, tx, issue, OutboxKindNotice, "", now)}
		unknown := listedRow{ID: plantOutboxRow(t, tx, issue, probeUnknownKind, "", now)}
		plantOutboxRow(t, tx, stored, probeUnknownKind, LaneBoard, now)
		plantOutboxRow(t, tx, stored, OutboxKindNotice, probeLane, now)
		want := map[OutboxLane][]listedRow{
			"":              {notice, unknown},
			LaneBoard:       {notice},
			LaneKindUnknown: {unknown},
		}
		for _, lane := range everyLaneAnd(probeLane, "") {
			if got := listedOn(t, tx, issue, lane, nil, now); !slices.Equal(got, want[lane]) {
				t.Errorf("DueRows(%s, lane %q) = %+v, want %+v", issue, lane, got, want[lane])
			}
		}
		lanes, err := NewStore().UnfinishedLanes(t.Context(), tx, "LEGION")
		must(t, err)
		wantLanes := []LaneKey{
			{Issue: issue, Lane: LaneKindUnknown}, {Issue: issue, Lane: LaneBoard},
			{Issue: stored, Lane: LaneBoard}, {Issue: stored, Lane: probeLane},
		}
		if !reflect.DeepEqual(lanes, wantLanes) {
			t.Errorf("UnfinishedLanes = %+v, want %+v", lanes, wantLanes)
		}
	})
}
