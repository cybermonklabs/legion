//go:build natslive

package lists

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestAWritingIsFinishedByWhoeverMeetsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, stop := range []struct {
		name    string
		session string
		lost    string
		pass    int
		landed  int
	}{
		{"after the copy has it", "ses_a", native.SessionListPrefix + "ses_a", 0, 1},
		{"after the log has it", "ses_b", recordsSubject + "list.ses_b", 1, 2},
	} {
		t.Run(stop.name, func(t *testing.T) {
			before := r.stores(stop.session, "one")
			first := r.losing(stop.lost, stop.pass)
			_, err := first.Write(r.short(), first.store, before, Next{List: list("two"), Kind: "list", Why: Change})
			requireAgain(t, err)
			require.Len(t, r.entries(stop.session), stop.landed)
			_, copied := r.copyOf(stop.session)
			require.NotNil(t, copied.Writing)
			begun := copied.Writing.Write

			second := r.replica(r.cluster.URL())
			for _, ask := range []Ask{{}, {AllSlices: true}} {
				_, err = second.Settle(r.ctx(), second.store, stop.session, ask)
				requireAgain(t, err)
			}
			require.Len(t, r.entries(stop.session), stop.landed)

			r.clock.Advance(WriterHas)
			got, err := second.Settle(r.ctx(), second.store, stop.session, Ask{AllSlices: true})
			require.NoError(t, err)
			require.Equal(t, begun, got.Newest.WriteID)
			require.Equal(t, []string{"two"}, got.NewestList.Topics)
			require.Equal(t, uint64(2), got.Newest.Count)
			require.Nil(t, got.Copy.Writing)
			require.Equal(t, before.Newest.WriteID, got.Copy.Before.Write)
			entries := r.entries(stop.session)
			require.Len(t, entries, 2)
			require.Equal(t, entries[1].seq, got.Newest.Number)
			require.Equal(t, before.Newest.WriteID, entries[1].WriteBefore)
			taken := r.clock.Now().UnixMilli()
			if stop.landed == 2 {
				taken = r.takenAt(got.Newest.Number)
			}
			require.Equal(t, taken, r.loggedAt(stop.session))

			_, err = r.Write(r.ctx(), r.store, before, Next{List: list("late"), Kind: "list", Why: Change})
			require.ErrorIs(t, err, ErrChanged)
			require.Len(t, r.entries(stop.session), 2)
			_, _, gaps := r.recordOf(stop.session)
			require.Empty(t, gaps)
		})
	}
	t.Run("after the copy has its number", func(t *testing.T) {
		stored := r.stores("ses_c", "one")
		second := r.replica(r.cluster.URL())
		got, err := second.Settle(r.ctx(), second.store, "ses_c", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, stored.Newest, got.Newest)
		require.Equal(t, stored.CopyAt.Value.Seq, got.CopyAt.Value.Seq)
		require.Len(t, r.entries("ses_c"), 1)
	})
	t.Run("the first writer comes back and has stored it", func(t *testing.T) {
		before := r.stores("ses_d", "one")
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], native.SessionListPrefix+"ses_d")
		first := r.replica(relay.URL())
		release := make(chan struct{})
		relay.HoldNext(release)
		_, err := first.Write(r.short(), first.store, before, Next{List: list("two"), Kind: "list", Why: Change})
		requireAgain(t, err)
		r.clock.Advance(WriterHas)
		got, err := r.Settle(r.ctx(), r.store, "ses_d", Ask{AllSlices: true})
		require.NoError(t, err)
		close(release)
		again, err := first.Settle(r.ctx(), first.store, "ses_d", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, got.Newest, again.Newest)
		require.Len(t, r.entries("ses_d"), 2)
	})
	t.Run("a renewal holds up only who needs more than to read", func(t *testing.T) {
		before := r.stores("ses_e", "one")
		first := r.losing(native.SessionListPrefix+"ses_e", 0)
		_, err := first.Write(r.short(), first.store, before, Next{List: before.NewestList, Kind: "list", Why: Renewal})
		requireAgain(t, err)
		got, err := r.Settle(r.ctx(), r.store, "ses_e", Ask{})
		require.NoError(t, err)
		require.Equal(t, before.Newest, got.Newest)
		require.NotNil(t, got.Copy.Writing)
		_, err = r.Write(r.ctx(), r.store, got, Next{List: list("two"), Kind: "list", Why: Change})
		requireAgain(t, err)
		_, err = r.Settle(r.ctx(), r.store, "ses_e", Ask{AllSlices: true})
		requireAgain(t, err)
	})
	t.Run("a first list has all four identities before it", func(t *testing.T) {
		at, err := r.Settle(r.ctx(), r.store, "ses_f", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Zero(t, at.RecordAt.Value.Seq)
		first := r.losing(recordsSubject+"list.ses_f", 0)
		_, err = first.Write(r.short(), first.store, at, Next{List: list("one"), Kind: "list", Why: Change})
		requireAgain(t, err)
		_, record, gaps := r.recordOf("ses_f")
		require.Equal(t, []string{r.mailID(), r.logID(), "records-a", "fanout-a"}, []string{record.MailboxID, record.LogID, record.RecordsID, record.FanoutID})
		require.Empty(t, gaps)
	})
}

