package stores

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALostQuestionForAValueIsAskedAgain(t *testing.T) {
	t.Parallel()
	relay := testnats.StartUnansweredRelayOn(t, playStream(t).URL(), readQuestions)
	relay.Arm(1)
	conn, err := nats.Connect(relay.URL(), nats.ReconnectBufSize(-1))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	store := newCall(t, conn, NewPlaces(), Receipt)
	record, err := store.ReadRecord(testnats.Context(t), "session.ses_a")
	require.NoError(t, err)
	require.NotZero(t, record.Value.Seq)
	require.Equal(t, 2, relay.Sent())
	require.True(t, store.MetSilence())
}

func TestMoreReadsOfMailThanPlacesOutlastASilentStore(t *testing.T) {
	t.Parallel()
	member := playStream(t)
	conn, places, logs := dial(t, member), NewPlaces(), &logtest.Buffer{}
	places.Log = slog.New(slog.NewJSONHandler(logs, nil))
	read := func(ctx context.Context) error {
		_, err := newCall(t, conn, places, Mail).ReadRecord(ctx, "session.ses_a")
		return err
	}
	require.NoError(t, read(testnats.Context(t)))
	member.fallsSilent(stateQuestions, readQuestions)
	most := ReadShares()[Mail]
	ended := make(chan error, most+50)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for range cap(ended) {
		go func() { ended <- read(ctx) }()
	}
	testwait.Until(t, "the shared question to be asked three times", func() (int, bool) {
		asked := member.lost(stateQuestions)
		return asked, asked >= 3
	})
	member.fallsSilent()
	for range cap(ended) {
		require.NoError(t, testwait.Receive(t, "a read of mail", ended))
	}
	require.LessOrEqual(t, member.lost(readQuestions), most, "the questions for a value while the store was silent")
	require.LessOrEqual(t, member.lost(stateQuestions), 4)
	for _, line := range []string{"catch-up gets no answer from a store", "catch-up gets answers from a store again"} {
		require.Equal(t, 1, strings.Count(logs.String(), line), logs)
	}
}

func mailPlaces(most int) *Places {
	places := NewPlaces()
	places.kinds[Mail], places.late[Mail] = make(chan struct{}, most), make(chan struct{}, most)
	return places
}

func TestMoreReadsOfMailThanPlacesOutlastTwoSilencesCloseTogether(t *testing.T) {
	t.Parallel()
	const most = 2
	member := playStream(t)
	conn, places := dial(t, member), mailPlaces(most)
	read := func(ctx context.Context) error {
		_, err := newCall(t, conn, places, Mail).ReadRecord(ctx, "session.ses_a")
		return err
	}
	require.NoError(t, read(testnats.Context(t)))
	member.fallsSilent(stateQuestions, readQuestions)
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
	defer cancel()
	ended := make(chan error, 10)
	for range cap(ended) {
		go func() { ended <- read(ctx) }()
	}
	awaitLost := func(what, subject string, least int) {
		testwait.Until(t, what, func() (int, bool) {
			lost := member.lost(subject)
			return lost, lost >= least
		})
	}
	awaitLost("the reads to wait for the store's state", stateQuestions, 1)
	member.fallsSilent(readQuestions)
	awaitLost("as many lost questions as can be open", readQuestions, 2*most)
	member.fallsSilent()
	for range cap(ended) {
		require.NoError(t, testwait.Receive(t, "a read of mail", ended))
	}
}

func TestAKindHasAtMostTwoOpenQuestionsForEachPlace(t *testing.T) {
	t.Parallel()
	const most = 2
	member := playStream(t)
	conn, places := dial(t, member), mailPlaces(most)
	member.fallsSilent(readQuestions)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ended := make(chan error, 10)
	for range cap(ended) {
		go func() {
			_, err := bus.ReadExactValue(ctx, newCall(t, conn, places, Mail).api, recordsStream, 7)
			ended <- err
		}()
	}
	testwait.Until(t, "more questions than can be open", func() (int, bool) {
		asked := member.lost(readQuestions)
		return asked, asked >= 3*most
	})
	testwait.Until(t, "two open questions for each place", func() (int, bool) {
		open := member.stillAwaited(readQuestions)
		return open, open == 2*most
	})
	cancel()
	for range cap(ended) {
		require.Error(t, testwait.Receive(t, "a read", ended))
	}
	testwait.Until(t, "each place to be free again", func() (int, bool) {
		held := len(places.kinds[Mail]) + len(places.late[Mail])
		return held, held == 0
	})
}

func TestAReadSaysThatItsStoreGaveNoAnswer(t *testing.T) {
	t.Parallel()
	member := playStream(t)
	conn := dial(t, member)
	state := func(ctx context.Context, store *Store) error {
		_, err := store.afterInfo(ctx, recordsStream)
		return err
	}
	value := func(ctx context.Context, store *Store) error {
		_, err := bus.ReadExactValue(ctx, store.api, recordsStream, 7)
		return err
	}
	for _, row := range []struct {
		of     string
		silent []string
		read   func(context.Context, *Store) error
	}{
		{"the state", []string{stateQuestions, readQuestions}, state},
		{"a value", []string{stateQuestions, readQuestions}, value},
		{"a value, though the state answers", []string{readQuestions}, value},
	} {
		member.fallsSilent(row.silent...)
		ctx, cancel := context.WithTimeout(t.Context(), 3*askAgain/2)
		err := row.read(ctx, newCall(t, conn, NewPlaces(), Mail))
		cancel()
		require.ErrorIs(t, err, ErrStoreSilent, row.of)
		require.ErrorIs(t, err, context.DeadlineExceeded, row.of)
		require.NotErrorIs(t, err, ErrNoPlace, row.of)
	}
}
