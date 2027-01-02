package bus_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	return &nats.Msg{Data: bustest.NamedInfo(subject, []byte(next))}, nil
}

func TestAnExactReadPreservesStoredBytesAndTime(t *testing.T) {
	header := []byte("NATS/1.0\r\nEnvoy-List-Write: 0123456789abcdef0123456789abcdef\r\n\r\n")
	body := []byte(" {\"topics\": []}\n")
	stored := time.Date(2026, 12, 29, 1, 2, 3, 456, time.UTC)
	message, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "s.a", "seq": 7, "hdrs": header, "data": body, "time": stored}})
	require.NoError(t, err)
	answers := &streamAnswers{t: t, replies: []string{string(message)}}
	got, err := bus.ReadExactValue(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", 7)
	require.NoError(t, err)
	require.Equal(t, header, got.Value.Header)
	require.Equal(t, nats.Header{"Envoy-List-Write": {"0123456789abcdef0123456789abcdef"}}, got.Header)
	require.Equal(t, body, got.Value.Data)
	require.Equal(t, stored, got.Value.StoredAt)
	require.Equal(t, uint64(7), got.Value.Seq)
}

func TestAReadOfOneMessageAsksTheLeader(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 29, 1, 2, 3, 456, time.UTC)
	message := func(header string) string {
		answer, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "s.a", "seq": 7, "hdrs": []byte(header), "data": []byte("body"), "time": stored}})
		require.NoError(t, err)
		return string(answer)
	}
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	whole := &jetstream.RawStreamMsg{Subject: "s.a", Sequence: 7, Header: nats.Header{"Name": {"value"}}, Data: []byte("body"), Time: stored}
	for _, row := range []struct {
		name, request string
		read          func(context.Context, bus.JetStreamAPI) (*jetstream.RawStreamMsg, error)
	}{
		{"by its number", `$JS.API.STREAM.MSG.GET.S {"seq":7}`, func(ctx context.Context, api bus.JetStreamAPI) (*jetstream.RawStreamMsg, error) {
			return bus.MessageAt(ctx, api, "S", 7)
		}},
		{"the newest under a filter", `$JS.API.STREAM.MSG.GET.S {"last_by_subj":"s.\u003e"}`, func(ctx context.Context, api bus.JetStreamAPI) (*jetstream.RawStreamMsg, error) {
			return bus.NewestMessage(ctx, api, "S", "s.>")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := &streamAnswers{t: t, replies: []string{message("NATS/1.0\r\nName: value\r\n\r\n"), missing, message("no header block")}}
			api := bus.JetStreamAPI{Requests: answers}
			got, err := row.read(t.Context(), api)
			require.NoError(t, err)
			require.Equal(t, whole, got)
			_, err = row.read(t.Context(), api)
			require.ErrorIs(t, err, nats.ErrMsgNotFound)
			got, err = row.read(t.Context(), api)
			require.Error(t, err)
			require.NotErrorIs(t, err, nats.ErrMsgNotFound)
			require.Nil(t, got)
			require.Equal(t, []string{row.request, row.request, row.request}, answers.requests)
		})
	}
}

// Any client can set the header of a deleted key on a message of a stream that holds no keys.
func TestOnlyTheReadsOfAKeyDropTheBodyUnderADeletionsHeader(t *testing.T) {
	t.Parallel()
	const body = "a message with a text"
	message, err := json.Marshal(map[string]any{"message": map[string]any{
		"subject": "s.a", "seq": 7, "hdrs": []byte("NATS/1.0\r\nKV-Operation: DEL\r\n\r\n"), "data": []byte(body),
	}})
	require.NoError(t, err)
	reply := string(message)
	api := bus.JetStreamAPI{Requests: &streamAnswers{t: t, replies: []string{reply, reply, reply}}}
	got, err := bus.ReadExactValue(t.Context(), api, "S", 7)
	require.NoError(t, err)
	require.True(t, got.Value.Marker)
	require.Equal(t, body, string(got.Value.Data))
	key, err := bus.LastValue(t.Context(), api, "S", "s.a", "test")
	require.NoError(t, err)
	require.True(t, key.Marker)
	require.Nil(t, key.Data)
	key, err = bus.NextValue(t.Context(), api, "S", "s.>", 1)
	require.NoError(t, err)
	require.True(t, key.Marker)
	require.Nil(t, key.Data)
}

// NATS checks no more than the length of a header block, so a client can have a message stored whose header nobody can
// decode.
func TestAStoredMessageWithABrokenHeaderComesWithAnErrorOfItsOwn(t *testing.T) {
	t.Parallel()
	const stream = "BROKEN_HEADERS"
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"broken.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	api := bus.JetStreamAPI{Requests: conn}
	for _, row := range []struct{ name, subject, block string }{
		{"a line without a colon", "broken.line", "NATS/1.0\r\nName value\r\n\r\n"},
		{"no version", "broken.version", "Name: value\r\n\r\n"},
		{"no empty line at the end", "broken.end", "NATS/1.0\r\nName: value\r\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			before, err := js.StreamInfo(stream)
			require.NoError(t, err)
			testnats.PublishHeaderBlock(t, url, "", row.subject, []byte(row.block), []byte("body"))
			stored := testwait.Until(t, "the message to be stored", func() (nats.StreamState, bool) {
				info, err := js.StreamInfo(stream)
				if err != nil {
					return nats.StreamState{}, false
				}
				return info.State, info.State.LastSeq > before.State.LastSeq
			})

			ctx := testwait.Context(t)
			got, err := bus.ReadExactValue(ctx, api, stream, stored.LastSeq)
			require.ErrorIs(t, err, bus.ErrBrokenHeader)
			require.Equal(t, stored.LastSeq, got.Value.Seq)
			require.Equal(t, row.subject, got.Value.Subject)
			require.Equal(t, "body", string(got.Value.Data))
			require.Equal(t, row.block, string(got.Value.Header))
			require.Nil(t, got.Header)
			require.Equal(t, stored.LastTime, got.Value.StoredAt)

			record, err := bus.LastValue(ctx, api, stream, row.subject, "test")
			require.ErrorIs(t, err, bus.ErrBrokenHeader)
			require.Equal(t, got.Value, record)
			record, err = bus.NextValue(ctx, api, stream, row.subject, stored.LastSeq)
			require.ErrorIs(t, err, bus.ErrBrokenHeader)
			require.Equal(t, got.Value, record)
		})
	}
}

