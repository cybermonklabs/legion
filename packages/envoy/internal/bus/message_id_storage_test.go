package bus

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeyedWriterAndAKeylessReaderShareStoredEnvelopeIdentity(t *testing.T) {
	t.Parallel()
	keyFile := filepath.Join(t.TempDir(), "message-id-key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("19", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	urls := []string{testnats.URL(t)}
	keyed := lookupOf(map[string]string{"ENVOY_MESSAGE_ID_KEY_FILE": keyFile})
	writer, err := ConnectOwningStream(urls, WithEnvironment(keyed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	reader, err := Connect(urls, WithEnvironment(lookupOf(nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	ctx := testwait.Context(t)
	item := contracts.Envelope{EventID: "keyed-envelope-event", Source: "github", SourceEventID: "source-event", Topic: "notifications.github.keyed.repo.body", DedupeKey: "github.keyed-envelope-event", IssuedAt: contracts.NowMillis(), PayloadSummary: "body", TraceID: "trace"}
	first, err := writer.PublishAckWithin(ctx, item)
	if err != nil || first.Duplicate {
		t.Fatalf("first publication: %+v, %v", first, err)
	}
	held, err := reader.NextStoredMessage(ctx, item.Topic, first.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if held.MsgID == "" || held.MsgID == StoredMsgID(item) || strings.Contains(held.MsgID, item.EventID) || strings.Contains(held.MsgID, item.Topic) {
		t.Errorf("keyed writer stored readable identity %q", held.MsgID)
	}
	var got contracts.Envelope
	if err := json.Unmarshal(held.Data, &got); err != nil || !reflect.DeepEqual(got, item) {
		t.Fatalf("stored envelope changed: %+v, %v", got, err)
	}
	found, err := reader.HoldsWithin(ctx, item, held.Time.Add(-time.Second), held.Time.Add(time.Second))
	if err != nil || !found {
		t.Errorf("keyless reader did not recognize keyed publication: %t, %v", found, err)
	}
	writer.Close()
	writer, err = Connect(urls, WithEnvironment(keyed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	again, err := writer.PublishAckWithin(ctx, item)
	if err != nil || !again.Duplicate || again.Sequence != first.Sequence {
		t.Errorf("restarted writer did not reuse stored sequence: %+v, %v; first %+v", again, err, first)
	}
	other := item
	other.EventID, other.SourceEventID, other.DedupeKey = "other-event", "other-source", "github.other-event"
	if _, err := reader.PublishIndependentAck(ctx, item.Topic, other, held.MsgID); err != nil {
		t.Fatal(err)
	}
	otherFound, err := reader.HoldsWithin(ctx, other, held.Time.Add(-time.Second), time.Now().Add(time.Second))
	if err != nil || otherFound {
		t.Errorf("a keyed-looking id substituted for another envelope's identity: %t, %v", otherFound, err)
	}
}
