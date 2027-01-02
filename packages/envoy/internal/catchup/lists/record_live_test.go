//go:build natslive

package lists

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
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

func TestALossOfTheMailboxesThatRenewsTheLogTooIsToldOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(4)
	r.places(4)
	r.handled("ses_a", 10)
	lostAt := uint64(time.Now().Add(-5 * time.Hour).UnixMilli())
	r.recovers(native.MailboxStream, "mail-b", lostAt)

	key, err := native.FanoutLossKey(native.FanoutLossStoreMailboxes)
	require.NoError(t, err)
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET.KV_"+native.FanoutBucket)
	slow := r.replica(relay.URL())
	relay.DropCarrying(key, 0)
	release := make(chan struct{})
	relay.HoldNext(release)
	ctx, settled := r.ctx(), make(chan error, 1)
	go func() {
		_, err := slow.Settle(ctx, slow.store, "ses_a", Ask{AllSlices: true})
		settled <- err
	}()
	testwait.Until(t, "the question for the loss value of the mailboxes", func() (int, bool) { return relay.Sent(), relay.Sent() == 1 })
	log, mailboxes := r.losses[native.FanoutLossStoreLog], r.losses[native.FanoutLossStoreMailboxes]
	r.draws(native.FanoutLossStoreLog, native.FanoutLoss{Value: hex32("a2"), Before: log.Value, Through: r.last(), At: lostAt + 1000, StreamID: "log-a"})
	r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: hex32("b2"), Before: mailboxes.Value, Through: 7, At: lostAt, StreamID: "mail-b"})
	r.places(4)
	r.compared()
	records, err := r.js.StreamInfo("KV_" + topology.SessionRecordsBucket)
	require.NoError(t, err)
	close(release)
	require.NoError(t, testwait.Receive(t, "the session to settle", settled))

	at, record, gaps := r.recordOf("ses_a")
	require.Equal(t, []string{r.logID(), r.mailID()}, []string{record.LogID, record.MailboxID})
	require.Len(t, gaps, 1)
	require.Equal(t, int64(lostAt), gaps[0].Since)
	require.False(t, gaps[0].OpenStart)
	require.Equal(t, records.State.LastSeq+1, at.Value.Seq, "one write names both stores")
}

func (r *rig) recovers(stream, identity string, at uint64) {
	r.t.Helper()
	info, err := r.js.StreamInfo(stream)
	require.NoError(r.t, err)
	info.Config.Metadata = map[string]string{
		bus.StreamIDMetadataKey: identity, "envoy_recovery.before": info.Config.Metadata[bus.StreamIDMetadataKey],
		"envoy_recovery.through": "7", "envoy_recovery.at": time.UnixMilli(int64(at)).UTC().Format(time.RFC3339Nano),
	}
	_, err = r.js.UpdateStream(&info.Config)
	require.NoError(r.t, err)
}

