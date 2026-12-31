//go:build natslive

package lists

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *rig) handled(session string, seq uint64) stores.Record {
	r.t.Helper()
	at, err := r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
	require.NoError(r.t, err)
	at, err = r.Note(r.ctx(), r.store, at, func(record *stores.Session) error {
		record.Place = stores.CopyPosition{Seq: seq, LogSeq: 3}
		record.PassedUnseen = json.RawMessage(`{"seq":9}`)
		record.Late = json.RawMessage(`[{"seq":5,"log_seq":1,"given_at":7},{"seq":8,"log_seq":2,"given_at":8}]`)
		return nil
	})
	require.NoError(r.t, err)
	return at.RecordAt
}

func TestANewMailboxCutsTheRecordWithItsGap(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(4)
	r.places(4)
	noted := r.handled("ses_a", 10)
	r.handled("ses_b", 10)
	old := r.losses[native.FanoutLossStoreMailboxes].Value
	at := uint64(time.Now().Add(-5 * time.Hour).UnixMilli())
	r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: hex32("b2"), Before: old, Through: 7, At: at, StreamID: "mail-a"})
	r.places(4)

	stopped := r.losing(recordsSubject+"session.ses_a", 0)
	_, err := stopped.Settle(r.short(), stopped.store, "ses_a", Ask{AllSlices: true})
	requireAgain(t, err)
	still, record, gaps := r.recordOf("ses_a")
	require.Equal(t, noted.Value.Seq, still.Value.Seq)
	require.Equal(t, uint64(10), record.Place.Seq)
	require.Empty(t, gaps)

	once := r.losing(recordsSubject+"session.ses_a", 1)
	_, err = once.Settle(r.short(), once.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	for range 2 {
		got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		require.NoError(t, err)
		_, record, gaps = r.recordOf("ses_a")
		require.Equal(t, r.mailID(), record.MailboxID)
		require.Equal(t, uint64(7), record.Place.Seq)
		require.Equal(t, uint64(3), record.Place.LogSeq)
		require.Empty(t, record.PassedUnseen)
		late, err := stores.DecodeNumbered(record.Late)
		require.NoError(t, err)
		require.Len(t, late, 1)
		require.Equal(t, uint64(5), late[0].Seq)
		require.Len(t, gaps, 1)
		require.Equal(t, r.mailID(), gaps[0].MailboxID)
		require.Equal(t, int64(at), gaps[0].Since)
		require.False(t, gaps[0].OpenStart)
		require.True(t, gaps[0].Noted)
		at, _, _ := r.recordOf("ses_a")
		require.Equal(t, at.Value.Seq, got.RecordAt.Value.Seq)
	}

	t.Run("a session that slept through two losses", func(t *testing.T) {
		r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: hex32("b3"), Before: hex32("b2"), Through: 6, At: at, StreamID: "mail-a"})
		_, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true})
		require.NoError(t, err)
		_, record, gaps := r.recordOf("ses_b")
		require.Zero(t, record.Place.Seq)
		require.Zero(t, record.Place.LogSeq)
		require.Empty(t, record.Late)
		require.Len(t, gaps, 1)
		require.True(t, gaps[0].OpenStart)
		require.Equal(t, r.clock.Now().UnixMilli()-3*dayMS, gaps[0].Since)
	})
}