func TestACallFinishesTheWritingInItsHandAfterTheRecordChanged(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	finishes := func(t *testing.T, before State, call func(s service) (State, error)) {
		t.Helper()
		session := before.Session
		network := testnats.StartProxy(t, r.cluster.URLs()[0])
		slow := r.replica(network.URL())
		last := network.Withhold(recordsSubject+"session."+session, "")
		type answer struct {
			at  State
			err error
		}
		answered := make(chan answer, 1)
		go func() {
			at, err := call(slow)
			answered <- answer{at, err}
		}()
		testwait.Receive(t, "the call to come to its last step", last.Held())
		_, err := r.Note(r.ctx(), r.store, before, movesTo(3))
		require.NoError(t, err)
		require.Len(t, r.entries(session), 2)
		r.reads(session)
		last.Release()

		got := testwait.Receive(t, "the call", answered)
		require.NoError(t, got.err)
		entries := r.entries(session)
		require.Len(t, entries, 2)
		require.Equal(t, entries[1].seq, got.at.Newest.Number)
		require.Equal(t, []string{"two"}, got.at.NewestList.Topics)
		_, copied := r.copyOf(session)
		require.Nil(t, copied.Writing)
		require.Equal(t, entries[1].Write, copied.Newest.Write)
		_, record, gaps := r.recordOf(session)
		require.Equal(t, uint64(3), record.Place.Seq)
		require.Empty(t, gaps)
		cases, _, _ := slow.heard.take()
		require.Empty(t, cases)
	}
	next := Next{List: list("two"), Kind: "list", Why: Change}
	t.Run("it began the writing", func(t *testing.T) {
		before, ctx := r.stores("ses_a", "one"), r.ctx()
		finishes(t, before, func(s service) (State, error) { return s.Write(ctx, s.store, before, next) })
	})
	t.Run("it has taken the writing up", func(t *testing.T) {
		before, ctx := r.stores("ses_b", "one"), r.ctx()
		first := r.losing(native.SessionListPrefix+"ses_b", 0)
		_, err := first.Write(r.short(), first.store, before, next)
		requireAgain(t, err)
		r.clock.Advance(WriterHas)
		finishes(t, before, func(s service) (State, error) {
			return s.Settle(ctx, s.store, "ses_b", Ask{AllSlices: true})
		})
	})
}

