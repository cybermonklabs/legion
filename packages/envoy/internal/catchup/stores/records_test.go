package stores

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
)

type recordAnswers struct {
	t       *testing.T
	answers []string
}

func (r *recordAnswers) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	r.t.Helper()
	if len(r.answers) == 0 {
		return nil, errors.New("no record answer scripted")
	}
	next := r.answers[0]
	r.answers = r.answers[1:]
	return answerAbout(subject, []byte(next)), nil
}

func answerAbout(subject string, answer []byte) *nats.Msg {
	stream, isInfo := strings.CutPrefix(subject, "$JS.API.STREAM.INFO.")
	var fields, config map[string]json.RawMessage
	if !isInfo || json.Unmarshal(answer, &fields) != nil || fields["state"] == nil {
		return &nats.Msg{Data: answer}
	}
	_ = json.Unmarshal(fields["config"], &config)
	if config == nil {
		config = map[string]json.RawMessage{}
	}
	config["name"], _ = json.Marshal(stream)
	fields["config"], _ = json.Marshal(config)
	named, _ := json.Marshal(fields)
	return &nats.Msg{Data: named}
}

const recordInfo = `{"config":{"name":"KV_envoy_session_records","metadata":{"envoy_stream_id":"records-a"},"max_age":259200000000000,"max_msgs_per_subject":1,"max_msg_size":393216,"max_bytes":68719476736,"max_msgs":-1,"deny_delete":true,"storage":"file","num_replicas":3,"discard":"new"},"state":{"first_seq":1,"last_seq":9},"cluster":{"leader":"n1","leader_since":"2026-01-01T00:00:00Z"}}`

func storedRecord(t *testing.T, value string, seq uint64) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "$KV.envoy_session_records.session.ses_a", "seq": seq, "data": []byte(value)}})
	require.NoError(t, err)
	return string(body)
}

func recordStore(t *testing.T, replies ...string) *Store {
	t.Helper()
	api := bus.JetStreamAPI{Requests: &recordAnswers{t: t, answers: replies}}
	return &Store{places: NewPlaces(), api: api, infoAPI: api}
}

func TestARecordWriteWithNoAnswerIsReadAgain(t *testing.T) {
	for _, failure := range []error{context.DeadlineExceeded, jetstream.ErrKeyRevisionMismatch} {
		t.Run(failure.Error(), func(t *testing.T) {
			body := " {\"place\":7}\n"
			s := recordStore(t, recordInfo, storedRecord(t, body, 9), recordInfo)
			at := Record{Key: "session.ses_a", StoreID: "records-a", Value: bus.StreamValue{Seq: 8}}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			got, err := s.changeRecord(ctx, time.Millisecond, at, []byte(body), false, false, func(context.Context, uint64) (uint64, error) { return 0, failure })
			require.NoError(t, err)
			require.Equal(t, Stored, got.Operation)
			require.Equal(t, []byte(body), got.Current.Value.Data)
			require.Equal(t, uint64(9), got.Current.Value.Seq)
		})
	}
}

func TestACompetingRecordIsReturnedWithoutOverwritingIt(t *testing.T) {
	s := recordStore(t, recordInfo, storedRecord(t, "other", 9), recordInfo)
	at := Record{Key: "session.ses_a", StoreID: "records-a", Value: bus.StreamValue{Seq: 8}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	got, err := s.changeRecord(ctx, time.Millisecond, at, []byte("mine"), false, false, func(context.Context, uint64) (uint64, error) { return 0, jetstream.ErrKeyRevisionMismatch })
	require.NoError(t, err)
	require.Equal(t, NotStored, got.Operation)
	require.Equal(t, []byte("other"), got.Current.Value.Data)
	require.Error(t, got.WriteError)
}

func TestAListedUnreadableRecordIsNeverAnEmptyKey(t *testing.T) {
	const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
	const listed = `{"state":{"subjects":{"$KV.envoy_session_records.session.ses_a":1}},"cluster":{"leader":"n1"}}`
	s := recordStore(t, recordInfo, missing, listed, missing, listed, missing)
	_, err := s.ReadRecord(t.Context(), "session.ses_a")
	require.ErrorIs(t, err, bus.ErrUnreadableSubject)
}

func TestARecordFromAnotherStoreCannotBecomeAWriteCondition(t *testing.T) {
	s := recordStore(t, recordInfo, recordInfo)
	called := false
	_, err := s.changeRecord(t.Context(), time.Millisecond, Record{Key: "session.ses_a", StoreID: "older-records"}, []byte("mine"), false, false, func(context.Context, uint64) (uint64, error) {
		called = true
		return 1, nil
	})
	require.ErrorIs(t, err, bus.ErrStreamIdentityChanged)
	require.False(t, called)
}

func TestAFirstWriteRetryRecognizesItsStoredBytes(t *testing.T) {
	const indexed = `{"state":{"subjects":{"$KV.envoy_session_records.session.ses_a":1}},"cluster":{"leader":"n1"}}`
	body := `{"v":1,"place":7}`
	s := recordStore(t, indexed, storedRecord(t, body, 9), recordInfo, storedRecord(t, body, 9), recordInfo)
	called := false
	got, err := s.changeRecord(t.Context(), time.Millisecond, Record{Key: "session.ses_a", StoreID: "records-a"}, []byte(body), false, true, func(context.Context, uint64) (uint64, error) {
		called = true
		return 0, nil
	})
	require.NoError(t, err)
	require.False(t, called)
	require.Equal(t, Stored, got.Operation)
	require.Equal(t, Unknown, got.Attempt)
	require.Equal(t, uint64(9), got.Revision)
}

type remadeRecords struct {
	first, later, marker string
	asked                int
}

func (r *remadeRecords) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	r.asked++
	switch {
	case strings.Contains(subject, ".STREAM.MSG.GET."):
		return &nats.Msg{Data: []byte(r.marker)}, nil
	case r.asked == 1:
		return &nats.Msg{Data: []byte(r.first)}, nil
	default:
		return &nats.Msg{Data: []byte(r.later)}, nil
	}
}

