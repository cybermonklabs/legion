package calls

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var (
	moveID      = strings.Repeat("1", 32)
	moveLink    = strings.Repeat("a", 64)
	moveBegan   = time.Unix(1_700_000_000, 0).UTC()
	moveChanged = moveBegan.Add(time.Hour)
)

func closedMove(change *native.TransferChange) native.Transfer {
	return native.Transfer{
		State: native.TransferClosed, SessionID: "ses_a", TransferID: moveID, To: native.SideNative,
		OpenedAt: moveBegan, Run: strings.Repeat("2", 32), Log: "log-a", Change: change,
	}
}

func movedHere(change, start uint64, topics ...string) native.Transfer {
	return closedMove(&native.TransferChange{
		TransferID: moveID, Place: change, Link: moveLink, At: moveChanged, Side: native.SideNative,
		Start: &native.TransferStart{Seq: start, Source: native.StartSourceServer, Log: "log-a", Topics: append([]string{}, topics...)},
	})
}

func movedAway(change uint64) native.Transfer {
	return closedMove(&native.TransferChange{TransferID: moveID, Place: change, Link: moveLink, At: moveChanged, Side: native.SideLegacy})
}

func openMove(change uint64) native.Transfer {
	move := movedHere(change, 40)
	move.State, move.Step, move.StepSince, move.PathLink, move.Delete = native.TransferOpen, native.TransferStepDelete, moveBegan, moveLink, true
	return move
}

func atUnknownPlace(move native.Transfer) native.Transfer {
	move.Change.Start.Source, move.Change.Start.Reason = native.StartSourceNone, native.FloorUnknownExpired
	return move
}

func backAgain(move *native.Transfer) {
	move.TransferID, move.To, move.OpenedAt = strings.Repeat("3", 32), native.SideLegacy, moveChanged.Add(time.Hour)
}

func givenUpOnItsWayBack(move native.Transfer) native.Transfer {
	backAgain(&move)
	return move
}

func copiedStart(move native.Transfer, heldSince time.Time) native.Transfer {
	move.Change.Start.At = heldSince
	return move
}

func inLog(name string) lists.State {
	id, value, _ := strings.Cut(name, ".")
	return lists.State{Session: "ses_a", Log: stores.Identity{Name: name, Info: bus.StreamInfo{ID: id}, Loss: native.FanoutLoss{Value: value}}}
}

func TestEachRecordOfAMoveSaysWhereTheSessionIs(t *testing.T) {
	t.Parallel()
	here := moveRecord{
		state: moveClosed, onNewPath: true, change: 7, began: moveBegan, log: "log-a", start: 40, startKnown: true,
		topics: []string{"notifications.a", "notifications.b.>"},
	}
	arrived := func() native.Transfer { return movedHere(7, 40, here.topics...) }
	with := func(move native.Transfer, change func(*native.Transfer)) native.Transfer {
		change(&move)
		return move
	}
	wanted := func(change func(*moveRecord)) moveRecord {
		record := here
		change(&record)
		return record
	}
	unknown := moveRecord{state: moveUnknown, err: errMoveUnknown}
	for _, row := range []struct {
		name string
		move native.Transfer
		want moveRecord
	}{
		{"on_its_way_here_with_its_new_path_recorded", openMove(7), moveRecord{state: moveOpen, change: 7, opened: moveBegan.UnixMilli()}},
		{"on_its_way_back", with(arrived(), func(move *native.Transfer) {
			backAgain(move)
			move.State, move.Step, move.StepSince, move.PathLink = native.TransferOpen, native.TransferStepAsk, move.OpenedAt, moveLink
		}), moveRecord{state: moveOpen, opened: moveChanged.Add(time.Hour).UnixMilli()}},
		{"nobody_knows", native.Transfer{State: native.TransferUnknown, SessionID: "ses_a"}, unknown},
		{"moved_here", arrived(), here},
		{"moved_here_from_an_unknown_place", atUnknownPlace(arrived()), wanted(func(record *moveRecord) { record.startKnown = false })},
		{"moved_away", with(movedAway(9), func(move *native.Transfer) { move.To = native.SideLegacy }), moveRecord{state: moveClosed, change: 9}},
		{"led_back_on_its_way_here", movedAway(9), moveRecord{state: moveClosed, change: 9}},
		{"given_up_on_its_way_here", closedMove(nil), moveRecord{state: moveMissing}},
		{"given_up_on_its_way_back", givenUpOnItsWayBack(arrived()), wanted(func(record *moveRecord) { record.began = moveChanged })},
		{"given_up_on_its_way_back_from_a_start_that_an_earlier_record_held", copiedStart(givenUpOnItsWayBack(arrived()), moveBegan), here},
		{"moved_here_from_a_start_that_an_earlier_record_held", copiedStart(arrived(), moveBegan.Add(-time.Hour)), wanted(func(record *moveRecord) { record.began = moveBegan.Add(-time.Hour) })},
		{"moved_away_from_here_with_a_start_on_the_old_side", with(movedAway(9), func(move *native.Transfer) {
			move.To = native.SideLegacy
			move.Change.Start = &native.TransferStart{Seq: 50, Source: native.StartSourceNewSide, Log: "log-a", Topics: here.topics}
		}), moveRecord{state: moveClosed, change: 9, began: moveBegan, log: "log-a", start: 50, startKnown: true, topics: here.topics}},
		{"change_recorded_anew", with(arrived(), func(move *native.Transfer) { move.Change.At = moveBegan.Add(30 * 24 * time.Hour) }), here},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body, err := native.EncodeTransfer(row.move)
			require.NoError(t, err)
			stored, err := native.DecodeTransfer(body)
			require.NoError(t, err)
			require.Equal(t, row.want, moveOf(stored))
		})
	}

	later, err := native.DecodeTransfer([]byte(`{"v":2,"state":"paused","session":"ses_a"}`))
	require.NoError(t, err)
	require.Equal(t, unknown, moveOf(later), "a state that this build does not know")
}