func TestASlowCallLeavesARecordThatIsNewerThanItsCopy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	given := fmt.Sprintf(`{"mailbox_id":%q,"next":1,"to":2,"since":1,"given_at":2}`, r.mailID())
	goesOn := func(t *testing.T, session string, meanwhile func(State) State) error {
		t.Helper()
		before, err := r.HandOver(r.ctx(), r.store, r.stores(session, "one"), "ses_z")
		require.NoError(t, err)
		network := testnats.StartProxy(t, r.cluster.URLs()[0])
		slow, ctx := r.replica(network.URL()), r.ctx()
		last := network.Withhold(recordsSubject+"session."+session, "")
		answered := make(chan error, 1)
		go func() {
			_, err := slow.Write(ctx, slow.store, before, Next{List: list("two"), Kind: "list", Why: Change})
			answered <- err
		}()
		testwait.Receive(t, "the call to come to its last step", last.Held())
		_, err = r.Note(r.ctx(), r.store, before, movesTo(3))
		require.NoError(t, err)
		copied := network.Withhold("", recordsSubject+"list."+session)
		last.Release()
		testwait.Receive(t, "the call to read the copy again", copied.Held())
		recorded := network.Withhold("", recordsSubject+"session."+session)
		copied.Release()
		testwait.Receive(t, "the call to read the record after it", recorded.Held())

		r.clock.Advance(WriterHas)
		at, err := r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, []string{"two"}, at.NewestList.Topics)
		_, err = r.Note(r.ctx(), r.store, meanwhile(at), func(record *stores.Session) error {
			record.GivenAgain = json.RawMessage(given)
			return nil
		})
		require.NoError(t, err)
		recorded.Release()

		err = testwait.Receive(t, "the call", answered)
		cases, _, _ := slow.heard.take()
		require.Empty(t, cases)
		_, record, _ := r.recordOf(session)
		require.Equal(t, given, string(record.GivenAgain))
		return err
	}
	t.Run("somebody else has finished its list", func(t *testing.T) {
		require.NoError(t, goesOn(t, "ses_a", func(at State) State { return at }))
	})
	t.Run("a newer list stands over it", func(t *testing.T) {
		require.ErrorIs(t, goesOn(t, "ses_b", func(at State) State {
			at, err := r.Write(r.ctx(), r.store, at, Next{List: list("three"), Kind: "list", Why: Change})
			require.NoError(t, err)
			return at
		}), ErrChanged)
	})
}

func TestAListThatSomebodyElseFinishesNamesTheGapOfItsLoss(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stores("ses_a", "one")
	base := mailrules.LogPosition{LogID: r.logID(), LogSeq: r.last() + 1}
	marked, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true, Base: &base, BaseWrite: hex32("ff")})
	require.NoError(t, err)
	require.NotNil(t, marked.Mark)
	r.confirms("ses_a")
	r.others(1)
	before, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)

	network := testnats.StartProxy(t, r.cluster.URLs()[0])
	slow, ctx := r.replica(network.URL()), r.ctx()
	last := network.Withhold(recordsSubject+"session.ses_a", "")
	type answer struct {
		at  State
		err error
	}
	answered := make(chan answer, 1)
	go func() {
		at, err := slow.Write(ctx, slow.store, before, Next{List: list("one", "two"), Kind: "list", Why: Change, Base: &base})
		answered <- answer{at, err}
	}()
	testwait.Receive(t, "the call to come to its last step", last.Held())
	r.clock.Advance(WriterHas)
	_, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	_, _, gaps := r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	last.Release()

	got := testwait.Receive(t, "the call", answered)
	require.NoError(t, got.err)
	require.Nil(t, got.at.Mark)
	require.NotNil(t, got.at.Gap, "the list ends the mark, and its answer tells no loss")
	require.Equal(t, gaps[0].ID, got.at.Gap.ID)
}

