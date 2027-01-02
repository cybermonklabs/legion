//go:build natslive

package lists

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestALostBaseIsNotedBeforeTheAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	other := hex32("ff")
	settle := func(session string, base mailrules.LogPosition, write string) (State, error) {
		return r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true, Base: &base, BaseWrite: write})
	}
	requireLost := func(t *testing.T, session string, got State, lost bool) {
		t.Helper()
		require.Equal(t, lost, got.BaseLost)
		require.True(t, aListCounts(got))
		_, _, gaps := r.recordOf(session)
		if !lost {
			require.Empty(t, gaps)
			require.Nil(t, got.Gap)
			return
		}
		require.Len(t, gaps, 1)
		require.Equal(t, gaps[0].ID, got.Gap.ID)
		require.True(t, gaps[0].OpenStart)
		require.Equal(t, r.clock.Now().UnixMilli()-3*dayMS, gaps[0].Since)
	}
	for _, row := range []struct {
		name    string
		session string
		base    func(first, foreign, newest uint64, a, b string) (uint64, string)
		lost    bool
	}{
		{"a lower one that stands", "ses_a", func(first, _, _ uint64, a, _ string) (uint64, string) { return first, a }, false},
		{"a lower one with another id", "ses_b", func(first, _, _ uint64, _, _ string) (uint64, string) { return first, other }, true},
		{"somebody else's message", "ses_c", func(_, foreign, _ uint64, a, _ string) (uint64, string) { return foreign, a }, true},
		{"the number in force with another id", "ses_d", func(_, _, newest uint64, _, _ string) (uint64, string) { return newest, other }, true},
		{"the number in force with its id", "ses_e", func(_, _, newest uint64, _, b string) (uint64, string) { return newest, b }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			first := r.stores(row.session, "one")
			r.others(1)
			newest := r.stores(row.session, "two")
			seq, write := row.base(first.Newest.Number, first.Newest.Number+1, newest.Newest.Number, first.Newest.WriteID, newest.Newest.WriteID)
			got, err := settle(row.session, mailrules.LogPosition{LogID: r.logID(), LogSeq: seq}, write)
			require.NoError(t, err)
			requireLost(t, row.session, got, row.lost)
			require.Equal(t, newest.Newest, got.Newest)
		})
	}
	for _, row := range []struct {
		name    string
		session string
		log     string
	}{
		{"nothing at the number", "ses_f", ""},
		{"nothing at the number, under an older identity", "ses_g", "log-z." + hex32("9")},
	} {
		t.Run(row.name, func(t *testing.T) {
			r.others(1)
			missing := r.last()
			newest := r.stores(row.session, "one")
			require.NoError(t, r.js.DeleteMsg(bus.Stream, missing))
			log := row.log
			if log == "" {
				log = r.logID()
			}
			for _, wait := range []time.Duration{0, missingFor - time.Second} {
				r.clock.Advance(wait)
				_, err := settle(row.session, mailrules.LogPosition{LogID: log, LogSeq: missing}, other)
				requireAgain(t, err)
				_, _, gaps := r.recordOf(row.session)
				require.Empty(t, gaps)
			}
			r.clock.Advance(time.Second)
			got, err := settle(row.session, mailrules.LogPosition{LogID: log, LogSeq: missing}, other)
			require.NoError(t, err)
			requireLost(t, row.session, got, true)
			require.Equal(t, newest.Newest, got.Newest)
		})
	}
	t.Run("a number that is not answered", func(t *testing.T) {
		first := r.stores("ses_h", "one")
		r.stores("ses_h", "two")
		mute := r.losing("$JS.API.STREAM.MSG.GET."+bus.Stream, 0)
		_, err := mute.Settle(r.short(), mute.store, "ses_h", Ask{AllSlices: true, Base: position(first), BaseWrite: other})
		requireAgain(t, err)
		_, _, gaps := r.recordOf("ses_h")
		require.Empty(t, gaps)
	})
	t.Run("a stop before the gap is noted", func(t *testing.T) {
		first := r.stores("ses_i", "one")
		r.stores("ses_i", "two")
		stopped := r.losing(recordsSubject+"session.ses_i", 0)
		_, err := stopped.Settle(r.short(), stopped.store, "ses_i", Ask{AllSlices: true, Base: position(first), BaseWrite: other})
		requireAgain(t, err)
		_, _, gaps := r.recordOf("ses_i")
		require.Empty(t, gaps)
	})
	t.Run("a number below the first one", func(t *testing.T) {
		first := r.stores("ses_j", "one")
		newest := r.stores("ses_j", "two")
		require.NoError(t, r.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: newest.Newest.Number}))
		got, err := settle("ses_j", mailrules.LogPosition{LogID: r.logID(), LogSeq: first.Newest.Number}, other)
		require.NoError(t, err)
		requireLost(t, "ses_j", got, false)
	})
}

