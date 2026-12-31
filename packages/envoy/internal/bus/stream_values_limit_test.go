package bus_test

import (
	"context"
	"fmt"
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
		"whether a sequence is held": func(ctx context.Context) error {
			_, err := bus.HoldsSequence(ctx, api, "S", 1)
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

func TestASequenceIsHeldByTheLeadersState(t *testing.T) {
	const (
		leader  = `"cluster":{"leader":"n1"}`
		another = `"cluster":{"leader":"n1","replicas":[{"name":"n1"}]}`
	)
	state := func(from string, first, last, removed int, listed string) string {
		return fmt.Sprintf(`{"state":{"first_seq":%d,"last_seq":%d,"num_deleted":%d,"deleted":[%s]},%s}`, first, last, removed, listed, from)
	}
	first := func(seq int) string { return fmt.Sprintf(`{"message":{"subject":"s.a","seq":%d}}`, seq) }
	for name, row := range map[string]struct {
		answers answers
		want    bool
		err     error
	}{
		"nothing is removed inside the stream":                {answers{state(leader, 1, 9, 0, "")}, true, nil},
		"another server than the leader answers":              {answers{state(another, 1, 4, 0, "")}, false, bus.ErrNotFromLeader},
		"the stream ends before it":                           {answers{state(leader, 1, 4, 0, "")}, false, nil},
		"the stream starts after it":                          {answers{state(leader, 6, 9, 0, "")}, false, nil},
		"it is the stream's first":                            {answers{state(leader, 5, 9, 2, "")}, true, nil},
		"the leader lists it as removed":                      {answers{state(leader, 1, 9, 1, ""), state(leader, 1, 9, 1, "5")}, false, nil},
		"the leader lists others as removed":                  {answers{state(leader, 1, 9, 1, ""), state(leader, 1, 9, 1, "4")}, true, nil},
		"another server lists the removed ones":               {answers{state(leader, 1, 9, 1, ""), state(another, 1, 9, 1, "5")}, false, bus.ErrNotFromLeader},
		"too many are removed, and the first readable is 7":   {answers{state(leader, 1, 9, 100_001, ""), first(7)}, false, nil},
		"too many are removed, and the first readable is 3":   {answers{state(leader, 1, 9, 100_001, ""), first(3)}, true, nil},
		"too many are removed, and the leader reads no entry": {answers{state(leader, 1, 9, 100_001, ""), `{"error":{"code":404,"err_code":10037}}`}, false, bus.ErrNoMessage},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := bus.HoldsSequence(t.Context(), bus.JetStreamAPI{Requests: &row.answers}, "S", 5)
			require.ErrorIs(t, err, row.err)
			require.Equal(t, row.want, got)
			require.Empty(t, row.answers)
		})
	}
}
