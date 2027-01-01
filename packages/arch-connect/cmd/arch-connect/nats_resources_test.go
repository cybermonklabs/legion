package main

import (
	"strings"
	"testing"
)

const natsResourceDeps = `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`

func natsResourceVias(t *testing.T, rows []row, expr string) []via {
	t.Helper()
	var found []row
	for _, r := range rows {
		if len(r.From) == 1 && r.From[0].Expr == expr {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one row for %s, got %d: %+v", expr, len(found), found)
	}
	for _, v := range found[0].Via {
		if v.Name == "" && v.Open == "" {
			t.Fatalf("%s has a via with neither a name nor an open reason: %+v", expr, v)
		}
	}
	return found[0].Via
}

func natsResourceFind(vias []via, medium, store, name, role string) (via, bool) {
	for _, v := range vias {
		if v.Medium == medium && v.Store == store && v.Name == name && v.Role == role {
			return v, true
		}
	}
	return via{}, false
}

// The daemon's intake shape at the pin: the Dispatch durable's filter list is seeded by a slice
// literal and grown by appends in a loop, the wake durable is a composite literal in the same
// []ConsumerConfig literal, each config goes through an interface method and a parameter copy into
// a closure that calls CreateConsumer, and the stream handle comes from js.Stream through a struct
// field.
func TestNATSResourcesDurableConsumerFiltersReachCreate(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

const notificationStream = "ENVOY_NOTIFICATIONS"
const legionWakeSubject = "notifications.legion.wake"

var projectRankEventTypes = []string{"project.updated", "project.access_changed"}

func projectEventSubject(project, eventType string) string {
	return "notifications.dispatch.project." + project + "." + eventType
}

func dispatchConsumerConfig(project string, projects []string) jetstream.ConsumerConfig {
	filters := []string{"notifications.dispatch.issue.>"}
	for _, p := range append(projects, project) {
		for _, eventType := range projectRankEventTypes {
			filters = append(filters, projectEventSubject(p, eventType))
		}
	}
	return jetstream.ConsumerConfig{Durable: "legion-dispatch", FilterSubjects: filters, AckPolicy: jetstream.AckExplicitPolicy}
}

type consumerNaming interface {
	open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error)
}

type fixedNaming struct{ stream jetstream.Stream }

func readNotificationStream(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
	return js.Stream(ctx, notificationStream)
}

func newFixedNaming(stream jetstream.Stream) *fixedNaming { return &fixedNaming{stream: stream} }

func (f *fixedNaming) open(ctx context.Context, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	return createConsumer(ctx, f.stream, config)
}

func writeOnce(ctx context.Context, write func(context.Context) (jetstream.Consumer, error)) (jetstream.Consumer, error) {
	return write(ctx)
}

func createConsumer(ctx context.Context, stream jetstream.Stream, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	config.DeliverPolicy = jetstream.DeliverNewPolicy
	return writeOnce(ctx, func(ctx context.Context) (jetstream.Consumer, error) { return stream.CreateConsumer(ctx, config) })
}

type Consumers struct{ names consumerNaming }

func (c *Consumers) openLane(ctx context.Context, config jetstream.ConsumerConfig) error {
	_, err := c.names.open(ctx, config)
	return err
}

func OpenConsumers(ctx context.Context, js jetstream.JetStream, project string) (*Consumers, error) {
	stream, err := readNotificationStream(ctx, js)
	if err != nil {
		return nil, err
	}
	c := &Consumers{names: newFixedNaming(stream)}
	for _, config := range []jetstream.ConsumerConfig{dispatchConsumerConfig(project, nil), {
		Durable: "legion-wake", FilterSubject: legionWakeSubject,
	}} {
		if err := c.openLane(ctx, config); err != nil {
			return nil, err
		}
	}
	return c, nil
}
`)
	vias := natsResourceVias(t, w.nats(), "stream.CreateConsumer(ctx, config)")
	dispatch, ok := natsResourceFind(vias, "jetstream", "ENVOY_NOTIFICATIONS", "notifications.dispatch.issue.>", "create")
	if !ok || !dispatch.Pattern || !strings.Contains(dispatch.How, `durable "legion-dispatch"`) {
		t.Fatalf("the Dispatch durable's seeded filter is missing or unattributed: %+v", vias)
	}
	wake, ok := natsResourceFind(vias, "jetstream", "ENVOY_NOTIFICATIONS", "notifications.legion.wake", "create")
	if !ok || wake.Pattern || !strings.Contains(wake.How, `durable "legion-wake"`) || strings.Contains(wake.How, "legion-dispatch") {
		t.Fatalf("the wake durable's filter is missing or carries the wrong durable: %+v", vias)
	}
	if wake.Waits || dispatch.Waits {
		t.Fatalf("creating a consumer waits only for the stream, not for another part: %+v", vias)
	}
}

// Legacy and modern stream definitions: every subject of the config is a via of the one row, the
// stream name is the store, and the config may come through a global pointer, a copy and a closure.
func TestNATSResourcesStreamSubjectList(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const Stream = "ENVOY_NOTIFICATIONS"

var streamSubjects = []string{"notifications.dispatch.>"}
var listenerOwnStreamLanes = []string{"notifications.listener.*.wake", "notifications.legion.>"}
var streamCarriedSubjects = slices.Concat(streamSubjects, listenerOwnStreamLanes)

var streamCfg = &nats.StreamConfig{Name: Stream, Subjects: streamCarriedSubjects}

func sentAgain(call func() (*nats.StreamInfo, error)) (*nats.StreamInfo, error) { return call() }

func ensureStreamWithConfig(js nats.JetStreamContext, cfg *nats.StreamConfig) error {
	created := *cfg
	created.Description = "made by the bus"
	_, err := sentAgain(func() (*nats.StreamInfo, error) { return js.AddStream(&created) })
	return err
}

func EnsureStream(js nats.JetStreamContext) error { return ensureStreamWithConfig(js, streamCfg) }

func EnsureWork(ctx context.Context, js jetstream.JetStream) error {
	_, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "WORK", Subjects: []string{"work.>"}})
	return err
}
`)
	rows := w.nats()
	vias := natsResourceVias(t, rows, "js.AddStream(&created)")
	for _, subject := range []string{"notifications.dispatch.>", "notifications.listener.*.wake", "notifications.legion.>"} {
		if _, ok := natsResourceFind(vias, "jetstream", "ENVOY_NOTIFICATIONS", subject, "create"); !ok {
			t.Fatalf("stream subject %s is missing: %+v", subject, vias)
		}
	}
	if len(vias) != 3 {
		t.Fatalf("want exactly the three carried subjects, got %+v", vias)
	}
	work := natsResourceVias(t, rows, `js.CreateStream(ctx, jetstream.StreamConfig{Name: "WORK", Subjects: []string{"work.>"}})`)
	if v, ok := natsResourceFind(work, "jetstream", "WORK", "work.>", "create"); !ok || !v.Pattern {
		t.Fatalf("modern stream definition is missing: %+v", work)
	}
}