func TestALossOfTwoServersIsToldOnceFromItsStart(t *testing.T) {
	t.Parallel()
	const away, running, stopped, replaced, replacing = "ses_away", "ses_run", "ses_stop", "ses_old", "ses_new"
	r := newRig(t)
	r.others(4)
	last := map[string]State{}
	for _, session := range []string{away, running, stopped, replaced} {
		last[session] = r.stores(session, "one")
	}
	r.reads(away, running, stopped, replaced)
	first := r.losses[native.FanoutLossStoreLog]
	r.draws(native.FanoutLossStoreLog, native.FanoutLoss{Value: hex32("a2"), Before: first.Value, At: first.At, StreamID: first.StreamID})
	r.places(r.last())
	r.compared()
	for _, session := range []string{running, stopped, replaced} {
		at, err := r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
		require.NoError(t, err)
		last[session] = at
		r.confirms(session)
	}

	copied, _ := r.copyOf(replaced)
	recorded, _, _ := r.recordOf(replaced)
	last[replacing] = r.stores(replacing, "one")
	r.handsOver(replaced, replacing)
	r.reads(running, stopped, replaced, replacing)
	r.put(recordsSubject+copied.Key, copied.Value.Data)
	r.put(recordsSubject+recorded.Key, recorded.Value.Data)
	r.delete("list." + replacing)
	r.delete("session." + replacing)

	before, _ := r.present()
	lostAt := uint64(time.Now().Add(-5 * time.Hour).UnixMilli())
	r.recovers("KV_"+native.FanoutBucket, "fanout-b", lostAt)
	r.recovers("KV_"+topology.SessionRecordsBucket, "records-b", lostAt+1000)
	r.recovers(native.MailboxStream, "mail-b", lostAt+2000)
	log, mailboxes := r.losses[native.FanoutLossStoreLog], r.losses[native.FanoutLossStoreMailboxes]
	r.draws(native.FanoutLossStoreLog, native.FanoutLoss{Value: hex32("a3"), Before: log.Value, Through: r.last(), At: lostAt + 2000, StreamID: "log-a"})
	r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{Value: hex32("b2"), Before: mailboxes.Value, Through: 7, At: lostAt + 2000, StreamID: "mail-b"})
	r.places(r.last())
	now, seen := r.present()
	now.RecordsID, seen.RecordsID = "records-b", "records-b"
	r.duty(before, seen)
	r.service = r.replica(r.cluster.URL())

	comesBack := func(session string) (State, error) {
		return r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true, Base: position(last[session]), BaseWrite: last[session].Newest.WriteID})
	}
	for _, session := range []string{running, replaced, replacing} {
		_, err := comesBack(session)
		requireAgain(t, err)
	}
	for session := range last {
		require.NoError(t, r.Compare(r.ctx(), r.store, session))
	}
	r.duty(now, seen)
	_, _, gaps := r.recordOf(away)
	require.Len(t, gaps, 1)
	require.True(t, gaps[0].OpenStart, "the first of two changes can have been a loss in the log")
	require.Equal(t, r.clock.Now().UnixMilli()-3*dayMS, gaps[0].Since)
	_, still := r.copyOf(away)
	require.NotNil(t, still.WholeWanted)
	require.True(t, still.WholeWanted.Every)

	r.clock.Advance(time.Hour)
	for _, heard := range []struct {
		session string
		since   uint64
	}{{running, lostAt}, {stopped, lostAt}, {replaced, lostAt}, {replacing, lostAt + 1000}} {
		t.Run(heard.session, func(t *testing.T) {
			at, err := comesBack(heard.session)
			require.NoError(t, err)
			require.False(t, at.BaseLost)
			require.Nil(t, at.Mark)
			require.True(t, aListCounts(at))
			_, _, gaps := r.recordOf(heard.session)
			require.Len(t, gaps, 1)
			require.EqualValues(t, heard.since, gaps[0].Since)
			require.False(t, gaps[0].OpenStart)
			r.confirms(heard.session)
			r.stores(heard.session, "one", "two")
			_, _, gaps = r.recordOf(heard.session)
			require.Empty(t, gaps, "the next list tells the loss once more")
		})
	}
}