func TestTheWholeListIsAskedForAfterBothStoresLostIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	older := r.stores("ses_a", "one")
	r.reads("ses_a")
	base := mailrules.LogPosition{LogID: r.logID(), LogSeq: 5}
	ask := Ask{AllSlices: true, Base: &base, BaseWrite: hex32("ff")}
	r.heard.take()
	gapAlone := r.losing(recordsSubject+"list.ses_a", 0)
	_, err := gapAlone.Settle(r.short(), gapAlone.store, "ses_a", ask)
	requireAgain(t, err)
	_, copied := r.copyOf("ses_a")
	require.Nil(t, copied.WholeWanted)
	_, _, gaps := r.recordOf("ses_a")
	require.Len(t, gaps, 1)

	got, err := r.Settle(r.ctx(), r.store, "ses_a", ask)
	require.NoError(t, err)
	require.True(t, got.BaseLost)
	require.Equal(t, older.Newest, got.Newest)
	require.Equal(t, &mailrules.WholeWanted{Above: base, Since: r.clock.Now().UnixMilli()}, got.Mark)
	_, _, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	require.True(t, gaps[0].OpenStart)
	_, _, wanted := r.heard.take()
	require.Equal(t, 1, wanted)

	since := got.Mark.Since
	r.clock.Advance(time.Minute)
	got, err = r.Settle(r.ctx(), r.store, "ses_a", ask)
	require.NoError(t, err)
	require.Equal(t, since, got.Mark.Since)
	_, _, wanted = r.heard.take()
	require.Zero(t, wanted)
	r.confirms("ses_a")
	got, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)

	whole := Next{List: list("one", "two"), Kind: "list", Why: Change, Base: &base}
	_, err = r.Write(r.ctx(), r.store, got, whole)
	requireAgain(t, err)
	require.Len(t, r.entries("ses_a"), 1)
	r.others(int(base.LogSeq - r.last()))
	got, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)

	stopped := r.losing(recordsSubject+"list.ses_a", 1)
	_, err = stopped.Write(r.short(), stopped.store, got, whole)
	requireAgain(t, err)
	_, copied = r.copyOf("ses_a")
	require.NotNil(t, copied.WholeWanted)
	_, _, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	require.Equal(t, since, gaps[0].Since)
	require.False(t, gaps[0].OpenStart)

	r.clock.Advance(WriterHas)
	got, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Nil(t, got.Mark)
	require.Equal(t, []string{"one", "two"}, got.NewestList.Topics)
	require.Greater(t, got.Newest.Number, base.LogSeq)
	_, _, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	require.Equal(t, since, gaps[0].Since)

	t.Run("a list of the service leaves the mark", func(t *testing.T) {
		r.stores("ses_b", "one", "two")
		base := mailrules.LogPosition{LogID: r.logID(), LogSeq: r.last() + 1}
		at, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true, Base: &base, BaseWrite: hex32("ff")})
		require.NoError(t, err)
		require.NotNil(t, at.Mark)
		r.others(1)
		at, err = r.Settle(r.ctx(), r.store, "ses_b", Ask{})
		require.NoError(t, err)
		at, err = r.Write(r.ctx(), r.store, at, Next{List: list("one"), Kind: "list", Why: Closed})
		require.NoError(t, err)
		require.NotNil(t, at.Mark)
	})
	t.Run("a number that no loss explains holds up nothing", func(t *testing.T) {
		r.stores("ses_c", "one")
		r.heard.take()
		far := mailrules.LogPosition{LogID: r.logID(), LogSeq: 5_000_000}
		var at State
		var told []string
		for _, start := range []bool{false, true, true} {
			var err error
			at, err = r.Settle(r.ctx(), r.store, "ses_c", Ask{AllSlices: true, Base: &far, BaseWrite: hex32("ff"), Start: start})
			require.NoError(t, err)
			require.Nil(t, at.Base)
			require.Nil(t, at.Mark)
			cases, _, _ := r.heard.take()
			require.Contains(t, cases, ListNumberTooHigh)
			_, _, gaps := r.recordOf("ses_c")
			told = append(told, "")
			for _, gap := range gaps {
				told[len(told)-1] += gap.ID
			}
		}
		require.Empty(t, told[0])
		require.Len(t, told[1], 32)
		require.Equal(t, told[1], told[2])
		at, err := r.Write(r.ctx(), r.store, at, Next{List: list("one", "two"), Kind: "list", Why: Change, Base: at.Base})
		require.NoError(t, err)
		require.Equal(t, uint64(2), at.Newest.Count)
	})
	t.Run("two new stores want it whatever a program names", func(t *testing.T) {
		at, copied := r.copyOf("ses_c")
		copied.RecordsID, copied.LogID = "records-old", "log-old."+hex32("1")
		r.rewrites(at, copied)
		r.duty(stores.Compared{}, stores.Compared{LogID: r.logID(), RecordsID: "records-a", LogLast: 1})
		r.reads("ses_c")
		got, err := r.Settle(r.ctx(), r.store, "ses_c", Ask{AllSlices: true})
		require.NoError(t, err)
		require.False(t, aListCounts(got))
		require.True(t, got.Mark.Every)
		require.Equal(t, r.logID(), got.Newest.LogID)
		r.compared()
	})
}

func (r *rig) rewrites(at stores.Record, copied stores.ListCopy) {
	r.t.Helper()
	body, err := stores.EncodeListCopy(copied)
	require.NoError(r.t, err)
	r.put(recordsSubject+at.Key, body)
}

