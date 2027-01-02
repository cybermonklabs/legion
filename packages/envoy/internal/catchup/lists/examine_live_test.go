//go:build natslive

package lists

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func (r *rig) examines(s service, silent *testnats.UnansweredRelay, session string) Examined {
	r.t.Helper()
	ctx, answers := r.ctx(), make(chan Examined, 1)
	go func() { answers <- s.Examine(ctx, s.store, session) }()
	for sent := 0; ; {
		testwait.Until(r.t, "the session, or only reads without an answer", func() (int, bool) {
			reads, waiting := silent.Sent()-sent, len(r.clock.Armed())
			return waiting, len(answers) != 0 || reads != 0 && waiting <= reads
		})
		if len(answers) != 0 {
			return <-answers
		}
		sent = silent.Sent()
		r.clock.Advance(examineWithin)
	}
}

func TestEachPartOfASessionIsReadForItself(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(2)
	standing := r.stores("ses_a", "one")
	r.reads("ses_a")
	r.marks("ses_a", 7)

	t.Run("the record first and the row last", func(t *testing.T) {
		network := testnats.StartProxy(t, r.cluster.URLs()[0])
		s := r.replica(network.URL())
		earlier := len(network.Traffic().APIRequests)
		got := s.Examine(r.ctx(), s.store, "ses_a")
		require.NoError(t, got.unread())
		require.Equal(t, standing.Newest, got.Newest)
		require.Equal(t, got.Record, got.Next)

		slice := topology.FanoutSliceOf("ses_a")
		place, err := native.FanoutPlaceKey(slice)
		require.NoError(t, err)
		mark, err := native.FanoutBehindKey(slice, "ses_a")
		require.NoError(t, err)
		row, err := native.FanoutRowKey(slice, "ses_a")
		require.NoError(t, err)
		wanted := []string{recordsSubject + "session.ses_a", recordsSubject + "list.ses_a", fanoutSubject + place, fanoutSubject + mark, fanoutSubject + row}
		var asked []string
		for _, request := range network.Traffic().APIRequests[earlier:] {
			if request.Get != nil && slices.Contains(wanted, request.Get.LastBySubject) {
				asked = append(asked, request.Get.LastBySubject)
			}
		}
		require.Equal(t, wanted, asked)
	})

	for _, part := range []struct {
		name                            string
		silent                          string
		record, list, mailboxes, fanout bool
	}{
		{"the records give no answer", recordsGets, true, true, false, false},
		{"fan-out's values give no answer", "$JS.API.STREAM.MSG.GET.KV_" + native.FanoutBucket, false, false, true, true},
		{"the log gives no answer", "$JS.API.STREAM.INFO." + bus.Stream, false, false, false, true},
		{"the mailboxes give no answer", "$JS.API.STREAM.INFO." + native.MailboxStream, false, false, true, false},
	} {
		t.Run(part.name, func(t *testing.T) {
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], part.silent)
			s := r.replica(relay.URL())
			relay.Arm(1000)
			got := r.examines(s, relay, "ses_a")
			require.Equal(t, []bool{part.record, part.list, part.mailboxes, part.fanout},
				[]bool{got.RecordUnread != nil, got.ListUnread != nil, got.MailboxesUnread != nil, got.FanoutUnread != nil}, got.unread())
			require.False(t, got.Unchecked)
			require.Equal(t, part.record, got.Next.MailboxID == "")
			require.Equal(t, part.record, got.RecordAt.Value.Seq == 0)
			require.Equal(t, part.list, got.Newest == nil)
			require.Equal(t, part.mailboxes, got.Mailboxes.Name == "")
			require.Equal(t, part.fanout, got.Log.Name == "" && got.Behind == nil && !got.RowStands && got.Place.LogID == "")
			if !part.fanout {
				require.Equal(t, uint64(7), got.Behind.Change)
				require.False(t, got.PlaceAt.IsZero() || got.BehindAt.IsZero())
			}
		})
	}

	t.Run("a record of a later release", func(t *testing.T) {
		standing := r.stores("ses_b", "one")
		r.reads("ses_b")
		r.put(recordsSubject+"session.ses_b", []byte(`{"v":2}`))
		got := r.Examine(r.ctx(), r.store, "ses_b")
		require.ErrorIs(t, got.RecordUnread, stores.ErrRecordVersion)
		require.NoError(t, errors.Join(got.ListUnread, got.MailboxesUnread, got.FanoutUnread))
		require.Equal(t, standing.Newest, got.Newest)
	})
}

