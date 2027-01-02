//go:build natslive

package lists

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func as(seen Attendance) Seen {
	return func(context.Context, string) (Attendance, error) { return seen, nil }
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
	require.Equal(t, Outcome{Did: Renewed, LogTook: true}, renewed)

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
		renewal, err := stopped.Renew(r.short(), stopped.store, "ses_a", seen, true)
		requireAgain(t, err)
		require.NotErrorIs(t, err, ErrLogTakesNothing)
		require.Equal(t, Outcome{LogTook: true}, renewal)
		at, _, _ := r.recordOf("ses_a")
		require.Equal(t, after.Value, at.Value)
		names, _, err := r.store.ReadReplaced(r.ctx(), "ses_a")
		require.NoError(t, err)
		require.Equal(t, kept.Value, names.Value)
		r.clock.Advance(WriterHas)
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
		require.Equal(t, Outcome{Did: Renewed, LogTook: true}, renewed)
		at, _, _ := r.recordOf("ses_a")
		require.Greater(t, at.Value.Seq, after.Value.Seq)
		require.Equal(t, after.Value.Data, at.Value.Data)
		names, _, err := r.store.ReadReplaced(r.ctx(), "ses_a")
		require.NoError(t, err)
		require.Equal(t, kept.Value, names.Value)

		r.clock.Advance(7 * time.Hour)
		renewed, err = r.Renew(r.ctx(), r.store, "ses_a", seen, true)
		require.NoError(t, err)
		require.Equal(t, Outcome{Did: Renewed, LogTook: true}, renewed)
		names, _, err = r.store.ReadReplaced(r.ctx(), "ses_a")
		require.NoError(t, err)
		require.Greater(t, names.Value.Seq, kept.Value.Seq)
		require.Equal(t, kept.Value.Data, names.Value.Data)
	})
}

func TestARenewalFinishesAnEntryThatIsBeingWritten(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for session, seen := range map[string]Attendance{"ses_here": {Present: true}, "ses_gone": {Last: r.clock.Now().Add(-time.Hour)}} {
		t.Run(session, func(t *testing.T) {
			before := r.stores(session, "one")
			cut := r.losing(native.SessionListPrefix+session, 0)
			_, err := cut.Write(r.short(), cut.store, before, Next{List: before.NewestList, Kind: "list", Why: Renewal})
			requireAgain(t, err)
			_, copied := r.copyOf(session)
			require.NotNil(t, copied.Writing)

			got, err := r.Renew(r.ctx(), r.store, session, as(seen), false)
			requireAgain(t, err)
			require.False(t, got.LogTook)
			require.Len(t, r.entries(session), 1, "its writer has 5 seconds")
			r.clock.Advance(WriterHas)
			got, err = r.Renew(r.ctx(), r.store, session, as(seen), false)
			require.NoError(t, err)
			require.True(t, got.LogTook)
			entries := r.entries(session)
			require.Len(t, entries, 2)
			require.Equal(t, copied.Writing.Write, entries[1].Write)
			_, copied = r.copyOf(session)
			require.Nil(t, copied.Writing)
			require.Equal(t, entries[1].seq, copied.Newest.Seq)
		})
	}
}

func TestARenewalTellsWhetherTheLogTakesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	here := Attendance{Present: true}
	const logState, logNumber = "$JS.API.STREAM.INFO." + bus.Stream, "$JS.API.STREAM.MSG.GET." + bus.Stream
	type silence struct {
		name    string
		session string
		subject string
		pass    int
		nothing bool
	}
	silences := []silence{
		{"the log does not tell its state", "ses_state", logState, 0, true},
		{"the log does not tell its state before the write", "ses_before", logState, 1, true},
		{"the log does not tell its state at the write", "ses_at", logState, 2, true},
		{"the log does not answer the write", "ses_write", native.SessionListPrefix + "ses_write", 0, true},
		{"the log does not give a number", "ses_number", logNumber, 0, true},
		{"the log does not give the last entry of a list that is unfinished under the earlier log", "ses_unfinished", logNumber, 0, true},
		{"the store of the copies does not answer", "ses_copy", "$JS.API.STREAM.MSG.GET.KV_" + topology.SessionRecordsBucket, 0, false},
	}
	sessions := []string{"ses_full", "ses_large", "ses_wide", "ses_unread", "ses_overtaken", "ses_loss"}
	for _, row := range silences {
		sessions = append(sessions, row.session)
	}
	for _, session := range sessions {
		r.stores(session, "one")
	}
	at, err := r.Settle(r.ctx(), r.store, "ses_large", Ask{AllSlices: true})
	require.NoError(t, err)
	large := list("one")
	large.Scope = json.RawMessage(`{"filler":"` + strings.Repeat("x", 8<<10) + `"}`)
	_, err = r.Write(r.ctx(), r.store, at, Next{List: large, Kind: "list", Why: Change})
	require.NoError(t, err)
	r.reads(slices.DeleteFunc(slices.Clone(sessions), func(session string) bool { return session == "ses_number" })...)
	r.clock.Advance(7 * time.Hour)

	t.Run("a full log", func(t *testing.T) {
		r.limit(int64(r.last()))
		defer r.limit(-1)
		got, err := r.Renew(r.ctx(), r.store, "ses_full", as(here), false)
		require.ErrorIs(t, err, ErrLogTakesNothing)
		require.False(t, got.LogTook)
	})
	t.Run("an entry that is too large for the log", func(t *testing.T) {
		narrow := r.log
		narrow.MaxMsgSize = 4 << 10
		_, err := r.js.UpdateStream(&narrow)
		require.NoError(t, err)
		defer r.limit(-1)
		got, err := r.Renew(r.ctx(), r.store, "ses_large", as(here), false)
		requireAgain(t, err)
		require.ErrorContains(t, err, "nobody can say whether the log took the list")
		require.NotErrorIs(t, err, ErrLogTakesNothing)
		require.False(t, got.LogTook)
	})
	t.Run("a list that does not fit into its copy", func(t *testing.T) {
		at, copied := r.copyOf("ses_wide")
		body, err := stores.EncodeListCopy(copied)
		require.NoError(t, err)
		copied.Fields["later"] = json.RawMessage(`"` + strings.Repeat("x", 258_048-len(body)-64) + `"`)
		r.rewrites(at, copied)
		got, err := r.Renew(r.ctx(), r.store, "ses_wide", as(here), false)
		require.ErrorIs(t, err, stores.ErrRecordTooLarge)
		require.NotErrorIs(t, err, ErrLogTakesNothing)
		require.False(t, got.LogTook)
	})
	t.Run("a copy that nobody can read", func(t *testing.T) {
		r.put(recordsSubject+"list.ses_unread", []byte(`{"v":2}`))
		got, err := r.Renew(r.ctx(), r.store, "ses_unread", as(here), false)
		requireAgain(t, err)
		require.NotErrorIs(t, err, ErrLogTakesNothing)
		require.False(t, got.LogTook)
	})
	t.Run("another entry at the number", func(t *testing.T) {
		at, copied := r.copyOf("ses_overtaken")
		newer := r.stores("ses_overtaken", "two")
		r.rewrites(at, copied)
		got, err := r.Renew(r.ctx(), r.store, "ses_overtaken", as(here), false)
		require.ErrorIs(t, err, ErrChanged)
		require.NotErrorIs(t, err, ErrLogTakesNothing)
		require.False(t, got.LogTook)
		require.Len(t, r.entries("ses_overtaken"), 2)
		_, copied = r.copyOf("ses_overtaken")
		require.Equal(t, newer.Newest.Number, copied.Newest.Seq)
	})
	t.Run("fan-out does not give its part of the identity", func(t *testing.T) {
		key, err := native.FanoutLossKey(native.FanoutLossStoreLog)
		require.NoError(t, err)
		relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], "$JS.API.STREAM.MSG.GET.KV_"+native.FanoutBucket)
		cut := r.replica(relay.URL())
		relay.DropCarrying(key, 1000)
		got, err := cut.Renew(r.short(), cut.store, "ses_loss", as(here), false)
		requireAgain(t, err)
		require.ErrorIs(t, err, stores.ErrLossUnread)
		require.NotErrorIs(t, err, ErrLogTakesNothing)
		require.False(t, got.LogTook)
	})
	standing, unfinished := r.copyOf("ses_unfinished")
	unfinished.Writing = &stores.WritingList{
		LogID: "log-before." + hex32("a1"), Write: hex32("e1"), Count: unfinished.Newest.Count + 1, After: unfinished.Newest.Seq,
		WriteBefore: unfinished.Newest.Write, Why: string(Change), Above: unfinished.Newest.Seq, Since: 1, List: unfinished.Newest.List,
	}
	r.rewrites(standing, unfinished)
	type told struct {
		took bool
		err  error
	}
	answers := make([]chan told, len(silences))
	for i, row := range silences {
		cut, ctx, answer := r.losing(row.subject, row.pass), r.short(), make(chan told, 1)
		answers[i] = answer
		go func() {
			got, err := cut.Renew(ctx, cut.store, row.session, as(here), false)
			answer <- told{got.LogTook, err}
		}()
	}
	for i, row := range silences {
		t.Run(row.name, func(t *testing.T) {
			got := testwait.Receive(t, "the renewal", answers[i])
			requireAgain(t, got.err)
			require.False(t, got.took)
			if row.nothing {
				require.ErrorIs(t, got.err, ErrLogTakesNothing)
			} else {
				require.NotErrorIs(t, got.err, ErrLogTakesNothing)
			}
		})
	}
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
				got, err := r.Renew(r.ctx(), r.store, row.session, as(seen), step.replaced)
				require.NoError(t, err)
				require.Equal(t, step.wrote, got.Did == NamesKept, step.what)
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
				Outcome
				err error
			}
			renewals := make(chan renewal, 1)
			go func() {
				got, err := stopped.Renew(ctx, stopped.store, row.session, as(Attendance{Present: true}), true)
				renewals <- renewal{got, err}
			}()
			testwait.Until(t, "the renewal, or a read without an answer", func() (int, bool) {
				return relay.Sent(), relay.Sent() != 0 || len(renewals) != 0
			})
			r.clock.Advance(10 * time.Second)
			got := testwait.Receive(t, "the renewal", renewals)
			requireAgain(t, got.err)
			require.Equal(t, Outcome{Did: NamesKept}, got.Outcome)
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
		return renewed.Did == Renewed
	}
	for _, session := range []string{"ses_a", "ses_b", "ses_c", "ses_d"} {
		at, err := r.Settle(r.ctx(), r.store, session, Ask{AllSlices: true})
		require.NoError(t, err)
		_, err = r.Write(r.ctx(), r.store, at, Next{List: list("one"), Kind: "list", Why: Change})
		require.NoError(t, err)
	}
	base := mailrules.LogPosition{LogID: r.logID(), LogSeq: 50}
	_, err := r.Settle(r.ctx(), r.store, "ses_c", Ask{AllSlices: true, Base: &base, BaseWrite: hex32("ff")})
	require.NoError(t, err)
	require.False(t, renews("ses_c", gone))
	r.others(int(base.LogSeq - r.last()))
	r.clock.Advance(time.Minute + time.Second)
	require.True(t, renews("ses_c", gone), "the older list while the whole one is missing")

	r.clock.Advance(7 * time.Hour)
	require.False(t, renews("ses_a", gone), "a session that is gone")
	require.True(t, renews("ses_b", Attendance{Present: true}), "a session that is present")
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

