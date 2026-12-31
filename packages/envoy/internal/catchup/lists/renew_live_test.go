//go:build natslive

package lists

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func as(seen Attendance) Seen {
	return func(context.Context, string) (Attendance, error) { return seen, nil }
}

func (r *rig) suspends(session string, body []byte) {
	r.t.Helper()
	complete, err := native.EncodeComplete(native.Complete{Store: "marks-a"})
	require.NoError(r.t, err)
	key, err := native.CompleteKey(marksOwner)
	require.NoError(r.t, err)
	r.put("$KV."+native.MarksBucket+"."+key, complete)
	key, err = native.MarkKey(marksOwner, session)
	require.NoError(r.t, err)
	if body == nil {
		body, err = native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: hex32("e1"), At: time.Unix(1798525300, 0).UTC(), Host: "host-a", Title: "suspended"})
		require.NoError(r.t, err)
	}
	r.put("$KV."+native.MarksBucket+"."+key, body)
}

func TestARenewalKeepsTheNameOfTheList(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	first := r.stores("ses_a", "one")
	names := []byte(`{"v":1,"sessions":[{"session":"ses_x","since":1}],"left_out":0}`)
	r.put(recordsSubject+"replaced.ses_a", names)
	recordAt, before, _ := r.recordOf("ses_a")
	replacedAt, _, err := r.store.ReadReplaced(r.ctx(), "ses_a")
	require.NoError(t, err)

	r.clock.Advance(6*time.Hour - 5*time.Minute)
	seen := as(Attendance{Present: true})
	renewed, err := r.Renew(r.ctx(), r.store, "ses_a", seen, true)
	require.NoError(t, err)
	require.Empty(t, renewed)
	require.Len(t, r.entries("ses_a"), 1)
	r.clock.Advance(10 * time.Minute)
	renewed, err = r.Renew(r.ctx(), r.store, "ses_a", seen, true)
	require.NoError(t, err)
	require.Equal(t, Renewed, renewed)

	got, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true, Base: position(first), BaseWrite: first.Newest.WriteID})
	require.NoError(t, err)
	require.True(t, aListCounts(got))
	require.False(t, got.BaseLost)
	require.Greater(t, got.Newest.Number, first.Newest.Number)
	require.Equal(t, first.Newest.Number, got.Newest.FirstNumber)
	require.Equal(t, first.Newest.WriteID, got.Newest.FirstWrite)
	require.Equal(t, first.NewestList.ListID, got.NewestList.ListID)
	require.Equal(t, first.NewestList.Topics, got.NewestList.Topics)
	require.False(t, got.NewestList.SignIn)
	require.Nil(t, got.Gap)
	require.Equal(t, first.Newest.WriteID, got.Copy.Newest.FirstWrite)

	after, record, gaps := r.recordOf("ses_a")
	require.Greater(t, after.Value.Seq, recordAt.Value.Seq)
	require.Equal(t, before.Place, record.Place)
	require.Empty(t, gaps)
	kept, _, err := r.store.ReadReplaced(r.ctx(), "ses_a")
	require.NoError(t, err)
	require.Equal(t, replacedAt.Value, kept.Value, "names that are not a day old")
	_, did, _ := r.heard.take()
	require.Contains(t, did, Renewed)

	t.Run("a stop at the record leaves the list on its way", func(t *testing.T) {
		r.clock.Advance(7 * time.Hour)
		stopped := r.losing(recordsSubject+"session.ses_a", 0)
		renewed, err := stopped.Renew(r.short(), stopped.store, "ses_a", seen, true)
		requireAgain(t, err)
		require.Empty(t, renewed)
		at, _, _ := r.recordOf("ses_a")
		require.Equal(t, after.Value, at.Value)
		names, _, err := r.store.ReadReplaced(r.ctx(), "ses_a")
		require.NoError(t, err)
		require.Equal(t, kept.Value, names.Value)
		r.clock.Advance(writerHas)
		again, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
		require.NoError(t, err)
		require.Greater(t, again.Newest.Number, got.Newest.Number)
		require.Equal(t, first.Newest.Number, again.Newest.FirstNumber)
	})
	t.Run("names that cannot be written wait for the next renewal, and the list does not", func(t *testing.T) {
		r.clock.Advance(11 * time.Hour)
		stopped := r.losing(recordsSubject+"replaced.ses_a", 0)
		renewed, err := stopped.Renew(r.short(), stopped.store, "ses_a", seen, true)
		requireAgain(t, err)
		require.Equal(t, Renewed, renewed)
		at, _, _ := r.recordOf("ses_a")
		require.Greater(t, at.Value.Seq, after.Value.Seq)
		require.Equal(t, after.Value.Data, at.Value.Data)
		names, _, err := r.store.ReadReplaced(r.ctx(), "ses_a")
		require.NoError(t, err)
		require.Equal(t, kept.Value, names.Value)

		r.clock.Advance(7 * time.Hour)
		renewed, err = r.Renew(r.ctx(), r.store, "ses_a", seen, true)
		require.NoError(t, err)
		require.Equal(t, Renewed, renewed)
		names, _, err = r.store.ReadReplaced(r.ctx(), "ses_a")
		require.NoError(t, err)
		require.Greater(t, names.Value.Seq, kept.Value.Seq)
		require.Equal(t, kept.Value.Data, names.Value.Data)
	})
}

