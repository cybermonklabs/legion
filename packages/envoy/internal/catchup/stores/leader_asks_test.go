package stores

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	stateQuestions = "$JS.API.STREAM.INFO." + recordsStream
	readQuestions  = "$JS.API.STREAM.MSG.GET." + recordsStream
	counted        = "counted"
)

type besideTheLeader interface {
	URL() string
	Answers(states, reads testnats.Answering)
}

type playedStream struct {
	url    string
	server *natsserver.Server

	mu            sync.Mutex
	states, reads testnats.Answering
	askedFor      map[string]int
	questions     int64
	silent        map[string]bool
	unheard       map[string][]string
}

func playStream(t *testing.T) *playedStream {
	t.Helper()
	server, _ := testnats.StartOptions(t, &natsserver.Options{ServerName: "played-stream", Host: "127.0.0.1", Port: -1, NoSigs: true})
	p := &playedStream{url: server.ClientURL(), server: server, askedFor: map[string]int{}, unheard: map[string][]string{}}
	leader, cluster, found := strings.Cut(recordInfo, `"cluster":`)
	require.True(t, found, cluster)
	conn := dial(t, p)
	for subject, answers := range map[string]struct {
		how             *testnats.Answering
		leaders, others string
	}{
		stateQuestions: {&p.states, recordInfo, leader + `"cluster":{"name":"hub","replicas":[{"name":"n2"}]}}`},
		readQuestions:  {&p.reads, storedRecord(t, `{"v":1}`, 7), testnats.Unavailable},
	} {
		_, err := conn.Subscribe(subject, func(msg *nats.Msg) {
			if string(msg.Data) == counted {
				_ = msg.Respond(nil)
				return
			}
			if p.hearsNot(subject, msg.Reply) {
				return
			}
			answer := answers.leaders
			if p.takes(answers.how, msg.Subject+string(msg.Data)) {
				answer = answers.others
			}
			_ = msg.Respond(bustest.NamedInfo(subject, []byte(answer)))
		})
		require.NoError(t, err)
	}
	require.NoError(t, conn.FlushTimeout(5*time.Second))
	return p
}

func (p *playedStream) takes(how *testnats.Answering, question string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	before := p.askedFor[question]
	p.askedFor[question]++
	p.questions++
	return *how == testnats.AnswersAlone || *how == testnats.AnswersFirst && before%2 == 0
}

func (p *playedStream) hearsNot(subject, reply string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.silent[subject] {
		p.unheard[subject] = append(p.unheard[subject], reply)
	}
	return p.silent[subject]
}

func (p *playedStream) fallsSilent(subjects ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.silent = map[string]bool{}
	for _, subject := range subjects {
		p.silent[subject] = true
	}
}

func (p *playedStream) lost(subject string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.unheard[subject])
}

func (p *playedStream) stillAwaited(subject string) (open int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, reply := range p.unheard[subject] {
		if p.server.GlobalAccount().SubscriptionInterest(reply) {
			open++
		}
	}
	return open
}

func (p *playedStream) URL() string { return p.url }

func (p *playedStream) Answers(states, reads testnats.Answering) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.states, p.reads, p.askedFor, p.questions = states, reads, map[string]int{}, 0
}

