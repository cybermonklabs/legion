//go:build natslive

package lists

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (r *rig) replaces(session string, names ...string) {
	r.t.Helper()
	value := stores.Replaced{Sessions: []stores.ReplacedName{}}
	for i, name := range names {
		value.Sessions = append(value.Sessions, stores.ReplacedName{Session: name, Since: int64(len(names) - i)})
	}
	body, err := stores.EncodeReplaced(value)
	require.NoError(r.t, err)
	r.put(recordsSubject+"replaced."+session, body)
}

func (r *rig) handsOver(session, to string) State {
	r.t.Helper()
	at, err := r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
	require.NoError(r.t, err)
	at, err = r.HandOver(r.ctx(), r.store, at, to)
	require.NoError(r.t, err)
	require.Equal(r.t, "handover", at.Newest.Kind)
	return at
}

func (r *rig) settlesAfter(s service, session string, wait time.Duration) (State, error) {
	r.t.Helper()
	_, err := s.Settle(r.ctx(), s.store, session, Ask{AllSlices: true})
	requireAgain(r.t, err)
	r.clock.Advance(wait)
	return s.Settle(r.short(), s.store, session, Ask{AllSlices: true})
}

func (r *rig) wayOf(session string) ([]Link, mailrules.ChainEnd) {
	r.t.Helper()
	from, err := r.Finished(r.ctx(), r.store, session, nil)
	require.NoError(r.t, err)
	way, end, err := r.Way(r.ctx(), r.store, from.State)
	require.NoError(r.t, err)
	return way, end
}

func (r *rig) unfinished(session string) []string {
	r.t.Helper()
	_, record, _ := r.recordOf(session)
	return record.Unfinished
}

func (r *rig) version(session string) uint64 {
	r.t.Helper()
	at, _, _ := r.recordOf(session)
	return at.Value.Seq
}

func TestANameIsWrittenAlsoWhereItStands(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first, err := r.Reopen(r.ctx(), r.store, r.stores("ses_e", "one"), []string{"ses_s", "ses_a", "ses_e"})
	require.NoError(t, err)
	require.Equal(t, []string{"ses_s", "ses_a"}, r.unfinished("ses_e"))
	again, err := r.Reopen(r.ctx(), r.store, first, []string{"ses_a"})
	require.NoError(t, err)
	require.Greater(t, again.RecordAt.Value.Seq, first.RecordAt.Value.Seq)
	require.Equal(t, r.version("ses_e"), again.RecordAt.Value.Seq)
	require.Equal(t, first.Record, again.Record)

	_, err = r.Note(r.ctx(), r.store, first, func(record *stores.Session) error {
		record.Unfinished = nil
		return nil
	})
	require.ErrorIs(t, err, ErrChanged)
	require.Equal(t, []string{"ses_s", "ses_a"}, r.unfinished("ses_e"))
}

