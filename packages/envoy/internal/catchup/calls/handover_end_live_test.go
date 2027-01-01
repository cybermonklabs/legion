//go:build natslive

package calls

import (
	"cmp"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type stood struct {
	stream string
	last   uint64
	at     time.Duration
}

type days struct {
	*stocked
	sessions []string
	strides  testnats.Strides
	at       time.Duration
	stood    []stood
}

func startDays(t *testing.T, sessions ...string) *days {
	t.Helper()
	d := &days{stocked: startHandovers(t), sessions: sessions}
	relay := testnats.StartUnansweredRelayOn(t, d.cluster.URLs()[0], "unused")
	relay.ShiftAllTimes(d.strides.At)
	d.rig.replica = d.equips(d.startReplica(relay.URL()))
	return d
}

func (d *days) reaches(at time.Duration) {
	d.t.Helper()
	for _, stream := range []string{bus.Stream, recordsStream, native.MailboxStream} {
		d.stood = append(d.stood, stood{stream, d.last(stream), d.at})
	}
	d.advance(at - d.at)
	d.strides.Take(testwait.Now(), d.ahead)
	d.at = at
	for _, before := range d.stood {
		if at-before.at >= 72*time.Hour {
			require.NoError(d.t, d.js.PurgeStream(before.stream, &nats.StreamPurgeRequest{Sequence: before.last + 1}))
		}
	}
	d.saysCompared()
}

func (d *days) fanoutFollows() {
	d.t.Helper()
	for _, session := range d.sessions {
		if d.hasEntry(session) {
			d.fanoutReads(session, d.rowOf(session))
		}
	}
	d.fanoutPasses(d.lastNumber())
}

func (d *days) renewsAll() map[string]lists.Did {
	d.t.Helper()
	seen := func(ctx context.Context, session string) (lists.Attendance, error) {
		facts, last := d.seen(ctx, session)
		return lists.Attendance{Present: facts.Live, Last: last}, nil
	}
	numbers := map[string]uint64{}
	for _, session := range d.sessions {
		if newest := d.copy(session).Newest; newest != nil {
			numbers[session] = newest.Seq
		}
	}
	slices.SortFunc(d.sessions, func(a, b string) int { return cmp.Compare(numbers[a], numbers[b]) })
	wrote := map[string]lists.Did{}
	for _, session := range d.sessions {
		got, err := d.calls.settings.Keeper.Renew(d.context(), d.store, session, seen, d.replacedBy(session).Sessions != nil)
		require.NoError(d.t, err)
		if got.Did == "" {
			continue
		}
		wrote[session] = got.Did
		d.fanoutFollows()
		d.isRenewed(session)
	}
	return wrote
}

func (d *days) readerInTheLog(session string) string {
	d.t.Helper()
	var way []mailrules.HandoverNode
	for next := session; next != ""; {
		if !d.hasEntry(next) {
			return ""
		}
		seq, entry := d.entry(next)
		node := mailrules.HandoverNode{Session: next, Known: true, OnNewPath: true, Number: seq}
		if entry.List.FirstSeq != nil {
			node.FirstNumber = *entry.List.FirstSeq
		}
		if entry.List.Handover != nil {
			node.To = entry.List.Handover.To
		}
		way, next = append(way, node), node.To
	}
	return mailrules.FollowHandovers(session, way).End
}

func (d *days) hearsFor(reader, addressee string) uint64 {
	d.t.Helper()
	require.Equal(d.t, reader, d.readerInTheLog(addressee), "nobody gets the message to %s at %s", addressee, d.at)
	subject := contracts.LegacyAgentSubject(addressee)
	sent := d.holdsOf(reader, subject, "", envelopeOn(subject, sentFrom), nil)
	d.fanoutFollows()
	return sent.Seq
}

func (d *days) handles(session string, page native.SessionMailPage) {
	d.t.Helper()
	receipt := native.SessionReceiptRequest{Places: map[string]native.SessionPlace{}}
	for _, copied := range page.Copies {
		receipt.Places[copied.Session] = native.SessionPlace{Seq: copied.Seq, LogID: copied.LogID, LogSeq: copied.LogSeq}
	}
	for _, gap := range page.Gaps {
		receipt.Gaps = append(receipt.Gaps, native.SessionGapID{Session: gap.Session, GapID: gap.GapID})
	}
	_, err := d.receiptOf(d.replica, session, fullScope, receipt)
	require.NoError(d.t, err)
	for range 3 {
		d.reaches(d.at + time.Minute)
		d.stands(session)
	}
	require.Empty(d.t, d.record(session).Unfinished)
}

func TestTheMailOfReplacedSessionsComesAsLongAsTheReadersLastEntryStands(t *testing.T) {
	t.Parallel()
	const first, second, reader = "ses_a", "ses_b", "ses_c"
	const minute, hour = time.Minute, time.Hour
	for _, row := range []struct {
		name                string
		takes, leaves, back time.Duration
		ends, standsStill   bool
	}{
		{name: "the reader comes back 71 hours after it left", leaves: 23 * hour, back: 94 * hour},
		{name: "it comes back 3 minutes before its list ends, and had taken the mail just before it left", takes: 20 * hour, leaves: 21 * hour, back: 93*hour + 2*minute},
		{name: "it comes back 71 hours after its own end", leaves: 22 * hour, back: 93 * hour, ends: true},
		{name: "it comes back 71 hours after it left, and the renewal stood still for 47 hours from just before the second daily writing", leaves: 47 * hour, back: 118 * hour, standsStill: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := startDays(t, first, second, reader)
			d.starts(reader)
			d.startsAndLeaves(first)
			d.starts(second)
			d.takes(second, first)
			d.leaves(second)
			d.fanoutFollows()
			takes := func() {
				d.takes(reader, second)
				d.fanoutFollows()
			}
			if row.takes == 0 {
				takes()
			}
			for at := 6 * hour; at < row.leaves; at += 6 * hour {
				d.reaches(at + 5*minute)
				d.renewsAll()
			}
			if row.takes != 0 {
				d.reaches(row.takes)
				takes()
			}
			d.reaches(row.leaves)
			if row.ends {
				d.ask(reader, native.SessionListStatusEnded, native.SessionListRequest{End: d.lastEntry(reader).ListID})
				d.fanoutFollows()
			}
			d.leaves(reader)
			next := row.leaves + 5*minute
			if row.standsStill {
				stops := 47*hour + 55*minute
				for _, at := range []time.Duration{next, stops, stops + 47*hour} {
					d.reaches(at)
					require.Equal(t, at > stops, d.renewsAll()[first] == lists.HandedOver, "%s after the handover", at)
				}
				next = 100 * hour
			}
			for ; next < row.leaves+70*hour; next += 6 * hour {
				d.reaches(next)
				d.renewsAll()
			}
			require.Equal(t, row.standsStill, slices.Contains(d.found, lists.HandoverOld))
			away := []uint64{d.hearsFor(reader, first)}

			d.reaches(row.back)
			d.runs(reader)
			if row.ends {
				away = append(away, d.hearsFor(reader, first))
				none := d.ask(reader, native.SessionListStatusNoList, startOn(nil))
				d.ask(reader, native.SessionListStatusStored, wholeAfter(none, nil, ownTopic))
			} else {
				d.ask(reader, native.SessionListStatusStored, startOn(d.base(reader)))
			}
			d.fanoutFollows()
			d.reaches(row.back + 5*minute)
			d.renewsAll()
			d.stands(reader)
			page := d.mail(reader, nil)
			require.Equal(t, map[string][]uint64{reader: away}, seqsOf(page))
			require.Empty(t, page.Gaps)

			d.reaches(row.back + 8*hour)
			d.renewsAll()
			d.listsPrivate()
			d.handles(reader, page)
			later := []uint64{d.hearsFor(reader, first), d.hearsFor(reader, second)}
			page = d.mail(reader, nil)
			require.Equal(t, map[string][]uint64{reader: later}, seqsOf(page), "8 hours later: once the old mailboxes are finished the names alone tell for whom such a message is")
			require.Empty(t, page.Gaps)
		})
	}
}