func TestALossSinceTheMoveBringsItsGap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		heldSince time.Time
		drawn     time.Time
		from      string
		gap       bool
	}{
		{"before_the_move", time.Time{}, moveBegan.Add(-time.Minute), "log-a.v2", false},
		{"between_the_opening_and_the_change", time.Time{}, moveBegan.Add(time.Second), "log-a.v1", true},
		{"at_an_unknown_time", time.Time{}, time.Time{}, "log-a.v1", true},
		{"before_the_move_and_after_an_earlier_record_held_its_start", moveBegan.Add(-time.Hour), moveBegan.Add(-time.Minute), "log-a.v1", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			at := inLog("log-a.v2")
			at.Log.Loss.Before, at.Log.Drawn = "v1", row.drawn
			got := stayOf(moveOf(copiedStart(movedHere(7, 40), row.heldSince)), native.SessionListRequest{Start: true}, at)
			require.True(t, got.First)
			require.Equal(t, &mailrules.LogPosition{LogID: row.from, LogSeq: 40}, got.From)
			require.Equal(t, row.gap, got.Gap)
		})
	}
}

func TestTheWordOfAMoveComesBack(t *testing.T) {
	require.Equal(t, &mailrules.MoveSaved{Move: 7, LogID: "log-a.v1"}, readSavedWord(savedWord(7, "log-a.v1")))
	for _, word := range []string{"", "7", "7.", ".log-a", "0.log-a", "07.log-a", "+7.log-a", "x.log-a", "18446744073709551616.log-a"} {
		require.Nil(t, readSavedWord(word), word)
	}

	start := func(word string) native.SessionListRequest {
		return native.SessionListRequest{Start: true, PathChangeSaved: word}
	}
	for _, row := range []struct {
		name  string
		word  string
		log   string
		first bool
		old   []string
	}{
		{"no word", "", "log-a.v1", true, []string{"notifications.a"}},
		{"a word of this move", "7.log-a.v1", "log-a.v1", false, nil},
		{"a word of this move under a log that is gone", "7.log-a.v1", "log-b.v2", true, nil},
		{"a word of an earlier move", "6.log-a.v1", "log-a.v1", true, []string{"notifications.a"}},
		{"a word of another form", "7", "log-a.v1", true, []string{"notifications.a"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := stayOf(moveOf(movedHere(7, 40, "notifications.a")), start(row.word), inLog(row.log))
			require.Equal(t, row.first, got.First)
			require.Equal(t, row.old, got.old)
			require.Equal(t, "7."+row.log, got.saved)
		})
	}
}