func TestALostHandoverGoesBackAsWhatItWas(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(1)
	covered := r.stores("ses_s", "one")
	r.stores("ses_e", "two")
	r.reads("ses_s", "ses_e")
	gone := r.handsOver("ses_s", "ses_e")
	require.Equal(t, uint64(4), gone.Newest.Number)
	same := func(got State) {
		t.Helper()
		require.Equal(t, gone.Newest.WriteID, got.Newest.WriteID)
		require.Equal(t, "handover", got.Newest.Kind)
		require.Equal(t, "ses_e", got.NewestList.Handover.To)
		require.Equal(t, gone.NewestList.Handover.Since, got.NewestList.Handover.Since)
		require.Equal(t, covered.Newest.WriteID, got.NewestList.Handover.OfWrite)
		require.Equal(t, []string{"one"}, got.NewestList.Topics)
		require.Equal(t, r.last(), got.Newest.Number)
	}

	t.Run("another message has its number", func(t *testing.T) {
		r.loses(3, "log-a", "")
		r.places(4)
		_, err := r.Settle(r.ctx(), r.store, "ses_s", Ask{AllSlices: true})
		requireAgain(t, err)
		require.Len(t, r.entries("ses_s"), 1)
		way, _ := r.wayOf("ses_s")
		require.True(t, way[0].Lost)
		require.Equal(t, []string{"ses_s"}, r.unfinished("ses_e"))

		r.others(1)
		r.clock.Advance(WriterHas)
		got, err := r.Settle(r.ctx(), r.store, "ses_s", Ask{AllSlices: true})
		require.NoError(t, err)
		same(got)
		require.Zero(t, got.Newest.FirstNumber)
		require.Equal(t, covered.Newest.Number, got.Newest.OfList)
		gone = got
	})
	t.Run("a new log that still has its first number", func(t *testing.T) {
		first := gone.Newest.Number
		r.clock.Advance(24 * time.Hour)
		renewed, err := r.Renew(r.ctx(), r.store, "ses_s", as(Attendance{Present: true}), true)
		require.NoError(t, err)
		require.Equal(t, Outcome{Did: HandedOver, LogTook: true}, renewed)
		gone, err = r.Settle(r.ctx(), r.store, "ses_s", Ask{AllSlices: true})
		require.NoError(t, err)
		r.reads("ses_s", "ses_e")
		r.loses(r.last()-1, "log-b", hex32("a2"))
		r.compared()
		r.places(r.last())
		got, err := r.Settle(r.ctx(), r.store, "ses_s", Ask{AllSlices: true})
		require.NoError(t, err)
		same(got)
		require.Equal(t, first, got.Newest.FirstNumber)
		require.Zero(t, got.Newest.OfList)
		gone = got
	})
	t.Run("a new log that lacks its first number", func(t *testing.T) {
		r.reads("ses_s", "ses_e")
		r.loses(3, "log-c", hex32("a3"))
		r.compared()
		r.places(3)
		r.others(4)
		got, err := r.Settle(r.ctx(), r.store, "ses_s", Ask{AllSlices: true})
		require.NoError(t, err)
		same(got)
		require.Zero(t, got.Newest.FirstNumber)
		require.Zero(t, got.Newest.OfList)
		gone = got
	})
	t.Run("nothing stands at its number", func(t *testing.T) {
		r.others(1)
		require.NoError(t, r.js.DeleteMsg(bus.Stream, gone.Newest.Number))
		r.places(r.last())
		before := len(r.entries("ses_s"))
		_, err := r.settlesAfter(r.service, "ses_s", missingFor-time.Second)
		requireAgain(t, err)
		require.Len(t, r.entries("ses_s"), before)
		r.clock.Advance(time.Second)
		got, err := r.Settle(r.ctx(), r.store, "ses_s", Ask{AllSlices: true})
		require.NoError(t, err)
		same(got)
		require.Equal(t, gone.Newest.Number, got.Newest.FirstNumber)
	})
}

func TestALostHandoverOpensTheMailboxesBehindIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, stop := range []struct {
		name   string
		id     string
		lost   func(b, c string) string
		pass   int
		opened bool
		noted  bool
		landed bool
	}{
		{"after the copy says that it goes back", "1", func(b, _ string) string { return recordsSubject + "session." + b }, 0, false, false, false},
		{"after its own gap", "2", func(_, c string) string { return recordsSubject + "session." + c }, 0, false, false, false},
		{"after the names", "3", func(b, _ string) string { return recordsSubject + "list." + b }, 1, true, false, false},
		{"after the word that they stand", "4", func(b, _ string) string { return native.SessionListPrefix + b }, 0, true, true, false},
		{"after the log has it", "5", func(b, _ string) string { return recordsSubject + "list." + b }, 3, true, true, true},
	} {
		t.Run(stop.name, func(t *testing.T) {
			a, b, c := "ses_a"+stop.id, "ses_b"+stop.id, "ses_c"+stop.id
			for _, session := range []string{a, b, c} {
				r.stores(session, "one")
			}
			r.handsOver(a, b)
			r.replaces(b, a)
			r.reads(a, b, c)
			gone := r.handsOver(b, c)
			r.replaces(c, b, a)
			require.Empty(t, r.unfinished(c))
			r.others(1)
			require.NoError(t, r.js.DeleteMsg(bus.Stream, gone.Newest.Number))
			r.places(r.last())

			stopped := r.losing(stop.lost(b, c), stop.pass)
			_, err := r.settlesAfter(stopped, b, missingFor)
			requireAgain(t, err)
			_, copied := r.copyOf(b)
			require.Equal(t, string(Lost), copied.Writing.Why)
			require.Equal(t, stop.noted, copied.Writing.Noted)
			require.Equal(t, stop.landed, len(r.entries(b)) == 2)
			require.Empty(t, r.unfinished(b))
			if stop.opened {
				require.ElementsMatch(t, []string{a, b}, r.unfinished(c))
			} else {
				require.Empty(t, r.unfinished(c))
			}
			for _, session := range []string{a, b} {
				way, end := r.wayOf(session)
				require.Equal(t, c, end.End)
				require.True(t, slices.ContainsFunc(way, func(link Link) bool { return link.Lost }), "the mailbox of %s counts as finished", session)
			}

			opened := r.version(c)
			r.clock.Advance(WriterHas)
			got, err := r.settlesAfterAll(b)
			require.NoError(t, err)
			require.Equal(t, gone.Newest.WriteID, got.Newest.WriteID)
			require.Equal(t, gone.Newest.Number, got.Newest.FirstNumber)
			require.Len(t, r.entries(b), 2)
			require.ElementsMatch(t, []string{a, b}, r.unfinished(c))
			require.Equal(t, stop.noted, opened == r.version(c))
			_, _, gaps := r.recordOf(b)
			require.Len(t, gaps, 1)
			for _, session := range []string{a, b} {
				way, end := r.wayOf(session)
				require.Equal(t, c, end.End)
				require.Contains(t, end.Places, got.Newest.Number)
				require.False(t, slices.ContainsFunc(way, func(link Link) bool { return link.Lost }))
			}
		})
	}
}