func TestAnOpenSessionGoesByTheStoresOfItsLastComparison(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	const older, olderAfterALoss = "left open by an older build", "left open by an older build, and the log names a loss"
	for _, name := range []string{"compared", "left open", older, olderAfterALoss} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.stores(session, "one")
			if name == olderAfterALoss {
				before := r.losses[native.FanoutLossStoreLog]
				r.draws(native.FanoutLossStoreLog, native.FanoutLoss{Value: hex32("a2"), Before: before.Value, At: uint64(time.Now().UnixMilli()), StreamID: before.StreamID})
				r.places(r.last())
			}
			r.reads(session)
			r.delete("list." + session)
			r.delete("session." + session)
			compared, seen := r.present()
			lostAt := time.Now().Add(-5 * time.Hour).UnixMilli()
			r.recovers("KV_"+topology.SessionRecordsBucket, "records-b", uint64(lostAt))
			seen.RecordsID = "records-b"
			duty := stores.Duty{DoneFor: r.encoded(compared), FirstSeen: r.encoded(seen)}
			if name != "compared" {
				duty.DoneFor, duty.Open = r.encoded(stores.Compared{LogID: seen.LogID, RecordsID: seen.RecordsID}), []string{session}
			}
			if name == "left open" {
				duty.OpenFrom = r.encoded(compared)
			}
			r.says(duty)
			r.service = r.replica(r.cluster.URL())

			require.NoError(t, r.Compare(r.ctx(), r.store, session))
			_, _, gaps := r.recordOf(session)
			require.Len(t, gaps, 1)
			_, copied := r.copyOf(session)
			if name != older && name != olderAfterALoss {
				require.Equal(t, lostAt, gaps[0].Since)
				require.False(t, gaps[0].OpenStart)
				require.Nil(t, copied.WholeWanted)
				return
			}
			require.Equal(t, r.clock.Now().UnixMilli()-3*dayMS, gaps[0].Since, "nobody knows in which records it was last compared")
			require.True(t, gaps[0].OpenStart)
			if name == older {
				require.Nil(t, copied.WholeWanted, "nothing names a loss of the log")
				return
			}
			require.NotNil(t, copied.WholeWanted)
			require.True(t, copied.WholeWanted.Every)
		})
	}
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
	require.Less(t, kept.Copy.Newest.LoggedAt, r.takenAt(kept.Newest.Number))
	require.Equal(t, kept.Copy.Newest.LoggedAt, r.loggedAt("ses_a"))
	_, _, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	require.Equal(t, told, gaps[0].ID)

	r.clock.Advance(time.Hour)
	back, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Equal(t, gone.Newest.WriteID, back.Newest.WriteID)
	require.Equal(t, r.logID(), back.Newest.LogID)
	require.Len(t, r.entries("ses_b"), 1)
	require.Equal(t, r.last(), back.Newest.Number)
	require.Equal(t, r.clock.Now().UnixMilli(), r.loggedAt("ses_b"), "the log has taken the list again")
	_, _, gaps = r.recordOf("ses_b")
	require.Len(t, gaps, 1)
	require.Equal(t, at, gaps[0].Since)
	require.True(t, gaps[0].OpenStart)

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
		require.True(t, gaps[0].OpenStart)
		require.True(t, got.Gap.OpenStart)
	})
}

func TestTheGapForALostEndCanBeginEarlierOnceItTookTheNewestList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		through func(first, renewed State) uint64
		open    bool
	}{
		{"the log lost the renewal of a list", func(first, _ State) uint64 { return first.Newest.Number }, true},
		{"the renewal of a list is the last entry that stands", func(_, renewed State) uint64 { return renewed.Newest.Number }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.others(1)
			first := r.stores("ses_a", "one")
			r.others(1)
			at, _ := r.looks()
			renewed, err := r.Write(r.ctx(), r.store, at, Next{List: at.NewestList, Kind: "list", Why: Renewal})
			require.NoError(t, err)
			require.Equal(t, first.Newest.Number, renewed.Newest.FirstNumber)
			require.Greater(t, renewed.Newest.Number, first.Newest.Number)
			r.reads("ses_a")
			r.loses(row.through(first, renewed), "log-b", hex32("a2"))
			r.compared()
			r.places(r.last())
			_, gaps := r.looks()
			require.Len(t, gaps, 1)
			require.EqualValues(t, r.losses[native.FanoutLossStoreLog].At, gaps[0].Since)
			require.Equal(t, row.open, gaps[0].OpenStart)
		})
	}
	t.Run("the mailboxes lost their end and the list stands", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.others(8)
		stored := r.stores("ses_a", "one")
		r.reads("ses_a")
		r.handled("ses_a", 10)
		loss := native.FanoutLoss{Value: hex32("b2"), Before: r.losses[native.FanoutLossStoreMailboxes].Value, Through: 7, At: uint64(time.Now().Add(-5 * time.Hour).UnixMilli()), StreamID: "mail-a"}
		require.Greater(t, stored.Newest.Number, loss.Through)
		r.draws(native.FanoutLossStoreMailboxes, loss)
		r.places(r.last())
		_, gaps := r.looks()
		require.Len(t, gaps, 1)
		require.EqualValues(t, loss.At, gaps[0].Since)
		require.False(t, gaps[0].OpenStart)
	})
	t.Run("a call cuts the record of a session that it does not settle", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.others(1)
		stored := r.stores("ses_a", "one")
		r.reads("ses_a")
		r.handled("ses_a", 10)
		r.loses(stored.Newest.Number-1, "log-b", hex32("a2"))
		r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{
			Value: hex32("b2"), Before: r.losses[native.FanoutLossStoreMailboxes].Value, Through: 7, At: r.losses[native.FanoutLossStoreLog].At, StreamID: "mail-a",
		})
		r.compared()
		r.places(r.last())
		read, err := r.Finished(r.ctx(), r.store, "ses_a", nil)
		require.NoError(t, err)
		_, err = r.Cut(r.ctx(), r.store, read.State, nil)
		require.NoError(t, err)
		_, record, gaps := r.recordOf("ses_a")
		require.Equal(t, r.logID(), record.LogID)
		require.Len(t, gaps, 1)
		require.EqualValues(t, r.losses[native.FanoutLossStoreLog].At, gaps[0].Since)
		require.True(t, gaps[0].OpenStart)
	})
}

