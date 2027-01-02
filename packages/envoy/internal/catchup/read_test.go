package catchup_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/calls"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/search"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const readLimit = 18 * time.Second

var benchStored = calls.StoredPage{Result: native.SessionReadPageResult{Status: native.SessionReadPageStatusPage, LogID: benchLog, Reached: 9}}

func noCleanup(context.Context) {}

func readsPages(page func(ctx context.Context) (calls.StoredPage, search.Cleanup, error)) *fakeCalls {
	with := givesMail()
	with.page = func(ctx context.Context, _ native.SessionReadRequest) (calls.StoredPage, search.Cleanup, error) {
		return page(ctx)
	}
	return with
}

func (b *bench) read(t *testing.T) native.SessionCallAnswer[native.SessionReadPageResult] {
	t.Helper()
	return hear(t, b, b.call(t, native.SessionCallVerbRead, benchSession), native.DecodeSessionReadPageAnswer)
}

func (b *bench) readOne(t *testing.T) native.SessionCallAnswer[native.SessionReadOneResult] {
	t.Helper()
	id := benchID()
	body, err := native.EncodeSessionReadRequest(native.SessionReadRequest{RequestID: id, One: &native.SessionReadOneRequest{LogID: benchLog, LogSeq: 9}})
	require.NoError(t, err)
	postCall(t, b.conn, benchScope, native.SessionCallVerbRead, benchSession, body)
	return hear(t, b, id, native.DecodeSessionReadOneAnswer)
}

func TestEachOutcomeOfAReadIsAnsweredAndCounted(t *testing.T) {
	t.Parallel()
	next := make(chan any, 1)
	with := readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) {
		page, err := takeNext[calls.StoredPage](next)
		return page, noCleanup, err
	})
	with.one = func(native.SessionReadOneRequest) (calls.StoredOne, error) { return takeNext[calls.StoredOne](next) }
	b := startBench(t, benchWith{calls: with})
	page := func() (string, *native.SessionCallRefusal) {
		answer := b.read(t)
		if answer.Refusal != nil {
			return "", answer.Refusal
		}
		return answer.Result.Status, nil
	}
	one := func() (string, *native.SessionCallRefusal) {
		answer := b.readOne(t)
		if answer.Refusal != nil {
			return "", answer.Refusal
		}
		return answer.Result.Status, nil
	}
	counted := map[string]float64{}
	for _, row := range []struct {
		ask            func() (string, *native.SessionCallRefusal)
		outcome        string
		given          any
		status, refuse string
	}{
		{page, "page", benchStored, "page", ""},
		{page, "refused", calls.StoredPage{Result: native.SessionReadPageResult{Status: "refused", Reason: "private_lane"}}, "refused", ""},
		{page, "other_log", calls.StoredPage{Result: native.SessionReadPageResult{Status: "other_log"}}, "other_log", ""},
		{page, "busy", &lists.TryAgain{Why: "a test", Err: search.ErrBusy}, "", "unavailable"},
		{page, "unavailable", errors.New("a fault"), "", "unavailable"},
		{one, "ended", calls.StoredOne{Result: native.SessionReadOneResult{Status: "ended"}}, "ended", ""},
		{one, "not_for_you", calls.StoredOne{Result: native.SessionReadOneResult{Status: "not_for_you"}}, "not_for_you", ""},
		{one, "other_mailbox", &calls.Refused{Code: "other_mailbox", MailboxID: "mail-b.2"}, "", "other_mailbox"},
		{one, "unavailable", errors.New("a fault"), "", "unavailable"},
		{one, "busy", &lists.TryAgain{Why: "a test", Err: calls.ErrBusy}, "", "unavailable"},
	} {
		next <- row.given
		status, refusal := row.ask()
		sample := calledWith("read", row.outcome)
		counted[sample]++
		b.awaitMetric(t, sample, counted[sample])
		require.Equal(t, row.status, status, sample)
		if row.refuse == "" {
			require.Nil(t, refusal, sample)
			continue
		}
		require.NotNil(t, refusal, sample)
		require.Equal(t, row.refuse, refusal.Code, sample)
		if row.refuse == native.SessionCallRefusalUnavailable {
			requireWait(t, refusal.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		}
	}
}

func TestAReadCountsWhatItPassesOverAndTimesItsTexts(t *testing.T) {
	t.Parallel()
	with := readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) {
		page := benchStored
		page.LeftOut = map[calls.LeftOut]int{calls.LeftWithheld: 3, calls.LeftForged: 1}
		page.Texts = []time.Duration{2 * time.Millisecond, 4 * time.Second}
		return page, noCleanup, nil
	})
	with.one = func(native.SessionReadOneRequest) (calls.StoredOne, error) {
		return calls.StoredOne{Texts: []time.Duration{3 * time.Millisecond}}, errors.New("a fault")
	}
	b := startBench(t, benchWith{calls: with})
	require.NotNil(t, b.read(t).Result)
	require.NotNil(t, b.readOne(t).Refusal)
	b.awaitMetric(t, `envoy_catchup_calls_total{call="read",outcome="unavailable"}`, 1)
	for series, want := range map[string]float64{
		`envoy_catchup_stored_left_out_total{why="withheld"}`:       3,
		`envoy_catchup_stored_left_out_total{why="forged"}`:         1,
		`envoy_catchup_stored_left_out_total{why="no_envelope"}`:    0,
		`envoy_catchup_text_seconds_count{call="read"}`:             3,
		`envoy_catchup_text_seconds_bucket{call="read",le="0.005"}`: 2,
		`envoy_catchup_text_seconds_count{call="mail"}`:             0,
	} {
		require.InDelta(t, want, b.metric(t, series), 0, series)
	}
}