func (r *rig) settlesAfterAll(session string) (State, error) {
	r.t.Helper()
	got, err := r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
	if err == nil {
		return got, nil
	}
	requireAgain(r.t, err)
	r.clock.Advance(missingFor)
	return r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
}

func TestAHeartbeatFromBeforeALostHandoverIsRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stores("ses_s", "one")
	r.stores("ses_e", "two")
	r.reads("ses_s", "ses_e")
	gone := r.handsOver("ses_s", "ses_e")
	at, err := r.Settle(r.ctx(), r.store, "ses_e", Ask{AllSlices: true})
	require.NoError(t, err)
	_, err = r.Reopen(r.ctx(), r.store, at, []string{"ses_s"})
	require.NoError(t, err)
	r.others(1)
	require.NoError(t, r.js.DeleteMsg(bus.Stream, gone.Newest.Number))
	r.places(r.last())

	heartbeat, err := r.Finished(r.ctx(), r.store, "ses_e", nil)
	require.NoError(t, err)
	_, err = r.settlesAfter(r.service, "ses_s", missingFor)
	require.NoError(t, err)
	_, err = r.Note(r.ctx(), r.store, heartbeat.State, func(record *stores.Session) error {
		record.Unfinished = nil
		return nil
	})
	require.ErrorIs(t, err, ErrChanged)
	require.Equal(t, []string{"ses_s"}, r.unfinished("ses_e"))
}

func TestAnOlderHandoverGoesBackFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
		r.stores(session, "one")
	}
	kept := r.last()
	r.handsOver("ses_a", "ses_b")
	r.replaces("ses_b", "ses_a")
	r.handsOver("ses_b", "ses_c")
	r.replaces("ses_c", "ses_b", "ses_a")
	r.reads("ses_a", "ses_b", "ses_c")
	r.loses(kept, "log-b", hex32("a2"))
	r.compared()
	r.places(kept)

	newer, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Zero(t, newer.Newest.FirstNumber)
	entries := r.entries("ses_a")
	require.Len(t, entries, 2)
	require.Equal(t, "ses_b", entries[1].List.Handover.To)
	require.Less(t, entries[1].seq, newer.Newest.Number)
	_, end := r.wayOf("ses_a")
	require.Equal(t, "ses_c", end.End)
	require.ElementsMatch(t, []string{"ses_a", "ses_b"}, r.unfinished("ses_c"))
}

