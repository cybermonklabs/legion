package stores

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/goroutinetest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type leaderWithoutValues struct {
	identity string
	listed   []string
	filters  []string
	returns  string
	answered func()
}

func (l *leaderWithoutValues) RequestWithContext(_ context.Context, subject string, body []byte) (*nats.Msg, error) {
	if strings.Contains(subject, ".STREAM.MSG.GET.") {
		if l.returns != "" {
			return &nats.Msg{Data: []byte(l.returns)}, nil
		}
		return &nats.Msg{Data: []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)}, nil
	}
	info := strings.Replace(recordInfo, `"records-a"`, fmt.Sprintf("%q", l.identity), 1)
	if len(body) != 0 {
		var asked struct {
			Filter string `json:"subjects_filter"`
		}
		if err := json.Unmarshal(body, &asked); err != nil {
			return nil, err
		}
		l.filters = append(l.filters, strings.TrimPrefix(asked.Filter, recordsSubject))
		subjects := map[string]int{}
		for _, key := range l.listed {
			if bus.TokensContain(strings.Split(asked.Filter, "."), strings.Split(recordsSubject+key, ".")) {
				subjects[recordsSubject+key] = 1
			}
		}
		named, err := json.Marshal(subjects)
		if err != nil {
			return nil, err
		}
		info = strings.Replace(info, `"last_seq":9`, fmt.Sprintf(`"last_seq":9,"subjects":%s`, named), 1)
		if answered := l.answered; answered != nil {
			l.answered = nil
			answered()
		}
	}
	return &nats.Msg{Data: bustest.NamedInfo(subject, []byte(info))}, nil
}

func (l *leaderWithoutValues) store(kind Kind) *Store {
	api := bus.JetStreamAPI{Requests: l}
	return &Store{places: NewPlaces(), kind: kind, api: api, infoAPI: api}
}

func TestAnAnswerProvesAKeyOnlyUntilItsWriteIsSent(t *testing.T) {
	t.Parallel()
	leader := &leaderWithoutValues{identity: "records-a"}
	s := leader.store(SignIn)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err := s.ReadRecord(ctx, "list.ses_a")
	require.NoError(t, err)
	at, err := s.ReadRecord(ctx, "session.ses_a")
	require.NoError(t, err)
	got, err := s.changeRecord(ctx, time.Millisecond, at, []byte(`{"v":1}`), false, false, func(_ context.Context, revision uint64) (uint64, error) {
		require.Zero(t, revision)
		require.Equal(t, []string{"*.ses_a"}, leader.filters, "one answer serves both reads and the first write")
		leader.listed = []string{"session.ses_a"}
		return 0, context.DeadlineExceeded
	})
	require.ErrorIs(t, err, bus.ErrUnreadableSubject, "the write has landed, and the leader cannot read it")
	require.Equal(t, Unknown, got.Operation)
	asked := len(leader.filters)
	_, err = s.ReadRecord(ctx, "replaced.ses_a")
	require.NoError(t, err)
	require.Len(t, leader.filters, asked, "the other keys keep their answer")
}

func TestAnAnswerAboutAnotherStoreProvesNothing(t *testing.T) {
	t.Parallel()
	leader := &leaderWithoutValues{identity: "records-a"}
	s := leader.store(SignIn)
	_, err := s.ReadRecord(t.Context(), "list.ses_a")
	require.NoError(t, err)
	leader.identity, leader.listed = "records-b", []string{"session.ses_a"}
	_, err = s.ReadRecord(t.Context(), "session.ses_a")
	require.ErrorIs(t, err, bus.ErrStreamIdentityChanged)
	_, err = s.ReadRecord(t.Context(), "session.ses_a")
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
}