func TestAListThatLandsWhileASessionIsReadIsNoLoss(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	before := r.stores("ses_a", "one")
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET.KV_"+topology.SessionRecordsBucket)
	slow := r.replica(relay.URL())
	release := make(chan struct{})
	relay.HoldNext(release)
	type answer struct {
		at  State
		err error
	}
	settled := make(chan answer, 1)
	go func() {
		at, err := slow.Settle(r.ctx(), slow.store, "ses_a", Ask{AllSlices: true})
		settled <- answer{at, err}
	}()
	testwait.Until(t, "the reading to come to the copy", func() (int, bool) { n := relay.Sent(); return n, n == 1 })
	r.others(3)
	second, err := r.Write(r.ctx(), r.store, before, Next{List: list("two"), Kind: "list", Why: Change})
	require.NoError(t, err)
	close(release)
	got := testwait.Receive(t, "the reading", settled)
	require.NoError(t, got.err)
	require.Equal(t, second.Newest, got.at.Newest)

	third, err := slow.Write(r.ctx(), slow.store, got.at, Next{List: list("three"), Kind: "list", Why: Change})
	require.NoError(t, err)
	_, err = slow.Write(r.ctx(), slow.store, third, Next{List: list("four"), Kind: "list", Why: Change})
	require.NoError(t, err)
	require.Len(t, r.entries("ses_a"), 4)
	cases, _, _ := slow.heard.take()
	require.Empty(t, cases)
	_, _, gaps := r.recordOf("ses_a")
	require.Empty(t, gaps)
}

func TestARefusalAloneTellsNoLoss(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	t.Run("the write had landed", func(t *testing.T) {
		before := r.stores("ses_a", "one")
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], native.SessionListPrefix+"ses_a")
		first := r.replica(relay.URL())
		release := make(chan struct{})
		relay.HoldNext(release)
		_, err := first.Write(r.short(), first.store, before, Next{List: list("two"), Kind: "list", Why: Change})
		requireAgain(t, err)
		require.Len(t, r.entries("ses_a"), 1)
		close(release)
		testwait.Until(t, "the held list to land", func() (int, bool) { n := len(r.entries("ses_a")); return n, n == 2 })
		r.clock.Advance(WriterHas)
		got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, []string{"two"}, got.NewestList.Topics)
		require.Len(t, r.entries("ses_a"), 2)
		_, _, gaps := r.recordOf("ses_a")
		require.Empty(t, gaps)
	})
	t.Run("another list was first", func(t *testing.T) {
		before := r.stores("ses_b", "one")
		r.stores("ses_b", "two")
		_, err := r.Write(r.ctx(), r.store, before, Next{List: list("three"), Kind: "list", Why: Change})
		require.ErrorIs(t, err, ErrChanged)
		require.Len(t, r.entries("ses_b"), 2)
		_, _, gaps := r.recordOf("ses_b")
		require.Empty(t, gaps)
	})
	t.Run("there was no answer", func(t *testing.T) {
		before := r.stores("ses_c", "one")
		first := r.losing(native.SessionListPrefix+"ses_c", 0)
		_, err := first.Write(r.short(), first.store, before, Next{List: list("two"), Kind: "list", Why: Change})
		requireAgain(t, err)
		_, copied := r.copyOf("ses_c")
		require.NotNil(t, copied.Writing)
		require.Equal(t, before.Newest.WriteID, copied.Newest.Write)
		_, _, gaps := r.recordOf("ses_c")
		require.Empty(t, gaps)
	})
	t.Run("the log lacks the list before, and names no other", func(t *testing.T) {
		before := r.stores("ses_d", "one")
		r.reads("ses_d")
		require.NoError(t, r.js.DeleteMsg(bus.Stream, before.Newest.Number))
		_, err := r.Write(r.ctx(), r.store, before, Next{List: list("two"), Kind: "list", Why: Change})
		require.ErrorIs(t, err, ErrChanged)
		entries := r.entries("ses_d")
		require.Len(t, entries, 1)
		require.Equal(t, before.Newest.WriteID, entries[0].Write)
		got, err := r.Settle(r.ctx(), r.store, "ses_d", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, before.Newest.WriteID, got.Newest.WriteID)
		require.Equal(t, entries[0].seq, got.Newest.Number)
		_, _, gaps := r.recordOf("ses_d")
		require.Len(t, gaps, 1)
		require.True(t, gaps[0].OpenStart)
	})
	t.Run("the log names an older one", func(t *testing.T) {
		r.stores("ses_e", "one")
		before := r.stores("ses_e", "two")
		r.reads("ses_e")
		require.NoError(t, r.js.DeleteMsg(bus.Stream, before.Newest.Number))
		_, err := r.Write(r.ctx(), r.store, before, Next{List: list("three"), Kind: "list", Why: Change})
		require.ErrorIs(t, err, ErrChanged)
		entries := r.entries("ses_e")
		require.Len(t, entries, 2)
		require.Equal(t, before.Newest.WriteID, entries[1].Write)
		require.Equal(t, entries[0].seq, entries[1].Before)
		require.Equal(t, entries[0].Write, entries[1].WriteBefore)
		_, _, gaps := r.recordOf("ses_e")
		require.Len(t, gaps, 1)
	})
}

