//go:build natslive

package lists

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const recordsGets = "$JS.API.STREAM.MSG.GET.KV_" + topology.SessionRecordsBucket

func (r *rig) marks(session string, change uint64) {
	r.t.Helper()
	body, err := native.FanoutBehind{
		LogID: r.logID(), LogSeq: 1, List: json.RawMessage("{}"), ListLogSeq: 1, ListLogID: r.logID(), ListWriteID: hex32("c1"), ListCountFrom: 1,
		Change: change, Reason: native.FanoutBehindCopiesInLine,
	}.Encode()
	require.NoError(r.t, err)
	key, err := native.FanoutBehindKey(topology.FanoutSliceOf(session), session)
	require.NoError(r.t, err)
	r.put(fanoutSubject+key, body)
}

func movesTo(seq uint64) func(*stores.Session) error {
	return func(record *stores.Session) error {
		record.Place = stores.CopyPosition{Seq: seq, LogSeq: 3}
		return nil
	}
}

func TestASessionIsReadByItsRecordFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(4)
	own := r.stores("ses_n", "one")
	replaced := r.stores("ses_p", "one")
	r.reads("ses_n", "ses_p")

	t.Run("as_its_last_finished_entry_has_it", func(t *testing.T) {
		got, err := r.Finished(r.ctx(), r.store, "ses_p", nil)
		require.NoError(t, err)
		require.Nil(t, got.Behind)
		require.Equal(t, r.logID(), got.Log.Name)
		require.Equal(t, r.mailID(), got.Mailboxes.Name)
		require.Equal(t, replaced.Newest, got.Newest)
		require.Equal(t, replaced.NewestList.Topics, got.NewestList.Topics)
		require.Equal(t, replaced.Newest.Number, got.Row.List.LogSeq)
		require.Equal(t, r.last(), got.Place.LogSeq)

		at, copied := r.copyOf("ses_p")
		copied.Writing = &stores.WritingList{
			LogID: r.logID(), Write: hex32("e1"), Count: 2, After: copied.Newest.Seq, WriteBefore: copied.Newest.Write, Why: string(Change),
			Above: copied.Newest.Seq, Since: 1, List: copied.Newest.List,
		}
		written, err := r.store.WriteListCopy(r.ctx(), time.Second, at, copied, false)
		require.NoError(t, err)
		require.Equal(t, stores.Stored, written.Operation)
		r.marks("ses_p", 7)
		beside, err := r.Finished(r.ctx(), r.store, "ses_p", &own)
		require.NoError(t, err)
		require.Equal(t, uint64(7), beside.Behind.Change)
		require.Equal(t, replaced.Newest, beside.Newest, "what somebody writes now is not finished")
		_, copied = r.copyOf("ses_p")
		require.NotNil(t, copied.Writing, "it puts nothing right")
	})

	t.Run("a_sign_in_that_comes_between_makes_the_write_fail", func(t *testing.T) {
		earlier := r.stores("ses_s", "one")
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], recordsGets)
		slow := r.replica(relay.URL())
		first, second := make(chan struct{}), make(chan struct{})
		relay.HoldNext(first)
		type answer struct {
			got Reading
			err error
		}
		answers := make(chan answer, 1)
		ctx := r.ctx()
		go func() {
			got, err := slow.Finished(ctx, slow.store, "ses_s", &own)
			answers <- answer{got, err}
		}()
		sent := func(what string) {
			testwait.Until(t, what, func() (int, bool) { return relay.Sent(), relay.Sent() == 1 })
		}
		sent("the first question for the session")
		relay.HoldNext(second)
		close(first)
		sent("the second question for the session")
		at, err := r.Settle(r.ctx(), r.store, "ses_s", Ask{})
		require.NoError(t, err)
		at, err = r.NoteGap(r.ctx(), r.store, at, mailrules.Gap{Kind: native.SessionMailGapKindLost, Session: "ses_s", MailboxID: r.mailID(), Since: 1}, nil)
		require.NoError(t, err)
		signed, err := r.Write(r.ctx(), r.store, at, Next{List: list("two"), Kind: "list", Why: Change})
		require.NoError(t, err)
		close(second)
		read := testwait.Receive(t, "the session", answers)
		require.NoError(t, read.err)
		require.Equal(t, signed.Newest.WriteID, read.got.Newest.WriteID)
		require.Equal(t, earlier.RecordAt.Value.Seq, read.got.RecordAt.Value.Seq)
		_, err = r.Note(r.ctx(), r.store, read.got.State, movesTo(3))
		require.ErrorIs(t, err, ErrChanged)
		_, record, _ := r.recordOf("ses_s")
		require.Zero(t, record.Place.Seq)
	})

	t.Run("a_copy_from_a_backup_or_an_earlier_log", func(t *testing.T) {
		at, copied := r.copyOf("ses_n")
		copied.RecordsID = "records-before"
		body, err := stores.EncodeListCopy(copied)
		require.NoError(t, err)
		r.put(recordsSubject+"list.ses_backup", body)
		_, err = r.Finished(r.ctx(), r.store, "ses_backup", &own)
		require.ErrorIs(t, err, ErrBackup)
		requireAgain(t, err)
		_, err = r.Copied(r.ctx(), r.store, "ses_backup", own)
		require.ErrorIs(t, err, ErrBackup)

		_, copied = r.copyOf("ses_n")
		copied.LogID = "log-before." + hex32("a0")
		body, err = stores.EncodeListCopy(copied)
		require.NoError(t, err)
		r.put(recordsSubject+"list.ses_older", body)
		older, err := r.Finished(r.ctx(), r.store, "ses_older", &own)
		require.NoError(t, err)
		require.Equal(t, copied.LogID, older.Newest.LogID)
		require.Equal(t, r.logID(), older.Log.Name)

		none, err := r.Finished(r.ctx(), r.store, "ses_none", &own)
		require.NoError(t, err)
		require.Nil(t, none.Newest)
		r.duty(stores.Compared{}, stores.Compared{})
		_, err = r.Finished(r.ctx(), r.store, "ses_none", &own)
		requireAgain(t, err)
		require.NotErrorIs(t, err, ErrBackup, "nobody knows yet whether it has a list, and Settle does not either")
		r.compared()
		again, _ := r.copyOf("ses_n")
		require.Equal(t, at.Value.Seq, again.Value.Seq)
	})

	t.Run("a_recovery_between_two_readings_cuts_nothing", func(t *testing.T) {
		r.handled("ses_c", 10)
		r.handled("ses_d", 10)
		before, err := r.Settle(r.ctx(), r.store, "ses_n", Ask{})
		require.NoError(t, err)
		r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{
			Value: hex32("b2"), Before: r.losses[native.FanoutLossStoreMailboxes].Value, Through: 7, At: uint64(time.Now().UnixMilli()), StreamID: "mail-a",
		})
		r.places(r.last())
		newer, err := r.Settle(r.ctx(), r.store, "ses_c", Ask{})
		require.NoError(t, err)
		require.Equal(t, uint64(7), newer.Record.Place.Seq)
		_, err = r.Note(r.ctx(), r.store, newer, movesTo(9))
		require.NoError(t, err)

		got, err := r.Finished(r.ctx(), r.store, "ses_c", &before)
		if err == nil {
			_, _ = r.Cut(r.ctx(), r.store, got.State, nil)
		}
		require.ErrorIs(t, err, ErrChanged)
		_, record, gaps := r.recordOf("ses_c")
		require.Equal(t, uint64(9), record.Place.Seq)
		require.Equal(t, r.mailID(), record.MailboxID)
		require.Len(t, gaps, 1)
	})

	t.Run("a_cut_and_its_change_are_one_write", func(t *testing.T) {
		now, err := r.Settle(r.ctx(), r.store, "ses_n", Ask{})
		require.NoError(t, err)
		got, err := r.Finished(r.ctx(), r.store, "ses_d", &now)
		require.NoError(t, err)
		earlier := got.Record.MailboxID
		require.NotEqual(t, r.mailID(), earlier)

		full := make([]stores.StoredGap, 33)
		for i := range full {
			full[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: "ses_d", MailboxID: earlier, Since: 1, Noted: true}
		}
		got.State, err = r.Note(r.ctx(), r.store, got.State, func(record *stores.Session) (err error) {
			record.Gaps, err = stores.EncodeGaps(full)
			return err
		})
		require.NoError(t, err)
		ended := []mailrules.GapReceipt{{Session: "ses_d", ID: full[0].ID}}
		left, err := r.EndGaps(r.ctx(), r.store, "ses_d", ended)
		require.NoError(t, err)
		at, record, gaps := r.recordOf("ses_d")
		require.JSONEq(t, string(record.Gaps), string(left.Gaps))
		require.Len(t, gaps, 32)
		require.Equal(t, full[1].ID, gaps[0].ID)
		require.Equal(t, earlier, record.MailboxID, "it cuts nothing")
		require.Equal(t, uint64(10), record.Place.Seq)
		_, err = r.EndGaps(r.ctx(), r.store, "ses_d", ended)
		require.NoError(t, err)
		again, _, _ := r.recordOf("ses_d")
		require.Equal(t, at.Value.Seq, again.Value.Seq, "it holds none of them")

		got, err = r.Finished(r.ctx(), r.store, "ses_d", &now)
		require.NoError(t, err)
		cut, err := r.Cut(r.ctx(), r.store, got.State, func(record *stores.Session) error {
			require.Equal(t, r.mailID(), record.MailboxID)
			require.Equal(t, uint64(7), record.Place.Seq)
			return movesTo(8)(record)
		})
		require.NoError(t, err)
		at, record, gaps = r.recordOf("ses_d")
		require.Equal(t, again.Value.Seq+1, at.Value.Seq)
		require.Equal(t, cut.RecordAt.Value.Seq, at.Value.Seq)
		require.Equal(t, uint64(8), record.Place.Seq)
		require.Len(t, gaps, 33, "a cut finds room also in a full record")
		require.Equal(t, full[1].ID, gaps[0].ID)
		require.Equal(t, r.mailID(), gaps[32].MailboxID)
		require.Equal(t, gaps[32].ID, cut.Gap.ID)

		same, err := r.Cut(r.ctx(), r.store, cut, movesTo(8))
		require.NoError(t, err)
		require.Equal(t, at.Value.Seq, same.RecordAt.Value.Seq, "nothing has changed")
	})
}