func (r *rig) written() map[string]uint64 {
	r.t.Helper()
	out := map[string]uint64{}
	for _, stream := range []string{bus.Stream, "KV_" + topology.SessionRecordsBucket, "KV_" + native.FanoutBucket} {
		info, err := r.js.StreamInfo(stream)
		require.NoError(r.t, err)
		out[stream] = info.State.LastSeq
	}
	return out
}

func gapsOf(t *testing.T, record stores.Session) []stores.StoredGap {
	t.Helper()
	gaps, err := stores.DecodeGaps(record.Gaps)
	require.NoError(t, err)
	var out []stores.StoredGap
	for _, gap := range gaps {
		out = append(out, stores.StoredGap{
			Kind: gap.Kind, Session: gap.Session, MailboxID: gap.MailboxID, LastLost: gap.LastLost, Since: gap.Since,
			To: gap.To, OpenStart: gap.OpenStart, Noted: gap.Noted, Reason: gap.Reason,
		})
	}
	return out
}

type foretold struct {
	gaps      int
	unchecked bool
	logBehind uint64
}

func (r *rig) foretells(t *testing.T, session string, want foretold) {
	t.Helper()
	before := r.written()
	examined := r.Examine(r.ctx(), r.store, session)
	require.Equal(t, before, r.written(), "it writes nothing")
	require.Equal(t, want.unchecked, examined.Unchecked)
	require.Equal(t, want.unchecked, examined.ListUnread != nil, examined.ListUnread)
	require.NoError(t, errors.Join(examined.RecordUnread, examined.MailboxesUnread, examined.FanoutUnread))
	require.Equal(t, want.logBehind, examined.LogBehind)

	settled, err := r.Settle(r.ctx(), r.store, session, Ask{})
	_, record, _ := r.recordOf(session)
	next := examined.Next
	require.Equal(t, gapsOf(t, record), gapsOf(t, next))
	require.Len(t, gapsOf(t, next), want.gaps)
	require.Equal(t, []uint64{record.NotedListLost, record.NotedListAgain}, []uint64{next.NotedListLost, next.NotedListAgain})
	require.Equal(t, []string{record.MailboxID, record.LogID, record.RecordsID, record.FanoutID}, []string{next.MailboxID, next.LogID, next.RecordsID, next.FanoutID})
	require.Equal(t, mailrules.Position{Seq: record.Place.Seq, LogSeq: record.Place.LogSeq, LogID: record.Place.LogID}, mailrules.Position{Seq: next.Place.Seq, LogSeq: next.Place.LogSeq, LogID: next.Place.LogID})
	if want.unchecked || want.logBehind != 0 {
		requireAgain(t, err)
		return
	}
	require.NoError(t, err)
	require.Equal(t, settled.Newest == nil, examined.Newest == nil)
	if settled.Newest != nil {
		require.Equal(t, settled.Newest.WriteID, examined.Newest.WriteID)
	}
	require.Equal(t, settled.NewestList.Topics, examined.NewestList.Topics)
	require.Equal(t, settled.Mark, examined.Mark)
}