func TestABrokenWayIsMadeStraight(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, session := range []string{"ses_a", "ses_b", "ses_c", "ses_e", "ses_p", "ses_q", "ses_r", "ses_x", "ses_y", "ses_z"} {
		r.stores(session, "one")
	}
	r.handsOver("ses_a", "ses_b")
	r.replaces("ses_b", "ses_a")
	r.reads("ses_a", "ses_b", "ses_c", "ses_e", "ses_p", "ses_q", "ses_r", "ses_x", "ses_y", "ses_z")
	kept := r.last()
	first := r.handsOver("ses_b", "ses_c")
	r.handsOver("ses_p", "ses_q")
	r.handsOver("ses_x", "ses_y")
	r.loses(kept, "log-a", "")
	r.others(2)
	r.handsOver("ses_c", "ses_e")
	r.replaces("ses_e", "ses_c", "ses_b", "ses_a")
	r.handsOver("ses_q", "ses_r")
	r.replaces("ses_r", "ses_q", "ses_p")
	r.handsOver("ses_y", "ses_z")
	r.replaces("ses_z", "ses_y")
	r.places(r.last())

	got, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true})
	require.NoError(t, err)
	entries := r.entries("ses_b")
	require.Len(t, entries, 3)
	require.Equal(t, "ses_c", entries[1].List.Handover.To)
	require.Equal(t, entries[2].seq, got.Newest.Number)
	require.Equal(t, "ses_e", got.NewestList.Handover.To)
	require.Equal(t, first.NewestList.Handover.Since, got.NewestList.Handover.Since)
	require.Equal(t, first.NewestList.Handover.OfWrite, got.NewestList.Handover.OfWrite)
	for _, session := range []string{"ses_a", "ses_b"} {
		_, end := r.wayOf(session)
		require.Equal(t, "ses_e", end.End)
	}
	require.ElementsMatch(t, []string{"ses_a", "ses_b"}, r.unfinished("ses_e"))

	t.Run("nobody else's way is", func(t *testing.T) {
		got, err := r.Settle(r.ctx(), r.store, "ses_x", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, "ses_y", got.NewestList.Handover.To)
		require.Len(t, r.entries("ses_x"), 2)
		_, end := r.wayOf("ses_x")
		require.True(t, end.Nowhere)
	})
	t.Run("one that is being turned stays", func(t *testing.T) {
		at, err := r.Settle(r.ctx(), r.store, "ses_q", Ask{AllSlices: true})
		require.NoError(t, err)
		cut := r.losing(native.SessionListPrefix+"ses_q", 0)
		_, err = cut.Write(r.short(), cut.store, at, Next{List: list("one"), Kind: "list", Why: Change})
		requireAgain(t, err)
		got, err := r.Settle(r.ctx(), r.store, "ses_p", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, "ses_q", got.NewestList.Handover.To)
		require.Len(t, r.entries("ses_p"), 2)
	})
}

func TestAWayCountsOnlyWhereItsHandoversStoodTogether(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
		r.stores(session, "one")
	}
	r.handsOver("ses_a", "ses_b")
	r.handsOver("ses_b", "ses_c")
	from, err := r.Finished(r.ctx(), r.store, "ses_a", nil)
	require.NoError(t, err)
	network := testnats.StartProxy(t, r.cluster.URLs()[0])
	slow := r.replica(network.URL())
	held := network.Withhold("", "list.ses_c")
	answer := make(chan error, 1)
	go func() {
		_, _, err := slow.Way(r.ctx(), slow.store, from.State)
		answer <- err
	}()
	testwait.Receive(t, "the read of the last session on the way", held.Held())
	at, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true})
	require.NoError(t, err)
	_, err = r.Write(r.ctx(), r.store, at, Next{List: list("one"), Kind: "list", Why: Change})
	require.NoError(t, err)
	held.Release()
	err = testwait.Receive(t, "the way", answer)
	require.ErrorIs(t, err, ErrChanged)
	var again *TryAgain
	require.False(t, errors.As(err, &again), "the caller can read it anew at once")
}

func (r *rig) closesTheNamesOf(session string, names ...stores.ReplacedName) {
	r.t.Helper()
	closed := uint64(1)
	body, err := stores.EncodeReplaced(stores.Replaced{Sessions: append([]stores.ReplacedName{}, names...), ClosedAt: &closed})
	require.NoError(r.t, err)
	r.put(recordsSubject+"replaced."+session, body)
}

func (r *rig) namesBehind(session string) []string {
	r.t.Helper()
	_, held, err := r.store.ReadReplaced(r.ctx(), session)
	require.NoError(r.t, err)
	require.Nil(r.t, held.ClosedAt)
	var names []string
	for _, name := range held.Sessions {
		names = append(names, name.Session)
	}
	return names
}

