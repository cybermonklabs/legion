package catchup

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/calls"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type owedWatch struct {
	*owed
	t    *testing.T
	now  time.Time
	mail native.HeartbeatMail
}

const watched = "ses_a"

func startOwedWatch(t *testing.T) *owedWatch {
	return &owedWatch{owed: newOwed(), t: t, now: time.Unix(1_800_000_000, 0), mail: native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: "m1", Newest: map[string]uint64{watched: 9},
	}}
}

func (w *owedWatch) beats(has uint64) *owedLook {
	w.t.Helper()
	return w.hears(watched, &native.HeartbeatMailRequest{MailboxID: "m1", AtHost: map[string]uint64{watched: has}}, w.mail, w.now)
}

func (w *owedWatch) looksNot(has uint64, want time.Duration) {
	w.t.Helper()
	require.Nil(w.t, w.beats(has))
	require.Equal(w.t, want, w.oldest(w.now))
}

func (w *owedWatch) ends(at *owedLook, found *calls.Owed, err error) (say bool) {
	w.t.Helper()
	require.NotNil(w.t, at, "no look is due")
	<-w.places
	return w.saw(watched, at, found, err, w.now) != nil
}

func (w *owedWatch) looks(found *calls.Owed, err error, want time.Duration) (say bool) {
	w.t.Helper()
	say = w.ends(w.beats(5), found, err)
	require.Equal(w.t, want, w.oldest(w.now))
	return say
}

func TestAnOwedCopyCountsAtTheSecondLook(t *testing.T) {
	w := startOwedWatch(t)
	stored := w.now.Add(-10 * time.Minute)
	passes := func(d time.Duration) (age time.Duration) {
		w.now = w.now.Add(d)
		return w.now.Sub(stored)
	}
	waits := func(behind uint64) *calls.Owed {
		return &calls.Owed{Mailbox: watched, Behind: behind, Seq: behind + 1, StoredAt: stored}
	}

	w.looksNot(5, 0)
	passes(59 * time.Second)
	w.looksNot(5, 0)
	counted := passes(time.Second)
	w.looks(waits(5), nil, counted)
	passes(59 * time.Second)
	w.looksNot(5, counted)
	passes(time.Second)
	require.Equal(t, counted, w.oldest(w.now), "the value grows without a look")
	w.looks(waits(7), nil, 0)
	require.False(t, w.counts(passes(time.Minute), waits(7)), "14 minutes are no line of the log")

	counted = w.now.Sub(stored)
	passes(time.Minute)
	w.looks(nil, errors.New("a store is away"), counted)
	w.mail.State = native.HeartbeatMailStateUnknown
	passes(4 * time.Minute)
	w.looksNot(5, counted)
	w.mail.State = native.HeartbeatMailStateKnown
	require.True(t, w.counts(passes(4*time.Minute), waits(7)), "a session of which it heard in time is still known")
	for range 9 {
		require.False(t, w.counts(passes(time.Minute), waits(7)), "a second line within ten minutes")
	}
	require.True(t, w.counts(passes(time.Minute), waits(7)))

	passes(time.Minute)
	w.looks(nil, nil, 0)
	w.looksNot(5, 0)
	w.counts(passes(time.Minute), waits(5))
	w.looksNot(9, 0)

	w.looksNot(5, 0)
	counted = passes(time.Minute)
	w.looks(waits(5), nil, counted)
	passes(5 * time.Minute)
	require.Equal(t, counted, w.oldest(w.now))
	passes(time.Second)
	w.looksNot(5, 0)
	passes(time.Minute)
	w.mail.MailboxID = "m2"
	w.looksNot(5, 0)
}

func (w *owedWatch) counts(age time.Duration, found *calls.Owed) (say bool) {
	w.t.Helper()
	return w.looks(found, nil, age)
}

func TestALookThatIsUnderWay(t *testing.T) {
	w := startOwedWatch(t)
	found := &calls.Owed{Mailbox: watched, Behind: 5, Seq: 6, StoredAt: w.now.Add(-time.Hour)}
	w.beats(5)
	w.now = w.now.Add(time.Minute)
	first := w.beats(5)
	require.NotNil(t, first)
	require.Nil(t, w.beats(5), "one session has two looks at a time")
	w.beats(9)
	w.beats(5)
	w.ends(first, found, nil)
	require.Zero(t, w.oldest(w.now), "a look counts for a session whose host has had all since")

	w.now = w.now.Add(time.Minute)
	for range looksAtOnce {
		w.places <- struct{}{}
	}
	require.Nil(t, w.beats(5))
	<-w.places
	require.NotNil(t, w.beats(5), "a look that found no place is made at the next heartbeat")
}

func TestEachMailboxBeginsAtTheFirstHeartbeat(t *testing.T) {
	w := startOwedWatch(t)
	const replaced = "ses_b"
	w.mail.Newest[replaced] = 4
	w.beats(5)
	w.now = w.now.Add(time.Minute)
	w.looks(&calls.Owed{Mailbox: replaced, Seq: 1, StoredAt: w.now.Add(-time.Hour)}, nil, time.Hour)
	w.now = w.now.Add(time.Minute)
	w.looks(&calls.Owed{Mailbox: watched, Seq: 1, StoredAt: w.now.Add(-time.Hour)}, nil, 0)
}

func TestAnOwedCopyGetsNoYoungerWhileItsHostHasTheSame(t *testing.T) {
	w := startOwedWatch(t)
	first := &calls.Owed{Mailbox: watched, Behind: 5, Seq: 6, StoredAt: w.now.Add(time.Minute - owedTooLong)}
	later := &calls.Owed{Mailbox: watched, Behind: 5, Seq: 300, StoredAt: w.now}
	w.beats(5)
	w.now = w.now.Add(time.Minute)
	require.False(t, w.looks(first, nil, owedTooLong))
	w.now = w.now.Add(time.Minute)
	at := w.beats(5)
	require.NotNil(t, at)
	<-w.places
	require.Equal(t, first, w.saw(watched, at, later, nil, w.now), "the row has moved on and no longer names the first one")
	require.Equal(t, owedTooLong+time.Minute, w.oldest(w.now))
}

func TestASessionHasOneLineInTenMinutes(t *testing.T) {
	w := startOwedWatch(t)
	found := &calls.Owed{Mailbox: watched, Behind: 5, Seq: 6, StoredAt: w.now.Add(-time.Hour)}
	passes := func(d time.Duration) time.Duration {
		w.now = w.now.Add(d)
		return w.now.Sub(found.StoredAt)
	}
	w.beats(5)
	require.True(t, w.counts(passes(time.Minute), found))
	w.looksNot(9, 0)
	w.looksNot(5, 0)
	for range 9 {
		require.False(t, w.counts(passes(time.Minute), found), "a session that had all in between has a second line within ten minutes")
	}
	require.True(t, w.counts(passes(time.Minute), found))
	passes(10 * time.Minute)
	w.oldest(w.now)
	require.Empty(t, w.said, "a replica remembers each session that it ever had a line for")
}