func TestAnOlderAnswerDoesNotComeBackAfterAWrite(t *testing.T) {
	t.Parallel()
	leader := &leaderWithoutValues{identity: "records-a"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	at, err := leader.store(SignIn).ReadRecord(ctx, "session.ses_a")
	require.NoError(t, err)
	s := leader.store(SignIn)
	leader.answered = func() {
		_, err := s.changeRecord(ctx, time.Millisecond, at, []byte(`{"v":1}`), false, false, func(context.Context, uint64) (uint64, error) {
			leader.listed = []string{"session.ses_a"}
			return 10, nil
		})
		require.NoError(t, err)
	}
	_, err = s.ReadRecord(ctx, "replaced.ses_a")
	require.NoError(t, err)
	_, err = s.ReadRecord(ctx, "session.ses_a")
	require.ErrorIs(t, err, bus.ErrUnreadableSubject, "another reading of the same Store has asked the index before the write")
}

func TestASecondLookForTheCopyGoesByNoEarlierAnswer(t *testing.T) {
	t.Parallel()
	leader := &leaderWithoutValues{identity: "records-a"}
	s := leader.store(SignIn)
	_, _, err := s.ReadListCopy(t.Context(), "ses_a")
	require.NoError(t, err)
	leader.listed = []string{"list.ses_a"}
	_, _, err = s.ReadListCopyAgain(t.Context(), "ses_a")
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
	_, _, err = s.ReadListCopy(t.Context(), "ses_a")
	require.ErrorIs(t, err, bus.ErrUnreadableSubject, "the key was named since")
}

func TestAKeyThatWasFoundIsNeverEmptyByAnEarlierAnswer(t *testing.T) {
	t.Parallel()
	leader := &leaderWithoutValues{identity: "records-a"}
	s := leader.store(SignIn)
	_, err := s.ReadRecord(t.Context(), "session.ses_a")
	require.NoError(t, err)
	leader.listed, leader.returns = []string{"session.ses_a"}, storedRecord(t, `{"v":1}`, 8)
	found, err := s.ReadRecord(t.Context(), "session.ses_a")
	require.NoError(t, err)
	require.EqualValues(t, 8, found.Value.Seq)
	leader.returns = ""
	_, err = s.ReadRecord(t.Context(), "session.ses_a")
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
}

func TestADutyAsksAnewForEachKey(t *testing.T) {
	t.Parallel()
	leader := &leaderWithoutValues{identity: "records-a"}
	s := leader.store(Duties)
	for range 2 {
		_, err := s.ReadRecord(t.Context(), "list.ses_a")
		require.NoError(t, err)
	}
	require.Equal(t, []string{"list.ses_a", "list.ses_a"}, leader.filters)
}

//nolint:paralleltest // it reads every goroutine of the process (AllParkedAt), and one of another test would count as its own.
func TestAnIndexQuestionWaitsForItsTurnWithoutAReadPlace(t *testing.T) {
	const more, moves = 3, "KV_" + native.TransfersBucket
	member := playStream(t)
	answered := make(chan struct{})
	answers := dial(t, member)
	_, err := answers.Subscribe("$JS.API.STREAM.INFO."+moves, func(msg *nats.Msg) {
		go func() {
			if len(msg.Data) != 0 {
				<-answered
			}
			_ = msg.Respond(bustest.NamedInfo(msg.Subject, snapshotInfo(moves, "moves-a", 9)))
		}()
	})
	require.NoError(t, err)
	require.NoError(t, answers.FlushTimeout(5*time.Second))

	conn, places := dial(t, member), NewPlaces()
	ended := make(chan error, indexQuestions+more)
	for i := range cap(ended) {
		store := newCall(t, conn, places, SignIn)
		go func() {
			_, _, err := bus.ListSubjectsInfo(testnats.Context(t), store.api, moves, fmt.Sprintf("$KV.%s.ses_%d", native.TransfersBucket, i))
			ended <- err
		}()
	}
	testwait.Until(t, "the questions above eight to wait", func() (int, bool) {
		waiting := len(goroutinetest.AllParkedAt("select", "stores.(*Store).askIndex.func1"))
		return waiting, waiting == more && len(places.kinds[SignIn]) == indexQuestions
	})
	_, err = newCall(t, conn, places, SignIn).afterInfo(testnats.Context(t), moves)
	require.NoError(t, err, "the state of the stream is read beside its index")
	close(answered)
	for range cap(ended) {
		require.NoError(t, testwait.Receive(t, "the answer to a question", ended))
	}
}
