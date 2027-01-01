package stores

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const fanoutInfo = `{"config":{"name":"KV_envoy_fanout","metadata":{"envoy_stream_id":"fanout-a"}},"state":{"first_seq":1,"last_seq":9},"cluster":{"leader":"n1"}}`

type fanoutExchange struct {
	subject string
	body    string
	answer  string
}

type fanoutAnswers struct {
	pending []fanoutExchange
}

func (a *fanoutAnswers) RequestWithContext(_ context.Context, subject string, body []byte) (*nats.Msg, error) {
	if len(a.pending) == 0 {
		return nil, fmt.Errorf("unexpected fanout request to %s", subject)
	}
	next := a.pending[0]
	a.pending = a.pending[1:]
	if subject != next.subject || string(body) != next.body {
		return nil, fmt.Errorf("fanout request was %s %s, want %s %s", subject, body, next.subject, next.body)
	}
	return &nats.Msg{Data: bustest.NamedInfo(subject, []byte(next.answer))}, nil
}

func fanoutValue(t *testing.T, key, body string) string {
	t.Helper()
	value, err := json.Marshal(map[string]any{"message": map[string]any{"subject": "$KV.envoy_fanout." + key, "seq": 7, "data": []byte(body)}})
	require.NoError(t, err)
	return string(value)
}

func fanoutStore(t *testing.T, key, body string) (*Store, *fanoutAnswers) {
	t.Helper()
	answers := &fanoutAnswers{pending: []fanoutExchange{
		{subject: "$JS.API.STREAM.INFO.KV_envoy_fanout", answer: fanoutInfo},
		{subject: "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", body: `{"last_by_subj":"$KV.envoy_fanout.` + key + `"}`, answer: fanoutValue(t, key, body)},
		{subject: "$JS.API.STREAM.INFO.KV_envoy_fanout", answer: fanoutInfo},
	}}
	api := bus.JetStreamAPI{Requests: answers}
	return &Store{places: NewPlaces(), api: api, infoAPI: api}, answers
}

func TestFanoutReadsUseTheirCanonicalKeysAndKeepBothPositions(t *testing.T) {
	for _, row := range []struct {
		key  string
		body string
		read func(*Store) (BucketReading, any, error)
		want any
	}{
		{
			key: "newest.4.a", body: `{"copy":"0","mailbox_id":"mail-a","log_id":"log-a","list":{"log_seq":"9","first_seq":"8","write_id":"11111111111111111111111111111111","stored_at":"11","log_id":"log-a","records_id":"records-a"}}`,
			read: func(s *Store) (BucketReading, any, error) {
				r, v, err := s.ReadFanoutRow(t.Context(), "a")
				return r, v, err
			},
			want: native.FanoutRow{MailboxID: "mail-a", LogID: "log-a", List: &native.FanoutListEntry{LogSeq: 9, FirstSeq: 8, WriteID: strings.Repeat("1", 32), StoredAt: 11, LogID: "log-a", RecordsID: "records-a"}},
		},
		{
			key: "place.4", body: `{"log_id":"log-a","log_seq":"10","log_at":"12","mailbox_id":"mail-a","mailbox_seq":"91","named_seq":"81","named_log_id":"log-a","named_at":"13","empty_at":"14"}`,
			read: func(s *Store) (BucketReading, any, error) {
				r, v, err := s.ReadFanoutPlace(t.Context(), 4)
				return r, v, err
			},
			want: native.FanoutPlace{LogID: "log-a", LogSeq: 10, LogAt: 12, MailboxID: "mail-a", MailboxSeq: 91, NamedSeq: 81, NamedLogID: "log-a", NamedAt: 13, EmptyAt: 14},
		},
		{
			key: "owner.4", body: `{"process":"process-a"}`,
			read: func(s *Store) (BucketReading, any, error) {
				r, v, err := s.ReadFanoutOwner(t.Context(), 4)
				return r, v, err
			},
			want: native.FanoutOwner{Process: "process-a"},
		},
		{
			key: "behind.4.a", body: `{"log_id":"log-a","log_seq":"10","list":{ "topics" : [] },"list_log_seq":"9","list_log_id":"log-a","list_write_id":"11111111111111111111111111111111","list_count_from":"8","change":"2","reason":"copies_in_line"}`,
			read: func(s *Store) (BucketReading, any, error) {
				r, v, err := s.ReadFanoutBehind(t.Context(), "a")
				return r, v, err
			},
			want: native.FanoutBehind{LogID: "log-a", LogSeq: 10, List: json.RawMessage(`{ "topics" : [] }`), ListLogSeq: 9, ListLogID: "log-a", ListWriteID: strings.Repeat("1", 32), ListCountFrom: 8, Change: 2, Reason: native.FanoutBehindCopiesInLine},
		},
		{
			key: "sign.4", body: `{"store":"log-a","bucket":"fanout-a","seq":"10","publication_digest":"` + strings.Repeat("a", 64) + `","stored_at":"12"}`,
			read: func(s *Store) (BucketReading, any, error) {
				r, v, err := s.ReadFanoutSign(t.Context(), 4)
				return r, v, err
			},
			want: native.FanoutSign{Store: "log-a", Bucket: "fanout-a", Seq: 10, PublicationDigest: strings.Repeat("a", 64), StoredAt: 12},
		},
		{
			key: "loss.mailboxes", body: `{"value":"11111111111111111111111111111111","before":"22222222222222222222222222222222","through":"91","at":"1798500000000","stream_id":"mail-a"}`,
			read: func(s *Store) (BucketReading, any, error) {
				r, v, err := s.ReadFanoutLoss(t.Context(), "mailboxes")
				return r, v, err
			},
			want: native.FanoutLoss{Value: strings.Repeat("1", 32), Before: strings.Repeat("2", 32), Through: 91, At: 1798500000000, StreamID: "mail-a"},
		},
	} {
		t.Run(strings.ReplaceAll(row.key, ".", "_"), func(t *testing.T) {
			store, answers := fanoutStore(t, row.key, row.body)
			reading, value, err := row.read(store)
			require.NoError(t, err)
			require.Equal(t, row.want, value)
			require.Equal(t, row.key, reading.Key)
			require.Equal(t, "fanout-a", reading.Info.ID)
			require.Equal(t, uint64(7), reading.Value.Seq)
			require.Equal(t, []byte(row.body), reading.Value.Data)
			require.Empty(t, answers.pending)
		})
	}
}