func (p *playedStream) asked(t *testing.T, conn *nats.Conn) int64 {
	t.Helper()
	for _, subject := range []string{stateQuestions, readQuestions} {
		_, err := conn.Request(subject, []byte(counted), 5*time.Second)
		require.NoError(t, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	asked := p.questions
	p.questions = 0
	return asked
}

func dial(t *testing.T, member besideTheLeader) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(member.URL(), nats.ReconnectBufSize(-1))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func newCall(t *testing.T, conn *nats.Conn, places *Places, kind Kind) *Store {
	t.Helper()
	store, err := New(oneSet(conn), places, kind, new(bus.LeaderAsks))
	require.NoError(t, err)
	return store
}

func TestAStoreWithoutTheLeaderAsksOfItsCallIsRefused(t *testing.T) {
	t.Parallel()
	_, err := New(oneSet(dial(t, playStream(t))), NewPlaces(), SignIn, nil)
	require.ErrorContains(t, err, "LeaderAsks")
}

func requireReadsBesideTheMember(t *testing.T, member besideTheLeader) {
	t.Helper()
	conn := dial(t, member)
	for _, row := range []struct {
		name          string
		states, reads testnats.Answering
	}{
		{"the leader alone answers", testnats.AnswersNever, testnats.AnswersNever},
		{"the state of the other server comes first at every other asking", testnats.AnswersFirst, testnats.AnswersNever},
		{"the message of the other server comes first at every other asking", testnats.AnswersNever, testnats.AnswersFirst},
		{"both", testnats.AnswersFirst, testnats.AnswersFirst},
	} {
		t.Run(row.name, func(t *testing.T) {
			member.Answers(row.states, row.reads)
			places := NewPlaces()
			for n := range 20 {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				record, err := newCall(t, conn, places, SignIn).ReadRecord(ctx, "session.ses_a")
				cancel()
				require.NoError(t, err, "read %d", n+1)
				require.NotZero(t, record.Value.Seq)
			}
		})
	}
}

func TestARecordIsReadBesideAPlayedServerThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	requireReadsBesideTheMember(t, playStream(t))
}

func TestTheLaterReadsOfACallTakeTheFirstAnswer(t *testing.T) {
	t.Parallel()
	member := playStream(t)
	conn, places := dial(t, member), NewPlaces()
	member.Answers(testnats.AnswersNever, testnats.AnswersAlone)
	for _, call := range []string{"the first call", "the next call"} {
		store := newCall(t, conn, places, SignIn)
		for n := range 3 {
			_, err := bus.ReadExactValue(testnats.Context(t), store.api, recordsStream, 7)
			require.ErrorIs(t, err, bus.ErrNoLeaderAnswered)
			if n == 0 {
				require.Greater(t, member.asked(t, conn), int64(1), call)
				require.True(t, store.MetSilence(), call)
			} else {
				require.Equal(t, int64(1), member.asked(t, conn), "read %d of %s", n+1, call)
			}
		}
		_, err := bus.ReadExactValue(testnats.Context(t), bus.JetStreamAPI{Requests: sharedValues{store}}, recordsStream, 7)
		require.ErrorIs(t, err, bus.ErrNoLeaderAnswered)
		require.Greater(t, member.asked(t, conn), int64(1), "a reading that other calls share, after %s", call)
	}
}

func TestAStreamRemembersThatNoLeaderAnswersForItsState(t *testing.T) {
	t.Parallel()
	member := playStream(t)
	conn, places := dial(t, member), NewPlaces()
	state := func() error {
		_, err := newCall(t, conn, places, Receipt).afterInfo(testnats.Context(t), recordsStream)
		return err
	}
	index := func() error {
		_, _, err := bus.ListSubjectsInfo(testnats.Context(t), newCall(t, conn, places, SignIn).api, recordsStream, recordsSubject+">")
		return err
	}
	for round := range 2 {
		member.Answers(testnats.AnswersAlone, testnats.AnswersNever)
		require.ErrorIs(t, state(), bus.ErrNoLeaderAnswered)
		require.Greater(t, member.asked(t, conn), int64(1), "round %d: a stream whose leader answered last asks again", round+1)
		for name, ask := range map[string]func() error{"the state": state, "an index": index} {
			require.ErrorIs(t, ask(), bus.ErrNoLeaderAnswered)
			require.Equal(t, int64(1), member.asked(t, conn), "round %d: %s for another call", round+1, name)
		}
		member.Answers(testnats.AnswersNever, testnats.AnswersNever)
		require.NoError(t, index())
		require.Equal(t, int64(1), member.asked(t, conn))
	}
}

func TestFiftyHeartbeatsBesideAServerThatAlwaysAnswersFirstEndInTime(t *testing.T) {
	t.Parallel()
	const heartbeats, states, limit = 50, 8, 4 * time.Second
	member := playStream(t)
	conn := dial(t, member)
	member.Answers(testnats.AnswersAlone, testnats.AnswersAlone)
	receipt := func(places *Places) time.Duration {
		began := time.Now()
		store := newCall(t, conn, places, Receipt)
		for range 2 {
			_, err := store.afterInfo(testnats.Context(t), recordsStream)
			require.ErrorIs(t, err, bus.ErrNoLeaderAnswered)
		}
		return time.Since(began)
	}
	alone := receipt(NewPlaces())
	places := NewPlaces()
	type heartbeat struct {
		took time.Duration
		errs []error
	}
	ended := make(chan heartbeat, heartbeats)
	for range heartbeats {
		store := newCall(t, conn, places, HeartbeatMail)
		go func() {
			began := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), limit)
			defer cancel()
			var got heartbeat
			for range states {
				_, err := store.afterInfo(ctx, recordsStream)
				got.errs = append(got.errs, err)
			}
			for range 3 {
				_, err := bus.ReadExactValue(ctx, store.api, recordsStream, 7)
				got.errs = append(got.errs, err)
			}
			got.took = time.Since(began)
			ended <- got
		}()
	}
	beside := receipt(places)
	for range heartbeats {
		got := testwait.Receive(t, "a heartbeat", ended)
		require.Less(t, got.took, limit)
		for _, err := range got.errs {
			require.ErrorIs(t, err, bus.ErrNoLeaderAnswered)
		}
	}
	require.Less(t, beside, alone+time.Second, "a call of another kind waited behind the heartbeats; alone it took %s", alone)
}