func (r *rig) logIsReplaced(through uint64, identity, value string) {
	r.t.Helper()
	r.loses(through, identity, value)
	r.others(3)
	r.compared()
	r.places(r.last())
}

func (r *rig) rowMovesOn() {
	r.t.Helper()
	_, row, err := r.store.ReadFanoutRow(r.ctx(), "ses_a")
	require.NoError(r.t, err)
	row.LogID = r.logID()
	body, err := row.Encode()
	require.NoError(r.t, err)
	key, err := native.FanoutRowKey(topology.FanoutSliceOf("ses_a"), "ses_a")
	require.NoError(r.t, err)
	r.put(fanoutSubject+key, body)
}

func (r *rig) looks() (State, []stores.StoredGap) {
	r.t.Helper()
	at, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(r.t, err)
	_, _, gaps := r.recordOf("ses_a")
	return at, gaps
}

func (r *rig) hearsOnce(what string) State {
	r.t.Helper()
	at, gaps := r.looks()
	require.Len(r.t, gaps, 1, what)
	r.confirms("ses_a")
	_, gaps = r.looks()
	require.Empty(r.t, gaps, "%s: told once more", what)
	return at
}

func TestAListThatAgedBeforeTheLogWasReplacedIsToldOnce(t *testing.T) {
	t.Parallel()
	aged := func(t *testing.T) *rig {
		r := newRig(t)
		r.others(4)
		r.stores("ses_a", "one")
		r.reads("ses_a")
		r.listAges()
		at, gaps := r.looks()
		require.Nil(t, at.Newest)
		require.Len(t, gaps, 1)
		r.confirms("ses_a")
		r.logIsReplaced(0, "log-b", hex32("a2"))
		return r
	}
	t.Run("the copy and the record stand", func(t *testing.T) {
		t.Parallel()
		r := aged(t)
		_, first := r.looks()
		require.Len(t, first, 1)
		_, second := r.looks()
		require.Equal(t, first, second)
		r.confirms("ses_a")
		_, third := r.looks()
		require.Empty(t, third)
	})
	t.Run("no record of the session", func(t *testing.T) {
		t.Parallel()
		r := aged(t)
		r.delete("session.ses_a")
		r.hearsOnce("a list that nobody has")
	})
	t.Run("no copy and a confirmed gap for the new log", func(t *testing.T) {
		t.Parallel()
		r := aged(t)
		_, gaps := r.looks()
		require.Len(t, gaps, 1)
		r.confirms("ses_a")
		r.delete("list.ses_a")
		r.hearsOnce("a list that nobody has")
	})
	t.Run("two calls at once without a record of the session", func(t *testing.T) {
		t.Parallel()
		r := aged(t)
		r.delete("session.ses_a")
		network := testnats.StartProxy(t, r.cluster.URLs()[0])
		late := r.replica(network.URL())
		held, settled := network.Withhold(recordsSubject+"session.ses_a", ""), make(chan error, 1)
		ctx := r.ctx()
		go func() {
			_, err := late.Settle(ctx, late.store, "ses_a", Ask{AllSlices: true})
			settled <- err
		}()
		testwait.Receive(t, "the late call to note its gap", held.Held())
		_, told := r.looks()
		require.Len(t, told, 1)
		held.Release()
		require.NoError(t, testwait.Receive(t, "the late call to settle", settled))
		_, _, gaps := r.recordOf("ses_a")
		require.Equal(t, told, gaps)
	})
}