func TestFanoutReadersRefuseMalformedValuesAndInvalidKeys(t *testing.T) {
	for _, body := range []string{`{}`, `{"process":""}`, `{"process":"` + strings.Repeat("a", native.FanoutOwnerMaxBytes) + `"}`} {
		store, answers := fanoutStore(t, "owner.4", body)
		_, _, err := store.ReadFanoutOwner(t.Context(), 4)
		require.Error(t, err)
		require.Empty(t, answers.pending)
	}
	store := &Store{}
	_, _, err := store.ReadFanoutRow(t.Context(), "a.b")
	require.Error(t, err)
	_, _, err = store.ReadFanoutBehind(t.Context(), strings.Repeat("a", 201))
	require.Error(t, err)
	_, _, err = store.ReadFanoutPlace(t.Context(), native.FanoutSlices)
	require.Error(t, err)
	_, _, err = store.ReadFanoutOwner(t.Context(), -1)
	require.Error(t, err)
	_, _, err = store.ReadFanoutSign(t.Context(), native.FanoutSlices)
	require.Error(t, err)
	_, _, err = store.ReadFanoutLoss(t.Context(), "other")
	require.Error(t, err)
}

func TestAnIndexedMissingFanoutRowIsNotAnEmptyRow(t *testing.T) {
	for _, listed := range []bool{false, true} {
		t.Run(fmt.Sprint(listed), func(t *testing.T) {
			index := fanoutInfo
			if listed {
				index = `{"config":{"name":"KV_envoy_fanout"},"state":{"subjects":{"$KV.envoy_fanout.newest.4.a":1}},"cluster":{"leader":"n1"}}`
			}
			const missing = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
			replies := []string{fanoutInfo, missing, index, fanoutInfo}
			if listed {
				replies = []string{fanoutInfo, missing, index, missing, index, missing}
			}
			store := recordStore(t, replies...)
			reading, row, err := store.ReadFanoutRow(t.Context(), "a")
			if listed {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, "fanout-a", reading.Info.ID)
				require.Zero(t, reading.Value.Seq)
			}
			require.Equal(t, native.FanoutRow{}, row)
		})
	}
}