func TestAReadHasLongerThanTheOtherCalls(t *testing.T) {
	t.Parallel()
	hung := make(chan struct{})
	b := startBench(t, benchWith{calls: readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) {
		<-hung
		return benchStored, noCleanup, nil
	})})
	defer close(hung)
	until := b.clock.Now().Add(readLimit)
	id := b.call(t, native.SessionCallVerbRead, benchSession)
	b.clock.AwaitArmedAt(t, "the read's limit", until)
	b.clock.Advance(readLimit - time.Millisecond)
	require.NotNil(t, b.receipt(t).Result)
	require.Empty(t, b.answers, "a read was answered before its limit")
	b.clock.Advance(time.Millisecond)
	answer := hear(t, b, id, native.DecodeSessionReadPageAnswer)
	require.NotNil(t, answer.Refusal)
	require.Equal(t, native.SessionCallRefusalUnavailable, answer.Refusal.Code)
}

func TestTheReadersOfAPageGoOnceItsAnswerIsOut(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]error{"after a page": nil, "after an error": errors.New("a fault")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cleaning, cleaned := make(chan struct{}), make(chan struct{})
			b := startBench(t, benchWith{calls: readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) {
				return benchStored, func(context.Context) {
					cleaning <- struct{}{}
					<-cleaned
				}, fails
			})})
			b.read(t)
			testwait.Receive(t, "the readers to be deleted", cleaning)
			close(cleaned)
		})
	}
	t.Run("after its time is over", func(t *testing.T) {
		t.Parallel()
		searching, hung, cleaned := make(chan struct{}), make(chan struct{}), make(chan struct{})
		b := startBench(t, benchWith{calls: readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) {
			close(searching)
			<-hung
			return benchStored, func(context.Context) { close(cleaned) }, nil
		})})
		until := b.clock.Now().Add(readLimit)
		id := b.call(t, native.SessionCallVerbRead, benchSession)
		testwait.Receive(t, "the search to begin", searching)
		b.clock.AwaitArmedAt(t, "the read's limit", until)
		b.clock.Advance(readLimit)
		require.NotNil(t, hear(t, b, id, native.DecodeSessionReadPageAnswer).Refusal)
		close(hung)
		testwait.Receive(t, "the readers to be deleted", cleaned)
	})
}

func TestAStopEndsASearchAndDeletesItsReaders(t *testing.T) {
	t.Parallel()
	searching, cleaned := make(chan struct{}), make(chan struct{})
	b := startBench(t, benchWith{calls: readsPages(func(ctx context.Context) (calls.StoredPage, search.Cleanup, error) {
		close(searching)
		<-ctx.Done()
		return calls.StoredPage{}, func(ctx context.Context) {
			if ctx.Err() == nil {
				close(cleaned)
			}
		}, ctx.Err()
	})})
	id := b.call(t, native.SessionCallVerbRead, benchSession)
	testwait.Receive(t, "the search to begin", searching)
	require.NoError(t, b.stop())
	answer := hear(t, b, id, native.DecodeSessionReadPageAnswer)
	require.NotNil(t, answer.Refusal)
	require.Equal(t, native.SessionCallRefusalUnavailable, answer.Refusal.Code)
	testwait.Receive(t, "the readers to be deleted", cleaned)
}

func TestAStoredPageGoesOutOnlyOnItsConnections(t *testing.T) {
	t.Parallel()
	judging, judged := make(chan struct{}), make(chan struct{})
	b := startBench(t, benchWith{calls: readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) {
		judging <- struct{}{}
		<-judged
		return benchStored, noCleanup, nil
	})})
	notSent := 0.0
	for _, row := range []struct {
		what  string
		meets func()
	}{
		{"a reconnect of the answering login", func() { reconnect(t, b.service.AnsweringLogin()) }},
		{"a reconnect of the storage login", func() { reconnect(t, b.service.StorageLogin()) }},
	} {
		id := b.call(t, native.SessionCallVerbRead, benchSession)
		testwait.Receive(t, "the page to be judged beside "+row.what, judging)
		row.meets()
		judged <- struct{}{}
		answer := hear(t, b, id, native.DecodeSessionReadPageAnswer)
		require.Nil(t, answer.Result)
		require.Equal(t, native.SessionCallRefusalUnavailable, answer.Refusal.Code)
		requireWait(t, answer.Refusal.RetryAfterMs, calls.RetryMin, calls.RetryMax)
		notSent++
		b.awaitMetric(t, calledWith(native.SessionCallVerbRead, "not_sent"), notSent)
	}
	require.NotNil(t, b.receipt(t).Result)
	require.Empty(t, b.answers)
}

func TestWithoutAKnownEndNoStoredMessageGoesOut(t *testing.T) {
	t.Parallel()
	with := readsPages(func(context.Context) (calls.StoredPage, search.Cleanup, error) {
		return calls.StoredPage{}, noCleanup, errors.New("a fault")
	})
	with.one = func(native.SessionReadOneRequest) (calls.StoredOne, error) {
		return calls.StoredOne{}, errors.New("a fault")
	}
	b := startBench(t, benchWith{calls: with, prepare: func(s *catchup.Service) {
		s.EndsBy(func() (time.Duration, error) { return 0, errors.New("no answer") })
	}})
	require.Equal(t, native.SessionCallRefusalUnavailable, b.read(t).Refusal.Code)
	require.Equal(t, native.SessionCallRefusalUnavailable, b.readOne(t).Refusal.Code)
	require.Zero(t, b.calls.asked.Load(), "a search was made whose page cannot go out")
	b.awaitMetric(t, calledWith(native.SessionCallVerbRead, "no_known_end"), 2)
}
