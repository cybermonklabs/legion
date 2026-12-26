//go:build natslive

package contextstate_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The server writes both forms the committed vectors hold, and ReadSourceOrigin reads each from it.
// One server holds two accounts with JetStream. The store account holds the bucket and exports its
// JetStream API and the deliver subject of one source's consumer; the notifications account imports
// that API under an API prefix and the deliver subject. A stream in the store account sources the
// bucket directly, and one in the notifications account through the import, each through a durable
// consumer of its own with the head source's two filters and two transforms. One put lands in both:
// each stored header carries the first field and the filters, transforms and origin subject of its
// vector, and ReadSourceOrigin reads from it the put's revision and its consumer's hash, the
// cross-account one under the API prefix the stream's STREAM.INFO names (bus.StreamStatus), and
// refuses the cross-account one under another prefix and under none.
func TestEachSourceFormReadsTheServersHeader(t *testing.T) {
	const (
		storeAccount         = "STORE"
		notificationsAccount = "NOTIFICATIONS"
		apiPrefix            = "JS.store.API"
		directConsumer       = "envoy_context_heads_1"
		directDeliver        = "envoy.context.heads.1"
		directStream         = "HEADS_DIRECT"
		crossConsumer        = "envoy_context_heads_2"
		crossDeliver         = "envoy.context.heads.2"
		crossStream          = "HEADS_CROSS"
	)
	vectors := readSourceVectors(t)
	directCase := sourceCaseNamed(t, vectors, "the direct form")
	crossCase := sourceCaseNamed(t, vectors, "the cross-account form with the configured prefix")
	if crossCase.APIPrefix != apiPrefix {
		t.Fatalf("the cross-account vector is read under the prefix %q, want %q", crossCase.APIPrefix, apiPrefix)
	}

	storeSeed, storeUser := testnats.User(t)
	notificationsSeed, notificationsUser := testnats.User(t)
	config := fmt.Sprintf(`accounts {
  %[1]q {
    jetstream: enabled
    users = [ { nkey: %[2]q } ]
    exports: [
      { service: "$JS.API.>" }
      { stream: %[3]q }
    ]
  }
  %[4]q {
    jetstream: enabled
    users = [ { nkey: %[5]q } ]
    imports: [
      { service: { account: %[1]q, subject: "$JS.API.>" }, to: %[6]q }
      { stream: { account: %[1]q, subject: %[3]q } }
    ]
  }
}
`, storeAccount, storeUser, crossDeliver, notificationsAccount, notificationsUser, apiPrefix+".>")
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false)
	connect := func(seed string) *natsgo.Conn {
		conn, err := testnats.AwaitConnectSeed(t, url, seed)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
	storeConn, notificationsConn := connect(storeSeed), connect(notificationsSeed)
	store, err := jetstream.New(storeConn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	notifications, err := jetstream.New(notificationsConn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)

	kv, err := store.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: native.ContextRecordsBucket})
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	transforms := []jetstream.SubjectTransformConfig{
		{Source: "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*", Destination: native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}"},
		{Source: native.ContextSyncKeySubject, Destination: native.ContextSyncSubject},
	}
	filters := make([]string, len(transforms))
	for i, transform := range transforms {
		filters[i] = transform.Source
	}
	for _, consumer := range []struct{ name, deliver string }{{directConsumer, directDeliver}, {crossConsumer, crossDeliver}} {
		if _, err := store.CreatePushConsumer(ctx, vectors.Stream, jetstream.ConsumerConfig{
			Durable:        consumer.name,
			DeliverSubject: consumer.deliver,
			FilterSubjects: filters,
			AckPolicy:      jetstream.AckFlowControlPolicy,
			FlowControl:    true,
			IdleHeartbeat:  time.Second,
			MaxAckPending:  1024,
			MaxDeliver:     -1,
		}); err != nil {
			t.Fatalf("make the source consumer %s: %v", consumer.name, err)
		}
	}
	if _, err := store.CreateStream(ctx, jetstream.StreamConfig{Name: directStream, Sources: []*jetstream.StreamSource{{
		Name:              vectors.Stream,
		SubjectTransforms: transforms,
		Consumer:          &jetstream.StreamConsumerSource{Name: directConsumer, DeliverSubject: directDeliver},
	}}}); err != nil {
		t.Fatalf("make the stream that sources the bucket directly: %v", err)
	}
	if _, err := notifications.CreateStream(ctx, jetstream.StreamConfig{Name: crossStream, Sources: []*jetstream.StreamSource{{
		Name:              vectors.Stream,
		SubjectTransforms: transforms,
		External:          &jetstream.ExternalStream{APIPrefix: apiPrefix},
		Consumer:          &jetstream.StreamConsumerSource{Name: crossConsumer, DeliverSubject: crossDeliver},
	}}}); err != nil {
		t.Fatalf("make the stream that sources the bucket across accounts: %v", err)
	}

	revision, err := kv.Put(ctx, native.ContextSyncKey, []byte("sync"))
	if err != nil {
		t.Fatalf("put the sync key: %v", err)
	}
	sourced := func(js jetstream.JetStream, stream string) string {
		t.Helper()
		handle, err := js.Stream(ctx, stream)
		if err != nil {
			t.Fatal(err)
		}
		msg := testwait.Until(t, "the put to land in "+stream, func() (*jetstream.RawStreamMsg, bool) {
			msg, err := handle.GetLastMsgForSubject(ctx, native.ContextSyncSubject)
			if err != nil && !errors.Is(err, jetstream.ErrMsgNotFound) {
				t.Fatalf("read %s: %v", stream, err)
			}
			return msg, err == nil
		})
		value := msg.Header.Get("Nats-Stream-Source")
		t.Logf("%s stored Nats-Stream-Source: %q", stream, value)
		return value
	}
	directValue, crossValue := sourced(store, directStream), sourced(notifications, crossStream)

	for _, form := range []struct {
		name          string
		stored, value string
	}{{"direct", directValue, directCase.Value}, {"cross-account", crossValue, crossCase.Value}} {
		stored, vector := strings.Split(form.stored, " "), strings.Split(form.value, " ")
		if len(stored) != len(vector) || stored[0] != vector[0] || strings.Join(stored[2:5], " ") != strings.Join(vector[2:5], " ") {
			t.Errorf("the server's %s form is %q, want the vector's first field and its filters, transforms and origin subject, %q", form.name, form.stored, form.value)
		}
	}

	direct, ok := contextstate.ReadSourceOrigin(directValue, vectors.Stream, "")
	if want := (contextstate.SourceOrigin{Revision: revision, ConsumerHash: contextstate.SourceHash(directConsumer)}); !ok || direct != want {
		t.Errorf("the direct form reads as %+v, %v; want %+v", direct, ok, want)
	}
	status, err := (&bus.Client{Conn: notificationsConn}).StreamStatus(ctx, crossStream, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Sources) != 1 || status.Sources[0].Name != vectors.Stream || status.Sources[0].APIPrefix != apiPrefix {
		t.Fatalf("%s's status names the sources %+v, want %s through the API prefix %s", crossStream, status.Sources, vectors.Stream, apiPrefix)
	}
	cross, ok := contextstate.ReadSourceOrigin(crossValue, vectors.Stream, status.Sources[0].APIPrefix)
	if want := (contextstate.SourceOrigin{Revision: revision, ConsumerHash: contextstate.SourceHash(crossConsumer)}); !ok || cross != want {
		t.Errorf("the cross-account form reads as %+v, %v; want %+v", cross, ok, want)
	}
	for _, other := range []string{"JS.other.API", ""} {
		if got, ok := contextstate.ReadSourceOrigin(crossValue, vectors.Stream, other); ok {
			t.Errorf("the cross-account form read under the prefix %q is %+v, want it refused", other, got)
		}
	}
}