func TestStreamInfoMustComeFromTheLeader(t *testing.T) {
	answers := &streamAnswers{t: t, replies: []string{bus.InfoOf("S", `"state":{"last_seq":9},"cluster":{"leader":"n2","replicas":[{"name":"n2"}]}`)}}
	_, err := bus.ReadStreamInfo(t.Context(), bus.JetStreamAPI{Requests: answers}, "S")
	require.ErrorIs(t, err, bus.ErrNotFromLeader)
}

func TestAnAnswerAboutAnotherStreamIsAnUnavailableRead(t *testing.T) {
	t.Parallel()
	const other = `{"config":{"name":"S_OTHER","metadata":{"envoy_stream_id":"store-b"}},"state":{"last_seq":9},"cluster":{"leader":"n1"}}`
	for name, read := range map[string]func(bus.JetStreamAPI) error{
		"state": func(api bus.JetStreamAPI) error {
			_, err := bus.ReadStreamInfo(t.Context(), api, "S")
			return err
		},
		"index": func(api bus.JetStreamAPI) error {
			_, err := bus.ListSubjects(t.Context(), api, "S", "s.>")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, read(bus.JetStreamAPI{Requests: &streamAnswers{t: t, replies: []string{other}}}), "S_OTHER")
		})
	}
}

func TestANewestReadingCannotReturnAnotherSubject(t *testing.T) {
	answers := &streamAnswers{t: t, replies: []string{`{"message":{"subject":"s.other","seq":7,"data":"eA=="}}`}}
	got, err := bus.LastValue(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", "s.a", "test")
	require.ErrorIs(t, err, bus.ErrOtherAnswer)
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
		"unreadable":  {`{"error":{"code":500,"err_code":10051,"description":"could not open the block"}}`, bus.ErrNoMessage, 0},
		"substituted": {`{"message":{"subject":"s.a","seq":8,"data":"eA=="}}`, bus.ErrWrongSequence, 8},
	} {
		t.Run(name, func(t *testing.T) {
			answers := &streamAnswers{t: t, replies: []string{row.reply}}
			got, err := bus.ReadExactValue(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", 7)
			require.ErrorIs(t, err, row.want)
			require.Equal(t, row.returned != 0, errors.Is(err, bus.ErrOtherAnswer))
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
		`{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"last_seq":9},"total":1,"cluster":{"leader":"n1"}}`,
		`{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"last_seq":9},"total":2,"cluster":{"leader":"n1"}}`,
	} {
		answers := &streamAnswers{t: t, replies: []string{first, second}}
		subjects, _, err := bus.ListSubjectsInfo(t.Context(), bus.JetStreamAPI{Requests: answers}, "S", "s.>")
		require.Error(t, err)
		require.Empty(t, subjects)
	}
}

func TestAnIndexedAnswerNamesTheStoreOfEachIndexItRestsOn(t *testing.T) {
	const (
		missing  = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
		value    = `{"message":{"subject":"s.a","seq":7,"data":"eA=="}}`
		listed   = `{"config":{"name":"S","metadata":{"envoy_stream_id":"store-a"}},"state":{"last_seq":9,"subjects":{"s.a":1}},"cluster":{"leader":"n1"}}`
		empty    = `{"config":{"name":"S","metadata":{"envoy_stream_id":"store-b"}},"state":{"last_seq":3},"cluster":{"leader":"n1"}}`
		unnamed  = `{"config":{"name":"S"},"state":{"last_seq":4},"cluster":{"leader":"n1"}}`
		follower = `{"config":{"name":"S","metadata":{"envoy_stream_id":"store-c"}},"state":{"last_seq":2},"cluster":{"leader":"n1","replicas":[{"name":"n1"}]}}`
	)
	type index struct {
		id   string
		last uint64
	}
	for name, row := range map[string]struct {
		replies []string
		seq     uint64
		indexes []index
	}{
		"a value found at once":        {[]string{value}, 7, nil},
		"nothing there":                {[]string{missing, empty}, 0, []index{{"store-b", 3}}},
		"a store without an identity":  {[]string{missing, unnamed}, 0, []index{{"", 4}}},
		"a value listed and found":     {[]string{missing, listed, value}, 7, []index{{"store-a", 9}}},
		"a value listed and then gone": {[]string{missing, listed, missing, empty}, 0, []index{{"store-a", 9}, {"store-b", 3}}},
		"a follower's index":           {[]string{missing, follower, empty}, 0, []index{{"store-b", 3}}},
	} {
		t.Run(name, func(t *testing.T) {
			var indexes []index
			api := bus.JetStreamAPI{Requests: &streamAnswers{t: t, replies: row.replies}, Indexed: func(info bus.StreamInfo) {
				indexes = append(indexes, index{info.ID, info.State.LastSeq})
			}}
			got, err := bus.LastValue(t.Context(), api, "S", "s.a", "test")
			require.NoError(t, err)
			require.Equal(t, row.seq, got.Seq)
			require.Equal(t, row.indexes, indexes)
		})
	}
}