func TestAFullLogLeavesTheListInForce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	before := r.stores("ses_a", "one")
	r.limit(int64(r.last()))
	_, err := r.Write(r.ctx(), r.store, before, Next{List: list("two"), Kind: "list", Why: Change})
	require.Equal(t, "the log is full", requireAgain(t, err).Why)
	got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Equal(t, before.Newest, got.Newest)
	require.Nil(t, got.Copy.Writing)

	first := r.losing(native.SessionListPrefix+"ses_a", 0)
	_, err = first.Write(r.short(), first.store, got, Next{List: list("two"), Kind: "list", Why: Change})
	requireAgain(t, err)
	r.clock.Advance(WriterHas)
	_, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	requireAgain(t, err)
	_, copied := r.copyOf("ses_a")
	require.NotNil(t, copied.Writing)
	require.NotNil(t, copied.Writing.TakenUp)
	r.limit(-1)
	r.clock.Advance(WriterHas)
	got, err = r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Equal(t, []string{"two"}, got.NewestList.Topics)
	require.Len(t, r.entries("ses_a"), 2)
	_, _, gaps := r.recordOf("ses_a")
	require.Empty(t, gaps)
}

func TestAListThatTheLogLacksGoesBackAboveItsNumber(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.others(2)
	old := r.stores("ses_a", "one")
	r.reads("ses_a")
	r.others(2)
	lost := r.stores("ses_a", "one", "two")
	require.Equal(t, uint64(6), lost.Newest.Number)
	r.loses(5, "log-a", "")
	r.places(6)
	require.Equal(t, uint64(5), r.last())

	var told string
	for i := range 10 {
		_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		requireAgain(t, err)
		require.Len(t, r.entries("ses_a"), 1)
		_, _, gaps := r.recordOf("ses_a")
		require.Len(t, gaps, 1)
		if i == 0 {
			told = gaps[0].ID
		}
		require.Equal(t, told, gaps[0].ID)
		require.True(t, gaps[0].OpenStart)
		_, copied := r.copyOf("ses_a")
		require.True(t, copied.Writing.Noted)
		require.Nil(t, copied.Writing.TakenUp)
		r.clock.Advance(WriterHas + time.Second)
	}
	cases, _, _ := r.heard.take()
	require.Contains(t, cases, NumberWentBack)
	at, _, err := r.store.ReadComparison(r.ctx())
	require.NoError(t, err)
	require.NotNil(t, at.Value.Data)

	r.others(1)
	got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Equal(t, uint64(7), got.Newest.Number)
	require.Equal(t, lost.Newest.WriteID, got.Newest.WriteID)
	require.Equal(t, lost.Newest.Count, got.Newest.Count)
	require.Zero(t, got.Newest.FirstNumber)
	entries := r.entries("ses_a")
	require.Len(t, entries, 2)
	require.Equal(t, old.Newest.WriteID, entries[1].WriteBefore)
	require.Equal(t, old.Newest.Number, entries[1].Before)
	_, _, gaps := r.recordOf("ses_a")
	require.Len(t, gaps, 1)
	require.Equal(t, told, gaps[0].ID)

	late, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true, Base: position(lost), BaseWrite: lost.Newest.WriteID})
	require.NoError(t, err)
	require.True(t, late.BaseLost)
	require.True(t, aListCounts(late))
}