func TestARowThatMovedOnInANewLogStillNamesItsListInTheOldOne(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(4)
	kept := r.stores("ses_a", "one")
	require.EqualValues(t, 5, kept.Newest.Number)
	r.reads("ses_a")
	_, before := r.copyOf("ses_a")
	r.loses(0, "log-b", hex32("a2"))
	r.others(6)
	r.compared()
	r.places(r.last())
	r.rowMovesOn()

	at, gaps := r.looks()
	require.Len(t, gaps, 1, "the gap for the new log")
	require.Equal(t, kept.Newest.WriteID, at.Newest.WriteID)
	require.Nil(t, at.Mark)
	require.Len(t, r.entries("ses_a"), 1)
	r.confirms("ses_a")

	standing, _ := r.copyOf("ses_a")
	require.NoError(t, r.js.DeleteMsg(bus.Stream, at.Newest.Number))
	r.rewrites(standing, before)
	r.row("ses_a", 4, hex32("ff"))
	r.places(r.last())
	at, gaps = r.looks()
	require.Len(t, gaps, 1, "a list below the number of the old log is lost")
	require.NotNil(t, at.Mark)
	require.True(t, at.Mark.Every, "the copy still counts under the old log, so its mark has no number of the new one")
	_, record, _ := r.recordOf("ses_a")
	require.EqualValues(t, 4, record.NotedListLost)
	r.confirms("ses_a")
	_, gaps = r.looks()
	require.Empty(t, gaps, "the lost list is told once more")
}

func TestNewRecordsAskTheLogBeforeAListOfAnEarlierRowGoes(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (*rig, State) {
		r := newRig(t)
		r.others(4)
		kept := r.stores("ses_a", "one")
		r.reads("ses_a")
		return r, kept
	}
	stays := func(r *rig, kept State) {
		r.t.Helper()
		_, copied := r.copyOf("ses_a")
		require.NotNil(r.t, copied.Newest)
		require.Equal(r.t, kept.Newest.WriteID, copied.Newest.Write)
		require.Equal(r.t, kept.Newest.Number, copied.Newest.Seq)
		require.Len(r.t, r.entries("ses_a"), 1)
	}
	t.Run("the copy is of the present log", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t)
		r.logIsReplaced(r.last(), "log-b", hex32("a2"))
		r.hearsOnce("the new log")
		r.recordsCameBack("ses_a")
		_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		requireAgain(t, err)
		stays(r, kept)
		require.NoError(t, r.Compare(r.ctx(), r.store, "ses_a"))
		stays(r, kept)
		r.hearsOnce("the restore of the records")
		stays(r, kept)
	})
	t.Run("the copy is of the earlier log and the lists are not compared yet", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t)
		r.logIsReplaced(r.last(), "log-b", hex32("a2"))
		now, first := r.present()
		now.LogID = kept.Log.Name
		r.duty(now, first)
		r.recordsCameBack("ses_a")
		_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		requireAgain(t, err)
		_, copied := r.copyOf("ses_a")
		require.NotNil(t, copied.Newest, "nobody has asked the log yet")
		require.NoError(t, r.Compare(r.ctx(), r.store, "ses_a"))
		stays(r, kept)
	})
	t.Run("a program names a lost number and the lists are not compared yet", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t)
		r.logIsReplaced(r.last(), "log-b", hex32("a2"))
		now, first := r.present()
		now.LogID = kept.Log.Name
		r.duty(now, first)
		ask := Ask{AllSlices: true, Base: &mailrules.LogPosition{LogID: r.logID(), LogSeq: 7}, BaseWrite: hex32("ff")}
		_, err := r.Settle(r.ctx(), r.store, "ses_a", ask)
		requireAgain(t, err)
		r.compared()
		at, err := r.Settle(r.ctx(), r.store, "ses_a", ask)
		require.NoError(t, err)
		require.True(t, at.BaseLost)
		stays(r, kept)
	})
}