func TestANewLogKeepsAListThatStillStands(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(1)
	kept := r.stores("ses_a", "one")
	r.others(1)
	gone := r.stores("ses_b", "two")
	r.reads("ses_a", "ses_b")
	r.loses(3, "log-b", hex32("a2"))
	r.compared()
	r.places(3)
	at := int64(r.losses[native.FanoutLossStoreLog].At)

	stopped := r.losing(recordsSubject+"list.ses_a", 0)
	_, err := stopped.Settle(r.short(), stopped.store, "ses_a", Ask{AllSlices: true})
	requireAgain(t, err)
	_, copied := r.copyOf("ses_a")
	require.Equal(t, kept.Newest.LogID, copied.LogID)
	_, record, gaps := r.recordOf("ses_a")
	require.Equal(t, r.logID(), record.LogID)
	require.Len(t, gaps, 1)
	require.Equal(t, at, gaps[0].Since)
	require.False(t, gaps[0].OpenStart)
	told := gaps[0].ID

	got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true, Base: position(kept), BaseWrite: kept.Newest.WriteID})
	require.NoError(t, err)
	require.Equal(t, r.logID(), got.Copy.LogID)
	require.Equal(t, r.logID(), got.Newest.LogID)
	require.Equal(t, kept.Newest.Number, got.Newest.Number)
	require.Equal(t, kept.Newest.WriteID, got.Newest.WriteID)
	require.False(t, got.BaseLost)
	require.True(t, aListCounts(got))
	require.Len(t, r.entries("ses_a"), 1)
	_, _, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	require.Equal(t, told, gaps[0].ID)

	back, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Equal(t, gone.Newest.WriteID, back.Newest.WriteID)
	require.Equal(t, r.logID(), back.Newest.LogID)
	require.Len(t, r.entries("ses_b"), 1)
	require.Equal(t, r.last(), back.Newest.Number)
	_, _, gaps = r.recordOf("ses_b")
	require.Len(t, gaps, 1)
	require.Equal(t, at, gaps[0].Since)
	require.False(t, gaps[0].OpenStart)

	t.Run("a number of the old log at which its list stands again", func(t *testing.T) {
		require.Equal(t, gone.Newest.Number, back.Newest.Number)
		got, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true, Base: position(gone), BaseWrite: gone.Newest.WriteID})
		require.NoError(t, err)
		require.False(t, got.BaseLost)
		require.True(t, aListCounts(got))
		_, _, after := r.recordOf("ses_b")
		require.Equal(t, gaps, after)
	})
	t.Run("a number of the old log that went with its end", func(t *testing.T) {
		base := mailrules.LogPosition{LogID: kept.Newest.LogID, LogSeq: gone.Newest.Number + 1}
		got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true, Base: &base, BaseWrite: hex32("ff")})
		require.NoError(t, err)
		require.True(t, got.BaseLost)
		require.Nil(t, got.Base)
		_, _, gaps := r.recordOf("ses_a")
		require.Len(t, gaps, 1)
		require.Equal(t, got.Gap.ID, gaps[0].ID)
		require.NotEqual(t, told, gaps[0].ID)
		require.Equal(t, at, gaps[0].Since)
		require.False(t, gaps[0].OpenStart)
	})
}

func TestAStoredValueKeepsWhatThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	at := r.stores("ses_a", "one")
	plant := func(at stores.Record, name, value string) {
		t.Helper()
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(at.Value.Data, &fields))
		fields[name] = json.RawMessage(value)
		body, err := json.Marshal(fields)
		require.NoError(t, err)
		r.put(recordsSubject+at.Key, body)
	}
	plant(at.CopyAt, "of_a_later_build", `{"a":1}`)
	plant(at.RecordAt, "of_a_later_build", `{"b":2}`)
	at, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	at, err = r.NoteGap(r.ctx(), r.store, at, mailrules.Gap{Kind: "lost", Session: "ses_a", MailboxID: r.mailID(), Since: 5}, nil)
	require.NoError(t, err)
	_, err = r.Write(r.ctx(), r.store, at, Next{List: list("two"), Kind: "list", Why: Change})
	require.NoError(t, err)
	copyAt, copied := r.copyOf("ses_a")
	recordAt, _, _ := r.recordOf("ses_a")
	require.Equal(t, uint64(2), copied.Newest.Count)
	require.Contains(t, string(copyAt.Value.Data), `"of_a_later_build":{"a":1}`)
	require.Contains(t, string(recordAt.Value.Data), `"of_a_later_build":{"b":2}`)

	plant(copyAt, "v", "2")
	newer, err := r.store.ReadRecord(r.ctx(), copyAt.Key)
	require.NoError(t, err)
	_, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.ErrorIs(t, requireAgain(t, err), stores.ErrRecordVersion)
	still, err := r.store.ReadRecord(r.ctx(), copyAt.Key)
	require.NoError(t, err)
	require.Equal(t, newer.Value, still.Value)
	require.Len(t, r.entries("ses_a"), 2)
}