func TestAFailedTryLeavesTheListAsOldAsItWas(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	renews := func(session string, seen Attendance) (bool, error) {
		got, err := r.Renew(r.ctx(), r.store, session, as(seen), false)
		return got.LogTook, err
	}
	refuses := func(session string, seen Attendance) {
		t.Helper()
		r.limit(int64(r.last()))
		for range 2 {
			_, err := renews(session, seen)
			require.ErrorContains(t, err, "the log is full")
		}
		r.limit(-1)
	}
	now := r.clock.Now()
	for _, row := range []struct {
		name    string
		session string
		age     time.Duration
		wanted  bool
		seen    Attendance
	}{
		{"a session that is present", "ses_here", 49 * time.Hour, false, Attendance{Present: true}},
		{"a session that has left", "ses_left", time.Hour, false, Attendance{Last: now.Add(-time.Minute)}},
		{"a session whose whole list is wanted", "ses_asked", 49 * time.Hour, true, Attendance{Last: now.Add(-50 * time.Hour)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r.clock.Set(now.Add(-row.age))
			r.stores(row.session, "one")
			taken := r.loggedAt(row.session)
			require.Equal(t, r.clock.Now().UnixMilli(), taken)
			if row.wanted {
				r.clock.Set(now.Add(-time.Minute))
				base := mailrules.LogPosition{LogID: r.logID(), LogSeq: r.last() + 1}
				got, err := r.Settle(r.ctx(), r.store, row.session, Ask{AllSlices: true, Base: &base, BaseWrite: hex32("ff")})
				require.NoError(t, err)
				require.NotNil(t, got.Mark)
				require.Equal(t, taken, r.loggedAt(row.session), "a mark makes an old list look new")
				r.others(1)
			}
			r.clock.Set(now)
			refuses(row.session, row.seen)
			require.Equal(t, taken, r.loggedAt(row.session))
			for _, want := range []bool{true, false} {
				renewed, err := renews(row.session, row.seen)
				require.NoError(t, err)
				require.Equal(t, want, renewed)
				require.Equal(t, now.UnixMilli(), r.loggedAt(row.session))
			}
		})
	}
	t.Run("a copy that does not say when the log took its list", func(t *testing.T) {
		r.stores("ses_unsaid", "one")
		at, copied := r.copyOf("ses_unsaid")
		copied.Newest.LoggedAt = 0
		r.rewrites(at, copied)
		at, copied = r.copyOf("ses_unsaid")
		require.Equal(t, at.Value.StoredAt.UnixMilli(), copied.Newest.LoggedAt)
		r.clock.Set(at.Value.StoredAt.Add(7 * time.Hour))
		refuses("ses_unsaid", Attendance{Present: true})
		require.Equal(t, at.Value.StoredAt.UnixMilli(), r.loggedAt("ses_unsaid"))
	})
}

