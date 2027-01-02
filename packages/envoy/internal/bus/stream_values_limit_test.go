package bus_test

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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

const (
	ownSummary   = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"S","metadata":{"envoy_stream_id":"own"}},"state":{"last_seq":7},"cluster":{"leader":"n1"}}`
	otherSummary = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":"T","metadata":{"envoy_stream_id":"other"}},"state":{"last_seq":9},"cluster":{"leader":"n1"}}`
	ownValue     = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
	otherValue   = `{"message":{"subject":"t.a","seq":9,"data":"eQ=="}}`
	ownPage      = `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":1,"config":{"name":"S"},"state":{"subjects":{"s.a":1}},"cluster":{"leader":"n1"}}`
	otherPage    = `{"type":"io.nats.jetstream.api.v1.stream_info_response","total":1,"config":{"name":"S"},"state":{"subjects":{"t.a":1}},"cluster":{"leader":"n1"}}`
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
	"the count": {ownPage, otherPage, uint64(1), func(ctx context.Context, api bus.JetStreamAPI) (any, error) {
		return bus.CountOnSubject(ctx, api, "S", "s.a")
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
			require.ErrorIs(t, err, bus.ErrOtherAnswer)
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
		value   = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
	)
	listed := bus.InfoOf("S", `"state":{"subjects":{"s.a":1}},"cluster":{"leader":"n1"}`)
	for name, row := range map[string]struct {
		subject string
		answers answers
		want    bus.StreamValue
		err     error
	}{
		"a value that has come since":  {"s.a", answers{missing, listed, value}, bus.StreamValue{Subject: "s.a", Seq: 7, Data: []byte("x")}, nil},
		"a value that goes on missing": {"s.a", answers{missing, listed, missing, listed, missing}, bus.StreamValue{}, bus.ErrUnreadableSubject},
		"one under a wildcard":         {"s.>", answers{missing, listed, missing, listed, missing}, bus.StreamValue{}, bus.ErrUnreadableSubject},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := bus.LastValue(t.Context(), bus.JetStreamAPI{Requests: &row.answers}, "S", row.subject, "test")
			require.ErrorIs(t, err, row.err)
			require.Equal(t, row.want, got)
			require.Empty(t, row.answers)
		})
	}
}