func TestEachNewListWritesTheRecord(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first := r.stores("ses_a", "one")
	t.Run("so that it lives as long as the list", func(t *testing.T) {
		again := r.stores("ses_a", "one", "two")
		require.Equal(t, first.RecordAt.Value.Data, again.RecordAt.Value.Data)
		require.Greater(t, again.RecordAt.Value.Seq, first.RecordAt.Value.Seq, "the 72 hours of the record go on while the list changes")
	})
	t.Run("so that it names the rights of the list in force", func(t *testing.T) {
		older, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		require.NoError(t, err)
		_, err = r.Note(r.ctx(), r.store, older, func(record *stores.Session) error {
			record.ContextID = hex32("b") + hex32("b")
			return nil
		})
		require.NoError(t, err)
		_, err = r.Write(r.ctx(), r.store, older, Next{List: list("three"), Kind: "list", Why: Change})
		requireAgain(t, err)
		r.clock.Advance(writerHas)
		got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, []string{"three"}, got.NewestList.Topics)
		_, record, _ := r.recordOf("ses_a")
		require.Equal(t, got.NewestList.ContextID, record.ContextID)
	})
}

func TestARecordIsWrittenAnewWhereNothingChanges(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	at := r.stores("ses_a", "one")
	keep := func(*stores.Session) error { return nil }
	same, err := r.Note(r.ctx(), r.store, at, keep)
	require.NoError(t, err)
	require.Equal(t, at.RecordAt, same.RecordAt)
	anew, err := r.NoteAnew(r.ctx(), r.store, at, keep)
	require.NoError(t, err)
	require.Greater(t, anew.RecordAt.Value.Seq, at.RecordAt.Value.Seq)
	require.Equal(t, at.RecordAt.Value.Data, anew.RecordAt.Value.Data)
	stored, _, _ := r.recordOf("ses_a")
	require.Equal(t, anew.RecordAt.Value.Seq, stored.Value.Seq)
	_, err = r.Note(r.ctx(), r.store, at, func(record *stores.Session) error {
		record.Unfinished = []string{"ses_y"}
		return nil
	})
	require.ErrorIs(t, err, ErrChanged)
}

func TestAListThatGoesBackReopensTheMailboxesBehindIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	lost := r.stores("ses_a", "one")
	at, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	_, err = r.Note(r.ctx(), r.store, at, func(record *stores.Session) error {
		record.Unfinished, record.Leaving = []string{"ses_y", "ses_z"}, &stores.Leaving{Since: 5, At: []int{0, 1}}
		return nil
	})
	require.NoError(t, err)
	names := []byte(`{"v":1,"sessions":[{"session":"ses_x","since":1},{"session":"ses_y","since":2}],"left_out":0}`)
	r.put(recordsSubject+"replaced.ses_a", names)

	r.clock.Advance(7 * time.Hour)
	renewed, err := r.Renew(r.ctx(), r.store, "ses_a", Attendance{Present: true})
	require.NoError(t, err)
	require.True(t, renewed)
	_, record, gaps := r.recordOf("ses_a")
	require.Equal(t, []string{"ses_y", "ses_z"}, record.Unfinished)
	require.Equal(t, []int{0, 1}, record.Leaving.At)
	require.Empty(t, gaps)

	_, copied := r.copyOf("ses_a")
	require.NoError(t, r.js.DeleteMsg(bus.Stream, lost.Newest.Number))
	require.NoError(t, r.js.DeleteMsg(bus.Stream, copied.Newest.Seq))
	r.others(1)
	r.row("ses_a", 0, "")
	r.places(r.last())
	stopped := r.losing(native.SessionListPrefix+"ses_a", 0)
	_, err = stopped.Settle(r.short(), stopped.store, "ses_a", Ask{AllSlices: true})
	requireAgain(t, err)
	require.Empty(t, r.entries("ses_a"))
	_, record, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	require.Equal(t, []string{"ses_y", "ses_z", "ses_x"}, record.Unfinished)
	require.Equal(t, []int{1}, record.Leaving.At)
}

func TestAListThatGoesBackWritesItsNamesAlsoWhereTheyStand(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(1)
	at := r.stores("ses_a", "one")
	_, err := r.Note(r.ctx(), r.store, at, func(record *stores.Session) error {
		record.Unfinished = []string{"ses_x"}
		return nil
	})
	require.NoError(t, err)
	r.put(recordsSubject+"replaced.ses_a", []byte(`{"v":1,"sessions":[{"session":"ses_x","since":1}],"left_out":0}`))
	r.reads("ses_a")
	r.loses(1, "log-b", hex32("a2"))
	r.compared()
	r.places(1)

	stopped := r.losing(recordsSubject+"session.ses_a", 1)
	_, err = stopped.Settle(r.short(), stopped.store, "ses_a", Ask{AllSlices: true})
	requireAgain(t, err)
	require.Empty(t, r.entries("ses_a"))
	_, record, gaps := r.recordOf("ses_a")
	require.Equal(t, r.logID(), record.LogID)
	require.Len(t, gaps, 1)

	r.clock.Advance(writerHas)
	_, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Len(t, r.entries("ses_a"), 1)
	_, record, _ = r.recordOf("ses_a")
	require.Equal(t, []string{"ses_x"}, record.Unfinished)
}