func TestAnOwnEndThatIsTakenOverIsNoEmptyList(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	open := r.stores("ses_a", "one")
	at, held := r.copyOf("ses_a")
	ended, err := r.Write(r.ctx(), r.store, open, Next{List: ownEnd(), Kind: "session_end", Why: Change})
	require.NoError(t, err)
	require.False(t, aListCounts(ended))
	r.rewrites(at, held)
	r.reads("ses_a")
	r.heard.take()
	r.clock.Advance(time.Hour)

	got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true, Base: position(open), BaseWrite: hex32("ff")})
	require.NoError(t, err)
	require.False(t, aListCounts(got))
	require.True(t, got.BaseLost, "the base is judged only by the entry that was taken over")
	require.Equal(t, "session_end", got.Newest.Kind)
	require.Equal(t, ended.Newest.WriteID, got.Newest.WriteID)
	require.Equal(t, r.takenAt(got.Newest.Number), r.loggedAt("ses_a"))
	_, did, _ := r.heard.take()
	require.Contains(t, did, TakenOver)
	require.Len(t, r.entries("ses_a"), 2)
}

func TestAWriteOfTheServiceCountsOnceAtTwoReplicas(t *testing.T) {
	t.Parallel()
	for _, each := range []struct {
		did   Did
		needs func(r *rig)
	}{
		{TakenOver, func(r *rig) {
			open := r.stores("ses_a", "one")
			at, held := r.copyOf("ses_a")
			_, err := r.Write(r.ctx(), r.store, open, Next{List: list("two"), Kind: "list", Why: Change})
			require.NoError(r.t, err)
			r.rewrites(at, held)
			r.reads("ses_a")
		}},
		{Repaired, func(r *rig) {
			r.others(1)
			r.stores("ses_a", "one")
			r.reads("ses_a")
			r.loses(1, "log-b", hex32("a2"))
			r.compared()
			r.places(1)
		}},
	} {
		t.Run(string(each.did), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			each.needs(r)
			r.heard.take()
			network := testnats.StartProxy(t, r.cluster.URLs()[0])
			late := r.replica(network.URL())
			held := network.Withhold(recordsSubject+"list.ses_a", "")
			ctx, settled := r.ctx(), make(chan error, 1)
			go func() {
				_, err := late.Settle(ctx, late.store, "ses_a", Ask{AllSlices: true})
				settled <- err
			}()
			testwait.Receive(t, "the first replica to write the copy", held.Held())
			_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
			require.NoError(t, err)
			held.Release()
			require.NoError(t, testwait.Receive(t, "the first replica to settle", settled))
			_, first, _ := r.heard.take()
			_, second, _ := late.heard.take()
			require.Equal(t, []Did{each.did}, first)
			require.Empty(t, second)
		})
	}
}

func (r *rig) recordsCameBack(session string) {
	r.t.Helper()
	at, copied := r.copyOf(session)
	copied.RecordsID = "records-old"
	r.rewrites(at, copied)
	at, record, _ := r.recordOf(session)
	record.RecordsID = "records-old"
	got, err := r.store.WriteSession(r.ctx(), time.Second, at, record, false)
	require.NoError(r.t, err)
	require.Equal(r.t, stores.Stored, got.Operation)
}

func (r *rig) bothLoseWhatTheRowNames() {
	r.t.Helper()
	r.others(5)
	r.row("ses_a", r.last()-1, hex32("ff"))
	r.places(r.last())
}

func (r *rig) listAges() {
	r.t.Helper()
	r.others(1)
	require.NoError(r.t, r.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: r.last()}))
}

func (r *rig) listStandsAgain() {
	r.t.Helper()
	entries := r.entries("ses_a")
	was := entries[len(entries)-1]
	header, body, err := listentry.Encode(was.Entry)
	require.NoError(r.t, err)
	r.others(1)
	require.NoError(r.t, r.js.DeleteMsg(bus.Stream, was.seq))
	_, err = r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + "ses_a", Data: body, Header: header})
	require.NoError(r.t, err)
	r.reads("ses_a")
}