// One bucket, written and watched: the bucket comes from KeyValue at construction and reaches the
// method receiver through an unexported struct field.
func TestNATSResourcesKeyValuePutAndWatchShareBucket(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const mergeStateBucket = "merge-state"

type mergeState struct{ kv nats.KeyValue }

func openMergeState(js nats.JetStreamContext) (*mergeState, error) {
	kv, err := js.KeyValue(mergeStateBucket)
	if err != nil {
		return nil, err
	}
	return &mergeState{kv: kv}, nil
}

func (s *mergeState) mark() error {
	_, err := s.kv.Put("pr.merged", nil)
	return err
}

func (s *mergeState) follow() error {
	_, err := s.kv.Watch("pr.*")
	return err
}

func Use(js nats.JetStreamContext) error {
	s, err := openMergeState(js)
	if err != nil {
		return err
	}
	if err := s.mark(); err != nil {
		return err
	}
	return s.follow()
}

func Read(ctx context.Context, js jetstream.JetStream) error {
	kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: mergeStateBucket})
	if err != nil {
		return err
	}
	_, err = kv.Get(ctx, "pr.merged")
	return err
}
`)
	rows := w.nats()
	put := natsResourceVias(t, rows, `s.kv.Put("pr.merged", nil)`)
	if v, ok := natsResourceFind(put, "nats-kv", "merge-state", "pr.merged", "write"); !ok || v.Pattern {
		t.Fatalf("KV write is missing: %+v", put)
	}
	watch := natsResourceVias(t, rows, `s.kv.Watch("pr.*")`)
	if v, ok := natsResourceFind(watch, "nats-kv", "merge-state", "pr.*", "watch"); !ok || !v.Pattern {
		t.Fatalf("KV watch on the same bucket is missing: %+v", watch)
	}
	get := natsResourceVias(t, rows, `kv.Get(ctx, "pr.merged")`)
	if _, ok := natsResourceFind(get, "nats-kv", "merge-state", "pr.merged", "read"); !ok {
		t.Fatalf("modern KV read is missing: %+v", get)
	}
}

// A config that only a caller outside the analyzed code decides, and a nil config, stay open with
// the reason.
func TestNATSResourcesKeepsUnknownConfigOpen(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func AddDurable(js nats.JetStreamContext, config *nats.ConsumerConfig) error {
	_, err := js.AddConsumer("ENVOY_NOTIFICATIONS", config)
	return err
}

func AddNothing(js nats.JetStreamContext) error {
	_, err := js.AddConsumer("ENVOY_NOTIFICATIONS", nil)
	return err
}
`)
	rows := w.nats()
	for expr, want := range map[string]string{
		`js.AddConsumer("ENVOY_NOTIFICATIONS", config)`: "exported",
		`js.AddConsumer("ENVOY_NOTIFICATIONS", nil)`:    "nil",
	} {
		vias := natsResourceVias(t, rows, expr)
		if len(vias) != 1 || vias[0].Name != "" || vias[0].Store != "ENVOY_NOTIFICATIONS" || !strings.Contains(vias[0].Open, want) {
			t.Fatalf("%s should keep one open via mentioning %q: %+v", expr, want, vias)
		}
	}
}