func TestAQuietSessionsListOutlivesALossInTheLog(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, before func(r *rig)) (*rig, State) {
		r := newRig(t)
		r.others(2)
		r.stores("ses_a", "one")
		r.others(1)
		kept := r.stores("ses_a", "one", "two")
		require.EqualValues(t, 5, kept.Newest.Number)
		r.reads("ses_a")
		r.others(3)
		if before != nil {
			before(r)
		}
		r.logIsReplaced(r.last()-1, "log-b", hex32("a2"))
		r.clock.Advance(2 * passedOverFor)
		r.heard.take()
		return r, kept
	}
	unchanged := func(r *rig, kept State) {
		r.t.Helper()
		cases, _, _ := r.heard.take()
		require.Empty(r.t, cases)
		entries := r.entries("ses_a")
		require.Len(r.t, entries, 2)
		require.Equal(r.t, kept.Newest.WriteID, entries[1].Write)
		_, copied := r.copyOf("ses_a")
		require.Equal(r.t, kept.Newest.WriteID, copied.Newest.Write)
	}
	alarmed := func(r *rig, kept State) {
		r.t.Helper()
		cases, _, _ := r.heard.take()
		require.Contains(r.t, cases, ListPassedOver)
		entries := r.entries("ses_a")
		require.Len(r.t, entries, 3)
		require.Equal(r.t, kept.Newest.WriteID, entries[2].Write)
	}
	t.Run("fan-out has not stored its row yet", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, nil)
		r.hearsOnce("the loss in the log")
		unchanged(r, kept)
	})
	t.Run("the log changes twice", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, nil)
		r.hearsOnce("the first loss")
		r.logIsReplaced(r.last()-1, "log-c", hex32("a3"))
		r.hearsOnce("the second loss")
		unchanged(r, kept)
	})
	t.Run("a whole list is wanted", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, nil)
		r.hearsOnce("the loss in the log")
		at, copied := r.copyOf("ses_a")
		copied.WholeWanted = &stores.WholeWanted{Every: true, Since: r.clock.Now().UnixMilli()}
		r.rewrites(at, copied)
		got, gaps := r.looks()
		require.Empty(t, gaps)
		require.True(t, got.Mark.Every)
		unchanged(r, kept)
	})
	t.Run("fan-out stores its row with this list", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, nil)
		r.hearsOnce("the loss in the log")
		r.reads("ses_a")
		_, gaps := r.looks()
		require.Empty(t, gaps)
		unchanged(r, kept)
	})
	t.Run("fan-out stores its row with an older list", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, nil)
		r.hearsOnce("the loss in the log")
		older := r.entries("ses_a")[0]
		r.row("ses_a", older.seq, older.Write)
		r.hearsOnce("the list that fan-out passed over")
		alarmed(r, kept)
	})
	t.Run("the log has lost the list too", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, nil)
		r.hearsOnce("the loss in the log")
		require.NoError(t, r.js.DeleteMsg(bus.Stream, kept.Newest.Number))
		r.hearsOnce("the lost list")
		cases, _, _ := r.heard.take()
		require.NotContains(t, cases, ListPassedOver)
		entries := r.entries("ses_a")
		require.Len(t, entries, 2)
		require.Equal(t, kept.Newest.WriteID, entries[1].Write)
		require.Greater(t, entries[1].seq, kept.Newest.Number)
	})
	t.Run("the row names another list at that number", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, func(r *rig) { r.row("ses_a", 5, hex32("ee")) })
		_, gaps := r.looks()
		require.Len(t, gaps, 1)
		alarmed(r, kept)
	})
	t.Run("fan-out moves its row on and keeps its list", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, nil)
		r.hearsOnce("the loss in the log")
		r.rowMovesOn()
		r.hearsOnce("the list that fan-out passed over")
		alarmed(r, kept)
	})
	t.Run("the log has a list that the copy still calls unfinished", func(t *testing.T) {
		t.Parallel()
		r, _ := start(t, func(r *rig) {
			stopped := r.losing(recordsSubject+"list.ses_a", 1)
			at, _ := r.looks()
			_, err := stopped.Write(r.short(), stopped.store, at, Next{List: list("three"), Kind: "list", Why: Change})
			requireAgain(r.t, err)
			_, copied := r.copyOf("ses_a")
			require.NotNil(r.t, copied.Writing)
			r.reads("ses_a")
			r.others(1)
		})
		entries := r.entries("ses_a")
		require.Len(t, entries, 3)
		at := r.hearsOnce("the loss in the log")
		require.Equal(t, entries[2].Write, at.Newest.WriteID)
		require.Equal(t, entries[2].seq, at.Newest.Number)
		require.Len(t, r.entries("ses_a"), 3)
		cases, _, _ := r.heard.take()
		require.Empty(t, cases)
	})
	t.Run("the log has the first list of a session whose copy still calls it unfinished", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.others(2)
		stopped := r.losing(recordsSubject+"list.ses_a", 1)
		at, _ := r.looks()
		_, err := stopped.Write(r.short(), stopped.store, at, Next{List: list("one"), Kind: "list", Why: Change})
		requireAgain(t, err)
		_, copied := r.copyOf("ses_a")
		require.Nil(t, copied.Newest)
		require.NotNil(t, copied.Writing)
		r.reads("ses_a")
		r.others(2)
		r.logIsReplaced(r.last()-1, "log-b", hex32("a2"))
		r.clock.Advance(2 * passedOverFor)
		r.heard.take()
		entries := r.entries("ses_a")
		require.Len(t, entries, 1)
		at = r.hearsOnce("the loss in the log")
		require.NotNil(t, at.Newest)
		require.Equal(t, entries[0].Write, at.Newest.WriteID)
		require.Equal(t, entries[0].seq, at.Newest.Number)
		require.Len(t, r.entries("ses_a"), 1)
		cases, _, _ := r.heard.take()
		require.Empty(t, cases)
	})
	t.Run("the list of a stranger stands above the finished one while another is being written", func(t *testing.T) {
		t.Parallel()
		r, _ := start(t, func(r *rig) {
			stopped := r.losing(native.SessionListPrefix+"ses_a", 0)
			at, _ := r.looks()
			_, err := stopped.Write(r.short(), stopped.store, at, Next{List: list("three"), Kind: "list", Why: Change})
			requireAgain(r.t, err)
			header, body, err := listentry.Encode(listentry.Entry{
				Write: hex32("77"), Count: at.Newest.Count + 1, WriteBefore: at.Newest.WriteID, Before: at.Newest.Number, List: list("foreign"),
			})
			require.NoError(r.t, err)
			_, err = r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + "ses_a", Data: body, Header: header})
			require.NoError(r.t, err)
			r.reads("ses_a")
			r.others(1)
		})
		at := r.hearsOnce("the loss in the log")
		require.Equal(t, hex32("77"), at.Newest.WriteID)
		require.Len(t, r.entries("ses_a"), 3)
		cases, _, _ := r.heard.take()
		require.Contains(t, cases, ListForeign)
	})
	t.Run("a list that was being written never came into the log", func(t *testing.T) {
		t.Parallel()
		r, kept := start(t, func(r *rig) {
			stopped := r.losing(native.SessionListPrefix+"ses_a", 0)
			at, _ := r.looks()
			_, err := stopped.Write(r.short(), stopped.store, at, Next{List: list("three"), Kind: "list", Why: Change})
			requireAgain(r.t, err)
			_, copied := r.copyOf("ses_a")
			require.NotNil(r.t, copied.Writing)
		})
		at := r.hearsOnce("the loss in the log")
		require.Equal(t, kept.Newest.WriteID, at.Newest.WriteID)
		require.Equal(t, kept.Newest.Number, at.Newest.Number)
		unchanged(r, kept)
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
		got, err := r.Write(r.ctx(), r.store, older, Next{List: list("three"), Kind: "list", Why: Change})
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
	renewed, err := r.Renew(r.ctx(), r.store, "ses_a", as(Attendance{Present: true}), true)
	require.NoError(t, err)
	require.Equal(t, Renewed, renewed.Did)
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

	r.clock.Advance(WriterHas)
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

func TestASessionThatWentBackLeavesTheUnfinishedOnes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	at, err := r.Reopen(r.ctx(), r.store, r.stores("ses_a", "one"), []string{"ses_back", "ses_x"})
	require.NoError(t, err)
	full := make([]stores.StoredGap, 32)
	for i := range full {
		full[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentTo, Session: "ses_x", MailboxID: r.mailID(), Since: 1, To: "ses_y", Noted: true}
	}
	at, err = r.Note(r.ctx(), r.store, at, func(record *stores.Session) (err error) {
		record.Gaps, err = stores.EncodeGaps(full)
		return err
	})
	require.NoError(t, err)
	goes := func(from State, since int64) (State, stores.StoredGap) {
		t.Helper()
		got, err := r.NoteWentBack(r.ctx(), r.store, from, "ses_back", since)
		require.NoError(t, err)
		_, record, gaps := r.recordOf("ses_a")
		require.Equal(t, []string{"ses_x"}, record.Unfinished)
		require.Len(t, gaps, 33)
		return got, gaps[32]
	}
	at, first := goes(at, 500)
	require.Equal(t, native.SessionMailGapKindWentBack, first.Kind)
	require.Equal(t, "ses_back", first.Session)
	require.Equal(t, r.mailID(), first.MailboxID)
	require.EqualValues(t, 500, first.Since)

	version := r.version("ses_a")
	_, same := goes(at, 900)
	require.Equal(t, first, same)
	require.Equal(t, version, r.version("ses_a"), "a repeat writes nothing")

	at, err = r.Reopen(r.ctx(), r.store, at, []string{"ses_back"})
	require.NoError(t, err)
	_, joined := goes(at, 900)
	require.EqualValues(t, 500, joined.Since, "it has come and gone once more")
	require.NotEqual(t, first.ID, joined.ID)
}

func TestAWayBackThatTheRecordCannotTakeIsToldToTheCaller(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	at, err := r.Reopen(r.ctx(), r.store, r.stores("ses_a", "one"), []string{"ses_back"})
	require.NoError(t, err)
	at, err = r.Note(r.ctx(), r.store, at, func(record *stores.Session) error {
		body, err := stores.EncodeSession(*record)
		if record.Fields == nil {
			record.Fields = map[string]json.RawMessage{}
		}
		record.Fields["later"] = json.RawMessage(`"` + strings.Repeat("x", 344_064-len(body)-64) + `"`)
		return err
	})
	require.NoError(t, err)
	r.heard.take()

	_, err = r.NoteWentBack(r.ctx(), r.store, at, "ses_back", 500)
	requireAgain(t, err)
	require.ErrorIs(t, err, stores.ErrRecordTooLarge)
	cases, _, _ := r.heard.take()
	require.Equal(t, []Case{ValueTooLarge}, cases)
	_, record, gaps := r.recordOf("ses_a")
	require.Equal(t, []string{"ses_back"}, record.Unfinished)
	require.Empty(t, gaps)
}