func TestALossKeepsItsNameWhereTwoReplicasFindItAtOnce(t *testing.T) {
	t.Parallel()
	for _, loss := range []struct {
		name  string
		needs func(r *rig)
	}{
		{"the records came back", func(r *rig) { r.recordsCameBack("ses_a") }},
		{"the records came back without a record of the session", func(r *rig) {
			r.recordsCameBack("ses_a")
			r.delete("session.ses_a")
		}},
		{"the log came back and still has the list", func(r *rig) {
			r.loses(r.last(), "log-b", hex32("a2"))
			r.compared()
			r.places(r.last())
		}},
		{"fan-out has read a list that both stores lost", (*rig).bothLoseWhatTheRowNames},
		{"the list stands again in the log at a higher number", (*rig).listStandsAgain},
		{"the list left the log by its age", (*rig).listAges},
	} {
		t.Run(loss.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.stores("ses_a", "one")
			r.reads("ses_a")
			loss.needs(r)
			network, beside := testnats.StartProxy(t, r.cluster.URLs()[0]), testnats.StartProxy(t, r.cluster.URLs()[0])
			settles := func(p service) <-chan error {
				ctx, settled := r.ctx(), make(chan error, 1)
				go func() {
					_, err := p.Settle(ctx, p.store, "ses_a", Ask{AllSlices: true})
					settled <- err
				}()
				return settled
			}
			first, second := r.replica(network.URL()), r.replica(beside.URL())
			copied := network.Withhold(recordsSubject+"list.ses_a", "")
			answered := settles(first)
			testwait.Receive(t, "the first replica to write the copy behind the gap", copied.Held())
			late := []*testnats.Withheld{beside.Withhold(recordsSubject+"session.ses_a", ""), beside.Withhold(recordsSubject+"list.ses_a", "")}
			settled := settles(second)
			testwait.Eventually(t, "the second replica to write what it has found", func() bool { return late[0].Count()+late[1].Count() != 0 })
			after := network.Withhold(recordsSubject+"session.ses_a", "")
			was, _ := r.copyOf("ses_a")
			copied.Release()
			testwait.Eventually(t, "the copy of the first replica to stand", func() bool {
				at, _ := r.copyOf("ses_a")
				return at.Value.Seq != was.Value.Seq
			})
			got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
			require.NoError(t, err)
			told, err := stores.DecodeGaps(got.Record.Gaps)
			require.NoError(t, err)
			require.Len(t, told, 1)
			for _, held := range late {
				held.Release()
			}
			require.NoError(t, testwait.Receive(t, "the second replica to settle", settled))
			after.Release()
			require.NoError(t, testwait.Receive(t, "the first replica to settle", answered))
			_, _, gaps := r.recordOf("ses_a")
			require.Equal(t, told, gaps)
		})
	}
}

type listLoss struct {
	name  string
	needs func(r *rig)
	taken func(at State, was uint64) bool
	noted func(record stores.Session) uint64
}

func listLosses() []listLoss {
	lost := func(record stores.Session) uint64 { return record.NotedListLost }
	none := func(at State, _ uint64) bool { return at.Newest == nil }
	return []listLoss{
		{"fan-out has read a list that both stores lost", (*rig).bothLoseWhatTheRowNames, func(at State, _ uint64) bool {
			return at.Mark != nil && at.Mark.Above.LogSeq == at.Row.List.LogSeq
		}, lost},
		{"the list stands again in the log at a higher number", (*rig).listStandsAgain, func(at State, was uint64) bool {
			return at.Newest.Number > was
		}, func(record stores.Session) uint64 { return record.NotedListAgain }},
		{"the list left the log by its age", (*rig).listAges, none, lost},
	}
}

func TestAStopBetweenTheGapAndTheCopyTellsTheLossOnce(t *testing.T) {
	t.Parallel()
	for _, loss := range listLosses() {
		for name, confirmed := range map[string]bool{"unconfirmed": false, "confirmed": true} {
			t.Run(loss.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				first := r.stores("ses_a", "one")
				r.reads("ses_a")
				loss.needs(r)
				stopped := r.losing(recordsSubject+"list.ses_a", 0)
				_, err := stopped.Settle(r.short(), stopped.store, "ses_a", Ask{AllSlices: true})
				requireAgain(t, err)
				_, record, told := r.recordOf("ses_a")
				require.Len(t, told, 1)
				require.NotZero(t, loss.noted(record))
				if confirmed {
					r.confirms("ses_a")
				}

				got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
				require.NoError(t, err)
				require.True(t, loss.taken(got, first.Newest.Number), "whoever comes second still brings the copy up to date: %+v", got)
				_, _, gaps := r.recordOf("ses_a")
				if confirmed {
					require.Empty(t, gaps)
				} else {
					require.Equal(t, told, gaps)
				}
			})
		}
	}
}

func TestAStoppedRepairIsTakenUpBeforeItsLossIsNotedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	kept := r.stores("ses_a", "one")
	r.others(1)
	require.NoError(t, r.js.DeleteMsg(bus.Stream, kept.Newest.Number))
	r.row("ses_a", 0, "")
	r.places(r.last())
	settles := func(p service) {
		t.Helper()
		_, err := p.Settle(r.short(), p.store, "ses_a", Ask{AllSlices: true})
		requireAgain(t, err)
	}
	settles(r.losing(recordsSubject+"list.ses_a", 1))
	_, copied := r.copyOf("ses_a")
	require.Equal(t, string(Lost), copied.Writing.Why)
	require.False(t, copied.Writing.Noted)
	_, _, told := r.recordOf("ses_a")
	require.Len(t, told, 1)

	r.clock.Advance(WriterHas)
	settles(r.losing(recordsSubject+"list.ses_a", 0))
	_, _, gaps := r.recordOf("ses_a")
	require.Equal(t, told, gaps, "a call that could not take the repair up has noted its loss")

	r.hearsOnce("the lost list")
	entries := r.entries("ses_a")
	require.Len(t, entries, 1)
	require.Equal(t, kept.Newest.WriteID, entries[0].Write)
}

