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
	record, err := newCall(t, conn, NewPlaces(), Receipt).ReadRecord(testnats.Context(t), "session.ses_a")
	require.NoError(t, err)
	require.NotZero(t, record.Value.Seq)
	require.Equal(t, 2, relay.Sent())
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

func TestAKindHasAtMostTwoOpenQuestionsForEachPlace(t *testing.T) {
	t.Parallel()
	const most = 2
	member := playStream(t)
	conn, places := dial(t, member), NewPlaces()
	places.kinds[Mail], places.late[Mail] = make(chan struct{}, most), make(chan struct{}, most)
	member.fallsSilent(readQuestions)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ended := make(chan error, 10)
	for range cap(ended) {
		go func() {
			_, err := bus.ReadExactValue(ctx, newCall(t, conn, places, Mail).api, recordsStream, 7)
			ended <- err
		}()
	}
	for range cap(ended) {
		require.Error(t, testwait.Receive(t, "a read", ended))
	}
	require.Equal(t, 2*most, member.lost(readQuestions))
	testwait.Until(t, "each place to be free again", func() (int, bool) {
		held := len(places.kinds[Mail]) + len(places.late[Mail])
		return held, held == 0
	})
}

func TestAReadSaysThatNobodyAnswersForItsStore(t *testing.T) {
	t.Parallel()
	member := playStream(t)
	store := newCall(t, dial(t, member), NewPlaces(), Mail)
	member.fallsSilent(stateQuestions, readQuestions)
	for of, read := range map[string]func(context.Context) error{
		"the state": func(ctx context.Context) error { _, err := store.afterInfo(ctx, recordsStream); return err },
		"a value": func(ctx context.Context) error {
			_, err := bus.ReadExactValue(ctx, store.api, recordsStream, 7)
			return err
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 3*askAgain/2)
		err := read(ctx)
		cancel()
		require.ErrorIs(t, err, ErrStoreSilent, of)
		require.ErrorIs(t, err, context.DeadlineExceeded, of)
		require.NotErrorIs(t, err, ErrNoPlace, of)
	}
}