func TestANewIdentityOfTheRecordsDropsTheFirstLook(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stores("ses_a", "one")
	r.reads("ses_a")
	looked := func(change func(*stores.Session)) {
		t.Helper()
		at, record, _ := r.recordOf("ses_a")
		record.Unfinished, record.Leaving = []string{"ses_x", "ses_y"}, &stores.Leaving{Since: 5, At: []int{0, 1}}
		change(&record)
		got, err := r.store.WriteSession(r.ctx(), time.Second, at, record, false)
		require.NoError(t, err)
		require.Equal(t, stores.Stored, got.Operation)
	}
	stands := func() stores.Session {
		t.Helper()
		_, record, _ := r.recordOf("ses_a")
		require.Equal(t, []string{"ses_x", "ses_y"}, record.Unfinished)
		return record
	}

	looked(func(record *stores.Session) { record.FanoutID = "fanout-old" })
	_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	record := stands()
	require.Equal(t, "fanout-a", record.FanoutID)
	require.Equal(t, []int{0, 1}, record.Leaving.At)

	older := func(record *stores.Session) { record.RecordsID = "records-old" }
	looked(older)
	_, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	record = stands()
	require.Equal(t, "records-a", record.RecordsID)
	require.Nil(t, record.Leaving)

	looked(older)
	at, err := r.Finished(r.ctx(), r.store, "ses_a", nil)
	require.NoError(t, err)
	_, err = r.Cut(r.ctx(), r.store, at.State, func(record *stores.Session) error {
		require.Nil(t, record.Leaving)
		return nil
	})
	require.NoError(t, err)
	require.Nil(t, stands().Leaving)
}

func TestALossAlwaysFindsRoomAndAnotherGapNeedsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	at, err := r.NoteGap(r.ctx(), r.store, r.stores("ses_a", "one"), mailrules.Gap{Kind: "lost", Session: "ses_a", MailboxID: r.mailID(), Since: 9, OpenStart: true}, nil)
	require.NoError(t, err)
	told := at.Gap.ID
	for i := range 31 {
		at, err = r.NoteGap(r.ctx(), r.store, at, mailrules.Gap{Kind: "went_to", Session: "ses_a", MailboxID: r.mailID(), Since: int64(i), To: "ses_b"}, nil)
		require.NoError(t, err)
	}
	_, _, gaps := r.recordOf("ses_a")
	require.Len(t, gaps, 32)
	require.Equal(t, told, gaps[0].ID)

	_, err = r.NoteGap(r.ctx(), r.store, at, mailrules.Gap{Kind: "went_to", Session: "ses_a", MailboxID: r.mailID(), Since: 1, To: "ses_b"}, nil)
	require.True(t, requireAgain(t, err).GapsFull)
	at, err = r.NoteGap(r.ctx(), r.store, at, mailrules.Gap{Kind: "lost", Session: "ses_a", MailboxID: r.mailID(), Since: 5}, nil)
	require.NoError(t, err)
	_, _, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 32)
	joined := gaps[slices.IndexFunc(gaps, func(gap stores.StoredGap) bool { return gap.Kind == "lost" })]
	require.Equal(t, at.Gap.ID, joined.ID)
	require.NotEqual(t, told, joined.ID)
	require.Equal(t, int64(5), joined.Since)
	require.True(t, joined.OpenStart)

	for i := range 2 {
		at, err = r.NoteGap(r.ctx(), r.store, at, mailrules.Gap{Kind: "lost", Session: "ses_a", MailboxID: "mail-later", Since: int64(5 - i)}, nil)
		require.NoError(t, err)
		_, _, gaps = r.recordOf("ses_a")
		require.Len(t, gaps, 33)
		require.Equal(t, at.Gap.ID, gaps[32].ID)
		require.Equal(t, int64(5-i), gaps[32].Since)
	}
}