func TestARepairThatStopsBeforeItsLossIsNotedLeavesItToTheNextOne(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	kept := r.stores("ses_a", "one")
	r.others(1)
	require.NoError(t, r.js.DeleteMsg(bus.Stream, kept.Newest.Number))
	r.row("ses_a", 0, "")
	r.places(r.last())
	for _, takenUp := range []bool{false, true} {
		stopped := r.losing(recordsSubject+"session.ses_a", 0)
		_, err := stopped.Settle(r.short(), stopped.store, "ses_a", Ask{AllSlices: true})
		requireAgain(t, err)
		_, copied := r.copyOf("ses_a")
		require.Equal(t, string(Lost), copied.Writing.Why)
		require.Equal(t, takenUp, copied.Writing.TakenUp != nil)
		require.False(t, copied.Writing.Noted)
		_, _, gaps := r.recordOf("ses_a")
		require.Empty(t, gaps)
		r.clock.Advance(WriterHas)
	}
	r.hearsOnce("the lost list")
	entries := r.entries("ses_a")
	require.Len(t, entries, 1)
	require.Equal(t, kept.Newest.WriteID, entries[0].Write)
}

func TestALaterLossOfAListIsTold(t *testing.T) {
	t.Parallel()
	for _, loss := range listLosses() {
		t.Run(loss.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.stores("ses_a", "one")
			r.reads("ses_a")
			before := uint64(0)
			for range 2 {
				loss.needs(r)
				at, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
				require.NoError(t, err)
				_, record, gaps := r.recordOf("ses_a")
				require.Len(t, gaps, 1)
				require.Greater(t, loss.noted(record), before)
				before = loss.noted(record)
				r.confirms("ses_a")
				if at.Newest == nil {
					r.stores("ses_a", "two")
					r.reads("ses_a")
				}
			}
		})
	}
}

func TestALossBelowANotedOneIsTold(t *testing.T) {
	t.Parallel()
	for _, next := range []struct {
		name  string
		needs func(r *rig, at State) (State, error)
		since func(r *rig, at State) int64
	}{
		{"the list in force stands again at a higher number", func(r *rig, _ State) (State, error) {
			r.listStandsAgain()
			return r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		}, nil},
		{"the list in force stands again below the lost number in a log that went back", func(r *rig, at State) (State, error) {
			r.loses(at.Newest.Number, "log-a", "")
			r.listStandsAgain()
			require.Less(r.t, r.last(), at.Row.List.LogSeq)
			r.others(int(at.Row.List.LogSeq))
			r.places(r.last())
			return r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		}, nil},
		{"the log loses the list in force, and the copy has it", func(r *rig, at State) (State, error) {
			require.NoError(r.t, r.js.DeleteMsg(bus.Stream, at.Newest.Number))
			r.row("ses_a", 0, "")
			r.others(1)
			r.places(r.last())
			return r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		}, nil},
		{"a program's whole list ends the mark", func(r *rig, at State) (State, error) {
			return r.Write(r.ctx(), r.store, at, Next{List: list("one", "two"), Kind: "list", Why: Change})
		}, func(_ *rig, at State) int64 { return at.Mark.Since }},
		{"a program names a list that nobody missed", func(r *rig, _ State) (State, error) {
			return r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true, Base: &mailrules.LogPosition{LogID: r.logID(), LogSeq: 1}, BaseWrite: hex32("ee")})
		}, nil},
	} {
		t.Run(next.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.others(1)
			r.stores("ses_a", "one")
			r.reads("ses_a")
			r.bothLoseWhatTheRowNames()
			at, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
			require.NoError(t, err)
			_, record, gaps := r.recordOf("ses_a")
			require.Len(t, gaps, 1)
			require.Equal(t, at.Row.List.LogSeq, record.NotedListLost)
			require.Less(t, at.Newest.Number, record.NotedListLost, "an older list is in force")
			r.confirms("ses_a")
			at, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
			require.NoError(t, err)
			since := r.clock.Now().UnixMilli() - 3*dayMS
			if next.since != nil {
				since = next.since(r, at)
			}

			_, err = next.needs(r, at)
			require.NoError(t, err)
			_, record, gaps = r.recordOf("ses_a")
			require.Len(t, gaps, 1)
			require.Equal(t, since, gaps[0].Since)
			require.Equal(t, at.Row.List.LogSeq, record.NotedListLost)
		})
	}
}

func TestANewIdentityOfTheLogStartsTheNotedNumbersAnew(t *testing.T) {
	t.Parallel()
	t.Run("the call stops once the identity is written", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.stores("ses_a", "one")
		r.reads("ses_a")
		r.listStandsAgain()
		r.bothLoseWhatTheRowNames()
		for range 2 {
			_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
			require.NoError(t, err)
		}
		_, record, _ := r.recordOf("ses_a")
		require.NotZero(t, record.NotedListLost)
		require.NotZero(t, record.NotedListAgain)

		r.loses(0, "log-b", hex32("a2"))
		r.others(1)
		r.compared()
		r.places(r.last())
		stopped := r.losing(recordsSubject+"session.ses_a", 1)
		_, _ = stopped.Settle(r.short(), stopped.store, "ses_a", Ask{AllSlices: true})
		_, record, gaps := r.recordOf("ses_a")
		require.Equal(t, r.logID(), record.LogID)
		require.Len(t, gaps, 2, "the identity comes with its gap")
		require.Zero(t, record.NotedListLost)
		require.Zero(t, record.NotedListAgain)
	})
	for _, loss := range listLosses() {
		t.Run(loss.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.others(20)
			r.stores("ses_a", "one")
			r.reads("ses_a")
			loss.needs(r)
			_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
			require.NoError(t, err)
			_, record, _ := r.recordOf("ses_a")
			high := loss.noted(record)
			require.NotZero(t, high)

			r.loses(0, "log-b", hex32("a2"))
			r.others(1)
			r.compared()
			r.places(r.last())
			r.stores("ses_a", "two")
			r.reads("ses_a")
			r.confirms("ses_a")
			loss.needs(r)
			_, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
			require.NoError(t, err)
			_, record, gaps := r.recordOf("ses_a")
			require.Len(t, gaps, 1)
			require.NotZero(t, loss.noted(record))
			require.Less(t, loss.noted(record), high)
		})
	}
}

