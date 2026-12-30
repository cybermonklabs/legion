package calls

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// movedHere is the record of a move onto the new path that is over.
func movedHere(change uint64, topics ...string) moveRecord {
	return moveRecord{
		state: moveClosed, onNewPath: true, change: change, topics: topics,
		start: mailrules.LogPosition{LogID: "log-a.v1", LogSeq: 40}, startKnown: true,
	}
}

func inLog(name string) lists.State {
	return lists.State{Session: "ses_a", Log: stores.Identity{Name: name}}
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
			got := stayOf(movedHere(7, "notifications.a"), start(row.word), inLog(row.log))
			require.Equal(t, row.first, got.First)
			require.Equal(t, row.old, got.old)
			require.Equal(t, "7."+row.log, got.saved)
		})
	}
}

func TestOnlyASignInOfAMovedSessionGetsAWord(t *testing.T) {
	changed := stayOf(movedHere(7, "notifications.a"), native.SessionListRequest{}, inLog("log-a.v1"))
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
	none, came := listentry.List{}, listentry.List{CameBy: seventh}
	ledBack := movedHere(8)
	ledBack.onNewPath = false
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
		{"it is on the move", moveRecord{state: moveOpen}, start(seventh), came, false, false},
		{"it ends its list on the move", moveRecord{state: moveOpen}, end, came, false, false},
		{"it moved here", movedHere(7), start(seventh), none, true, false},
		{"its move led back", ledBack, start(eighth), came, false, false},
		{"its list names a later move than the record", movedHere(7), change, listentry.List{CameBy: eighth}, false, false},
		{"the record says that nobody knows", moveRecord{state: "unknown"}, change, came, false, true},
		{"the record is gone, and the sign-in names a move", moveRecord{state: moveMissing}, start(seventh), none, false, true},
		{"the record is gone, and the list names a move", moveRecord{state: moveMissing}, change, came, false, true},
		{"unread, before the first list", moveRecord{state: moveUnread, err: unread}, start(seventh), none, false, false},
		{"unread, at a later sign-in", moveRecord{state: moveUnread, err: unread}, start(seventh), came, true, false},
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