func TestNATSResourcesKeepsConsumerWithUntracedConfigOpen(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

type Store struct {
	Consumers []nats.ConsumerConfig
}

func AddConsumers(js nats.JetStreamContext, option func(*Store)) {
	var store Store
	option(&store)
	for _, config := range store.Consumers {
		js.AddConsumer("EVENTS", &config)
	}
}
`)
	vias := natsResourceVias(t, w.nats(), `js.AddConsumer("EVENTS", &config)`)
	if len(vias) != 1 || vias[0].Medium != "jetstream" || vias[0].Store != "EVENTS" ||
		vias[0].Role != "create" || vias[0].Name != "" || vias[0].Open == "" {
		t.Fatalf("want one open consumer via on the known stream, got %+v", vias)
	}
}

// The pinned daemon reads the stream through a generic retry helper that calls a closure.
func TestNATSResourcesStreamThroughGenericRetry(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

func tryOnce[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	return call(ctx)
}

func readEachTry[T any](ctx context.Context, call func(context.Context) (T, error)) (T, error) {
	for {
		value, err := tryOnce(ctx, call)
		if err == nil || ctx.Err() != nil {
			return value, err
		}
	}
}

func readNotificationStream(ctx context.Context, js jetstream.JetStream) (jetstream.Stream, error) {
	return js.Stream(ctx, "ENVOY_NOTIFICATIONS")
}

func Open(ctx context.Context, js jetstream.JetStream) error {
	stream, err := readEachTry(ctx, func(ctx context.Context) (jetstream.Stream, error) { return readNotificationStream(ctx, js) })
	if err != nil {
		return err
	}
	_, err = stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "legion-wake", FilterSubject: "notifications.legion.wake"})
	return err
}
`)
	vias := natsResourceVias(t, w.nats(), `stream.CreateConsumer(ctx, jetstream.ConsumerConfig{Durable: "legion-wake", FilterSubject: "notifications.legion.wake"})`)
	if _, ok := natsResourceFind(vias, "jetstream", "ENVOY_NOTIFICATIONS", "notifications.legion.wake", "create"); !ok {
		t.Fatalf("stream through the generic retry is missing: %+v", vias)
	}
}
