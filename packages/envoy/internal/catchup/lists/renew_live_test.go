//go:build natslive

package lists

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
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
	t.Run("a stop after the record leaves the names for the next renewal", func(t *testing.T) {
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

func TestTheReplacedNamesLiveAsLongAsTheList(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.livesByItsClock()
	number := func() uint64 {
		t.Helper()
		at, _, err := r.store.ReadReplaced(r.ctx(), "ses_a")
		require.NoError(t, err)
		require.JSONEq(t, `{"v":1,"sessions":[{"session":"ses_x","since":1}],"left_out":0}`, string(at.Value.Data))
		return at.Value.Seq
	}
	r.put(recordsSubject+"replaced.ses_a", []byte(`{"v":1,"sessions":[{"session":"ses_x","since":1}],"left_out":0}`))
	r.passes(23*time.Hour + 30*time.Minute)
	r.stores("ses_a", "one")
	here, gone := Attendance{Present: true}, Attendance{Last: r.clock.Now()}
	for _, step := range []struct {
		after    time.Duration
		seen     Attendance
		replaced bool
		wrote    bool
		what     string
	}{
		{20 * time.Minute, here, true, false, "not a day old, and older than the list"},
		{20 * time.Minute, here, false, false, "no pass has found them"},
		{0, here, true, true, "a day old, with a list that changes too often to be renewed"},
		{23*time.Hour + 50*time.Minute, gone, true, false, "not a day old, and the session is gone"},
		{20 * time.Minute, gone, true, true, "a day old, and younger than the list of a session that is gone"},
	} {
		before := number()
		r.passes(step.after)
		did, err := r.Renew(r.ctx(), r.store, "ses_a", as(step.seen), step.replaced)
		require.NoError(t, err)
		require.Equal(t, step.wrote, did == NamesKept, step.what)
		require.Len(t, r.entries("ses_a"), 1)
		require.Equal(t, step.wrote, number() > before, step.what)
	}
}

func TestTheReplacedNamesOutliveAnEnd(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.livesByItsClock()
	r.stores("ses_a", "one")
	r.replaces("ses_a", "ses_x")
	r.passes(5 * time.Hour)
	at, err := r.Settle(r.ctx(), r.store, "ses_a", Ask{AllSlices: true})
	require.NoError(t, err)
	_, err = r.Write(r.ctx(), r.store, at, Next{List: ownEnd(), Kind: "session_end", Why: Change})
	require.NoError(t, err)
	number := func() uint64 {
		t.Helper()
		at, _, err := r.store.ReadReplaced(r.ctx(), "ses_a")
		require.NoError(t, err)
		return at.Value.Seq
	}
	gone := as(Attendance{Last: r.clock.Now()})
	for _, step := range []struct {
		after time.Duration
		wrote bool
	}{{18*time.Hour + 50*time.Minute, false}, {20 * time.Minute, true}, {23*time.Hour + 50*time.Minute, false}, {20 * time.Minute, true}} {
		before := number()
		r.passes(step.after)
		did, err := r.Renew(r.ctx(), r.store, "ses_a", gone, true)
		require.NoError(t, err)
		require.Equal(t, step.wrote, did == NamesKept, step.after)
		require.Equal(t, step.wrote, number() > before, step.after)
	}
	require.Len(t, r.entries("ses_a"), 2, "the end itself is not renewed")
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
