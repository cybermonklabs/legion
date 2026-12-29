package bus_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
)

type streamAnswers struct {
	t        *testing.T
	replies  []string
	requests []string
}

func (a *streamAnswers) RequestWithContext(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
	a.t.Helper()
	a.requests = append(a.requests, subject+" "+string(data))
	require.NotEmpty(a.t, a.replies)
	next := a.replies[0]
	a.replies = a.replies[1:]
	return &nats.Msg{Data: []byte(next)}, nil
}

const exactInfo = `{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"first_seq":4,"last_seq":9},"cluster":{"leader":"n1","replicas":[{"name":"n2"},{"name":"n3"}]}}`

func TestAnExactReadNeverSubstitutesAHigherNumber(t *testing.T) {
	for name, row := range map[string]struct {
		message  string
		err      error
		returned uint64
	}{
		"missing": {`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`, bus.ErrNoMessage, 0},
		"higher":  {`{"message":{"subject":"s.a","seq":8,"data":"eA=="}}`, bus.ErrWrongSequence, 8},
	} {
		t.Run(name, func(t *testing.T) {
			answers := &streamAnswers{t: t, replies: []string{exactInfo, row.message, exactInfo}}
			got, err := bus.ExactValue(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", 7)
			require.ErrorIs(t, err, row.err)
			require.Zero(t, got.Value)
			require.Equal(t, row.returned, got.ReturnedSequence)
			require.Equal(t, "store-a", got.Info.ID)
			require.Equal(t, uint64(4), got.Info.State.FirstSeq)
			require.Equal(t, uint64(9), got.Info.State.LastSeq)
			require.Equal(t, "$JS.API.STREAM.MSG.GET.S {\"seq\":7}", answers.requests[1])
		})
	}
}

func TestAnExactReadPreservesStoredBytesAndTime(t *testing.T) {
	header := []byte("NATS/1.0\r\nEnvoy-List-Write: 0123456789abcdef0123456789abcdef\r\n\r\n")
	body := []byte(" {\"topics\": []}\n")
	stored := time.Date(2026, 12, 29, 1, 2, 3, 456, time.UTC)
	message, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "s.a", "seq": 7, "hdrs": header, "data": body, "time": stored}})
	require.NoError(t, err)
	answers := &streamAnswers{t: t, replies: []string{exactInfo, string(message), exactInfo}}
	got, err := bus.ExactValue(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", 7)
	require.NoError(t, err)
	require.Equal(t, header, got.Value.Header)
	require.Equal(t, body, got.Value.Data)
	require.Equal(t, stored, got.Value.StoredAt)
	require.Equal(t, uint64(7), got.Value.Seq)
}

func TestAStoreRemadeDuringAnExactReadSuppliesNoValue(t *testing.T) {
	answers := &streamAnswers{t: t, replies: []string{exactInfo, `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`, `{"config":{"metadata":{"envoy_stream_id":"store-b"}},"state":{"first_seq":1,"last_seq":7},"cluster":{"leader":"n1"}}`}}
	got, err := bus.ExactValue(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", 7)
	require.ErrorIs(t, err, bus.ErrStreamIdentityChanged)
	require.Zero(t, got.Value)
	require.Equal(t, "store-b", got.Info.ID)
}

func TestStreamInfoMustComeFromTheLeader(t *testing.T) {
	answers := &streamAnswers{t: t, replies: []string{`{"config":{"metadata":{"envoy_stream_id":"store-a"}},"state":{"last_seq":9},"cluster":{"leader":"n2","replicas":[{"name":"n2"}]}}`}}
	_, err := bus.ReadStreamInfo(t.Context(), bus.JetStreamAPI{Requests: answers}, "S")
	require.Error(t, err)
}

func TestANewestReadingCannotReturnAnotherSubject(t *testing.T) {
	answers := &streamAnswers{t: t, replies: []string{`{"message":{"subject":"s.other","seq":7,"data":"eA=="}}`}}
	got, err := bus.LastValue(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", "s.a", "test")
	require.Error(t, err)
	require.Zero(t, got)
}

func TestTheRawExactReadSendsOnlyTheNumber(t *testing.T) {
	for name, row := range map[string]struct {
		reply    string
		want     error
		returned uint64
	}{
		"stored":      {`{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`, nil, 0},
		"missing":     {`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`, bus.ErrNoMessage, 0},
		"substituted": {`{"message":{"subject":"s.a","seq":8,"data":"eA=="}}`, bus.ErrWrongSequence, 8},
	} {
		t.Run(name, func(t *testing.T) {
			answers := &streamAnswers{t: t, replies: []string{row.reply}}
			got, err := bus.ReadExactValue(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", 7)
			require.ErrorIs(t, err, row.want)
			require.Equal(t, []string{`$JS.API.STREAM.MSG.GET.S {"seq":7}`}, answers.requests)
			require.Equal(t, row.returned, got.ReturnedSequence)
			if row.want != nil {
				require.Zero(t, got.Value)
			} else {
				require.Equal(t, uint64(7), got.Value.Seq)
				require.Equal(t, []byte("x"), got.Value.Data)
			}
		})
	}
}

func TestTheSubjectIndexKeepsItsOwnIdentityAndBounds(t *testing.T) {
	const page = `{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"first_seq":4,"last_seq":9,"subjects":{"s.b":1,"s.a":1}},"total":2,"cluster":{"leader":"n1"}}`
	answers := &streamAnswers{t: t, replies: []string{page}}
	subjects, info, err := bus.ListSubjectsInfo(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", "s.>")
	require.NoError(t, err)
	require.Equal(t, []string{"s.a", "s.b"}, subjects)
	require.Equal(t, "store-a", info.ID)
	require.Equal(t, uint64(9), info.State.LastSeq)
	require.Len(t, answers.requests, 1)
	subject, request, found := strings.Cut(answers.requests[0], " ")
	require.True(t, found)
	require.Equal(t, "$JS.API.STREAM.INFO.S", subject)
	require.JSONEq(t, `{"subjects_filter":"s.>"}`, request)
}

func TestAChangingSubjectIndexNeverCountsAsWhole(t *testing.T) {
	const first = `{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"first_seq":4,"last_seq":9,"subjects":{"s.a":1}},"total":2,"cluster":{"leader":"n1"}}`
	for _, second := range []string{
		`{"config":{"name":"S","metadata":{"envoy_stream_id":"store-b"}},"state":{"last_seq":9,"subjects":{"s.b":1}},"total":2,"cluster":{"leader":"n1"}}`,
		`{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"last_seq":10,"subjects":{"s.b":1}},"total":2,"cluster":{"leader":"n1"}}`,
	} {
		answers := &streamAnswers{t: t, replies: []string{first, second}}
		subjects, _, err := bus.ListSubjectsInfo(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", "s.>")
		require.Error(t, err)
		require.Empty(t, subjects)
	}
}