func TestTheReplacedNamesAreWrittenOnceADay(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.livesByItsClock()
	const names = `{"v":1,"sessions":[{"session":"ses_x","since":1}],"left_out":0}`
	number := func(session string) uint64 {
		t.Helper()
		at, _, err := r.store.ReadReplaced(r.ctx(), session)
		require.NoError(t, err)
		require.JSONEq(t, names, string(at.Value.Data))
		return at.Value.Seq
	}
	type step struct {
		after    time.Duration
		here     bool
		replaced bool
		wrote    bool
		what     string
	}
	for _, row := range []struct {
		session string
		older   time.Duration
		ends    bool
		steps   []step
	}{
		{"ses_list", 23*time.Hour + 30*time.Minute, false, []step{
			{20 * time.Minute, true, true, false, "not a day old, and older than the list"},
			{20 * time.Minute, true, false, false, "no pass has found them"},
			{0, true, true, true, "a day old, with a list that changes too often to be renewed"},
			{23*time.Hour + 50*time.Minute, false, true, false, "not a day old, and the session is gone"},
			{20 * time.Minute, false, true, true, "a day old, and younger than the list of a session that is gone"},
		}},
		{"ses_end", 5 * time.Hour, true, []step{
			{18*time.Hour + 50*time.Minute, false, true, false, "not a day old, and older than the end"},
			{20 * time.Minute, false, true, true, "a day old, and older than the end"},
			{23*time.Hour + 50*time.Minute, false, true, false, "not a day old, and younger than the end"},
			{20 * time.Minute, false, true, true, "a day old, and younger than the end"},
		}},
	} {
		t.Run(row.session, func(t *testing.T) {
			r.put(recordsSubject+"replaced."+row.session, []byte(names))
			r.passes(row.older)
			r.stores(row.session, "one")
			if row.ends {
				at, err := r.Settle(r.ctx(), r.store, row.session, Ask{AllSlices: true})
				require.NoError(t, err)
				_, err = r.Write(r.ctx(), r.store, at, Next{List: ownEnd(), Kind: "session_end", Why: Change})
				require.NoError(t, err)
			}
			entries, left := len(r.entries(row.session)), r.clock.Now()
			for _, step := range row.steps {
				seen := Attendance{Last: left}
				if step.here {
					seen = Attendance{Present: true}
				}
				before := number(row.session)
				r.passes(step.after)
				did, err := r.Renew(r.ctx(), r.store, row.session, as(seen), step.replaced)
				require.NoError(t, err)
				require.Equal(t, step.wrote, did == NamesKept, step.what)
				require.Equal(t, step.wrote, number(row.session) > before, step.what)
				require.Len(t, r.entries(row.session), entries, "the last entry is not renewed")
			}
		})
	}
}