func TestEachRestoreOfTheRecordsIsAGapOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stores("ses_a", "one")
	r.reads("ses_a")
	told := []stores.StoredGap{}
	for range 2 {
		r.recordsCameBack("ses_a")
		_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		require.NoError(t, err)
		_, _, gaps := r.recordOf("ses_a")
		require.Len(t, gaps, len(told)+1)
		require.Equal(t, told, gaps[:len(told)])
		told = gaps
		_, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		require.NoError(t, err)
		_, _, gaps = r.recordOf("ses_a")
		require.Equal(t, told, gaps)
	}
}

func TestACopyOfAnOlderRecordStoreDoesNotCount(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stores("ses_a", "one")
	at, held := r.copyOf("ses_a")
	newer := r.stores("ses_a", "one", "two")
	r.others(3)
	r.rewrites(at, held)
	r.recordsCameBack("ses_a")
	r.row("ses_a", newer.Newest.Number, newer.Newest.WriteID)
	r.places(newer.Newest.Number)
	r.duty(stores.Compared{}, stores.Compared{LogID: r.logID(), RecordsID: "records-a", LogLast: r.last()})
	_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	requireAgain(t, err)
	_, copied := r.copyOf("ses_a")
	require.Equal(t, "records-old", copied.RecordsID)

	r.places(r.last())
	got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Equal(t, newer.Newest.WriteID, got.Newest.WriteID)
	require.Equal(t, "records-a", got.Copy.RecordsID)
	require.Equal(t, []string{"one", "two"}, got.NewestList.Topics)
	_, _, gaps := r.recordOf("ses_a")
	require.Len(t, gaps, 1)

	t.Run("a session without a copy waits for the comparison", func(t *testing.T) {
		_, err := r.Settle(r.ctx(), r.store, "ses_new", Ask{AllSlices: true})
		requireAgain(t, err)
		r.compared()
		got, err := r.Settle(r.ctx(), r.store, "ses_new", Ask{AllSlices: true})
		require.NoError(t, err)
		require.False(t, aListCounts(got))
		require.Zero(t, got.CopyAt.Value.Seq)
	})
}

func TestASessionThatWasLeftOpenWaitsAndANewOneDoesNot(t *testing.T) {
	t.Parallel()
	for _, word := range []struct {
		name string
		says func(r *rig, open ...string)
	}{
		{"all lists were compared", (*rig).compared},
		{"those without a copy were compared", (*rig).uncopied},
	} {
		t.Run(word.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			open := r.stores("ses_open", "one")
			r.delete(open.CopyAt.Key)
			r.places(r.last())
			word.says(r, "ses_other", "ses_open")

			_, err := r.Settle(r.ctx(), r.store, "ses_open", Ask{AllSlices: true})
			requireAgain(t, err)
			got, err := r.Settle(r.ctx(), r.store, "ses_new", Ask{AllSlices: true})
			require.NoError(t, err)
			require.False(t, aListCounts(got))
			_, err = r.Write(r.ctx(), r.store, got, Next{List: list("two"), Kind: "list", Why: Change})
			require.NoError(t, err)

			require.NoError(t, r.Compare(r.ctx(), r.store, "ses_open"))
			got, err = r.Settle(r.ctx(), r.store, "ses_open", Ask{AllSlices: true})
			require.NoError(t, err)
			require.Equal(t, open.Newest.WriteID, got.Newest.WriteID)
			require.Equal(t, []string{"one"}, got.NewestList.Topics)
		})
	}
}

func TestACopyThatComesBeforeTheMarkIsReadIsTheSessionsList(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	own := r.stores("ses_a", "one")
	body := own.CopyAt.Value.Data
	r.delete(own.CopyAt.Key)
	r.says(stores.Duty{})
	network := testnats.StartProxy(t, r.cluster.URLs()[0])
	reads := r.replica(network.URL())
	mark := network.Withhold("", "duty.lists")
	type settled struct {
		at  State
		err error
	}
	answer := make(chan settled, 1)
	ctx := r.ctx()
	go func() {
		at, err := reads.Settle(ctx, reads.store, "ses_a", Ask{AllSlices: true})
		answer <- settled{at, err}
	}()
	testwait.Receive(t, "the replica to ask for the mark after it has found no copy", mark.Held())
	r.put(recordsSubject+own.CopyAt.Key, body)
	r.uncopied()
	mark.Release()
	got := testwait.Receive(t, "the session to be settled", answer)
	require.NoError(t, got.err)
	require.NotNil(t, got.at.Newest, "a session with a list hears that it has none")
	require.Equal(t, own.Newest.WriteID, got.at.Newest.WriteID)
}