func TestANameGoesToTheSessionThatReplacesItsReaderAtThatMoment(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stores("ses_a", "one")
	r.stores("ses_b", "two")
	r.stores("ses_c", "three")
	r.handsOver("ses_a", "ses_b")
	r.closesTheNamesOf("ses_b")
	requireAgain(t, r.NameAgain(r.ctx(), r.store, "ses_a"))
	r.handsOver("ses_b", "ses_c")
	require.NoError(t, r.NameAgain(r.ctx(), r.store, "ses_a"))
	require.Contains(t, r.namesBehind("ses_c"), "ses_a")
}

func TestANameOpensTheNamesThatABrokenOffHandoverClosed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.livesByItsClock()
	r.stores("ses_a", "one")
	r.stores("ses_b", "two")
	r.stores("ses_full", "three")
	r.handsOver("ses_a", "ses_b")
	r.closesTheNamesOf("ses_b")
	full := make([]stores.ReplacedName, mailrules.NamesMax)
	for i := range full {
		full[i] = stores.ReplacedName{Session: fmt.Sprintf("ses_%04d", i), Since: int64(len(full) - i)}
	}
	r.stores("ses_d", "four")
	r.handsOver("ses_d", "ses_full")
	r.closesTheNamesOf("ses_full", full...)
	r.passes(2 * time.Minute)
	require.NoError(t, r.NameAgain(r.ctx(), r.store, "ses_a"))
	require.Equal(t, []string{"ses_a"}, r.namesBehind("ses_b"))
	require.NoError(t, r.NameAgain(r.ctx(), r.store, "ses_d"))
	require.Equal(t, []string{"ses_d"}, r.unfinished("ses_full"), "full names stay closed")
}

func TestAHandoverLivesWhileItsReaderDoes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.livesByItsClock()
	seen := func(_ context.Context, session string) (Attendance, error) {
		if session == "ses_unread" {
			return Attendance{}, errors.New("the presence cannot be read")
		}
		return Attendance{Present: true}, nil
	}
	first := map[string]State{}
	for _, reader := range []string{"ses_present", "ses_unread"} {
		at, err := r.Settle(r.ctx(), r.store, reader, Ask{AllSlices: true})
		require.NoError(t, err)
		_, err = r.Write(r.ctx(), r.store, at, Next{List: list("one"), Kind: "list", Why: Change})
		require.NoError(t, err)
		r.stores("ses_to"+reader[3:], "two")
		first[reader] = r.handsOver("ses_to"+reader[3:], reader)
	}
	renews := func(reader string) Did {
		t.Helper()
		got, err := r.Renew(r.ctx(), r.store, "ses_to"+reader[3:], seen, true)
		require.NoError(t, err)
		return got.Did
	}
	names := func() uint64 {
		t.Helper()
		at, held, err := r.store.ReadReplaced(r.ctx(), "ses_to_present")
		require.NoError(t, err)
		require.Len(t, held.Sessions, 1)
		return at.Value.Seq
	}
	r.replaces("ses_to_present", "ses_behind")
	r.heard.take()
	stood := names()
	r.passes(23 * time.Hour)
	require.Empty(t, renews("ses_present"))
	require.Equal(t, stood, names(), "names that are not a day old")
	r.passes(time.Hour + time.Minute)
	for day := 1; day <= 5; day++ {
		for _, reader := range []string{"ses_present", "ses_unread"} {
			require.Equal(t, HandedOver, renews(reader), "%s on day %d", reader, day)
			_, copied := r.copyOf("ses_to" + reader[3:])
			require.Equal(t, first[reader].Newest.Number, copied.Newest.FirstSeq)
			require.Equal(t, first[reader].Newest.WriteID, copied.Newest.FirstWrite)
			require.Equal(t, r.last(), copied.Newest.Seq)
			var body map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(copied.Newest.List, &body))
			require.Equal(t, day < 3, body["topics"] != nil, "topics of %s on day %d", reader, day)
		}
		written := names()
		require.Greater(t, written, stood, "the names behind it live as long, day %d", day)
		stood = written
		cases, _, _ := r.heard.take()
		require.Empty(t, cases, "day %d", day)
		r.passes(24*time.Hour + time.Minute)
	}
}