func TestASessionIsExaminedAsItsNextQuestionFindsIt(t *testing.T) {
	t.Parallel()

	t.Run("one session alone", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		passedOver := func(session string) {
			r.stores(session, "one")
			r.reads(session)
			r.stores(session, "one", "two")
			r.places(r.last())
		}
		for _, row := range []struct {
			name   string
			stands func(session string)
			want   foretold
		}{
			{"nothing is owed", func(session string) {
				r.stores(session, "one")
				r.reads(session)
			}, foretold{}},
			{"no entry", func(string) {}, foretold{}},
			{"the log has a newer entry than the copy", func(session string) {
				open := r.stores(session, "one")
				at, held := r.copyOf(session)
				_, err := r.Write(r.ctx(), r.store, open, Next{List: list("two"), Kind: "list", Why: Change})
				require.NoError(t, err)
				r.rewrites(at, held)
				r.reads(session)
			}, foretold{}},
			{"fan-out has passed the list over within the hour", passedOver, foretold{}},
			{"fan-out has passed the list over for more than an hour", func(session string) {
				passedOver(session)
				r.clock.Advance(passedOverFor + time.Minute)
			}, foretold{gaps: 1}},
			{"an older entry stands above the list", func(session string) {
				r.stores(session, "one")
				newest := r.stores(session, "two")
				header, body, err := listentry.Encode(listentry.Entry{Write: hex32("77"), Count: 1, WriteBefore: newest.Newest.WriteID, Before: newest.Newest.Number, List: list("foreign")})
				require.NoError(t, err)
				_, err = r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Data: body, Header: header})
				require.NoError(t, err)
				r.reads(session)
			}, foretold{gaps: 1}},
			{"no copy, and the lists were not compared", func(string) {
				r.duty(stores.Compared{}, stores.Compared{})
			}, foretold{unchecked: true}},
			{"a copy from a backup that fan-out has not reached", func(session string) {
				r.compared()
				r.stores(session, "one")
				at, held := r.copyOf(session)
				held.RecordsID = "records-old"
				r.rewrites(at, held)
				r.reads(session)
				r.others(1)
				r.duty(stores.Compared{}, stores.Compared{LogID: r.logID(), RecordsID: "records-a", LogLast: r.last()})
			}, foretold{unchecked: true}},
			{"records from a backup, and fan-out has reached what the log held", func(session string) {
				r.compared()
				r.stores(session, "one")
				r.recordsCameBack(session)
				r.duty(stores.Compared{}, stores.Compared{LogID: r.logID(), RecordsID: "records-a", LogLast: r.last()})
				r.reads(session)
			}, foretold{gaps: 1}},
		} {
			t.Run(row.name, func(t *testing.T) {
				session := "ses_" + strings.ReplaceAll(strings.ReplaceAll(row.name, " ", "-"), ",", "")
				row.stands(session)
				r.foretells(t, session, row.want)
			})
		}
	})

	t.Run("the mailboxes were recovered", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		full := make([]stores.StoredGap, 32)
		for i := range full {
			full[i] = stores.StoredGap{ID: newID(), Kind: native.SessionMailGapKindWentBack, Session: "ses_full", MailboxID: r.mailID(), Since: 1, Noted: true}
		}
		for session, gaps := range map[string][]stores.StoredGap{"ses_a": nil, "ses_full": full} {
			at := r.stores(session, "one")
			r.reads(session)
			_, err := r.Note(r.ctx(), r.store, at, func(record *stores.Session) (err error) {
				record.Place = stores.CopyPosition{Seq: 10, LogSeq: 1}
				record.Gaps, err = stores.EncodeGaps(gaps)
				return err
			})
			require.NoError(t, err)
		}
		r.draws(native.FanoutLossStoreMailboxes, native.FanoutLoss{
			Value: hex32("b2"), Before: r.losses[native.FanoutLossStoreMailboxes].Value, Through: 7, At: uint64(time.Now().UnixMilli()), StreamID: "mail-a",
		})
		r.places(r.last())
		r.foretells(t, "ses_a", foretold{gaps: 1})
		_, record, _ := r.recordOf("ses_a")
		require.Equal(t, uint64(7), record.Place.Seq)
		r.foretells(t, "ses_full", foretold{gaps: native.SessionMailPageMaxGaps + 1})
	})

	t.Run("the log was recovered without the list", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.others(1)
		r.stores("ses_a", "one")
		r.reads("ses_a")
		r.loses(1, "log-b", hex32("a2"))
		r.compared()
		r.places(1)
		r.foretells(t, "ses_a", foretold{gaps: 1})
	})

	for _, row := range []struct {
		name   string
		stops  string
		pass   int
		why    Why
		kept   uint64
		place  uint64
		behind uint64
	}{
		{"a list that the copy still calls unfinished stands in the new log", recordsSubject + "list.ses_a", 1, Change, 3, 3, 0},
		{"a renewal that the copy still calls unfinished stands in the new log", recordsSubject + "list.ses_a", 1, Renewal, 3, 3, 0},
		{"an unfinished list of the log before waits until the new log has grown", native.SessionListPrefix + "ses_a", 0, Change, 1, 4, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.others(1)
			before := r.stores("ses_a", "one")
			r.reads("ses_a")
			stops := r.losing(row.stops, row.pass)
			_, err := stops.Write(r.short(), stops.store, before, Next{List: list("two"), Kind: "list", Why: row.why})
			requireAgain(t, err)
			r.loses(row.kept, "log-b", hex32("a2"))
			r.compared()
			r.places(row.place)
			r.foretells(t, "ses_a", foretold{gaps: 1, logBehind: row.behind})
		})
	}

	for place, behind := range map[uint64]uint64{6: 1, 8: 3} {
		t.Run(fmt.Sprintf("the log is shorter than the number of the list, and fan-out is at %d", place), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.others(2)
			r.stores("ses_a", "one")
			r.reads("ses_a")
			r.others(2)
			r.stores("ses_a", "one", "two")
			r.loses(5, "log-a", "")
			r.places(place)
			r.foretells(t, "ses_a", foretold{gaps: 1, logBehind: behind})
			_, copied := r.copyOf("ses_a")
			require.True(t, copied.Writing.Noted)
			again := r.Examine(r.ctx(), r.store, "ses_a")
			require.NoError(t, again.unread())
			require.Equal(t, behind, again.LogBehind)
			require.Equal(t, again.Record, again.Next, "the gap stands in the record")
		})
	}
}