func TestTheReplacedNamesOutliveAnEntryThatCannotBeRenewed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, row := range []struct {
		name, session, stream string
		breaks                func(session string)
	}{
		{"fan-out's values give no answer", "ses_a", "KV_" + native.FanoutBucket, func(string) {}},
		{"the copy of the list is not readable", "ses_b", "unused", func(session string) { r.put(recordsSubject+"list."+session, []byte(`{"v":2}`)) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			r.stores(row.session, "one")
			r.replaces(row.session, "ses_x")
			before, _, err := r.store.ReadReplaced(r.ctx(), row.session)
			require.NoError(t, err)
			row.breaks(row.session)
			r.clock.Advance(25 * time.Hour)
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET."+row.stream)
			stopped := r.replica(relay.URL())
			relay.Arm(1000)

			ctx, cancel := clock.WithShownTimeout(r.clock, r.ctx(), 10*time.Second)
			defer cancel()
			type renewal struct {
				did Did
				err error
			}
			renewals := make(chan renewal, 1)
			go func() {
				did, err := stopped.Renew(ctx, stopped.store, row.session, as(Attendance{Present: true}), true)
				renewals <- renewal{did, err}
			}()
			testwait.Until(t, "the renewal, or a read without an answer", func() (int, bool) {
				return relay.Sent(), relay.Sent() != 0 || len(renewals) != 0
			})
			r.clock.Advance(10 * time.Second)
			got := testwait.Receive(t, "the renewal", renewals)
			requireAgain(t, got.err)
			require.Equal(t, NamesKept, got.did)
			after, _, err := r.store.ReadReplaced(r.ctx(), row.session)
			require.NoError(t, err)
			require.Greater(t, after.Value.Seq, before.Value.Seq)
			require.Equal(t, before.Value.Data, after.Value.Data)
			require.Len(t, r.entries(row.session), 1)
		})
	}
}

func TestAListIsRenewedForWhoeverStillNeedsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	gone := Attendance{Last: r.clock.Now().Add(-time.Hour)}
	renews := func(session string, seen Attendance) bool {
		t.Helper()
		renewed, err := r.Renew(r.ctx(), r.store, session, as(seen), false)
		require.NoError(t, err)
		return renewed == Renewed
	}
	for _, session := range []string{"ses_a", "ses_b", "ses_c", "ses_d"} {
		at, err := r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
		require.NoError(t, err)
		owned := list("one")
		if session == "ses_b" {
			owned.Owner = marksOwner
		}
		_, err = r.Write(r.ctx(), r.store, at, Next{List: owned, Kind: "list", Why: Change})
		require.NoError(t, err)
	}
	r.suspends("ses_b", nil)
	base := mailrules.LogPosition{LogID: r.logID(), LogSeq: 50}
	_, err := r.Settle(r.ctx(), r.store, "ses_c", Ask{AllSlices: true, Base: &base, BaseWrite: hex32("ff")})
	require.NoError(t, err)
	require.False(t, renews("ses_c", gone))
	r.others(int(base.LogSeq - r.last()))
	r.clock.Advance(time.Minute + time.Second)
	require.True(t, renews("ses_c", gone), "the older list while the whole one is missing")

	r.clock.Advance(7 * time.Hour)
	require.False(t, renews("ses_a", gone), "a session that is gone")
	require.True(t, renews("ses_b", gone), "a session whose agent is suspended")
	left := Attendance{Last: r.clock.Now().Add(-time.Minute)}
	require.True(t, renews("ses_a", left), "once after the session has left")
	require.False(t, renews("ses_none", left), "a session without a list")

	at, err := r.Settle(r.ctx(), r.store, "ses_d", Ask{AllSlices: true})
	require.NoError(t, err)
	_, err = r.Write(r.ctx(), r.store, at, Next{List: ownEnd(), Kind: "session_end", Why: Change})
	require.NoError(t, err)
	r.clock.Advance(7 * time.Hour)
	require.False(t, renews("ses_d", Attendance{Present: true}), "an end")
}