func TestAHandoverIsWrittenWhileTheLastEntryOfItsReaderStands(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.livesByItsClock()
	const listed, ended, unknown = "ses_listed", "ses_ended", "ses_unknown"
	to := func(reader string) string { return "ses_to_" + reader[4:] }
	r.stores(listed, "one")
	r.stores(ended, "one")
	for _, reader := range []string{listed, ended, unknown} {
		r.stores(to(reader), "one")
		r.handsOver(to(reader), reader)
	}
	r.passes(2 * time.Hour)
	r.stores(listed, "two")
	at, err := r.Settle(r.ctx(), r.store, ended, Ask{AllSlices: true})
	require.NoError(t, err)
	_, err = r.Write(r.ctx(), r.store, at, Next{List: ownEnd(), Kind: "session_end", Why: Change})
	require.NoError(t, err)

	gone := as(Attendance{Last: r.clock.Now()})
	renews := func(after time.Duration, want Did) {
		t.Helper()
		r.passes(after)
		for _, reader := range []string{listed, ended} {
			got, err := r.Renew(r.ctx(), r.store, to(reader), gone, false)
			require.NoError(t, err)
			require.Equal(t, want, got.Did, reader)
		}
		got, err := r.Renew(r.ctx(), r.store, to(unknown), gone, false)
		require.NoError(t, err)
		require.Empty(t, got, "a reader without an entry")
	}
	renews(21*time.Hour+50*time.Minute, "")
	renews(20*time.Minute, HandedOver)
	renews(23*time.Hour+50*time.Minute, "")
	renews(20*time.Minute, HandedOver)
	for _, reader := range []string{listed, ended} {
		require.NoError(t, r.js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Subject: native.SessionListPrefix + reader}))
		r.delete("list." + reader)
	}
	renews(26*time.Hour, "")
	renews(24*time.Hour, "")
	cases, _, _ := r.heard.take()
	require.NotContains(t, cases, HandoverOld)
}

func TestALateHandoverIsFoundWhereItHasToStand(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const reader, nobody = "ses_reader", "ses_nobody"
	r.stores(reader, "one")
	rows := []struct {
		session, reader string
		seen            Attendance
		after           time.Duration
		did             Did
		cases           []Case
	}{
		{"ses_young", reader, Attendance{Present: true}, 47 * time.Hour, HandedOver, nil},
		{"ses_here", reader, Attendance{Present: true}, 49 * time.Hour, HandedOver, []Case{HandoverOld}},
		{"ses_left", reader, Attendance{Last: r.clock.Now()}, 49 * time.Hour, HandedOver, []Case{HandoverOld}},
		{"ses_over", nobody, Attendance{Last: r.clock.Now()}, 49 * time.Hour, "", nil},
	}
	for _, row := range rows {
		r.stores(row.session, "one")
		r.handsOver(row.session, row.reader)
	}
	began := r.clock.Now()
	r.clock.Set(began.Add(-49 * time.Hour))
	r.stores("ses_stuck", "one")
	r.handsOver("ses_stuck", reader)
	r.heard.take()
	for _, row := range rows {
		r.clock.Set(began.Add(row.after))
		got, err := r.Renew(r.ctx(), r.store, row.session, as(row.seen), false)
		require.NoError(t, err)
		require.Equal(t, row.did, got.Did, row.session)
		cases, _, _ := r.heard.take()
		require.ElementsMatch(t, row.cases, cases, row.session)
	}
	tries := func(want []Case) (Outcome, error) {
		t.Helper()
		got, err := r.Renew(r.ctx(), r.store, "ses_stuck", as(Attendance{Last: began}), false)
		cases, _, _ := r.heard.take()
		require.Equal(t, want, cases)
		return got, err
	}
	r.clock.Set(began)
	r.limit(int64(r.last()))
	for range 2 {
		got, err := tries([]Case{HandoverOld})
		require.ErrorIs(t, err, ErrLogTakesNothing)
		require.Empty(t, got)
	}
	r.limit(-1)
	got, err := tries([]Case{HandoverOld})
	require.NoError(t, err)
	require.Equal(t, Outcome{Did: HandedOver, LogTook: true}, got)
	got, err = tries(nil)
	require.NoError(t, err)
	require.Empty(t, got, "the log has taken it again")
}
