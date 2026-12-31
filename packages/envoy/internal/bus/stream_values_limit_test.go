package bus_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

type unanswered struct{}

func (unanswered) RequestWithContext(ctx context.Context, _ string, _ []byte) (*nats.Msg, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAReadOfAStreamWithoutALeaderEnds(t *testing.T) {
	api := bus.JetStreamAPI{Requests: unanswered{}}
	for name, read := range map[string]func(context.Context) error{
		"the summary": func(ctx context.Context) error {
			_, err := bus.ReadStreamSummary(ctx, api, "S")
			return err
		},
		"the last value": func(ctx context.Context) error {
			_, err := bus.LastValue(ctx, api, "S", "s.a", "test")
			return err
		},
		"the next value": func(ctx context.Context) error {
			_, err := bus.NextValue(ctx, api, "S", "s.>", 1)
			return err
		},
		"the subjects": func(ctx context.Context) error {
			_, err := bus.ListSubjects(ctx, api, "S", "s.>")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				for _, allowed := range []context.Context{t.Context(), ctx} {
					began := time.Now()
					require.ErrorIs(t, read(allowed), context.DeadlineExceeded)
					require.Equal(t, bus.RequestTimeout, time.Since(began))
				}
			})
		})
	}
}

const (
	ownSummary   = `{"config":{"name":"S","metadata":{"envoy_stream_id":"own"}},"state":{"last_seq":7},"cluster":{"leader":"n1"}}`
	otherSummary = `{"config":{"name":"T","metadata":{"envoy_stream_id":"other"}},"state":{"last_seq":9},"cluster":{"leader":"n1"}}`
	ownValue     = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
	otherValue   = `{"message":{"subject":"t.a","seq":9,"data":"eQ=="}}`
	ownPage      = `{"total":1,"config":{"name":"S"},"state":{"subjects":{"s.a":1}},"cluster":{"leader":"n1"}}`
	otherPage    = `{"total":1,"config":{"name":"S"},"state":{"subjects":{"t.a":1}},"cluster":{"leader":"n1"}}`
)

var readsOfAStream = map[string]struct {
	own, other string
	want       any
	read       func(ctx context.Context, api bus.JetStreamAPI) (any, error)
}{
	"the summary": {ownSummary, otherSummary, bus.StreamSummary{ID: "own", LastSeq: 7}, func(ctx context.Context, api bus.JetStreamAPI) (any, error) {
		return bus.ReadStreamSummary(ctx, api, "S")
	}},
	"the last value": {ownValue, otherValue, bus.StreamValue{Subject: "s.a", Seq: 7, Data: []byte("x")}, func(ctx context.Context, api bus.JetStreamAPI) (any, error) {
		return bus.LastValue(ctx, api, "S", "s.a", "test")
	}},
	"the next value": {ownValue, otherValue, bus.StreamValue{Subject: "s.a", Seq: 7, Data: []byte("x")}, func(ctx context.Context, api bus.JetStreamAPI) (any, error) {
		return bus.NextValue(ctx, api, "S", "s.>", 1)
	}},
	"the subjects": {ownPage, otherPage, []string{"s.a"}, func(ctx context.Context, api bus.JetStreamAPI) (any, error) {
		return bus.ListSubjects(ctx, api, "S", "s.>")
	}},
}

func TestAReadOfAStreamRefusesACrossedAnswer(t *testing.T) {
	for name, row := range readsOfAStream {
		t.Run(name, func(t *testing.T) {
			once := answers{row.other, row.own}
			got, err := row.read(t.Context(), bus.JetStreamAPI{Requests: &once})
			require.NoError(t, err)
			require.Equal(t, row.want, got)
			require.Empty(t, once)
			twice := answers{row.other, row.other}
			_, err = row.read(t.Context(), bus.JetStreamAPI{Requests: &twice})
			require.ErrorIs(t, err, bus.ErrCrossed)
			require.Empty(t, twice)
		})
	}
}

type lateThenSilent struct {
	unanswered
	late string
}

func (l *lateThenSilent) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if l.late == "" {
		return l.unanswered.RequestWithContext(ctx, subject, data)
	}
	time.Sleep(bus.RequestTimeout - time.Second)
	late := l.late
	l.late = ""
	return &nats.Msg{Data: []byte(late)}, nil
}

func TestTheTryAfterACrossedAnswerHasOnlyTheTimeThatIsLeft(t *testing.T) {
	for name, row := range readsOfAStream {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				began := time.Now()
				_, err := row.read(t.Context(), bus.JetStreamAPI{Requests: &lateThenSilent{late: row.other}})
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.Equal(t, bus.RequestTimeout, time.Since(began))
			})
		})
	}
}

type answers []string

func (a *answers) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	next := (*a)[0]
	*a = (*a)[1:]
	return &nats.Msg{Data: []byte(next)}, nil
}

func TestAValueThatTheFirstReadMissesIsJudgedByTheIndex(t *testing.T) {
	const (
		missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
		listed  = `{"config":{"name":"S"},"state":{"subjects":{"s.a":1}},"cluster":{"leader":"n1"}}`
		value   = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
	)
	for name, row := range map[string]struct {
		answers answers
		want    bus.StreamValue
		err     error
	}{
		"a value that has come since":  {answers{missing, listed, value}, bus.StreamValue{Subject: "s.a", Seq: 7, Data: []byte("x")}, nil},
		"a value that goes on missing": {answers{missing, listed, missing, listed, missing}, bus.StreamValue{}, bus.ErrUnreadableSubject},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := bus.LastValue(t.Context(), bus.JetStreamAPI{Requests: &row.answers}, "S", "s.a", "test")
			require.ErrorIs(t, err, row.err)
			require.Equal(t, row.want, got)
			require.Empty(t, row.answers)
		})
	}
}