func TestALossOfAStoreGoesIntoAFullRecord(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	full := map[string][]stores.StoredGap{}
	fills := func(session string) {
		t.Helper()
		for range 32 {
			full[session] = append(full[session], stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: session, MailboxID: r.mailID(), Since: 1, Noted: true})
		}
		at, err := r.Settle(r.ctx(), r.store, session, Ask{})
		require.NoError(t, err)
		_, err = r.Note(r.ctx(), r.store, at, func(record *stores.Session) (err error) {
			record.Gaps, err = stores.EncodeGaps(full[session])
			return err
		})
		require.NoError(t, err)
	}
	finds := func(session string) (lost stores.StoredGap) {
		t.Helper()
		got, err := r.Settle(r.ctx(), r.store, session, Ask{})
		require.NoError(t, err)
		require.NotNil(t, got.Newest)
		_, _, gaps := r.recordOf(session)
		require.Len(t, gaps, 33)
		for i, each := range full[session] {
			require.Equal(t, each.ID, gaps[i].ID)
		}
		lost = gaps[32]
		require.Equal(t, native.SessionMailGapKindLost, lost.Kind)
		require.Equal(t, r.mailID(), lost.MailboxID)
		require.Equal(t, lost.ID, got.Gap.ID)
		return lost
	}
	for _, session := range []string{"ses_a", "ses_b"} {
		r.stores(session, "one")
		r.reads(session)
	}
	fills("ses_a")
	r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: hex32("b2"), Before: r.losses[native.FanoutLossStoreMailboxes].Value, At: 1, StreamID: "mail-a"})
	mailboxes := finds("ses_a")
	fills("ses_b")
	r.draws(native.FanoutLossStoreLog, native.FanoutLoss{Value: hex32("b3"), Before: r.losses[native.FanoutLossStoreLog].Value, At: 1, StreamID: "log-a"})
	finds("ses_b")
	require.NotEqual(t, mailboxes.ID, finds("ses_a").ID, "the next loss of that mailbox joins it")
}
