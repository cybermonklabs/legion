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

type answers []string

func (a *answers) RequestWithContext(context.Context, string, []byte) (*nats.Msg, error) {
	next := (*a)[0]
	*a = (*a)[1:]
	return &nats.Msg{Data: []byte(next)}, nil
}

func TestAValueThatTheFirstReadMissesIsJudgedByTheIndex(t *testing.T) {
	const (
		missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
		listed  = `{"state":{"subjects":{"s.a":1}},"cluster":{"leader":"n1"}}`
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

func TestTheLastValueReadRefusesAnAnswerForAnotherSubject(t *testing.T) {
	const (
		other = `{"message":{"subject":"s.b","seq":8,"data":"eQ=="}}`
		value = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
	)
	for name, row := range map[string]struct {
		answers answers
		want    bus.StreamValue
		err     error
	}{
		"one such answer":  {answers{other, value}, bus.StreamValue{Subject: "s.a", Seq: 7, Data: []byte("x")}, nil},
		"two such answers": {answers{other, other}, bus.StreamValue{}, bus.ErrOtherSubject},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := bus.LastValue(t.Context(), bus.JetStreamAPI{Requests: &row.answers}, "S", "s.a", "test")
			require.ErrorIs(t, err, row.err)
			require.Equal(t, row.want, got)
			require.Empty(t, row.answers)
		})
	}
}

func TestListSubjectsAndNextValueRefuseASubjectOutsideTheirFilter(t *testing.T) {
	const (
		otherValue = `{"message":{"subject":"t.a","seq":8,"data":"eQ=="}}`
		value      = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
		otherPage  = `{"total":2,"state":{"subjects":{"s.b":1,"t.a":1}},"cluster":{"leader":"n1"}}`
		first      = `{"total":2,"state":{"subjects":{"s.a":1}},"cluster":{"leader":"n1"}}`
		second     = `{"total":2,"state":{"subjects":{"s.b":1}},"cluster":{"leader":"n1"}}`
	)
	next := func(ctx context.Context, api bus.JetStreamAPI) ([]string, error) {
		got, err := bus.NextValue(ctx, api, "S", "s.*", 1)
		if err != nil {
			return nil, err
		}
		return []string{got.Subject}, nil
	}
	list := func(ctx context.Context, api bus.JetStreamAPI) ([]string, error) {
		return bus.ListSubjects(ctx, api, "S", "s.*")
	}
	for name, row := range map[string]struct {
		read    func(context.Context, bus.JetStreamAPI) ([]string, error)
		answers answers
		want    []string
		err     error
	}{
		"one other value":       {next, answers{otherValue, value}, []string{"s.a"}, nil},
		"two other values":      {next, answers{otherValue, otherValue}, nil, bus.ErrOtherSubject},
		"one other first page":  {list, answers{otherPage, first, second}, []string{"s.a", "s.b"}, nil},
		"one other second page": {list, answers{first, otherPage, second}, []string{"s.a", "s.b"}, nil},
		"two other pages":       {list, answers{first, otherPage, otherPage}, nil, bus.ErrOtherSubject},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := row.read(t.Context(), bus.JetStreamAPI{Requests: &row.answers})
			require.ErrorIs(t, err, row.err)
			require.Equal(t, row.want, got)
			require.Empty(t, row.answers)
		})
	}
}