func TestASlowReadingLeavesARecordThatIsNewerThanItsCopy(t *testing.T) {
	t.Parallel()
	const session = "ses_a"
	isSlow := func(t *testing.T, r *rig, newer func() State, notes func(State, *stores.Session)) {
		t.Helper()
		network := testnats.StartProxy(t, r.cluster.URLs()[0])
		slow, ctx := r.replica(network.URL()), r.ctx()
		recorded := network.Withhold("", recordsSubject+"session."+session)
		answered := make(chan error, 1)
		go func() {
			at, err := slow.Settle(ctx, slow.store, session, Ask{AllSlices: true})
			if err == nil && notes != nil {
				_, err = slow.Note(ctx, slow.store, at, func(record *stores.Session) error {
					notes(at, record)
					return nil
				})
			}
			answered <- err
		}()
		testwait.Receive(t, "the call to read the record after the copy", recorded.Held())
		given := fmt.Sprintf(`{"mailbox_id":%q,"next":1,"to":2,"since":1,"given_at":2}`, r.mailID())
		at := newer()
		require.Equal(t, []string{"two"}, at.NewestList.Topics)
		_, err := r.Note(r.ctx(), r.store, at, func(record *stores.Session) error {
			record.ContextID, record.GivenAgain = at.NewestList.ContextID, json.RawMessage(given)
			return nil
		})
		require.NoError(t, err)
		recorded.Release()
		err = testwait.Receive(t, "the call", answered)
		if notes == nil {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, ErrChanged)
		}
		_, record, _ := r.recordOf(session)
		require.Equal(t, []string{at.NewestList.ContextID, given}, []string{record.ContextID, string(record.GivenAgain)})
	}
	t.Run("it takes over a list that the copy lacks", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.stores(session, "one")
		over := r.handsOver(session, "ses_z")
		header, body, err := listentry.Encode(listentry.Entry{Write: hex32("77"), Count: over.Newest.Count + 1, WriteBefore: over.Newest.WriteID, Before: over.Newest.Number, List: list("two")})
		require.NoError(t, err)
		_, err = r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Data: body, Header: header})
		require.NoError(t, err)
		r.reads(session)
		isSlow(t, r, func() State {
			at, _ := r.looks()
			return at
		}, nil)
	})
	t.Run("it meets a writing that an earlier log never took", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.stores(session, "one")
		over := r.handsOver(session, "ses_z")
		stops := r.losing(native.SessionListPrefix+session, 0)
		_, err := stops.Write(r.short(), stops.store, over, Next{List: list("two"), Kind: "list", Why: Change})
		requireAgain(t, err)
		r.loses(r.last(), "log-b", hex32("a2"))
		r.compared()
		r.reads(session)
		isSlow(t, r, func() State { return r.stores(session, "two") }, nil)
	})
	for name, notes := range map[string]func(State, *stores.Session){
		"it notes the rights of its list":          func(at State, record *stores.Session) { record.ContextID = at.NewestList.ContextID },
		"it notes that no mail is given once more": func(_ State, record *stores.Session) { record.GivenAgain = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.stores(session, "one")
			r.reads(session)
			isSlow(t, r, func() State {
				at, _ := r.looks()
				other := list("two")
				other.ContextID = strings.Repeat("d", 64)
				at, err := r.Write(r.ctx(), r.store, at, Next{List: other, Kind: "list", Why: Change})
				require.NoError(t, err)
				return at
			}, notes)
		})
	}
}

func (r *rig) questions() func() int {
	r.t.Helper()
	watcher := testnats.Connect(r.t, r.conn.ConnectedUrl())
	r.t.Cleanup(watcher.Close)
	wire := make(chan *nats.Msg, 1000)
	_, err := watcher.ChanSubscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, wire)
	require.NoError(r.t, err)
	flush := func(conn *nats.Conn) { require.NoError(r.t, conn.FlushWithContext(r.ctx())) }
	flush(watcher)
	return func() int {
		r.t.Helper()
		flush(r.conn)
		flush(watcher)
		asked := 0
		for len(wire) != 0 {
			var get struct {
				Last string `json:"last_by_subj"`
			}
			require.NoError(r.t, json.Unmarshal((<-wire).Data, &get))
			if get.Last != "" {
				asked++
			}
		}
		return asked
	}
}