func TestALossThatATakeoverFindsConcernsAllLists(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	stopsIn := func(session string) State {
		t.Helper()
		before := r.stores(session, "one")
		first := r.losing(native.SessionListPrefix+session, 0)
		_, err := first.Write(r.short(), first.store, before, Next{List: before.NewestList, Kind: "list", Why: Renewal})
		requireAgain(t, err)
		r.clock.Advance(WriterHas)
		return before
	}
	stopsIn("ses_a")
	_, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	at, _, err := r.store.ReadComparison(r.ctx())
	require.NoError(t, err)
	require.Nil(t, at.Value.Data, "nothing is lost")

	lost := stopsIn("ses_b")
	r.others(1)
	require.NoError(t, r.js.DeleteMsg(bus.Stream, lost.Newest.Number))
	r.row("ses_b", 0, "")
	r.places(r.last())
	got, err := r.Settle(r.ctx(), r.store, "ses_b", Ask{AllSlices: true})
	require.NoError(t, err)
	require.Equal(t, lost.NewestList.ListID, got.NewestList.ListID)
	require.Greater(t, got.Newest.Number, lost.Newest.Number)
	_, _, gaps := r.recordOf("ses_b")
	require.Len(t, gaps, 1)
	_, asked, err := r.store.ReadComparison(r.ctx())
	require.NoError(t, err)
	require.Equal(t, "ses_b", asked.Session)
	require.Equal(t, lost.Newest.Number, asked.ListSeq)
}

func TestALossThatTheComparisonFindsConcernsAllLists(t *testing.T) {
	t.Parallel()
	for _, takeover := range []bool{false, true} {
		t.Run(fmt.Sprintf("takeover=%t", takeover), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			lost := r.stores("ses_a", "one")
			if takeover {
				first := r.losing(native.SessionListPrefix+"ses_a", 0)
				_, err := first.Write(r.short(), first.store, lost, Next{List: lost.NewestList, Kind: "list", Why: Renewal})
				requireAgain(t, err)
				r.clock.Advance(WriterHas)
			}
			r.others(1)
			require.NoError(t, r.js.DeleteMsg(bus.Stream, lost.Newest.Number))
			r.row("ses_a", 0, "")
			r.places(r.last())
			require.NoError(t, r.Compare(r.ctx(), r.store, "ses_a"))
			_, _, gaps := r.recordOf("ses_a")
			require.Len(t, gaps, 1)
			_, asked, err := r.store.ReadComparison(r.ctx())
			require.NoError(t, err)
			require.Equal(t, "ses_a", asked.Session, "the sessions that the run has passed are not compared again")
			require.Equal(t, lost.Newest.Number, asked.ListSeq)
		})
	}
}

func TestALossAsksForARunThatIsStillToCome(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	const request = recordsSubject + "compare.lists"
	lost := map[string]uint64{}
	for _, session := range []string{"ses_a", "ses_b", "ses_c"} {
		lost[session] = r.stores(session, "one").Newest.Number
	}
	r.others(1)
	for session, seq := range lost {
		require.NoError(t, r.js.DeleteMsg(bus.Stream, seq))
		r.row(session, 0, "")
	}
	r.places(r.last())
	begun := func() uint64 {
		t.Helper()
		now := r.clock.Now().UnixMilli()
		body, err := stores.EncodeComparison(stores.Comparison{Session: "ses_x", ListSeq: 1, Since: 1, Begun: &now})
		require.NoError(t, err)
		return r.put(request, body)
	}
	finds := func(by service, session string) (stores.Record, stores.Comparison) {
		t.Helper()
		got, err := by.Settle(r.ctx(), by.store, session, Ask{AllSlices: true})
		require.NoError(t, err)
		require.Greater(t, got.Newest.Number, lost[session])
		at, asked, err := r.store.ReadComparison(r.ctx())
		require.NoError(t, err)
		return at, asked
	}

	of := begun()
	first, asked := finds(r.service, "ses_a")
	require.Greater(t, first.Value.Seq, of, "the run that has begun can have passed what is lost now")
	require.Equal(t, "ses_a", asked.Session)
	require.Equal(t, lost["ses_a"], asked.ListSeq)
	require.Nil(t, asked.Begun)
	next, _ := finds(r.service, "ses_b")
	require.Equal(t, first.Value.Seq, next.Value.Seq, "each loss writes a request of its own for one run")

	of = begun()
	network := testnats.StartProxy(t, r.cluster.URLs()[0])
	slow := r.replica(network.URL())
	held := network.Withhold(request, "")
	deleted := make(chan error, 1)
	ctx := r.ctx()
	go func() {
		select {
		case <-held.Held():
			deleted <- kvpublish.Delete(ctx, r.admin, request, of)
		case <-ctx.Done():
			deleted <- ctx.Err()
		}
		held.Release()
	}()
	_, asked = finds(slow, "ses_c")
	require.NoError(t, testwait.Receive(t, "the run to delete the request that it has answered", deleted))
	require.Equal(t, "ses_c", asked.Session, "the run has deleted its request while the loss was found, and nobody asks for the next one")
	require.Nil(t, asked.Begun)
}