func TestAHandoverThatBothStoresLostIsFoundWithinADay(t *testing.T) {
	const replaced, reader = "ses_a", "ses_b"
	d := startDays(t, reader)
	d.starts(reader)
	passes := func(at time.Duration) {
		t.Helper()
		d.reaches(at)
		request := native.SessionListRequest{Base: d.base(reader), Add: []string{otherTopic}}
		if slices.Contains(d.lastEntry(reader).Topics, otherTopic) {
			request.Add, request.Remove = nil, request.Add
		}
		d.ask(reader, native.SessionListStatusStored, request)
		d.fanoutFollows()
		require.NotEqual(t, lists.Renewed, d.renewsAll()[reader], "a list that changes too often to be renewed")
	}
	for at := 5 * time.Hour; at <= 110*time.Hour; at += 5 * time.Hour {
		passes(at)
	}
	d.sessions = append(d.sessions, replaced)
	d.startsAndLeaves(replaced)
	before := d.copy(replaced)
	d.takes(reader, replaced)
	d.fanoutFollows()
	d.hearsFor(reader, replaced)
	d.handles(reader, d.mail(reader, nil))

	require.NoError(t, d.js.DeleteMsg(bus.Stream, d.copy(replaced).Newest.Seq))
	d.changeCopy(replaced, func(copied *stores.ListCopy) { *copied = before })
	d.fanoutFollows()
	require.Empty(t, d.leadsTo(replaced))
	missed := d.holds(replaced, nil).Seq
	d.fanoutFollows()
	for at := 115 * time.Hour; at <= 135*time.Hour; at += 5 * time.Hour {
		passes(at)
		d.isGoneThrough(replaced)
	}
	d.fanoutFollows()
	heard := d.hearsFor(reader, replaced)
	require.Equal(t, map[string][]uint64{replaced: {missed}, reader: {heard}}, seqsOf(d.mail(reader, nil)))
}