func TestOnlyASignInOfAMovedSessionGetsAWord(t *testing.T) {
	changed := stayOf(moveOf(movedHere(7, 40, "notifications.a")), native.SessionListRequest{}, inLog("log-a.v1"))
	require.Empty(t, changed.saved)
	require.Empty(t, changed.old)
	for _, state := range []string{moveMissing, moveUnread} {
		at := inLog("log-a.v1")
		at.NewestList.CameBy = new(uint64(7))
		require.Equal(t, stay{move: 7}, stayOf(moveRecord{state: state}, native.SessionListRequest{Start: true}, at), state)
	}
}

func TestTheMoveSaysWhoIsServed(t *testing.T) {
	unread := errors.New("no answer")
	never, seventh, eighth := new(uint64(0)), new(uint64(7)), new(uint64(8))
	start := func(change *uint64) native.SessionListRequest {
		return native.SessionListRequest{Start: true, PathChange: change}
	}
	change, end := native.SessionListRequest{}, native.SessionListRequest{End: "list-a"}
	known := start(seventh)
	known.PathChangeSaved = "7.log-a.v1"
	none, came := listentry.List{}, listentry.List{CameBy: seventh}
	for _, row := range []struct {
		name    string
		record  moveRecord
		request native.SessionListRequest
		last    listentry.List
		serve   bool
		unknown bool
	}{
		{"it never moved", moveRecord{state: moveMissing}, start(never), none, true, false},
		{"it never moved, and changes its list", moveRecord{state: moveMissing}, change, none, true, false},
		{"the sign-in does not know of its move", moveRecord{state: moveMissing}, start(nil), none, false, false},
		{"it is on the move", moveOf(openMove(7)), start(seventh), came, false, false},
		{"it ends its list on the move", moveOf(openMove(7)), end, came, false, false},
		{"it moved here", moveOf(movedHere(7, 40)), start(seventh), none, true, false},
		{"its move led back", moveOf(movedAway(8)), start(eighth), came, false, false},
		{"its move here was given up", moveOf(closedMove(nil)), start(never), none, true, false},
		{"its move here was given up, and the sign-in names a move", moveOf(closedMove(nil)), start(seventh), none, false, true},
		{"its move here was given up, and the list names a move", moveOf(closedMove(nil)), change, came, false, true},
		{"it moved here and its move back was given up", moveOf(givenUpOnItsWayBack(movedHere(7, 40))), start(seventh), came, true, false},
		{"it began here and its move back was given up", moveOf(givenUpOnItsWayBack(closedMove(nil))), start(never), none, true, false},
		{"its list names a later move than the record", moveOf(movedHere(7, 40)), change, listentry.List{CameBy: eighth}, false, false},
		{"the record says that nobody knows", moveOf(native.Transfer{State: native.TransferUnknown}), change, came, false, true},
		{"the record is gone, and the sign-in names a move", moveRecord{state: moveMissing}, start(seventh), none, false, true},
		{"the record is gone, and the list names a move", moveRecord{state: moveMissing}, change, came, false, true},
		{"unread, before the first list", moveRecord{state: moveUnread, err: unread}, start(seventh), none, false, false},
		{"unread, at a later sign-in with the word of the move", moveRecord{state: moveUnread, err: unread}, known, came, true, false},
		{"unread, at a change", moveRecord{state: moveUnread, err: unread}, change, came, true, false},
		{"unread, after an end by a move", moveRecord{state: moveUnread, err: unread}, change, listentry.List{CameBy: seventh, LeftBy: eighth}, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var found []lists.Case
			c := New(Settings{Found: func(c lists.Case, session string) {
				require.Equal(t, "ses_a", session)
				found = append(found, c)
			}})
			err := c.admit("ses_a", row.record, row.request, row.last)
			if row.serve {
				require.NoError(t, err)
			} else {
				var again *lists.TryAgain
				require.ErrorAs(t, err, &again)
				require.Equal(t, row.record.err, again.Err)
			}
			if row.unknown {
				require.Equal(t, []lists.Case{MoveUnknown}, found)
			} else {
				require.Empty(t, found)
			}
		})
	}
}