func TestAnOldListThatCouldNotBeRenewedIsCounted(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	now := r.clock.Now()
	here := Attendance{Present: true}
	ages := func(session string, age time.Duration) {
		t.Helper()
		r.clock.Set(now.Add(-age))
		r.stores(session, "one")
		r.clock.Set(now)
	}
	counts := func(s service) []Case {
		cases, _, _ := s.heard.take()
		return cases
	}
	refused := func(t *testing.T, session string, seen Attendance) []Case {
		t.Helper()
		r.limit(int64(r.last()))
		defer r.limit(-1)
		_, err := r.Renew(r.ctx(), r.store, session, as(seen), false)
		require.ErrorContains(t, err, "maximum messages exceeded")
		return counts(r.service)
	}
	opens := func(t *testing.T, session string) {
		t.Helper()
		ages(session, 50*time.Hour)
		cut := r.losing(native.SessionListPrefix+session, 0)
		ctx, stop := context.WithCancel(r.ctx())
		defer stop()
		ended := make(chan error, 1)
		go func() {
			_, err := cut.Renew(ctx, cut.store, session, as(here), false)
			ended <- err
		}()
		testwait.Until(t, "the list to be on its way", func() (*stores.WritingList, bool) {
			_, copied := r.copyOf(session)
			return copied.Writing, copied.Writing != nil
		})
		stop()
		require.ErrorIs(t, testwait.Receive(t, "the renewal", ended), context.Canceled)
		r.clock.Advance(WriterHas)
	}
	for _, row := range []struct {
		name    string
		session string
		age     time.Duration
		seen    Attendance
		want    []Case
	}{
		{"7 hours", "ses_young", 7 * time.Hour, here, nil},
		{"48 hours", "ses_two_days", 48 * time.Hour, here, nil},
		{"more than 48 hours", "ses_older", 48*time.Hour + time.Millisecond, here, []Case{ListOld}},
		{"49 hours, and the session has left", "ses_left", 49 * time.Hour, Attendance{Last: now.Add(-time.Minute)}, []Case{ListOld}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ages(row.session, row.age)
			for range 2 {
				require.Equal(t, row.want, refused(t, row.session, row.seen))
			}
			renewed, err := r.Renew(r.ctx(), r.store, row.session, as(row.seen), false)
			require.NoError(t, err)
			require.True(t, renewed.LogTook)
			r.clock.Advance(47 * time.Hour)
			require.Empty(t, refused(t, row.session, here), "the log has taken the list again")
		})
	}
	t.Run("a log that takes the list", func(t *testing.T) {
		ages("ses_back", 50*time.Hour)
		renewed, err := r.Renew(r.ctx(), r.store, "ses_back", as(here), false)
		require.NoError(t, err)
		require.True(t, renewed.LogTook)
		require.Empty(t, counts(r.service))
	})
	t.Run("the open writing of a list that nobody needs", func(t *testing.T) {
		opens(t, "ses_gone")
		require.Empty(t, refused(t, "ses_gone", Attendance{Last: now.Add(-51 * time.Hour)}))
	})
	t.Run("a heartbeat takes the writing up between two passes", func(t *testing.T) {
		opens(t, "ses_open")
		require.Equal(t, []Case{ListOld}, refused(t, "ses_open", here))
		r.clock.Advance(WriterHas)
		r.limit(int64(r.last()))
		_, err := r.Settle(r.ctx(), r.store, "ses_open", Ask{})
		r.limit(-1)
		requireAgain(t, err)
		_, copied := r.copyOf("ses_open")
		require.Equal(t, r.clock.Now().UnixMilli(), *copied.Writing.TakenUp)
		_, err = r.Renew(r.ctx(), r.store, "ses_open", as(here), false)
		require.ErrorIs(t, err, ErrBeingWritten)
		require.Empty(t, counts(r.service))
		r.clock.Advance(WriterHas)
		require.Equal(t, []Case{ListOld}, refused(t, "ses_open", here))
	})
	t.Run("a log that does not even tell its state", func(t *testing.T) {
		ages("ses_silent", 49*time.Hour)
		silent := r.losing("$JS.API.STREAM.INFO."+bus.Stream, 0)
		_, err := silent.Renew(r.short(), silent.store, "ses_silent", as(here), false)
		requireAgain(t, err)
		require.Equal(t, []Case{ListOld}, counts(silent))
	})
	t.Run("a log that takes the list before its record fails", func(t *testing.T) {
		ages("ses_unnoted", 49*time.Hour)
		cut := r.losing(recordsSubject+"session.ses_unnoted", 0)
		got, err := cut.Renew(r.short(), cut.store, "ses_unnoted", as(here), false)
		requireAgain(t, err)
		require.True(t, got.LogTook)
		require.Empty(t, counts(cut))
	})
	for _, row := range []struct {
		name      string
		session   string
		held      string
		meanwhile func(at stores.Record, copied stores.ListCopy, stop context.CancelFunc)
		want      error
	}{
		{"somebody else is first", "ses_overtaken", recordsSubject + "list.ses_overtaken", func(at stores.Record, copied stores.ListCopy, _ context.CancelFunc) {
			r.rewrites(at, copied)
		}, ErrChanged},
		{"somebody else takes the writing up", "ses_taken_up", native.SessionListPrefix + "ses_taken_up", func(at stores.Record, copied stores.ListCopy, _ context.CancelFunc) {
			taken := r.clock.Now().UnixMilli()
			copied.Writing.TakenUp = &taken
			r.rewrites(at, copied)
		}, ErrBeingWritten},
		{"a new login cuts the pass", "ses_cut", "$JS.API.STREAM.INFO." + bus.Stream, func(_ stores.Record, _ stores.ListCopy, stop context.CancelFunc) {
			stop()
		}, context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			ages(row.session, 49*time.Hour)
			relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[0], row.held)
			slow := r.replica(relay.URL())
			release := make(chan struct{})
			relay.HoldNext(release)
			ctx, stop := context.WithCancel(r.ctx())
			defer stop()
			ended := make(chan error, 1)
			go func() {
				_, err := slow.Renew(ctx, slow.store, row.session, as(here), false)
				ended <- err
			}()
			testwait.Until(t, "the renewal to be held", func() (int, bool) { n := relay.Sent(); return n, n == 1 })
			at, copied := r.copyOf(row.session)
			row.meanwhile(at, copied, stop)
			close(release)
			require.ErrorIs(t, testwait.Receive(t, "the renewal", ended), row.want)
			require.Empty(t, counts(slow))
		})
	}
}