func TestAStopBeforeTheGapIsTold(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	t.Run("after all lists were asked to be compared", func(t *testing.T) {
		lost := r.stores("ses_e", "one")
		r.others(1)
		require.NoError(t, r.js.DeleteMsg(bus.Stream, lost.Newest.Number))
		r.row("ses_e", 0, "")
		r.places(r.last())
		first := r.losing(recordsSubject+"list.ses_e", 0)
		_, err := first.Settle(r.short(), first.store, "ses_e", Ask{AllSlices: true})
		requireAgain(t, err)
		_, copied := r.copyOf("ses_e")
		require.Nil(t, copied.Writing)
		_, _, gaps := r.recordOf("ses_e")
		require.Empty(t, gaps)
		at, asked, err := r.store.ReadComparison(r.ctx())
		require.NoError(t, err)
		require.Equal(t, "ses_e", asked.Session)
		require.Equal(t, lost.Newest.Number, asked.ListSeq)

		got, err := r.Settle(r.ctx(), r.store, "ses_e", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Equal(t, lost.Newest.WriteID, got.Newest.WriteID)
		_, _, gaps = r.recordOf("ses_e")
		require.Len(t, gaps, 1)
		still, _, err := r.store.ReadComparison(r.ctx())
		require.NoError(t, err)
		require.Equal(t, at.Value.Seq, still.Value.Seq)
	})
	for _, stop := range []struct {
		name    string
		session string
		lost    string
		pass    int
		gaps    int
		noted   bool
	}{
		{"after the copy says that the list goes back", "ses_a", recordsSubject + "session.ses_a", 0, 0, false},
		{"after the gap", "ses_b", recordsSubject + "list.ses_b", 1, 1, false},
		{"after the word that it is noted", "ses_c", native.SessionListPrefix + "ses_c", 0, 1, true},
		{"after the log has the list", "ses_d", recordsSubject + "list.ses_d", 2, 1, true},
	} {
		t.Run(stop.name, func(t *testing.T) {
			lost := r.stores(stop.session, "one")
			r.others(1)
			require.NoError(t, r.js.DeleteMsg(bus.Stream, lost.Newest.Number))
			r.row(stop.session, 0, "")
			r.places(r.last())
			first := r.losing(stop.lost, stop.pass)
			_, err := first.Settle(r.short(), first.store, stop.session, Ask{AllSlices: true})
			requireAgain(t, err)
			_, copied := r.copyOf(stop.session)
			require.Equal(t, string(Lost), copied.Writing.Why)
			require.Equal(t, stop.noted, copied.Writing.Noted)
			_, _, gaps := r.recordOf(stop.session)
			require.Len(t, gaps, stop.gaps)

			r.clock.Advance(WriterHas)
			got, err := r.Settle(r.ctx(), r.store, stop.session, Ask{AllSlices: true})
			require.NoError(t, err)
			require.Equal(t, lost.Newest.WriteID, got.Newest.WriteID)
			require.Greater(t, got.Newest.Number, lost.Newest.Number)
			require.Len(t, r.entries(stop.session), 1)
			_, _, gaps = r.recordOf(stop.session)
			require.Len(t, gaps, 1)
			require.True(t, gaps[0].OpenStart)
		})
	}
}
