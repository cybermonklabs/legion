package bus

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestSenderBudgetTransportUsesLeaderGetAndStoredHeaders(t *testing.T) {
	request := func(_ context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if msg.Subject != "$JS.API.STREAM.MSG.GET.KV_envoy_sender_budget" || string(msg.Data) != `{"last_by_subj":"$KV.envoy_sender_budget.ses_a"}` {
			t.Fatalf("leader read = %s %s", msg.Subject, msg.Data)
		}
		raw, err := json.Marshal(map[string]any{"message": map[string]any{
			"subject": "$KV.envoy_sender_budget.ses_a",
			"seq":     7,
			"data":    []byte(`{"v":1,"b":2,"t":3}`),
			"hdrs":    []byte("NATS/1.0\r\nNats-TTL: 18s\r\n\r\n"),
			"time":    "2026-12-12T09:00:00Z",
		}})
		if err != nil {
			t.Fatal(err)
		}
		return &nats.Msg{Data: raw}, nil
	}
	got, err := senderBudgetLast(t.Context(), request, "KV_envoy_sender_budget", "$KV.envoy_sender_budget.ses_a")
	if err != nil || got.Sequence != 7 || string(got.Data) != `{"v":1,"b":2,"t":3}` || nats.Header(got.Header).Get(jetstream.MsgTTLHeader) != "18s" {
		t.Fatalf("leader record = %+v, %v", got, err)
	}
	_, err = senderBudgetLast(t.Context(), func(context.Context, *nats.Msg) (*nats.Msg, error) {
		return &nats.Msg{Data: []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)}, nil
	}, "KV_envoy_sender_budget", "$KV.envoy_sender_budget.ses_a")
	if !errors.Is(err, ErrNoMessage) {
		t.Fatalf("missing record = %v", err)
	}
}

func TestSenderBudgetTransportFencesOneWriteWithoutMutatingInput(t *testing.T) {
	header := map[string][]string{
		"Nats-TTL":                                    {"18s"},
		"Nats-Expected-Stream":                        {"other"},
		"Nats-Expected-Last-Subject-Sequence":         {"123"},
		"Nats-Expected-Last-Subject-Sequence-Subject": {">"},
	}
	want := map[string][]string{
		"Nats-TTL":                                    {"18s"},
		"Nats-Expected-Stream":                        {"other"},
		"Nats-Expected-Last-Subject-Sequence":         {"123"},
		"Nats-Expected-Last-Subject-Sequence-Subject": {">"},
	}
	calls := 0
	request := func(_ context.Context, msg *nats.Msg) (*nats.Msg, error) {
		calls++
		if msg.Subject != "$KV.envoy_sender_budget.ses_a" || string(msg.Data) != "record" || msg.Header.Get("Nats-TTL") != "18s" ||
			msg.Header.Get(jetstream.ExpectedStreamHeader) != "KV_envoy_sender_budget" || msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader) != "7" ||
			msg.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != "" || msg.Header.Get(jetstream.MsgIDHeader) != "" {
			t.Fatalf("conditional write = %+v", msg)
		}
		return &nats.Msg{Data: []byte(`{"stream":"KV_envoy_sender_budget","seq":8}`)}, nil
	}
	seq, err := senderBudgetPublish(t.Context(), request, "KV_envoy_sender_budget", SubjectWrite{Subject: "$KV.envoy_sender_budget.ses_a", Header: header, Data: []byte("record")}, "", 7)
	if err != nil || seq != 8 || calls != 1 || !reflect.DeepEqual(header, want) {
		t.Fatalf("publish = %d, %v, calls %d, input headers %v", seq, err, calls, header)
	}
}

func TestSenderBudgetTransportClassifiesConditionalAndPermanentRefusals(t *testing.T) {
	for _, row := range []struct {
		body string
		want error
	}{
		{`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 3"}}`, ErrWrongLastSequence},
		{`{"error":{"code":400,"err_code":10164,"description":"wrong last sequence"}}`, ErrWrongLastSequence},
		{`{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`, ErrStreamRefused},
		{`{"error":{"code":400,"err_code":10139,"description":"message TTL not permitted"}}`, ErrStreamRefused},
		{`{}`, ErrUnacknowledged},
		{`not-json`, ErrUnacknowledged},
	} {
		_, err := senderBudgetPublish(t.Context(), func(context.Context, *nats.Msg) (*nats.Msg, error) {
			return &nats.Msg{Data: []byte(row.body)}, nil
		}, "KV_envoy_sender_budget", SubjectWrite{Subject: "$KV.envoy_sender_budget.ses_a"}, "", 3)
		if !errors.Is(err, row.want) {
			t.Errorf("answer %s = %v, want %v", row.body, err, row.want)
		}
	}
	_, err := senderBudgetPublish(t.Context(), func(context.Context, *nats.Msg) (*nats.Msg, error) {
		return nil, nats.ErrNoResponders
	}, "KV_envoy_sender_budget", SubjectWrite{Subject: "$KV.envoy_sender_budget.ses_a"}, "", 0)
	if !errors.Is(err, ErrNoStreamResponder) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("no stream = %v", err)
	}
}

func TestSenderBudgetTransportRejectsMessageIDBeforeSending(t *testing.T) {
	_, err := senderBudgetPublish(t.Context(), func(context.Context, *nats.Msg) (*nats.Msg, error) {
		t.Fatal("sent a budget record carrying an id")
		return nil, nil
	}, "KV_envoy_sender_budget", SubjectWrite{Subject: "$KV.envoy_sender_budget.ses_a", Header: map[string][]string{"Nats-Msg-Id": {""}}}, "", 0)
	if !errors.Is(err, ErrPublishCarriesMsgID) {
		t.Fatalf("id refusal = %v", err)
	}
}
