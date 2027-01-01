package bus

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestNoWriteIntoNotificationsCarriesANegativeTTL(t *testing.T) {
	t.Parallel()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the record writers: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	js := client.JS()
	want := map[uint64]struct {
		subject string
		body    []byte
	}{}
	stored := func(what, subject string, body []byte, sequence uint64) {
		t.Helper()
		message, err := js.GetLastMsg(Stream, subject, nats.Context(ctx))
		if err != nil || message == nil {
			t.Fatalf("%s was acknowledged but its stored copy was not found: %v", what, err)
		}
		if sequence == 0 || message.Sequence != sequence || message.Subject != subject || !bytes.Equal(message.Data, body) {
			t.Fatalf("%s stored %+v, want acknowledged sequence %d on %s with body %s", what, message, sequence, subject, body)
		}
		want[sequence] = struct {
			subject string
			body    []byte
		}{subject, body}
		t.Logf("%s acknowledged and stored at %d on %s", what, sequence, subject)
	}
	bodyOf := func(value any) []byte {
		t.Helper()
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode the writer's value: %v", err)
		}
		return body
	}
	lastSequence := func(subject string) uint64 {
		t.Helper()
		message, err := js.GetLastMsg(Stream, subject, nats.Context(ctx))
		if err != nil {
			t.Fatalf("read the acknowledged write on %s: %v", subject, err)
		}
		return message.Sequence
	}

	const role, previous, successor = "ttl-proof", "ses_ttl_previous", "ses_ttl_successor"
	takeover := TakeoverSubject(role, previous, "attempt")
	record := TakeoverRecord{Role: role, Previous: previous, ClaimedAt: time.Now().UnixMilli()}
	if err := client.WriteTakeoverRecord(ctx, takeover, record); err != nil {
		t.Fatalf("A1 takeover record was not acknowledged: %v", err)
	}
	first := lastSequence(takeover)
	stored("A1 takeover create", takeover, bodyOf(record), first)
	record.Next = 7
	sequence, err := client.WriteTakeoverRecordAt(ctx, StoredTakeoverRecord{Subject: takeover, Sequence: first}, record)
	if err != nil {
		t.Fatalf("A1 takeover update was not acknowledged: %v", err)
	}
	stored("A1 takeover update", takeover, bodyOf(record), sequence)

	handover := HandoverSubject(role, previous, successor)
	if err := client.WriteHandoverRecord(ctx, handover, record); err != nil {
		t.Fatalf("A2 handover record was not acknowledged: %v", err)
	}
	handed := record
	handed.Role, handed.Previous = "", ""
	stored("A2 handover create", handover, bodyOf(handed), lastSequence(handover))

	for _, subject := range []string{KeptRoleCursorSubject(role), KeptRoleForCursorSubject(time.Minute, role)} {
		cursor := KeptRoleCursor{Kept: first, Claiming: sequence}
		body := bodyOf(cursor)
		created, err := client.PublishCursorAt(ctx, subject, body, 0)
		if err != nil {
			t.Fatalf("A3 kept-role cursor create on %s was not acknowledged: %v", subject, err)
		}
		stored("A3 kept-role cursor create", subject, body, created)
		cursor.Kept, cursor.Claiming = sequence, 0
		body = bodyOf(cursor)
		updated, err := client.PublishCursorAt(ctx, subject, body, created)
		if err != nil {
			t.Fatalf("A3 kept-role cursor update on %s was not acknowledged: %v", subject, err)
		}
		stored("A3 kept-role cursor update", subject, body, updated)
	}

	info, err := js.StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		t.Fatalf("read the written stream: %v", err)
	}
	if info.Config.AllowMsgTTL {
		t.Fatalf("the notification stream permits message TTLs: %+v", info.Config)
	}
	checked := 0
	for sequence := info.State.FirstSeq; info.State.Msgs > 0 && sequence <= info.State.LastSeq; sequence++ {
		message, err := js.GetMsg(Stream, sequence, nats.Context(ctx))
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read stored message %d and its headers: %v", sequence, err)
		}
		for name, values := range message.Header {
			if !strings.EqualFold(name, nats.MsgTTLHdr) {
				continue
			}
			for _, value := range values {
				ttl := strings.TrimSpace(value)
				if strings.EqualFold(ttl, "never") || strings.HasPrefix(ttl, "-") {
					t.Errorf("stored message %d on %s carries forbidden %s: %q", sequence, message.Subject, name, value)
				}
			}
		}
		if expected, ok := want[sequence]; ok {
			if message.Subject != expected.subject || !bytes.Equal(message.Data, expected.body) {
				t.Errorf("writer copy %d changed: %+v, want %s on %s", sequence, message, expected.body, expected.subject)
			}
			delete(want, sequence)
		}
		checked++
	}
	if len(want) != 0 || checked != 7 {
		t.Fatalf("inspected %d stored messages, with %d acknowledged writer copies absent; want all seven writer copies", checked, len(want))
	}
}