func TestTheLastEntryIsAskedForByTheRule(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stores("ses_a", "one")
	r.reads("ses_a")
	questions := r.questions()
	ask := Ask{AllSlices: true, Base: &mailrules.LogPosition{LogID: r.logID(), LogSeq: 9}, BaseWrite: hex32("ff")}

	unasked := func() {
		t.Helper()
		_, err := r.Settle(r.ctx(), r.store, "ses_a", ask)
		requireAgain(t, err)
		require.Zero(t, questions())
	}
	r.duty(stores.Compared{LogID: "log-old." + hex32("1"), RecordsID: "records-a"}, stores.Compared{})
	unasked()
	r.uncopied()
	unasked()
	_, _, gaps := r.recordOf("ses_a")
	require.Empty(t, gaps)

	r.compared()
	got, err := r.Settle(r.ctx(), r.store, "ses_none", ask)
	require.NoError(t, err)
	require.False(t, aListCounts(got))
	require.True(t, got.BaseLost)
	require.Zero(t, questions())

	func() {
		defer taken(r.Keeper.others.last)()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		_, err := r.Settle(ctx, r.store, "ses_a", ask)
		require.True(t, requireAgain(t, err).Crowded)
		require.Zero(t, questions())
	}()
	goesOn, release := allTaken(r.Keeper.signIns.turns), taken(r.Keeper.signIns.last)
	r.clock.Advance(groupFor)
	got, err = r.Settle(r.ctx(), r.store, "ses_a", ask)
	goesOn()
	release()
	require.NoError(t, err)
	require.True(t, got.BaseLost)
	require.Equal(t, *ask.Base, got.Mark.Above)
	require.Equal(t, 1, questions())

	t.Run("the holder may ask without a number", func(t *testing.T) {
		at := r.stores("ses_b", "one")
		r.delete(at.CopyAt.Key)
		r.duty(stores.Compared{}, stores.Compared{LogID: r.logID(), RecordsID: "records-a", LogLast: r.last()})
		r.places(r.last())
		questions()
		require.NoError(t, r.Compare(r.ctx(), r.store, "ses_b"))
		require.Equal(t, 1, questions())
		_, copied := r.copyOf("ses_b")
		require.Equal(t, at.Newest.WriteID, copied.Newest.Write)
	})
}

func taken(places ...chan struct{}) (release func()) {
	for _, each := range places {
		for range cap(each) {
			each <- struct{}{}
		}
	}
	return func() {
		for _, each := range places {
			for range cap(each) {
				<-each
			}
		}
	}
}

func (r *rig) delete(key string) {
	r.t.Helper()
	at, err := r.store.ReadRecord(r.ctx(), key)
	require.NoError(r.t, err)
	got, err := r.store.DeleteRecord(r.ctx(), time.Second, at, false)
	require.NoError(r.t, err)
	require.Equal(r.t, stores.Stored, got.Operation)
}

func TestAPassedOverListIsWrittenOnceAnHour(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stores("ses_a", "one")
	r.reads("ses_a")
	passed := r.stores("ses_a", "one", "two")
	r.places(r.last())
	r.heard.take()
	settle := func(entries int) State {
		t.Helper()
		got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, passed.Newest.WriteID, got.Newest.WriteID)
		require.Len(t, r.entries("ses_a"), entries)
		return got
	}
	settle(2)
	cases, _, _ := r.heard.take()
	require.Contains(t, cases, ListPassedOver)
	_, _, gaps := r.recordOf("ses_a")
	require.Empty(t, gaps)

	far := mailrules.LogPosition{LogID: r.logID(), LogSeq: 5_000_000}
	_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true, Base: &far, BaseWrite: hex32("ff"), Start: true})
	require.NoError(t, err)
	require.Len(t, r.entries("ses_a"), 2)
	_, _, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	r.confirms("ses_a")

	r.clock.Advance(passedOverFor + time.Minute)
	got := settle(3)
	require.Greater(t, got.Newest.Number, passed.Newest.Number)
	require.Equal(t, r.clock.Now().UnixMilli(), r.loggedAt("ses_a"), "the log has taken the list again")
	_, _, gaps = r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	r.places(r.last())
	r.clock.StepWall(-passedOverFor)
	settle(3)
}

func TestAForeignOlderEntryIsWrittenOverWithAnAlarm(t *testing.T) {
	t.Parallel()
	for _, reading := range []struct {
		name   string
		behind uint64
	}{
		{"fan-out has passed the list", 0},
		{"fan-out passes the list between the readings of its place and of its row", 2},
	} {
		t.Run(reading.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.stores("ses_a", "one")
			newest := r.stores("ses_a", "two")
			entry := listentry.Entry{Write: hex32("77"), Count: 1, WriteBefore: newest.Newest.WriteID, Before: newest.Newest.Number, List: list("foreign")}
			header, body, err := listentry.Encode(entry)
			require.NoError(t, err)
			_, err = r.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + "ses_a", Data: body, Header: header})
			require.NoError(t, err)
			r.reads("ses_a")
			r.places(r.last() - reading.behind)
			r.heard.take()
			got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
			require.NoError(t, err)
			require.Equal(t, newest.Newest.WriteID, got.Newest.WriteID)
			require.Equal(t, r.last(), got.Newest.Number)
			cases, _, _ := r.heard.take()
			require.Contains(t, cases, ListForeign)
			_, _, gaps := r.recordOf("ses_a")
			require.Len(t, gaps, 1)
			at, _, err := r.store.ReadComparison(r.ctx())
			require.NoError(t, err)
			require.Nil(t, at.Value.Data, "the log still has the list, and all lists are to be compared")
		})
	}
}

func TestACallWithoutAPlaceOfEachSliceWaits(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	key, err := native.FanoutPlaceKey(0)
	require.NoError(t, err)
	session := "ses_a"
	for i := 0; topology.FanoutSliceOf(session) == 0; i++ {
		session = fmt.Sprintf("ses_a%d", i)
	}
	r.put(fanoutSubject+key, []byte(`{"log_id":"log-old.`+hex32("1")+`","log_seq":"0","mailbox_id":"`+r.mailID()+`","mailbox_seq":"0","named_seq":"0","empty_at":"0"}`))
	_, err = r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
	requireAgain(t, err)
	r.places(0)
	_, err = r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
	require.NoError(t, err)
}