func TestAFirstWriteAsksForTheStoreAfterItsKey(t *testing.T) {
	info := func(identity string, marked bool) string {
		subjects := ""
		if marked {
			subjects = `"` + recordsSubject + `session.ses_a":1`
		}
		body := strings.Replace(recordInfo, `"last_seq":9`, `"last_seq":9,"subjects":{`+subjects+`}`, 1)
		return strings.Replace(body, `"records-a"`, `"`+identity+`"`, 1)
	}
	for _, row := range []struct {
		name         string
		first, later string
		marker       uint64
		want         error
		asked        int
	}{
		{"nothing_there", info("records-a", false), info("records-a", false), 0, nil, 2},
		{"marker_at_the_end", info("records-a", true), info("records-a", true), 9, nil, 3},
		{"marker_above_the_end", info("records-a", true), info("records-a", true), 12, bus.ErrStreamWentBack, 3},
		{"made_anew", info("records-a", false), info("records-b", false), 0, bus.ErrStreamIdentityChanged, 2},
		{"made_anew_with_a_marker", info("records-a", false), info("records-b", true), 2, bus.ErrStreamIdentityChanged, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			marker, err := json.Marshal(map[string]any{"message": map[string]any{"subject": recordsSubject + "session.ses_a", "seq": row.marker, "hdrs": []byte("NATS/1.0\r\nKV-Operation: DEL\r\n\r\n")}})
			require.NoError(t, err)
			answers := &remadeRecords{first: row.first, later: row.later, marker: string(marker)}
			api := bus.JetStreamAPI{Requests: answers}
			s := &Store{places: NewPlaces(), api: api, infoAPI: api}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			var sent []uint64
			got, err := s.changeRecord(ctx, time.Millisecond, Record{Key: "session.ses_a", StoreID: "records-a"}, []byte("mine"), false, false, func(_ context.Context, revision uint64) (uint64, error) {
				sent = append(sent, revision)
				return 10, nil
			})
			require.ErrorIs(t, err, row.want)
			require.Equal(t, row.asked, answers.asked)
			if row.want != nil {
				require.Empty(t, sent)
				require.Zero(t, got)
				return
			}
			require.Equal(t, []uint64{row.marker}, sent)
			require.Equal(t, Stored, got.Operation)
			require.Equal(t, "records-a", got.StoreID)
		})
	}
}

func TestADeleteRetryDoesNotClaimSomebodyElsesMarker(t *testing.T) {
	body, err := json.Marshal(map[string]any{"message": map[string]any{"subject": recordsSubject + "session.ses_a", "seq": 9, "hdrs": []byte("NATS/1.0\r\nKV-Operation: DEL\r\n\r\n")}})
	require.NoError(t, err)
	s := recordStore(t, recordInfo, string(body), recordInfo)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	at := Record{Key: "session.ses_a", StoreID: "records-a", Value: bus.StreamValue{Seq: 8}}
	got, err := s.changeRecord(ctx, time.Millisecond, at, nil, true, true, func(context.Context, uint64) (uint64, error) {
		return 0, jetstream.ErrKeyRevisionMismatch
	})
	require.NoError(t, err)
	require.True(t, got.Current.Value.Marker)
	require.Equal(t, Unknown, got.Operation)
	require.Equal(t, NotStored, got.Attempt)
}

func TestAHigherRecordVersionCannotBeDeletedOrOverwritten(t *testing.T) {
	at := Record{Key: "session.ses_a", StoreID: "records-a", Value: bus.StreamValue{Seq: 8, Data: []byte(`{"v":2}`)}}
	s := &Store{}
	_, err := s.WriteRecord(t.Context(), time.Millisecond, at, []byte(`{"v":1}`), false)
	require.ErrorIs(t, err, ErrRecordVersion)
	_, err = s.DeleteRecord(t.Context(), time.Millisecond, at, false)
	require.ErrorIs(t, err, ErrRecordVersion)
}