func TestAnAnswerToAnotherRequestIsRefused(t *testing.T) {
	const (
		missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
		value   = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
		other   = `{"message":{"subject":"x.\n","seq":7,"data":"eA=="}}`
		written = `{"stream":"S","seq":7}`

		typed     = `{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":`
		config    = `"metadata":{"` + bus.StreamIDMetadataKey + `":"log-one"}},"state":{"first_seq":2,"last_seq":7},"cluster":{"leader":"n1"}}`
		described = typed + `"S",` + config
		elsewhere = typed + `"T",` + config
	)
	listed := bus.InfoOf("S", `"state":{"subjects":{"s.a":1}},"cluster":{"leader":"n1"}`)
	index := bus.InfoOf("S", `"state":{"subjects":{"x.\n":3}},"cluster":{"leader":"n1"}`)
	last := func(subject string) func(bus.JetStreamAPI) (any, error) {
		return func(api bus.JetStreamAPI) (any, error) { return bus.LastValue(t.Context(), api, "S", subject, "test") }
	}
	next := func(filter string, seq uint64) func(bus.JetStreamAPI) (any, error) {
		return func(api bus.JetStreamAPI) (any, error) { return bus.NextValue(t.Context(), api, "S", filter, seq) }
	}
	list := func(api bus.JetStreamAPI) (any, error) { return bus.ListSubjects(t.Context(), api, "S", "s.>") }
	count := func(api bus.JetStreamAPI) (any, error) { return bus.CountOnSubject(t.Context(), api, "S", "s.a") }
	summary := func(api bus.JetStreamAPI) (any, error) { return bus.ReadStreamSummary(t.Context(), api, "S") }
	stored := bus.StreamValue{Subject: "s.a", Seq: 7, Data: []byte("x")}
	for name, row := range map[string]struct {
		read    func(bus.JetStreamAPI) (any, error)
		answers answers
		want    any
		err     error
	}{
		"the last value":                               {last("s.a"), answers{value}, stored, nil},
		"the last value under a wildcard":              {last("s.*"), answers{value}, stored, nil},
		"the last value, of another subject":           {last("s.a"), answers{other, other}, nil, bus.ErrOtherAnswer},
		"the last value under a wildcard, of another":  {last("s.>"), answers{other, other}, nil, bus.ErrOtherAnswer},
		"the last value, of a write":                   {last("s.a"), answers{written, written}, nil, bus.ErrOtherAnswer},
		"the last value, of another at the next read":  {last("s.a"), answers{missing, listed, other, value}, stored, nil},
		"the last value, of a write at the next read":  {last("s.a"), answers{missing, listed, written, value}, stored, nil},
		"the last value, of others at each next read":  {last("s.a"), answers{missing, listed, other, written, other}, nil, bus.ErrNoLeaderAnswer},
		"the last value, behind the index of another":  {last("s.a"), answers{missing, index, listed, value}, stored, nil},
		"the last value, with the index of another":    {last("s.a"), answers{missing, index, index, index, index}, nil, bus.ErrNoLeaderAnswer},
		"the next value":                               {next("s.>", 7), answers{value}, stored, nil},
		"the next value, of another subject":           {next("s.>", 7), answers{other, other}, nil, bus.ErrOtherAnswer},
		"the next value, from before the asked number": {next("s.>", 8), answers{value, value}, nil, bus.ErrOtherAnswer},
		"the subjects":                                 {list, answers{listed}, []string{"s.a"}, nil},
		"the subjects, of another filter":              {list, answers{index, index}, nil, bus.ErrOtherAnswer},
		"the count":                                    {count, answers{listed}, uint64(1), nil},
		"the count, of another subject":                {count, answers{index, index}, nil, bus.ErrOtherAnswer},
		"the count, of another stream":                 {count, answers{elsewhere, elsewhere}, nil, bus.ErrOtherAnswer},
		"the subjects, of another stream":              {list, answers{elsewhere, elsewhere}, nil, bus.ErrOtherAnswer},
		"the last value, with another stream's index":  {last("s.a"), answers{missing, elsewhere, elsewhere, elsewhere, elsewhere}, nil, bus.ErrNoLeaderAnswer},
		"the summary":                                  {summary, answers{described}, bus.StreamSummary{ID: "log-one", FirstSeq: 2, LastSeq: 7}, nil},
		"the summary, of another stream":               {summary, answers{elsewhere, elsewhere}, nil, bus.ErrOtherAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := row.read(bus.JetStreamAPI{Requests: &row.answers})
			require.Empty(t, row.answers)
			if row.want != nil {
				require.NoError(t, err)
				require.Equal(t, row.want, got)
				return
			}
			require.ErrorIs(t, err, row.err)
			require.NotErrorIs(t, err, bus.ErrUnreadableSubject)
			require.NotErrorIs(t, err, bus.ErrNoMessage)
			require.NotErrorIs(t, err, jetstream.ErrMsgNotFound)
			require.NotContains(t, err.Error(), "\n")
		})
	}
}

func TestASequenceIsHeldByTheLeadersState(t *testing.T) {
	const (
		leader  = `"cluster":{"leader":"n1"}`
		another = `"cluster":{"leader":"n1","replicas":[{"name":"n1"}]}`
	)
	state := func(stream, from string, last, removed int, listed string) string {
		return bus.InfoOf(stream, fmt.Sprintf(`"state":{"first_seq":1,"last_seq":%d,"num_deleted":%d,"deleted":[%s]},%s`, last, removed, listed, from))
	}
	for name, row := range map[string]struct {
		answers answers
		want    bool
		err     error
	}{
		"nothing is removed inside the stream":                {answers{state("S", leader, 9, 0, "")}, true, nil},
		"another server than the leader answers":              {answers{state("S", another, 4, 0, "")}, false, bus.ErrNotFromLeader},
		"another stream's leader answers":                     {answers{state("OTHER", leader, 4, 0, "")}, false, bus.ErrOtherAnswer},
		"the leader lists it as removed":                      {answers{state("S", leader, 9, 1, ""), state("S", leader, 9, 1, "5")}, false, nil},
		"another server lists the removed ones":               {answers{state("S", leader, 9, 1, ""), state("S", another, 9, 1, "5")}, false, bus.ErrNotFromLeader},
		"too many are removed, and the first readable is 7":   {answers{state("S", leader, 9, 100_001, ""), `{"message":{"subject":"s.a","seq":7}}`}, false, nil},
		"too many are removed, and the leader reads no entry": {answers{state("S", leader, 9, 100_001, ""), `{"error":{"code":404,"err_code":10037}}`}, false, bus.ErrNoMessage},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := bus.HoldsSequence(t.Context(), bus.JetStreamAPI{Requests: &row.answers}, "S", 5)
			require.ErrorIs(t, err, row.err)
			require.Equal(t, row.want, got)
			require.Empty(t, row.answers)
		})
	}
}
