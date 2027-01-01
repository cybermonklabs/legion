package main

import (
	"encoding/json"
	"fmt"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

func natsRowAt(t *testing.T, rows []row, expr string) row {
	t.Helper()
	var found []row
	for _, r := range rows {
		if r.Kind == "nats" && len(r.From) == 1 && r.From[0].Expr == expr {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one NATS row for %s, got %d: %+v", expr, len(found), found)
	}
	return found[0]
}

func natsViaNames(r row) []string {
	var names []string
	for _, v := range r.Via {
		names = append(names, v.Name)
	}
	return names
}

func natsEndNames(t *testing.T, r row) []string {
	t.Helper()
	ends, ok := r.To.([]end)
	if !ok {
		t.Fatalf("%s joined nothing: %+v", r.From[0].Expr, r.To)
	}
	var got []string
	for _, e := range ends {
		got = append(got, e.Symbol[strings.LastIndex(e.Symbol, ".")+1:])
	}
	slices.Sort(got)
	return got
}

// (n) A subject builder that puts a runtime id between fixed tokens keeps its fixed suffix, so a
// control send joins only the control subscriber, not also the frames reader, as a subject
// rendered as "fixture.agentstream.>" would.
func TestNATSFaultSuffixKeptJoinsOnlyItsFilter(t *testing.T) {
	w := subjectFixture(t, map[string]string{
		"subjects/subjects.go": `package subjects

func Frames(id string) string { return "fixture.agentstream." + id + ".frames" }

func Control(id string) string { return "fixture.agentstream." + id + ".control" }

const DeliverPrefix = "fixture.deliver."

func Deliver(id string) string { return DeliverPrefix + id }
`,
		"fixture.go": `package fixture

import (
	"github.com/nats-io/nats.go"

	"example.org/fixture/subjects"
)

func onFrames(*nats.Msg)  {}
func onControl(*nats.Msg) {}
func onDeliver(*nats.Msg) {}

func watch(nc *nats.Conn, id string) {
	nc.Subscribe(subjects.Frames(id), onFrames)
	nc.Subscribe(subjects.Control(id), onControl)
	nc.Subscribe(subjects.Deliver(id), onDeliver)
}

func steer(nc *nats.Conn, id string) {
	nc.Publish(subjects.Control(id), nil)
	nc.Request(subjects.Deliver(id), nil, 0)
}
`,
	})
	rows := w.nats()
	control := natsRowAt(t, rows, "nc.Publish(subjects.Control(id), nil)")
	if got := natsViaNames(control); !slices.Equal(got, []string{"fixture.agentstream.*.control"}) {
		t.Fatalf("control send names %v, want the suffix kept", got)
	}
	if got := natsEndNames(t, control); !slices.Equal(got, []string{"onControl"}) {
		t.Fatalf("control send joined %v, want only onControl", got)
	}
	deliver := natsRowAt(t, rows, "nc.Request(subjects.Deliver(id), nil, 0)")
	if got := natsViaNames(deliver); !slices.Equal(got, []string{"fixture.deliver.>"}) {
		t.Fatalf("deliver request names %v, want the runtime last token as >", got)
	}
	if got := natsEndNames(t, deliver); !slices.Equal(got, []string{"onDeliver"}) {
		t.Fatalf("deliver request joined %v, want only onDeliver", got)
	}
	for _, r := range rows {
		for _, v := range r.Via {
			if (v.Role == "publish" || v.Role == "request") && strings.HasPrefix(v.Name, "fixture.agentstream.") && strings.Contains(v.Name, ">") {
				t.Errorf("a published name drops the fixed suffix with >, which N2 rejects: %+v", v)
			}
		}
	}
}

// (n) A range over a fixed list of two-token event types gives one name per item. A "*" there
// would be wrong: each item is two tokens.
func TestNATSFaultFixedListItemsAreSeparateNames(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func handle(*nats.Msg) {}

func watchProject(nc *nats.Conn, project string) {
	for _, eventType := range []string{"project.updated", "project.access_changed"} {
		nc.Subscribe("fixture.project."+project+"."+eventType, handle)
	}
}
`)
	r := natsRowAt(t, w.nats(), `nc.Subscribe("fixture.project."+project+"."+eventType, handle)`)
	got := natsViaNames(r)
	slices.Sort(got)
	if !slices.Equal(got, []string{"fixture.project.*.project.access_changed", "fixture.project.*.project.updated"}) {
		t.Fatalf("names %v, want one per list item", got)
	}
	for _, v := range r.Via {
		if v.Open != "" || !v.Pattern || !strings.Contains(v.How, "separate paths") {
			t.Errorf("each item is a resolved pattern that says it is one of several: %+v", v)
		}
	}
}

// (n) A subject that is one constant on one branch and another on the other is both names, not
// unresolved.
func TestNATSFaultBranchesAreSeparateNames(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func pick(nc *nats.Conn, urgent bool) {
	subject := "fixture.normal"
	if urgent {
		subject = "fixture.urgent"
	}
	nc.Publish(subject, nil)
}
`)
	r := natsRowAt(t, w.nats(), "nc.Publish(subject, nil)")
	got := natsViaNames(r)
	slices.Sort(got)
	if !slices.Equal(got, []string{"fixture.normal", "fixture.urgent"}) {
		t.Fatalf("names %v, want both branches", got)
	}
	if r.Name != "fixture.normal, fixture.urgent" && r.Name != "fixture.urgent, fixture.normal" {
		t.Fatalf("row name %q should list both", r.Name)
	}
}

// (o) A subject parameter of a function whose callers are all in the analyzed code takes each
// caller's value. When one caller passes a runtime value, the row stays open for that path and
// keeps the fixed names of the others, instead of dropping them.
func TestNATSFaultCallerValuesAndPartialNames(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func publishKind(nc *nats.Conn, kind string) { nc.Publish("fixture.kind."+kind, nil) }

func publishTo(nc *nats.Conn, subject string) { nc.Publish(subject, nil) }

func Run(nc *nats.Conn, fromFlag string) {
	publishKind(nc, "created")
	publishKind(nc, "closed")
	publishTo(nc, "fixture.fixed")
	publishTo(nc, fromFlag)
}
`)
	rows := w.nats()
	kind := natsRowAt(t, rows, `nc.Publish("fixture.kind."+kind, nil)`)
	got := natsViaNames(kind)
	slices.Sort(got)
	if !slices.Equal(got, []string{"fixture.kind.closed", "fixture.kind.created"}) {
		t.Fatalf("names %v, want each caller's kind", got)
	}
	for _, v := range kind.Via {
		if v.Pattern || v.Open != "" || !strings.Contains(v.How, "each of its 2 calls") {
			t.Errorf("a caller's constant is a fixed name that cites the callers: %+v", v)
		}
	}
	partial := natsRowAt(t, rows, "nc.Publish(subject, nil)")
	if len(partial.Via) != 2 || partial.Via[0].Name != "" || !strings.Contains(partial.Via[0].Open, "run time") {
		t.Fatalf("the runtime path must stay open as the first via: %+v", partial.Via)
	}
	if partial.Via[1].Name != "fixture.fixed" || partial.Via[1].Open != "" {
		t.Fatalf("the fixed caller's name must be kept: %+v", partial.Via)
	}
	if !strings.Contains(partial.Name, "fixture.fixed") || !strings.Contains(partial.Name, "(runtime subject)") {
		t.Fatalf("row name %q should say both", partial.Name)
	}
	if _, ok := partial.To.(openEnd); !ok {
		t.Fatalf("a partly runtime subject keeps its row open: %+v", partial.To)
	}
}

// (m) A consumer definition is setup: role create on the stream, never a consumer end. The
// message's reader is the end.
func TestNATSFaultConsumerDefinitionIsSetup(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func handleWork(*nats.Msg) {}

func setup(js nats.JetStreamContext) {
	js.AddConsumer("WORK", &nats.ConsumerConfig{Durable: "worker", FilterSubject: "fixture.work"})
	js.Subscribe("fixture.work", handleWork, nats.Durable("worker"), nats.BindStream("WORK"))
	js.Publish("fixture.work", nil)
}
`)
	rows := w.nats()
	add := natsResourceVias(t, rows, `js.AddConsumer("WORK", &nats.ConsumerConfig{Durable: "worker", FilterSubject: "fixture.work"})`)
	if v, ok := natsResourceFind(add, "jetstream", "WORK", "fixture.work", "create"); !ok || !strings.Contains(v.How, `durable "worker"`) {
		t.Fatalf("the consumer definition should be a create on stream WORK: %+v", add)
	}
	work := natsRowAt(t, rows, `js.Publish("fixture.work", nil)`)
	if got := natsEndNames(t, work); !slices.Equal(got, []string{"handleWork"}) {
		t.Fatalf("the JetStream send joined %v, want only the reader handleWork", got)
	}
}

// (m) A handler made by a factory reads in the closure the factory returns, not at the factory
// call or nowhere.
func TestNATSFaultFactoryHandlerIsTheReader(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func makeHandler(prefix string) nats.MsgHandler {
	return func(m *nats.Msg) { _ = prefix + m.Subject }
}

func setup(nc *nats.Conn) {
	nc.Subscribe("fixture.factory", makeHandler("p"))
	nc.Publish("fixture.factory", nil)
}
`)
	rows := w.nats()
	factory := natsRowAt(t, rows, `nc.Subscribe("fixture.factory", makeHandler("p"))`)
	if got := natsEndNames(t, factory); !slices.Equal(got, []string{"makeHandler$1"}) {
		t.Fatalf("the factory subscription reads in %v, want the closure makeHandler returns", got)
	}
	sent := natsRowAt(t, rows, `nc.Publish("fixture.factory", nil)`)
	if got := natsEndNames(t, sent); !slices.Equal(got, []string{"makeHandler$1"}) {
		t.Fatalf("the send to the factory subscription joined %v", got)
	}
}

// A send whose transport the code leaves to run time lists both media and says so; a constant
// choice gives one medium. A publish whose caller passes a constant bool is such a constant
// choice.
func TestNATSFaultTransportChosenAtRunTime(t *testing.T) {
	w := fixtureModule(t, busPkg, "", `
import (
	"context"
	"time"
)

type Envelope struct{ Topic string }

type Client struct{}

func (c *Client) PublishAckOn(ctx context.Context, msg Envelope, jetStream bool) error { return nil }

func (c *Client) PublishWithin(ctx context.Context, msg Envelope, within time.Duration) error {
	return nil
}

func send(ctx context.Context, c *Client, durable bool) {
	c.PublishAckOn(ctx, Envelope{Topic: "fixture.always"}, true)
	c.PublishAckOn(ctx, Envelope{Topic: "fixture.core"}, false)
	c.PublishAckOn(ctx, Envelope{Topic: "fixture.chosen"}, durable)
	c.PublishWithin(ctx, Envelope{Topic: "fixture.within"}, time.Second)
}
`)
	media := map[string][]string{}
	hows := map[string]string{}
	for _, r := range w.nats() {
		for _, v := range r.Via {
			media[v.Name] = append(media[v.Name], v.Medium)
			hows[v.Name] += v.How
		}
	}
	for name, want := range map[string][]string{
		"fixture.always": {"jetstream"},
		"fixture.core":   {"nats"},
		"fixture.chosen": {"nats", "jetstream"},
		"fixture.within": {"nats", "jetstream"},
	} {
		if !slices.Equal(media[name], want) {
			t.Errorf("%s has media %v, want %v", name, media[name], want)
		}
	}
	for name, cite := range map[string]string{"fixture.chosen": "argument 3", "fixture.within": "PublishTakesJetStream"} {
		if !strings.Contains(hows[name], "chosen at run time") || !strings.Contains(hows[name], cite) {
			t.Errorf("%s should say the transport is chosen at run time and by what (%s): %q", name, cite, hows[name])
		}
	}
	if !strings.Contains(hows["fixture.always"], "constant true") {
		t.Errorf("the constant choice should be cited: %q", hows["fixture.always"])
	}
}

// Key-value: the bucket and the key reach the call through an exported function of an internal
// package, whose callers are all in the module, so the trace follows that function's parameters
// to its callers.
func TestNATSFaultKeyValueBucketAndKeysThroughInternalPackage(t *testing.T) {
	w := subjectFixture(t, map[string]string{
		"internal/store/store.go": `package store

import "github.com/nats-io/nats.go"

// Put is exported, but its package is internal: every caller is in this module.
func Put(kv nats.KeyValue, key string) error {
	_, err := kv.Put(key, nil)
	return err
}
`,
		"fixture.go": `package fixture

import (
	"github.com/nats-io/nats.go"

	"example.org/fixture/internal/store"
)

func Open(js nats.JetStreamContext, hook string) error {
	kv, err := js.KeyValue("fixture_redelivery")
	if err != nil {
		return err
	}
	if err := store.Put(kv, "index"); err != nil {
		return err
	}
	if err := store.Put(kv, "cursor"); err != nil {
		return err
	}
	return store.Put(kv, "hook."+hook)
}
`,
	})
	vias := natsResourceVias(t, w.nats(), "kv.Put(key, nil)")
	var got []string
	for _, v := range vias {
		if v.Medium != "nats-kv" || v.Store != "fixture_redelivery" || v.Role != "write" || v.Open != "" {
			t.Errorf("each key is a resolved write to bucket fixture_redelivery: %+v", v)
		}
		got = append(got, v.Name)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"cursor", "hook.>", "index"}) {
		t.Fatalf("keys %v, want index, cursor and hook.>", got)
	}
}

// Key-value: one wrapper serves two buckets, and each bucket's callers use their own keys. A key
// is paired only with the bucket its own caller opened, never with every bucket the wrapper
// serves.
func TestNATSFaultKeyValueKeyPairsWithItsOwnBucket(t *testing.T) {
	w := subjectFixture(t, map[string]string{
		"internal/store/store.go": `package store

import "github.com/nats-io/nats.go"

type Store struct{ kv nats.KeyValue }

func Open(js nats.JetStreamContext, bucket string) (*Store, error) {
	kv, err := js.KeyValue(bucket)
	if err != nil {
		return nil, err
	}
	return &Store{kv: kv}, nil
}

func (s *Store) Put(key string) error {
	_, err := s.kv.Put(key, nil)
	return err
}
`,
		"fixture.go": `package fixture

import (
	"github.com/nats-io/nats.go"

	"example.org/fixture/internal/store"
)

func Run(js nats.JetStreamContext) error {
	ci, err := store.Open(js, "fixture_ci")
	if err != nil {
		return err
	}
	if err := ci.Put("synced"); err != nil {
		return err
	}
	sessions, err := store.Open(js, "fixture_sessions")
	if err != nil {
		return err
	}
	return sessions.Put("session.one")
}
`,
	})
	vias := natsResourceVias(t, w.nats(), "s.kv.Put(key, nil)")
	var got []string
	for _, v := range vias {
		got = append(got, v.Store+" "+v.Name+v.Open)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"fixture_ci synced", "fixture_sessions session.one"}) {
		t.Fatalf("bucket and key pairs %v, want each key with its own caller's bucket only", got)
	}
}

// Key-value, shaped like the pinned bus.KeyValue: a value-type wrapper whose bucket handle field
// is set by one constructor that several bucket constructors call, a PutWithin method that sends
// from inside two function literals, a Put method over it, and stores in other packages that hold
// the wrapper in a field and use their own keys. Each key pairs only with its own store's bucket.
func TestNATSFaultKeyValueWrapperPairsThroughClosures(t *testing.T) {
	w := subjectFixture(t, map[string]string{
		"internal/bus/kv.go": `package bus

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

type KeyValue struct {
	watch jetstream.KeyValue
	owner string
}

func wrap(ctx context.Context, js jetstream.JetStream, bucket string) (KeyValue, error) {
	watch, err := js.KeyValue(ctx, bucket)
	if err != nil {
		return KeyValue{}, err
	}
	return KeyValue{watch: watch, owner: "bus"}, nil
}

func OpenSessions(ctx context.Context, js jetstream.JetStream) (KeyValue, error) {
	return wrap(ctx, js, "fixture_sessions")
}

func OpenCI(ctx context.Context, js jetstream.JetStream) (KeyValue, error) {
	return wrap(ctx, js, "fixture_ci")
}

func watchedOn(call func() (uint64, error)) (uint64, error) { return call() }

func writtenWithin(ctx context.Context, send func(context.Context) (uint64, error)) (uint64, error) {
	return send(ctx)
}

func (kv KeyValue) PutWithin(ctx context.Context, key string, value []byte) (uint64, error) {
	return writtenWithin(ctx, func(sends context.Context) (uint64, error) {
		return watchedOn(func() (uint64, error) { return kv.watch.Put(sends, key, value) })
	})
}

func (kv KeyValue) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return kv.PutWithin(ctx, key, value)
}
`,
		"internal/session/registry.go": `package session

import (
	"context"

	"example.org/fixture/internal/bus"
)

type Registry struct{ kv bus.KeyValue }

func NewRegistry(kv bus.KeyValue) *Registry { return &Registry{kv: kv} }

func (r *Registry) Save(ctx context.Context, id string) error {
	_, err := r.kv.Put(ctx, "session."+id, nil)
	return err
}
`,
		"internal/ci/store.go": `package ci

import (
	"context"

	"example.org/fixture/internal/bus"
)

type Store struct{ kv bus.KeyValue }

func NewStore(kv bus.KeyValue) *Store { return &Store{kv: kv} }

func (s *Store) Verify(ctx context.Context, repo, sha string) error {
	_, err := s.kv.Put(ctx, "verify."+repo+"."+sha, nil)
	return err
}

func (s *Store) Mark(ctx context.Context) error {
	_, err := s.kv.Put(ctx, "synced", nil)
	return err
}
`,
		"fixture.go": `package fixture

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"example.org/fixture/internal/bus"
	"example.org/fixture/internal/ci"
	"example.org/fixture/internal/session"
)

func Run(ctx context.Context, js jetstream.JetStream, id, repo, sha string) error {
	sessions, err := bus.OpenSessions(ctx, js)
	if err != nil {
		return err
	}
	states, err := bus.OpenCI(ctx, js)
	if err != nil {
		return err
	}
	if err := session.NewRegistry(sessions).Save(ctx, id); err != nil {
		return err
	}
	store := ci.NewStore(states)
	if err := store.Verify(ctx, repo, sha); err != nil {
		return err
	}
	return store.Mark(ctx)
}
`,
	})
	vias := natsResourceVias(t, w.nats(), "kv.watch.Put(sends, key, value)")
	var got []string
	for _, v := range vias {
		got = append(got, v.Store+" "+v.Name+v.Open)
	}
	slices.Sort(got)
	if !slices.Equal(got, []string{"fixture_ci synced", "fixture_ci verify.*.>", "fixture_sessions session.>"}) {
		t.Fatalf("bucket and key pairs %v, want each store's keys with its own bucket only", got)
	}
}

// Key-value: when the trace cannot tell which key goes with which bucket (here both come from
// the same branch, at one call), it pairs none and leaves the key open for each bucket. A wrong
// pair would draw a line the code does not have.
func TestNATSFaultKeyValueUnpairedKeysStayOpen(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

func save(ctx context.Context, js jetstream.JetStream, urgent bool) error {
	bucket, key := "fixture_a", "x"
	if urgent {
		bucket, key = "fixture_b", "y"
	}
	kv, err := js.KeyValue(ctx, bucket)
	if err != nil {
		return err
	}
	_, err = kv.Put(ctx, key, nil)
	return err
}
`)
	vias := natsResourceVias(t, w.nats(), "kv.Put(ctx, key, nil)")
	var stores []string
	for _, v := range vias {
		if v.Name != "" || !strings.Contains(v.Open, "pairs none") || !strings.Contains(v.Open, "x, y") {
			t.Errorf("each bucket keeps an open key that names the candidates: %+v", v)
		}
		stores = append(stores, v.Store)
	}
	slices.Sort(stores)
	if !slices.Equal(stores, []string{"fixture_a", "fixture_b"}) {
		t.Fatalf("stores %v, want both buckets", stores)
	}
}

// Key-value: one key under a bucket field that a setter writes, so the trace sees every bucket
// any value of the type holds. Pairing the key with each of them would put "verify.*" under the
// sessions bucket, as the pinned cistore path did; the key stays open for each bucket instead.
func TestNATSFaultKeyValueOneKeySeveralBucketsStaysOpen(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

type store struct{ kv jetstream.KeyValue }

func (s *store) use(kv jetstream.KeyValue) { s.kv = kv }

func (s *store) verify(ctx context.Context, sha string) error {
	_, err := s.kv.Put(ctx, "verify."+sha, nil)
	return err
}

func run(ctx context.Context, js jetstream.JetStream, sha string) error {
	sessions, err := js.KeyValue(ctx, "fixture_sessions")
	if err != nil {
		return err
	}
	states, err := js.KeyValue(ctx, "fixture_ci")
	if err != nil {
		return err
	}
	other, ci := &store{}, &store{}
	other.use(sessions)
	ci.use(states)
	return ci.verify(ctx, sha)
}
`)
	vias := natsResourceVias(t, w.nats(), `s.kv.Put(ctx, "verify."+sha, nil)`)
	for _, v := range vias {
		if v.Name != "" {
			t.Errorf("a key the trace cannot tie to one bucket must stay open: %+v", v)
		}
		if v.Store == "fixture_sessions" && !strings.Contains(v.Open, "verify.>") {
			t.Errorf("the open via should name the candidate key: %+v", v)
		}
	}
}

// (n) A path on which the subject has an empty token ("fixture.legion..wake" when the project
// is empty) sends nothing: NATS refuses such a subject. It is no name of the row, which keeps
// the real path's name and joins on it.
func TestNATSFaultEmptyTokenPathIsNoName(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"strings"

	"github.com/nats-io/nats.go"
)

type wakeProject struct{ token string }

func project(role string) wakeProject {
	token, _, ok := strings.Cut(role, "-")
	if !ok {
		return wakeProject{}
	}
	return wakeProject{token: token}
}

func onWake(*nats.Msg) {}

func wake(nc *nats.Conn, role string) {
	nc.Subscribe("fixture.legion.*.wake", onWake)
	nc.Publish("fixture.legion."+project(role).token+".wake", nil)
}
`)
	r := natsRowAt(t, w.nats(), `nc.Publish("fixture.legion."+project(role).token+".wake", nil)`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.legion.*.wake"}) {
		t.Fatalf("names %v, want only the real path's name", got)
	}
	if got := natsEndNames(t, r); !slices.Equal(got, []string{"onWake"}) {
		t.Fatalf("joined %v, want onWake", got)
	}
}

// (r) The generator walks the program in source order. In map order (ssautil.AllFunctions), the
// call list, the global store lists and the call graph edges came in a new order on each run, so
// traces that stop at a step budget found other values: two runs at one commit differed in 91
// NATS rows, one of them in its buckets.
func TestNATSFaultProgramWalkIsInSourceOrder(t *testing.T) {
	var src strings.Builder
	src.WriteString("import \"github.com/nats-io/nats.go\"\n\n")
	for i := range 40 {
		fmt.Fprintf(&src, "func send%02d(nc *nats.Conn) { nc.Publish(\"fixture.order.%02d\", nil) }\n\n", i, i)
	}
	w := fixture(t, natsResourceDeps, src.String())
	if len(w.calls) != 40 {
		t.Fatalf("want the 40 fixture calls, got %d", len(w.calls))
	}
	for i := 1; i < len(w.calls); i++ {
		before, at := w.fset.Position(w.calls[i-1].Pos()), w.fset.Position(w.calls[i].Pos())
		if before.Filename > at.Filename || before.Filename == at.Filename && before.Offset > at.Offset {
			t.Fatalf("call %d (%s) comes after call %d (%s): the walk is not in source order", i-1, before, i, at)
		}
	}
	for range 3 {
		again := natsSortedFunctions(w.calls[0].Parent().Prog)
		if first := natsSortedFunctions(w.calls[0].Parent().Prog); !slices.Equal(first, again) {
			t.Fatal("two walks of one program gave two orders")
		}
	}
}

// (s) A position in a body one world borrows from another is named at its own file and line.
// Each load had its own file set, so such a position was read in the borrowing world's file set
// and named another file: "consumernames.LogicalOf (call_option.go:295)" in a daemon row, a file
// that changed from run to run.
func TestNATSFaultBorrowedBodyEvidenceNamesItsFile(t *testing.T) {
	lib := fixtureModule(t, "github.com/sjawhar/envoy/fixture", "", strings.Repeat("// padding so the builder is far into its file\n", 60)+
		`func Subject(id string) string { return "fixture.shared." + id }`)
	app := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func Send(nc *nats.Conn) { nc.Publish("fixture.other", nil) }
`)
	var subject *ssa.Function
	for obj, fn := range lib.functions {
		if obj.Name() == "Subject" {
			subject = fn
		}
	}
	if subject == nil {
		t.Fatal("the library fixture has no Subject")
	}
	linked := natsCompilationWorlds([]*world{lib, app})
	if got := linked[1].subjectAt(subject.Pos()); got != "fixture.go:62" {
		t.Fatalf("the borrowing world names the builder's place %q, want fixture.go:62", got)
	}
}

// (t) A message handed to a function of the analyzed code that does not write its Subject keeps
// the Subject its maker wrote. Any call that took the message made its subject unknown, so a
// publish through a helper named no subject (bus/session_consumers.go:265, from
// session_relay.go:2690); a helper that does write the Subject still leaves it open.
func TestNATSFaultMessageHandedToHelperKeepsItsSubject(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func stamp(msg *nats.Msg) { msg.Header = nats.Header{"k": []string{"v"}} }

func rename(msg *nats.Msg) { msg.Subject = "fixture.other" }

func publishKept(nc *nats.Conn, kept *nats.Msg) error {
	stamp(kept)
	return nc.PublishMsg(kept)
}

func publishRenamed(nc *nats.Conn, renamed *nats.Msg) error {
	rename(renamed)
	return nc.PublishMsg(renamed)
}

func send(nc *nats.Conn) {
	publishKept(nc, &nats.Msg{Subject: "fixture.kept"})
	publishRenamed(nc, &nats.Msg{Subject: "fixture.kept"})
}

func onKept(*nats.Msg) {}

func listen(nc *nats.Conn) { nc.Subscribe("fixture.kept", onKept) }
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, "nc.PublishMsg(kept)")
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.kept"}) {
		t.Fatalf("names %v, want fixture.kept: %+v", got, r.Via)
	}
	if got := natsEndNames(t, r); !slices.Equal(got, []string{"onKept"}) {
		t.Fatalf("joined %v, want onKept", got)
	}
	if open := natsRowAt(t, rows, "nc.PublishMsg(renamed)"); open.Via[0].Name != "" {
		t.Fatalf("a helper that writes the Subject must leave it open: %+v", open.Via)
	}
}

func natsOutsideModule(t *testing.T, deps, src string) string {
	t.Helper()
	lib := fixtureModule(t, "example.org/outside", deps, src)
	for file := range lib.files {
		return filepath.Dir(file.Name())
	}
	t.Fatal("the outside fixture has no source file")
	return ""
}

func natsOutsideApp(t *testing.T, outsideDir, src string) *world {
	t.Helper()
	return fixtureModule(t, "example.org/app/internal/relay", `require (
 github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f
 example.org/outside v0.0.0
)
replace example.org/outside => `+outsideDir, src)
}

// (u) A method whose name an outside interface has keeps its callers when no code puts its
// receiver into an interface value. Every caller of every method named Publish was hidden, so the
// relay's publish (session_relay.go:2690 through SessionConsumers.Publish) named no subject; a
// receiver the code does put into an interface, of a type that implements the outside one, stays
// hidden.
func TestNATSFaultOutsideMethodNameHidesOnlyBoxedReceivers(t *testing.T) {
	dir := natsOutsideModule(t, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Sink interface{ Publish(context.Context, *nats.Msg) error }
`)
	app := natsOutsideApp(t, dir, `
import (
	"context"

	outside "example.org/outside"
	"github.com/nats-io/nats.go"
)

type logSink struct{}

func (logSink) Publish(context.Context, *nats.Msg) error { return nil }

func sinks() outside.Sink { return logSink{} }

type consumers struct{ nc *nats.Conn }

func (c *consumers) Publish(ctx context.Context, msg *nats.Msg) error { return c.nc.PublishMsg(msg) }

type boxed struct{ nc *nats.Conn }

func (b *boxed) Publish(ctx context.Context, msg *nats.Msg) error { return b.nc.PublishMsg(msg) }

func held(b *boxed) any { return b }

func deliverSubject(id string) string { return "fixture.deliver." + id }

func send(c *consumers, b *boxed, id string) {
	c.Publish(context.Background(), &nats.Msg{Subject: deliverSubject(id)})
	b.Publish(context.Background(), &nats.Msg{Subject: deliverSubject(id)})
}

func onDeliver(*nats.Msg) {}

func listen(nc *nats.Conn) { nc.Subscribe("fixture.deliver.>", onDeliver) }
`)
	rows := natsRows(app)
	open := natsRowAt(t, rows, "b.nc.PublishMsg(msg)")
	if open.Via[0].Name != "" {
		t.Fatalf("a receiver the code puts into an interface must keep its subject open: %+v", open.Via)
	}
	r := natsRowAt(t, rows, "c.nc.PublishMsg(msg)")
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.deliver.>"}) {
		t.Fatalf("names %v, want fixture.deliver.>: %+v", got, r.Via)
	}
	if got := natsEndNames(t, r); !slices.Equal(got, []string{"onDeliver"}) {
		t.Fatalf("joined %v, want onDeliver", got)
	}
}

// (v) A receiver the code puts into an interface hides its method's callers only when its type
// implements an outside interface that holds the method. SessionConsumers is put into a
// gatedConnection (cmd/listener/consumer_naming.go:23) and an outside interface has a method named
// Publish, but with another signature, so no outside code can call SessionConsumers.Publish, and
// the relay's publish (session_relay.go:2690) still named no subject.
func TestNATSFaultBoxedReceiverHidesOnlyWhenItImplementsOutsideInterface(t *testing.T) {
	dir := natsOutsideModule(t, "", `type Sink interface{ Publish(string) }`)
	app := natsOutsideApp(t, dir, `
import (
	"context"

	outside "example.org/outside"
	"github.com/nats-io/nats.go"
)

type logSink struct{}

func (logSink) Publish(string) {}

func sinks() outside.Sink { return logSink{} }

type consumers struct{ nc *nats.Conn }

func (c *consumers) Publish(ctx context.Context, msg *nats.Msg) error { return c.nc.PublishMsg(msg) }

type loud struct{ nc *nats.Conn }

func (l *loud) Publish(subject string) { l.nc.Publish(subject, nil) }

type gate struct{ held any }

func gated(c *consumers, l *loud) []gate { return []gate{{held: c}, {held: l}} }

func deliverSubject(id string) string { return "fixture.deliver." + id }

func send(c *consumers, l *loud, id string) {
	c.Publish(context.Background(), &nats.Msg{Subject: deliverSubject(id)})
	l.Publish(deliverSubject(id))
}

func onDeliver(*nats.Msg) {}

func listen(nc *nats.Conn) { nc.Subscribe("fixture.deliver.>", onDeliver) }
`)
	rows := natsRows(app)
	if open := natsRowAt(t, rows, "l.nc.Publish(subject, nil)"); open.Via[0].Name != "" {
		t.Fatalf("a boxed receiver that implements the outside interface must keep its subject open: %+v", open.Via)
	}
	r := natsRowAt(t, rows, "c.nc.PublishMsg(msg)")
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.deliver.>"}) {
		t.Fatalf("names %v, want fixture.deliver.>: %+v", got, r.Via)
	}
	if got := natsEndNames(t, r); !slices.Equal(got, []string{"onDeliver"}) {
		t.Fatalf("joined %v, want onDeliver", got)
	}
}

// (w) A bus function that subscribes the handler its caller passes, through the Client's
// subscriptions field, makes a row at its caller whose reader is that handler. The role lane
// (bus.ConnectRoleLane, internal/bus/role_lane.go:21) had no reader: bind
// (internal/bus/nats.go:1444/1446) reads the handler from the stored subscription, and no row was
// made at the caller (cmd/listener/role_lane.go:205).
func TestNATSFaultRoleLaneHandlerIsTheReader(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, `
import "github.com/nats-io/nats.go"

const RoleTopicPrefix = "notifications.role."

type subscriptionTransport int

const (
	jetStreamSubscription subscriptionTransport = iota
	coreSubscription
)

type recoverableSubscription struct {
	transport subscriptionTransport
	subject   string
	queue     string
	handler   nats.MsgHandler
}

type Client struct {
	Conn          *nats.Conn
	subscriptions [2]recoverableSubscription
}

func Connect(url string) (*Client, error) {
	nc, err := nats.Connect(url)
	return &Client{Conn: nc}, err
}

func (c *Client) subscribeCore(next recoverableSubscription) (*nats.Subscription, error) {
	return c.registerSubscription(next)
}

func (c *Client) registerSubscription(next recoverableSubscription) (*nats.Subscription, error) {
	c.subscriptions[next.transport] = next
	return bind(next, c.Conn)
}

func bind(registration recoverableSubscription, conn *nats.Conn) (*nats.Subscription, error) {
	if registration.queue == "" {
		return conn.Subscribe(registration.subject, registration.handler)
	}
	return conn.QueueSubscribe(registration.subject, registration.queue, registration.handler)
}

func ConnectRoleLane(url, machine string, handler nats.MsgHandler) (*Client, string, error) {
	if client, err := openRoleLane(url, "roles", handler); err == nil {
		return client, "roles", nil
	}
	client, err := openRoleLane(url, "roles."+machine, handler)
	return client, "roles." + machine, err
}

func openRoleLane(url, queue string, handler nats.MsgHandler) (*Client, error) {
	client, err := Connect(url)
	if err != nil {
		return nil, err
	}
	subject := RoleTopicPrefix + ">"
	if _, err := client.subscribeCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: handler}); err != nil {
		return nil, err
	}
	return client, nil
}

func deliveryHandler(name string) nats.MsgHandler {
	return func(msg *nats.Msg) { _ = name + msg.Subject }
}

func listen(url string) {
	ConnectRoleLane(url, "m1", deliveryHandler("roles"))
}

func ask(nc *nats.Conn) { nc.Publish(RoleTopicPrefix+"ask.alpha", nil) }
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `ConnectRoleLane(url, "m1", deliveryHandler("roles"))`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"notifications.role.>"}) {
		t.Fatalf("names %v, want notifications.role.>: %+v", got, r.Via)
	}
	if got := natsEndNames(t, r); !slices.Equal(got, []string{"deliveryHandler$1"}) {
		t.Fatalf("the role lane reads in %v, want the closure deliveryHandler returns", got)
	}
	if got := natsEndNames(t, natsRowAt(t, rows, `nc.Publish(RoleTopicPrefix+"ask.alpha", nil)`)); !slices.Contains(got, "deliveryHandler$1") {
		t.Fatalf("the role ask joins %v, want the role lane's handler", got)
	}
}

// (x) An element of the list a function returns, when each of its returns is a fixed list, is one
// of their items; and a copy whose field is then written in the same block holds the written
// value. The Slack producer (internal/webhook/slack.go:71) publishes each envelope of
// contracts.SlackEnvelopes, whose two lists hold the subject and the thread subject
// (contracts/normalize.go:788-803), and named no subject.
func TestNATSFaultReturnedFixedListItemsAreItsNames(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

type Envelope struct{ Topic string }

func subject(team, channel, kind string) string {
	return "fixture.slack." + team + "." + channel + "." + kind
}

func threadSubject(team, channel, thread, kind string) string {
	return "fixture.slack." + team + "." + channel + ".thread." + thread + "." + kind
}

func envelope(team, channel, kind string) Envelope { return Envelope{Topic: subject(team, channel, kind)} }

func envelopes(team, channel, thread, kind string) []Envelope {
	item := envelope(team, channel, kind)
	out := []Envelope{item}
	if thread != "" {
		threaded := item
		threaded.Topic = threadSubject(team, channel, thread, kind)
		out = []Envelope{threaded, item}
	}
	return out
}

func send(nc *nats.Conn, team, channel, thread, kind string) {
	for _, item := range envelopes(team, channel, thread, kind) {
		nc.Publish(item.Topic, nil)
	}
}

func onSlack(*nats.Msg) {}

func listen(nc *nats.Conn) { nc.Subscribe("fixture.slack.>", onSlack) }
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, "nc.Publish(item.Topic, nil)")
	got := natsViaNames(r)
	slices.Sort(got)
	if want := []string{"fixture.slack.*.*.>", "fixture.slack.*.*.thread.*.>"}; !slices.Equal(got, want) {
		t.Fatalf("names %v, want %v: %+v", got, want, r.Via)
	}
	if got := natsEndNames(t, r); !slices.Equal(got, []string{"onSlack"}) {
		t.Fatalf("joined %v, want onSlack", got)
	}
}

// (y) A value the code tests against "" is not empty on the path past the test: a phi edge that
// leaves "x == \"\"" false, and an argument of a call made only where "x != \"\"" holds, take no
// empty value. The Slack producer's team and channel (contracts/normalize.go:765-773) each took
// three values (a runtime value, "" and "unknown"), so with two kinds the subject passed the
// 16-name union limit and stayed open; its thread subject (contracts/normalize.go:796-798) had
// names with an empty token.
func TestNATSFaultTestedEmptyValueIsNotEmptyPastTheTest(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func threadSubject(team, thread string) string { return "fixture.slack." + team + ".thread." + thread }

func send(nc *nats.Conn, body map[string]any) {
	team := stringValue(body["team"])
	if team == "" {
		team = "unknown"
	}
	channel := stringValue(body["channel"])
	if channel == "" {
		channel = "unknown"
	}
	kind := "message"
	if stringValue(body["type"]) == "app_mention" {
		kind = "mention"
	}
	nc.Publish("fixture.slack."+team+"."+channel+"."+kind, nil)
	owner := stringValue(body["owner"])
	thread := stringValue(body["thread"])
	if owner != "" && thread != "" {
		nc.Publish(threadSubject(owner, thread), nil)
	}
}
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `nc.Publish("fixture.slack."+team+"."+channel+"."+kind, nil)`)
	got := natsViaNames(r)
	slices.Sort(got)
	want := []string{
		"fixture.slack.*.*.mention", "fixture.slack.*.*.message", "fixture.slack.*.unknown.mention", "fixture.slack.*.unknown.message",
		"fixture.slack.unknown.*.mention", "fixture.slack.unknown.*.message", "fixture.slack.unknown.unknown.mention", "fixture.slack.unknown.unknown.message",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("names %v, want %v: %+v", got, want, r.Via)
	}
	threaded := natsRowAt(t, rows, "nc.Publish(threadSubject(owner, thread), nil)")
	if got := natsViaNames(threaded); !slices.Equal(got, []string{"fixture.slack.*.thread.>"}) {
		t.Fatalf("names %v, want fixture.slack.*.thread.>: %+v", got, threaded.Via)
	}
}

// (z) A JetStream bind with an empty subject reads what its consumer's filters select: the filters
// of the consumer definitions the bind's function makes for the durable, through a call that is
// passed the durable or returns it, also inside a closure. The listener's durable bind
// (cmd/listener/durable.go:120, Subscribe("", bus.Stream, consumer, ...)) named no subject though
// its definitions (durable.go:151/175, listener_durable_names.go:203) name the filters. A bind
// whose durable no definition in its function makes stays open.
func TestNATSFaultEmptySubjectBindTakesItsConsumerFilters(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, `
import "github.com/nats-io/nats.go"

const Stream = "FIXTURE_EVENTS"

func StreamSubjects() []string { return []string{"fixture.slack.>", "fixture.agent.>"} }

type Client struct{ js nats.JetStreamContext }

func (c *Client) JS() nats.JetStreamContext { return c.js }

func (c *Client) Subscribe(subject, stream, durable string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	return c.js.Subscribe(subject, handler, append([]nats.SubOpt{nats.Bind(stream, durable)}, opts...)...)
}

func applyPolicy(config *nats.ConsumerConfig, subjects []string) {
	config.FilterSubject = ""
	config.FilterSubjects = subjects
	config.AckPolicy = nats.AckExplicitPolicy
}

func ensureDurable(c *Client, consumer string, subjects []string) error {
	config := nats.ConsumerConfig{Durable: consumer}
	applyPolicy(&config, subjects)
	_, err := c.JS().AddConsumer(Stream, &config)
	return err
}

func freshDurable(c *Client, consumer string, subjects []string) (string, error) {
	name := consumer + "-1"
	create := func() error {
		config := nats.ConsumerConfig{Durable: name}
		applyPolicy(&config, subjects)
		_, err := c.JS().AddConsumer(Stream, &config)
		return err
	}
	return name, create()
}

func start(c *Client, consumer string, fresh bool, handler nats.MsgHandler) (*nats.Subscription, error) {
	subjects := StreamSubjects()
	if fresh {
		physical, err := freshDurable(c, consumer, subjects)
		if err != nil {
			return nil, err
		}
		consumer = physical
	} else if err := ensureDurable(c, consumer, subjects); err != nil {
		return nil, err
	}
	return c.Subscribe("", Stream, consumer, handler, nats.ManualAck())
}

func onEvent(*nats.Msg) {}

func run(c *Client) { start(c, "listener", false, onEvent) }

func other(c *Client, name string) { c.Subscribe("", Stream, name, onEvent) }
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `c.Subscribe("", Stream, consumer, handler, nats.ManualAck())`)
	got := natsViaNames(r)
	slices.Sort(got)
	if want := []string{"fixture.agent.>", "fixture.slack.>"}; !slices.Equal(got, want) {
		t.Fatalf("names %v, want %v: %+v", got, want, r.Via)
	}
	if got := natsEndNames(t, r); !slices.Equal(got, []string{"onEvent"}) {
		t.Fatalf("the bind reads in %v, want onEvent", got)
	}
	if open := natsRowAt(t, rows, `c.Subscribe("", Stream, name, onEvent)`); open.Via[0].Name != "" {
		t.Fatalf("a bind whose durable no definition makes must stay open: %+v", open.Via)
	}
}

const natsMethodValueFixture = `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type StoredAck struct{ Duplicate bool }

type Client struct{ js nats.JetStreamContext }

func (c *Client) PublishRetained(ctx context.Context, subject string, data []byte, msgID string) (StoredAck, error) {
	_, err := c.js.Publish(subject, data, nats.MsgId(msgID))
	return StoredAck{}, err
}

func (c *Client) PublishStoredAck(ctx context.Context, subject string, data []byte) (StoredAck, error) {
	_, err := c.js.Publish(subject, data)
	return StoredAck{}, err
}

func HandoffSubject(project, session string) string {
	return "fixture.legion." + project + ".agents." + session
}

type retainFunc func(context.Context, string, []byte, string) (StoredAck, error)

type Handoff struct {
	client *Client
	retain retainFunc
}

func pastInProcess(send func() (StoredAck, error)) (StoredAck, error) { return send() }
`

// (aa) A subject that a closure captures is what its function writes to the variable. The
// hand-off's closure (cmd/listener/legion_handoff.go:135-137) reads subject through a free
// variable, which the evaluator left unknown. A captured variable that a closure also rewrites
// has two writes and stays open.
func TestNATSFaultCapturedSubjectIsWhatItsFunctionWrites(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, natsMethodValueFixture+`
func (h *Handoff) Send(ctx context.Context, project, session string, data []byte) error {
	subject := HandoffSubject(project, session)
	_, err := pastInProcess(func() (StoredAck, error) {
		return h.client.PublishRetained(ctx, subject, data, "id:"+subject)
	})
	return err
}

func (h *Handoff) Rewritten(ctx context.Context, data []byte) error {
	subject := "fixture.legion.first"
	rewrite := func() { subject = "fixture.legion.second" }
	rewrite()
	_, err := pastInProcess(func() (StoredAck, error) {
		return h.client.PublishStoredAck(ctx, subject, data)
	})
	return err
}
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `h.client.PublishRetained(ctx, subject, data, "id:"+subject)`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.legion.*.agents.>"}) {
		t.Fatalf("names %v, want [fixture.legion.*.agents.>]: %+v", got, r.Via)
	}
	open := natsRowAt(t, rows, `h.client.PublishStoredAck(ctx, subject, data)`)
	if got := natsViaNames(open); !slices.Equal(got, []string{""}) {
		t.Fatalf("a captured variable a closure rewrites must stay open, got %v: %+v", got, open.Via)
	}
}

// (ab) A call through a function value that is a NATS method value on one of its paths is that
// method's send there. The listener's hand-off to its legion daemon (retain := h.retain; if
// retain == nil { retain = h.client.PublishRetained }, cmd/listener/legion_handoff.go:131-136)
// made no row, as SSA has no static callee for retain(...). The value is followed through phis
// and captured variables; a value that is only a field (set by tests) makes no row.
func TestNATSFaultMethodValueCallIsItsMethodsSend(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, natsMethodValueFixture+`
func (h *Handoff) Direct(ctx context.Context, project, session string, data []byte) error {
	retain := h.retain
	if retain == nil {
		retain = h.client.PublishRetained
	}
	_, err := retain(ctx, HandoffSubject(project, session), data, "direct")
	return err
}

func (h *Handoff) Captured(ctx context.Context, data []byte) error {
	retain := h.retain
	if retain == nil {
		retain = h.client.PublishRetained
	}
	_, err := pastInProcess(func() (StoredAck, error) {
		return retain(ctx, "fixture.legion.captured", data, "captured")
	})
	return err
}

func (h *Handoff) FieldOnly(ctx context.Context, data []byte) error {
	_, err := h.retain(ctx, "fixture.legion.field", data, "field")
	return err
}
`)
	rows := natsRows(w)
	for expr, want := range map[string]string{
		`retain(ctx, HandoffSubject(project, session), data, "direct")`: "fixture.legion.*.agents.>",
		`retain(ctx, "fixture.legion.captured", data, "captured")`:      "fixture.legion.captured",
	} {
		r := natsRowAt(t, rows, expr)
		if got := natsViaNames(r); !slices.Equal(got, []string{want}) {
			t.Fatalf("%s names %v, want [%s]: %+v", expr, got, want, r.Via)
		}
		if v := r.Via[0]; v.Medium != "jetstream" || v.Role != "publish" || !strings.Contains(v.How, "method value") || !strings.Contains(v.How, "other path") {
			t.Fatalf("%s: want a JetStream publish that says it goes through a method value and has another path: %+v", expr, v)
		}
	}
	for _, r := range rows {
		if r.Kind == "nats" && len(r.From) == 1 && r.From[0].Expr == `h.retain(ctx, "fixture.legion.field", data, "field")` {
			t.Fatalf("a function held only in a field is no NATS send: %+v", r)
		}
	}
}

// (ac) A function literal that the code holds in an unexported field, and calls only through that
// field, is called at each of those calls. The CI backfill's publish (backfillLane.publish, set
// at cmd/dispatch/ci_backfill.go:131 and called at ci_backfill_run.go:290 and :450) was "a
// function literal, called through its value", so the repair subject it passes on to
// lanerepair's publishOne (internal/dispatch/lanerepair/publisher.go:236) stayed open. A literal
// whose field is also read as a value stays open.
func TestNATSFaultFieldHeldLiteralIsCalledThroughItsField(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Client struct{ js nats.JetStreamContext }

func (c *Client) PublishStoredAck(ctx context.Context, subject string, data []byte) error {
	_, err := c.js.Publish(subject, data)
	return err
}

func RepairSubject(owner, repo string) string { return "fixture.github." + owner + "." + repo + ".ci.repair" }

func publishIDs(c *Client, ctx context.Context, subject string, ids []string) error {
	for range ids {
		if err := c.PublishStoredAck(ctx, subject, nil); err != nil {
			return err
		}
	}
	return nil
}

func noticeIDs(c *Client, ctx context.Context, subject string) error {
	return c.PublishStoredAck(ctx, subject, []byte("notice"))
}

type Lane struct {
	publish func(ctx context.Context, subject string, ids []string) error
}

func NewLane(c *Client) *Lane {
	return &Lane{publish: func(ctx context.Context, subject string, ids []string) error {
		return publishIDs(c, ctx, subject, ids)
	}}
}

func (l *Lane) Run(ctx context.Context, owner, repo string) error {
	subject := RepairSubject(owner, repo)
	return l.publish(ctx, subject, nil)
}

type Given struct {
	notice func(ctx context.Context, subject string) error
}

func NewGiven(c *Client) *Given {
	return &Given{notice: func(ctx context.Context, subject string) error { return noticeIDs(c, ctx, subject) }}
}

func (g *Given) Run(ctx context.Context) error { return g.notice(ctx, "fixture.notice.given") }

func (g *Given) Notice() func(context.Context, string) error { return g.notice }
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `c.PublishStoredAck(ctx, subject, nil)`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.github.*.*.ci.repair"}) {
		t.Fatalf("names %v, want [fixture.github.*.*.ci.repair]: %+v", got, r.Via)
	}
	given := natsRowAt(t, rows, `c.PublishStoredAck(ctx, subject, []byte("notice"))`)
	if got := natsViaNames(given); !slices.Equal(got, []string{""}) {
		t.Fatalf("a literal whose field is also read as a value must stay open, got %v: %+v", got, given.Via)
	}
}

// (ad) A read of a variable sees only the writes that reach it: the last write before it in its
// block, else the last write of each block on a path back to it. lanerepair's publishOne writes
// item whole (contracts.GithubCIRepairEnvelope) and then item.Topic = subject before each of its
// two sends (internal/dispatch/lanerepair/publisher.go:234-236 and :244-246). The four writes
// were merged as one, and the subject stayed open because the envelope's topic and the
// parameter have different shapes. Writes in two branches before one read are two paths.
func TestNATSFaultReadSeesOnlyTheWritesThatReachIt(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Client struct{ js nats.JetStreamContext }

func (c *Client) PublishStoredAck(ctx context.Context, subject string, data []byte) error {
	_, err := c.js.Publish(subject, data)
	return err
}

type Envelope struct {
	Topic string
	Body  []byte
}

func RepairEnvelope(owner string) Envelope {
	return Envelope{Topic: "fixture.github." + owner + ".ci.repair"}
}

func publishOne(c *Client, ctx context.Context, owner, subject string, small bool) error {
	item := RepairEnvelope(owner)
	item.Topic = subject
	err := c.PublishStoredAck(ctx, item.Topic, item.Body)
	if err == nil || small {
		return err
	}
	item = RepairEnvelope(owner)
	item.Topic = subject
	item.Body = nil
	return c.PublishStoredAck(ctx, item.Topic, []byte("again"))
}

func Run(c *Client, ctx context.Context, owner string) error {
	return publishOne(c, ctx, owner, "fixture.github.direct.ci.repair", false)
}

func Branches(c *Client, ctx context.Context, urgent bool) error {
	var item Envelope
	if urgent {
		item.Topic = "fixture.alert.urgent"
	} else {
		item.Topic = "fixture.alert.later"
	}
	return c.PublishStoredAck(ctx, item.Topic, []byte("branches"))
}
`)
	rows := natsRows(w)
	for _, expr := range []string{`c.PublishStoredAck(ctx, item.Topic, item.Body)`, `c.PublishStoredAck(ctx, item.Topic, []byte("again"))`} {
		r := natsRowAt(t, rows, expr)
		if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.github.direct.ci.repair"}) {
			t.Fatalf("%s names %v, want [fixture.github.direct.ci.repair]: %+v", expr, got, r.Via)
		}
	}
	r := natsRowAt(t, rows, `c.PublishStoredAck(ctx, item.Topic, []byte("branches"))`)
	got := natsViaNames(r)
	slices.Sort(got)
	if want := []string{"fixture.alert.later", "fixture.alert.urgent"}; !slices.Equal(got, want) {
		t.Fatalf("writes in two branches give two names, got %v: %+v", got, r.Via)
	}
}

// (ae) A path that reads a field through a nil pointer panics there and sends nothing, so it is
// no path of the value. The listener's hand-off builds its subject from agent.LegionProject and
// agent.SessionID, where answeringAgent returns nil on six of its paths
// (cmd/listener/legion_handoff.go:228-283; the caller returns first when agent is nil). Those
// paths failed the subject as "the constant nil has no string field there".
func TestNATSFaultNilPointerFieldReadIsNoPath(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Client struct{ js nats.JetStreamContext }

func (c *Client) PublishStoredAck(ctx context.Context, subject string, data []byte) error {
	_, err := c.js.Publish(subject, data)
	return err
}

type Entry struct{ Project, Session string }

func HandoffSubject(project, session string) string {
	return "fixture.legion." + project + ".agents." + session
}

func lookup(found bool, entry Entry) *Entry {
	if !found {
		return nil
	}
	return &entry
}

func Send(c *Client, ctx context.Context, found bool, entry Entry) error {
	agent := lookup(found, entry)
	if agent == nil {
		return nil
	}
	return c.PublishStoredAck(ctx, HandoffSubject(agent.Project, agent.Session), nil)
}
`)
	r := natsRowAt(t, natsRows(w), `c.PublishStoredAck(ctx, HandoffSubject(agent.Project, agent.Session), nil)`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.legion.*.agents.>"}) {
		t.Fatalf("names %v, want [fixture.legion.*.agents.>]: %+v", got, r.Via)
	}
	if r.Via[0].Open != "" {
		t.Fatalf("the nil path must not leave the subject open: %+v", r.Via)
	}
}

// (af) An argument that the caller tested against the empty string before the call is not empty
// at that call. The listener's wake copies publish projectSubject(project) only past
// if subject == "" (cmd/listener/wake.go:240-259), but the parameter of publishWithinBudget
// (wake.go:307-311) took the empty string too, and the row stayed partly open: "the value is the
// empty string". A caller without the test keeps it.
func TestNATSFaultCallerTestedEmptyArgumentIsNotEmpty(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Client struct{ js nats.JetStreamContext }

func (c *Client) PublishStoredAck(ctx context.Context, subject string, data []byte) error {
	_, err := c.js.Publish(subject, data)
	return err
}

func ProjectSubject(token string, shared bool) string {
	if token == "" || shared {
		return ""
	}
	return "fixture.legion." + token + ".wake"
}

func publishWithin(c *Client, ctx context.Context, subject string) error {
	return c.PublishStoredAck(ctx, subject, nil)
}

func StoreWake(c *Client, ctx context.Context, token string, shared bool) error {
	if err := publishWithin(c, ctx, "fixture.legion.wake"); err != nil {
		return err
	}
	subject := ProjectSubject(token, shared)
	if subject == "" {
		return nil
	}
	return publishWithin(c, ctx, subject)
}

func publishUnguarded(c *Client, ctx context.Context, subject string) error {
	return c.PublishStoredAck(ctx, subject, []byte("unguarded"))
}

func StoreUnguarded(c *Client, ctx context.Context, token string, shared bool) error {
	return publishUnguarded(c, ctx, ProjectSubject(token, shared))
}
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `c.PublishStoredAck(ctx, subject, nil)`)
	got := natsViaNames(r)
	slices.Sort(got)
	if want := []string{"fixture.legion.*.wake", "fixture.legion.wake"}; !slices.Equal(got, want) {
		t.Fatalf("names %v, want %v: %+v", got, want, r.Via)
	}
	unguarded := natsRowAt(t, rows, `c.PublishStoredAck(ctx, subject, []byte("unguarded"))`)
	if got := natsViaNames(unguarded); !slices.Contains(got, "") {
		t.Fatalf("an argument no caller tests keeps its empty path open, got %v: %+v", got, unguarded.Via)
	}
}

// (ag) A zero value returned beside a non-nil error is a failure path: the caller returns on the
// error and never uses the value, as with the empty string. legionagents' prepare returns
// prepared{} with its errors (internal/legionagents/store.go:298, :308), and write returns on them
// (:334-336), but the key built from next.entry (role.<RoleToken>.<session>, :360) got an open
// path "role..{SessionID}" from the zero value.
func TestNATSFaultZeroResultBesideErrorIsNoPath(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"
)

type Entry struct{ Role, Session string }

type prepared struct {
	entry    Entry
	revision uint64
}

func prepare(entry Entry, fail bool) (prepared, error) {
	if fail {
		return prepared{}, errors.New("conflict")
	}
	return prepared{entry: entry}, nil
}

func write(ctx context.Context, js jetstream.JetStream, entry Entry, fail bool) error {
	next, err := prepare(entry, fail)
	if err != nil {
		return err
	}
	kv, err := js.KeyValue(ctx, "fixture_agents")
	if err != nil {
		return err
	}
	_, err = kv.Put(ctx, "role."+next.entry.Role+"."+next.entry.Session, nil)
	return err
}
`)
	vias := natsResourceVias(t, w.nats(), `kv.Put(ctx, "role."+next.entry.Role+"."+next.entry.Session, nil)`)
	if len(vias) != 1 || vias[0].Name != "role.*.>" || vias[0].Open != "" || vias[0].Store != "fixture_agents" {
		t.Fatalf("want the one key role.*.> in fixture_agents with no open path: %+v", vias)
	}
}

// (ah) A channel subscription's reader is the code that receives from its channel, or the
// handler a received message is handed to. The auth callout's hub subscribes
// $SYS.REQ.USER.AUTH into s.requests (internal/cipher/natscallout/level_hub.go:211); a goroutine
// ranges over it and hands each message to h.deliver (:224-225), which start sets (:38) from the
// method value s.deliver (callout.go:233). The row had no reader: "the callback or channel reader
// could not be recovered from SSA". A channel field handed to another function stays open.
func TestNATSFaultChannelSubscriptionReaderIsItsReceiver(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

const authSubject = "$SYS.REQ.USER.AUTH"

type Hub struct {
	conn    *nats.Conn
	deliver func(*nats.Msg)
	pending int
}

func (h *Hub) start(deliver func(*nats.Msg)) { h.deliver = deliver }

type Sub struct {
	sub      *nats.Subscription
	requests chan *nats.Msg
}

func (h *Hub) Subscribe(queue string) (*Sub, error) {
	s := &Sub{requests: make(chan *nats.Msg, h.pending)}
	sub, err := h.conn.ChanQueueSubscribe(authSubject, queue, s.requests)
	if err != nil {
		return nil, err
	}
	s.sub = sub
	sub.SetClosedHandler(func(string) { close(s.requests) })
	go func() {
		for msg := range s.requests {
			h.deliver(msg)
		}
	}()
	return s, nil
}

type Service struct{ hub *Hub }

func (s *Service) deliver(msg *nats.Msg) { _ = msg.Respond(nil) }

func NewService(h *Hub) *Service {
	s := &Service{hub: h}
	h.start(s.deliver)
	return s
}

type Leaky struct {
	conn *nats.Conn
	ch   chan *nats.Msg
}

func (l *Leaky) Listen() error {
	l.ch = make(chan *nats.Msg)
	_, err := l.conn.ChanSubscribe("fixture.leaky", l.ch)
	drain(l.ch)
	return err
}

func drain(ch chan *nats.Msg) {
	for range ch {
	}
}
`)
	rows := natsRows(w)
	r := natsRowSubscribedAt(t, rows, `h.conn.ChanQueueSubscribe(authSubject, queue, s.requests)`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"$SYS.REQ.USER.AUTH"}) {
		t.Fatalf("names %v: %+v", got, r.Via)
	}
	if len(r.From) != 1 || !strings.HasSuffix(r.From[0].Symbol, "Service).deliver") {
		t.Fatalf("the subscription's reader is not Service.deliver: %+v", r.From)
	}
	leaky := natsRowAt(t, rows, `l.conn.ChanSubscribe("fixture.leaky", l.ch)`)
	if _, joined := leaky.To.([]end); joined {
		t.Fatalf("a channel handed to another function keeps its reader open: %+v", leaky.To)
	}
}

// (ai) A subject passed down through four parameters is followed to the caller that names it.
// The CI backfill's cover passes the repair subject through publishCover, the lane's publish
// literal, PublishIDs and publishOne (cmd/dispatch/ci_backfill_run.go:450 to
// internal/dispatch/lanerepair/publisher.go:236), one more than the evaluator followed, so that
// path stayed open beside the named one.
func TestNATSFaultFourParameterChainIsFollowed(t *testing.T) {
	w := fixtureModule(t, busPkg, natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Client struct{ js nats.JetStreamContext }

func (c *Client) PublishStoredAck(ctx context.Context, subject string, data []byte) error {
	_, err := c.js.Publish(subject, data)
	return err
}

func one(c *Client, ctx context.Context, subject string) error {
	return c.PublishStoredAck(ctx, subject, []byte("one"))
}

func two(c *Client, ctx context.Context, subject string) error { return one(c, ctx, subject) }

func three(c *Client, ctx context.Context, subject string) error { return two(c, ctx, subject) }

func four(c *Client, ctx context.Context, subject string) error { return three(c, ctx, subject) }

func Run(c *Client, ctx context.Context) error { return four(c, ctx, "fixture.four.hops") }
`)
	r := natsRowAt(t, natsRows(w), `c.PublishStoredAck(ctx, subject, []byte("one"))`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.four.hops"}) {
		t.Fatalf("names %v, want [fixture.four.hops]: %+v", got, r.Via)
	}
}

// (aj) A subscription whose reader is known keeps it when one of its subject paths is open: the
// named paths join, the open one joins nothing. The listener's durable bind
// (cmd/listener/durable.go:120) names its 12 filters and its reader jetStreamDeliveryHandler$1,
// but the update definition at :175 leaves one filter path open, and the row's reader was dropped,
// so no publish joined the listener's main reader.
func TestNATSFaultPartlyOpenSubscriptionKeepsItsReader(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"os"

	"github.com/nats-io/nats.go"
)

func onEvent(*nats.Msg) {}

func listen(nc *nats.Conn, extra bool) {
	subject := "fixture.events.>"
	if extra {
		subject = os.Getenv("FIXTURE_SUBJECT")
	}
	nc.Subscribe(subject, onEvent)
}

func send(nc *nats.Conn) { nc.Publish("fixture.events.created", nil) }
`)
	rows := natsRows(w)
	sub := natsRowAt(t, rows, `nc.Subscribe(subject, onEvent)`)
	got := natsViaNames(sub)
	slices.Sort(got)
	if !slices.Equal(got, []string{"", "fixture.events.>"}) {
		t.Fatalf("want one named and one open path, got %v: %+v", got, sub.Via)
	}
	if got := natsEndNames(t, sub); !slices.Equal(got, []string{"onEvent"}) {
		t.Fatalf("the subscription reads in %v, want onEvent", got)
	}
	if got := natsEndNames(t, natsRowAt(t, rows, `nc.Publish("fixture.events.created", nil)`)); !slices.Equal(got, []string{"onEvent"}) {
		t.Fatalf("the publish joins %v, want onEvent", got)
	}
}

// (ak) A read of an unexported field that the path through its object leaves open is what every
// write of the field gives, when the field's address is used only to write or read it and every
// write names the same subjects. A session pull's request subject is written once, when the pull
// is made (SessionPull.next, internal/bus/session_pull.go:198); the pull's pointer then goes to
// calls and method values SSA does not follow, so the request at :269 was open. Writes that give
// different subjects, and a field whose address is handed on, stay open.
func TestNATSFaultUnexportedFieldIsWhatItsWritesGive(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

type Puller interface{ Pull(nc *nats.Conn) }

type pull struct {
	name string
	next string
}

func pullAPI(op, name string) string { return "$JS.API.CONSUMER." + op + ".FIXTURE." + name }

func (p *pull) Pull(nc *nats.Conn) { nc.PublishRequest(p.next, "_INBOX.fixture", nil) }

func NewPull(name string) Puller {
	p := &pull{name: name, next: pullAPI("MSG.NEXT", "fixture-consumer")}
	go p.Pull(nil)
	return p
}

type twoWay struct{ subject string }

func (t *twoWay) Pull(nc *nats.Conn) { nc.Publish(t.subject, nil) }

func NewA() Puller { return &twoWay{subject: "fixture.way.a"} }

func NewB() Puller { return &twoWay{subject: "fixture.way.b"} }

type handed struct{ subject string }

func (h *handed) Pull(nc *nats.Conn) { nc.Publish(h.subject, []byte("handed")) }

func fill(s *string, v string) { *s = v }

func NewHanded(v string) Puller {
	h := &handed{subject: "fixture.handed"}
	fill(&h.subject, v)
	return h
}
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `nc.PublishRequest(p.next, "_INBOX.fixture", nil)`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"$JS.API.CONSUMER.MSG.NEXT.FIXTURE.fixture-consumer"}) {
		t.Fatalf("names %v, want the one write's subject: %+v", got, r.Via)
	}
	if got := natsViaNames(natsRowAt(t, rows, `nc.Publish(t.subject, nil)`)); !slices.Equal(got, []string{""}) {
		t.Fatalf("writes of different subjects must leave the read open, got %v", got)
	}
	if got := natsViaNames(natsRowAt(t, rows, `nc.Publish(h.subject, []byte("handed"))`)); !slices.Equal(got, []string{""}) {
		t.Fatalf("a field whose address is handed on must stay open, got %v", got)
	}
}

// (al) An argument the caller checked to be one subject token is one token at the call, where
// the value the caller passes cannot be named on some path. A session pull is made only after
// consumerNameToken(name) (internal/bus/session_pull.go:175), which is true only through
// native.ValidSubjectToken, whose function refuses '.'; the name's own trace through the pull's
// callers ran past the budget, so the request subject (:198, sent at :269) was open. A check that
// does not refuse '.' proves nothing.
func TestNATSFaultCheckedTokenArgumentIsOneToken(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"errors"
	"strings"

	"github.com/nats-io/nats.go"
)

func validToken(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r == '.' || r == '*' || r == '>' })
}

func consumerToken(s string) bool { return !strings.ContainsAny(s, "/\\") && validToken(s) }

func slashFree(s string) bool { return !strings.ContainsAny(s, "/") }

func api(op, name string) string { return "$JS.API.CONSUMER." + op + ".FIXTURE." + name }

func Pull(nc *nats.Conn, parts []string) error {
	name := ""
	for _, part := range parts {
		name += part
	}
	if !consumerToken(name) {
		return errors.New("not one token")
	}
	return nc.PublishRequest(api("MSG.NEXT", name), "_INBOX.fixture", nil)
}

func PullLoose(nc *nats.Conn, parts []string) error {
	name := ""
	for _, part := range parts {
		name += part
	}
	if !slashFree(name) {
		return errors.New("a slash")
	}
	return nc.PublishRequest(api("MSG.NEXT", name), "_INBOX.loose", nil)
}
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `nc.PublishRequest(api("MSG.NEXT", name), "_INBOX.fixture", nil)`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"$JS.API.CONSUMER.MSG.NEXT.FIXTURE.*"}) {
		t.Fatalf("names %v, want the checked name as one token: %+v", got, r.Via)
	}
	if !strings.Contains(r.Via[0].How, "consumerToken") || !strings.Contains(r.Via[0].How, "validToken") {
		t.Fatalf("the how must cite the check and the function it rests on: %s", r.Via[0].How)
	}
	if got := natsViaNames(natsRowAt(t, rows, `nc.PublishRequest(api("MSG.NEXT", name), "_INBOX.loose", nil)`)); !slices.Equal(got, []string{""}) {
		t.Fatalf("a check that allows '.' must leave the name open, got %v", got)
	}
}

// (am) A field's write set is built from the shapes of its writes, not by shaping them again. A
// session pull's consumer name is traced through the pull's callers before it is taken as one
// token, which spends the evaluation budget; shaping SessionPull.next's write again
// (internal/bus/session_pull.go:198) then came back cut short, so the request at :269 stayed
// open. Here the write runs through 7000 calls, more than half the budget.
func TestNATSFaultFieldWriteSetShapesEachWriteOnce(t *testing.T) {
	var src strings.Builder
	src.WriteString(`import "github.com/nats-io/nats.go"

type Puller interface{ Pull(nc *nats.Conn) }

type pull struct{ next string }

func (p *pull) Pull(nc *nats.Conn) { nc.PublishRequest(p.next, "_INBOX.deep", nil) }

func NewPull() Puller { return &pull{next: hop0("fixture.deep.next")} }
`)
	const hops = 7000
	for i := range hops {
		fmt.Fprintf(&src, "func hop%d(s string) string { return hop%d(s) }\n", i, i+1)
	}
	fmt.Fprintf(&src, "func hop%d(s string) string { return s }\n", hops)
	w := fixture(t, natsResourceDeps, src.String())
	r := natsRowAt(t, natsRows(w), `nc.PublishRequest(p.next, "_INBOX.deep", nil)`)
	if got := natsViaNames(r); !slices.Equal(got, []string{"fixture.deep.next"}) {
		t.Fatalf("names %v, want the write's subject: %+v", got, r.Via)
	}
}

// (an) A callback held in a variable a function literal captures is what is stored in the
// variable, when nothing else writes it (go/ssa captures such a variable by reference). The
// listener starts its durable subscription in a goroutine literal that captures the handler
// (cmd/listener/durable.go:125-127), so the handler at :120 was a captured variable, which
// callback did not follow, and the subscription had no reader. Two callers that pass different
// handlers name none, and a literal that writes the variable names none.
func TestNATSFaultCapturedCallbackIsWhatItsClosureBinds(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func deliver(*nats.Msg) {}

func audit(*nats.Msg) {}

func subscribeWithin(nc *nats.Conn, handler nats.MsgHandler) error {
	attempt := make(chan error, 1)
	go func() {
		_, err := nc.Subscribe("fixture.captured.>", handler)
		attempt <- err
	}()
	return <-attempt
}

func Start(nc *nats.Conn) error { return subscribeWithin(nc, deliver) }

func eitherWithin(nc *nats.Conn, handler nats.MsgHandler) {
	go func() { nc.Subscribe("fixture.either.>", handler) }()
}

func Both(nc *nats.Conn) {
	eitherWithin(nc, deliver)
	eitherWithin(nc, audit)
}

func rebindWithin(nc *nats.Conn, handler nats.MsgHandler) {
	go func() {
		handler = audit
		nc.Subscribe("fixture.rebound.>", handler)
	}()
}

func Rebind(nc *nats.Conn) { rebindWithin(nc, deliver) }
`)
	rows := natsRows(w)
	if got := natsEndNames(t, natsRowAt(t, rows, `nc.Subscribe("fixture.captured.>", handler)`)); !slices.Equal(got, []string{"deliver"}) {
		t.Fatalf("the captured handler reads in %v, want deliver", got)
	}
	if _, ok := natsRowAt(t, rows, `nc.Subscribe("fixture.either.>", handler)`).To.(openEnd); !ok {
		t.Fatal("a captured handler that two callers set differently must leave the reader open")
	}
	if _, ok := natsRowAt(t, rows, `nc.Subscribe("fixture.rebound.>", handler)`).To.(openEnd); !ok {
		t.Fatal("a handler the literal writes must leave the reader open, not take the caller's")
	}
}

// (ao) A call from a function that never runs passes no handler. bindListenerDurable
// (cmd/listener/durable.go:204) is called only by tests, which the analyzed code leaves out, so
// its handler parameter has no callers, and the listener's durable subscription (:120), whose
// handler also comes through it, had no reader. A function the code takes as a value may run.
func TestNATSFaultCallFromFunctionThatNeverRunsPassesNoHandler(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func deliver(*nats.Msg) {}

func subscribe(nc *nats.Conn, handler nats.MsgHandler) { nc.Subscribe("fixture.live.>", handler) }

func Start(nc *nats.Conn) { subscribe(nc, deliver) }

func onlyTests(nc *nats.Conn, handler nats.MsgHandler) { subscribe(nc, handler) }

func subscribeTaken(nc *nats.Conn, handler nats.MsgHandler) { nc.Subscribe("fixture.taken.>", handler) }

func StartTaken(nc *nats.Conn) { subscribeTaken(nc, deliver) }

func viaValue(nc *nats.Conn, handler nats.MsgHandler) { subscribeTaken(nc, handler) }

var Hook = viaValue
`)
	rows := natsRows(w)
	if got := natsEndNames(t, natsRowAt(t, rows, `nc.Subscribe("fixture.live.>", handler)`)); !slices.Equal(got, []string{"deliver"}) {
		t.Fatalf("the subscription reads in %v, want deliver", got)
	}
	if _, ok := natsRowAt(t, rows, `nc.Subscribe("fixture.taken.>", handler)`).To.(openEnd); !ok {
		t.Fatal("a caller the code takes as a value may run, so the reader must stay open")
	}
}

// (ap) The JetStream server answers its API subjects and sends its advisories, so a send whose
// every subject is an API subject of one stream, or a subscription whose every subject is an
// advisory of one stream, has that stream as its other end ({"thing": "nats|stream:<S>"}). A
// session pull's request for its next messages (internal/bus/session_pull.go:269) joined a load
// test's spy on that subject (loadtest/relay.go:251) instead, and the CI copy stream's info
// requests (internal/bus/ci_stream.go:38) and stream advisories (cmd/listener/ci_copy_epoch.go:52)
// had no other end. A subscription to an API subject stands in for the server and reads no
// request; an API subject that names no one stream says so.
func TestNATSFaultJetStreamServerIsTheStreamEnd(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"time"

	"github.com/nats-io/nats.go"
)

func onAdvisory(*nats.Msg) {}

func spy(*nats.Msg) {}

func Info(nc *nats.Conn) { nc.Request("$JS.API.STREAM.INFO.FIXTURE_STREAM", nil, time.Second) }

func Next(nc *nats.Conn) { nc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.FIXTURE_STREAM.puller", "_INBOX.next", nil) }

func Advise(nc *nats.Conn) { nc.Subscribe("$JS.EVENT.ADVISORY.STREAM.CREATED.FIXTURE_STREAM", onAdvisory) }

func Spy(nc *nats.Conn) { nc.Subscribe("$JS.API.CONSUMER.MSG.NEXT.FIXTURE_STREAM.>", spy) }

func Any(nc *nats.Conn, stream string) { nc.Request("$JS.API.STREAM.INFO."+stream, nil, time.Second) }

func Account(nc *nats.Conn) { nc.Request("$JS.API.INFO", nil, time.Second) }
`)
	rows := natsRows(w)
	const want = `{"thing":"nats|stream:FIXTURE_STREAM"}`
	for _, expr := range []string{
		`nc.Request("$JS.API.STREAM.INFO.FIXTURE_STREAM", nil, time.Second)`,
		`nc.PublishRequest("$JS.API.CONSUMER.MSG.NEXT.FIXTURE_STREAM.puller", "_INBOX.next", nil)`,
	} {
		got, err := json.Marshal(natsRowAt(t, rows, expr).To)
		if err != nil || string(got) != want {
			t.Fatalf("%s: to %s, want %s", expr, got, want)
		}
	}
	advisory := natsRowSubscribedAt(t, rows, `nc.Subscribe("$JS.EVENT.ADVISORY.STREAM.CREATED.FIXTURE_STREAM", onAdvisory)`)
	if got, _ := json.Marshal(advisory.To); string(got) != want || len(advisory.From) != 1 || !strings.HasSuffix(advisory.From[0].Symbol, ".onAdvisory") {
		t.Fatalf("the advisory's subscription: from %+v to %s, want onAdvisory to %s", advisory.From, got, want)
	}
	if got := natsEndNames(t, natsRowAt(t, rows, `nc.Subscribe("$JS.API.CONSUMER.MSG.NEXT.FIXTURE_STREAM.>", spy)`)); !slices.Equal(got, []string{"spy"}) {
		t.Fatalf("the spy keeps its own reader, got %v", got)
	}
	for _, expr := range []string{
		`nc.Request("$JS.API.STREAM.INFO."+stream, nil, time.Second)`,
		`nc.Request("$JS.API.INFO", nil, time.Second)`,
	} {
		open, ok := natsRowAt(t, rows, expr).To.(openEnd)
		if !ok || !strings.Contains(open.Reason, "names no one stream") {
			t.Fatalf("%s: want an open end that says no one stream is named, got %+v", expr, natsRowAt(t, rows, expr).To)
		}
	}
}

// (aq) The webhook's CI copy lane sends its copies and receipts through storedCIPublisher, an
// interface of its own whose implementers publish to JetStream with argument 3 as the expected
// stream (internal/webhook/ci_copy.go:107, :110, :136, :150 and :154). The invoke made no row, so
// the listener had no line to ENVOY_CI_COPIES or ENVOY_CI_RECEIPTS.
func TestNATSFaultStoredCIPublisherSendsToItsStream(t *testing.T) {
	w := fixtureModule(t, "github.com/sjawhar/envoy/internal/webhook", "", `
import "context"

type Envelope struct{ Topic string }

type storedCIPublisher interface {
	PublishStoredEachWithin(context.Context, Envelope, string, string, func(string, bool, bool, int)) (uint64, error)
}

const copies = "FIXTURE_COPIES"

func Copy(ctx context.Context, publisher any) {
	if store, ok := publisher.(storedCIPublisher); ok {
		store.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.ci.copy"}, copies, "key", nil)
	}
}
`)
	r := natsRowAt(t, natsRows(w), `store.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.ci.copy"}, copies, "key", nil)`)
	got := fmt.Sprintf("%s %s %s %v", r.Via[0].Role, r.Via[0].Medium, r.Via[0].Store, natsViaNames(r))
	if want := "publish jetstream FIXTURE_COPIES [fixture.ci.copy]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// (ar) The listener's Send enrols each direct send with bus.Client.PublishEnrolledDirectSend
// (cmd/listener/api.go:850), which publishes its envelope to JetStream
// (internal/bus/direct_send_receipt.go:103). The method was missing from the bus methods the
// generator knows, so the send made no row beside its siblings at api.go:854 and :856.
func TestNATSFaultEnrolledDirectSendIsAJetStreamPublish(t *testing.T) {
	w := fixtureModule(t, "github.com/sjawhar/envoy/internal/bus", "", `
import "context"

type Envelope struct{ Topic string }

type DirectSend struct{ Attempt int }

type StoredAck struct{ Sequence uint64 }

type Client struct{}

func (c *Client) PublishEnrolledDirectSend(ctx context.Context, item Envelope, send DirectSend, epoch string) (StoredAck, error) {
	return StoredAck{}, nil
}

func Enrol(ctx context.Context, c *Client) {
	c.PublishEnrolledDirectSend(ctx, Envelope{Topic: "fixture.direct"}, DirectSend{Attempt: 1}, "epoch")
}
`)
	r := natsRowAt(t, natsRows(w), `c.PublishEnrolledDirectSend(ctx, Envelope{Topic: "fixture.direct"}, DirectSend{Attempt: 1}, "epoch")`)
	got := fmt.Sprintf("%s %s %v", r.Via[0].Role, r.Via[0].Medium, natsViaNames(r))
	if want := "publish jetstream [fixture.direct]"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func natsStoredFixture(t *testing.T, header string) *world {
	t.Helper()
	return fixtureModule(t, "github.com/sjawhar/envoy/internal/bus", natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Envelope struct{ Topic string }

type Client struct{ nc *nats.Conn }

const Stream = "FIXTURE_STREAM"

func (c *Client) PublishStoredEachWithin(ctx context.Context, item Envelope, stream, key string, published func(string, bool, bool, int)) (uint64, error) {
	header := nats.Header{nats.ExpectedStreamHdr: {`+header+`}}
	return 0, c.nc.PublishMsg(&nats.Msg{Subject: item.Topic, Header: header})
}

func (c *Client) PublishGithubRate(ctx context.Context, item Envelope) (uint64, error) {
	return c.publishOnOwnID(ctx, item, Stream)
}

func (c *Client) publishOnOwnID(ctx context.Context, item Envelope, stream string) (uint64, error) {
	header := nats.Header{nats.ExpectedStreamHdr: []string{stream}}
	return 0, c.nc.PublishMsg(&nats.Msg{Subject: item.Topic, Header: header})
}

func onJoined(*nats.Msg) {}

func Copy(ctx context.Context, c *Client) {
	c.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.copy"}, "FIXTURE_COPIES", "key", nil)
}

func Rate(ctx context.Context, c *Client) { c.PublishGithubRate(ctx, Envelope{Topic: "fixture.rate"}) }

func Any(ctx context.Context, c *Client, stream string) {
	c.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.any"}, stream, "key", nil)
}

func Joined(ctx context.Context, c *Client, nc *nats.Conn) {
	nc.Subscribe("fixture.joined", onJoined)
	c.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.joined"}, "FIXTURE_COPIES", "key", nil)
}
`)
}

// (as) A JetStream publish whose Nats-Expected-Stream header names its stream is stored in that
// stream or refused, so when no reader joins it its other end is the stream: the webhook's CI
// copies (internal/webhook/ci_copy.go:107) are stored in ENVOY_CI_COPIES, whose reader, a raw pull
// (internal/bus/ci_pull.go:164), is no row. Each via cites the code that sets the header. A
// publish joined to a reader keeps it; a header that names another stream, or a stream the code
// does not name, gives no end.
func TestNATSFaultHeaderFixedStreamStoresAnUnreadPublish(t *testing.T) {
	rows := natsRows(natsStoredFixture(t, "stream"))
	for expr, want := range map[string]string{
		`c.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.copy"}, "FIXTURE_COPIES", "key", nil)`: `{"thing":"nats|stream:FIXTURE_COPIES"}`,
		`c.PublishGithubRate(ctx, Envelope{Topic: "fixture.rate"})`:                                     `{"thing":"nats|stream:FIXTURE_STREAM"}`,
	} {
		r := natsRowAt(t, rows, expr)
		got, _ := json.Marshal(r.To)
		if string(got) != want {
			t.Fatalf("%s: to %s, want %s", expr, got, want)
		}
		for _, v := range r.Via {
			if !strings.Contains(v.How, "the Nats-Expected-Stream header set at fixture.go:") {
				t.Fatalf("%s: via how %q cites no header", expr, v.How)
			}
		}
	}
	if _, ok := natsRowAt(t, rows, `c.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.any"}, stream, "key", nil)`).To.(openEnd); !ok {
		t.Fatal("a publish to a stream the code does not name got an end")
	}
	if got := natsEndNames(t, natsRowAt(t, rows, `c.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.joined"}, "FIXTURE_COPIES", "key", nil)`)); !slices.Equal(got, []string{"onJoined"}) {
		t.Fatalf("the joined publish's reader: %v, want [onJoined]", got)
	}
	other := natsRows(natsStoredFixture(t, `"FIXTURE_OTHER"`))
	if _, ok := natsRowAt(t, other, `c.PublishStoredEachWithin(ctx, Envelope{Topic: "fixture.copy"}, "FIXTURE_COPIES", "key", nil)`).To.(openEnd); !ok {
		t.Fatal("a publish whose header names another stream got an end")
	}
}

// (at) The NATS server sends the auth callout's requests ($SYS.REQ.USER.AUTH) to the service that
// subscribes to them (internal/cipher/natscallout/level_hub.go:211), so that subscription's other
// end is the server (thing:nats); no program publishes the subject. A subscription to a subject
// clients send keeps its reader.
func TestNATSFaultServerSentSubjectComesFromTheServer(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func onAuth(*nats.Msg) {}

func onPing(*nats.Msg) {}

func Callout(nc *nats.Conn) { nc.Subscribe("$SYS.REQ.USER.AUTH", onAuth) }

func Ping(nc *nats.Conn) { nc.Subscribe("$SYS.REQ.SERVER.PING", onPing) }
`)
	rows := natsRows(w)
	r := natsRowSubscribedAt(t, rows, `nc.Subscribe("$SYS.REQ.USER.AUTH", onAuth)`)
	if got, _ := json.Marshal(r.To); string(got) != `{"thing":"nats"}` || r.Via[0].Role != "subscribe" ||
		!strings.Contains(r.Via[0].How, "only the NATS server sends this subject") || len(r.From) != 1 || !strings.HasSuffix(r.From[0].Symbol, ".onAuth") {
		t.Fatalf("the callout's subscription: from %+v to %s, via %+v", r.From, got, r.Via[0])
	}
	if got := natsEndNames(t, natsRowAt(t, rows, `nc.Subscribe("$SYS.REQ.SERVER.PING", onPing)`)); !slices.Equal(got, []string{"onPing"}) {
		t.Fatalf("the ping subscription's reader: %v, want [onPing]", got)
	}
}

// (au) The bus sends each confirmed request and each stored forward through a function value it
// is handed (publishConfirmedWith's publish, internal/bus/confirm.go:57), so neither the bus's own
// requests (ci_stream.go:102 asks $JS.API.STREAM.INFO.<stream> through requestConfirmed) nor the
// listener's role forward (cmd/listener/role_lane.go:170, StartRequestStoredWithin) made a row. A
// call inside one of these entries that only passes its caller's subject on (requestConfirmed
// calls requestConfirmedMsg, stored.go:827) makes none, since its caller's row holds the send.
func TestNATSFaultConfirmedRequestIsASend(t *testing.T) {
	w := fixtureModule(t, "github.com/sjawhar/envoy/internal/bus", natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Client struct{ nc *nats.Conn }

type Envelope struct{ Topic string }

type Keep struct{ Origin bool }

type PendingForward struct{ msg *nats.Msg }

type APIRequester struct{ client *Client }

func (r APIRequester) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return r.client.requestConfirmed(ctx, subject, data)
}

func (c *Client) requestConfirmed(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return c.requestConfirmedMsg(ctx, &nats.Msg{Subject: subject, Data: data})
}

func (c *Client) requestConfirmedMsg(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return nil, publishWith(msg, c.nc.PublishMsg)
}

func RequestConfirmedOnConn(ctx context.Context, conn *nats.Conn, subject string, data []byte) (*nats.Msg, error) {
	return RequestConfirmedMsgOnConn(ctx, conn, &nats.Msg{Subject: subject, Data: data})
}

func RequestConfirmedMsgOnConn(ctx context.Context, conn *nats.Conn, msg *nats.Msg) (*nats.Msg, error) {
	return nil, publishWith(msg, conn.PublishMsg)
}

func publishWith(msg *nats.Msg, publish func(*nats.Msg) error) error { return publish(msg) }

func (c *Client) StartRequestStoredWithin(ctx context.Context, subject string, item Envelope, msgID string, keep Keep) (*PendingForward, error) {
	forward := &nats.Msg{Subject: subject}
	return &PendingForward{forward}, publishWith(forward, c.nc.PublishMsg)
}

func (c *Client) StreamInfo(ctx context.Context) {
	c.requestConfirmed(ctx, "$JS.API.STREAM.INFO.FIXTURE_STREAM", nil)
}

func ReadRecord(ctx context.Context, conn *nats.Conn) {
	RequestConfirmedMsgOnConn(ctx, conn, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET.KV_fixture"})
}

func Forward(ctx context.Context, c *Client) {
	c.StartRequestStoredWithin(ctx, "fixture.forward", Envelope{Topic: "fixture.forward"}, "id", Keep{})
}

func Ask(ctx context.Context, c *Client) {
	APIRequester{c}.RequestWithContext(ctx, "fixture.ask", nil)
}
`)
	rows := natsRows(w)
	for expr, want := range map[string]string{
		`c.requestConfirmed(ctx, "$JS.API.STREAM.INFO.FIXTURE_STREAM", nil)`:                                   `request nats [$JS.API.STREAM.INFO.FIXTURE_STREAM] {"thing":"nats|stream:FIXTURE_STREAM"}`,
		`RequestConfirmedMsgOnConn(ctx, conn, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET.KV_fixture"})`:        `request nats [$JS.API.STREAM.MSG.GET.KV_fixture] {"thing":"nats|stream:KV_fixture"}`,
		`c.StartRequestStoredWithin(ctx, "fixture.forward", Envelope{Topic: "fixture.forward"}, "id", Keep{})`: `publish jetstream [fixture.forward]`,
		`APIRequester{c}.RequestWithContext(ctx, "fixture.ask", nil)`:                                          `request nats [fixture.ask]`,
	} {
		r := natsRowAt(t, rows, expr)
		got := fmt.Sprintf("%s %s %v", r.Via[0].Role, r.Via[0].Medium, natsViaNames(r))
		if thing, ok := r.To.(natsThingEnd); ok {
			end, _ := json.Marshal(thing)
			got += " " + string(end)
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", expr, got, want)
		}
	}
	var count int
	for _, r := range rows {
		if r.Kind == "nats" {
			count++
		}
	}
	if count != 4 {
		t.Errorf("got %d NATS rows, want the 4 sends: a call that passes its caller's subject on is no send of its own", count)
	}
}

// (au) The session consumers' selection store reads and writes its bucket through raw JetStream
// requests made through its Requester interface (consumernames/kv.go:205, :250), whose
// implementations are the bus's confirmed requests (internal/bus/session_fresh.go:38, :44). A
// Request method of another Requester that hands the message on is no send of its own.
func TestNATSFaultSelectionStoreRequestIsASend(t *testing.T) {
	w := fixtureModule(t, "github.com/sjawhar/envoy/consumernames", natsResourceDeps, `
import (
	"context"

	"github.com/nats-io/nats.go"
)

type Requester interface {
	Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error)
}

type KVStore struct{ request Requester }

func (s *KVStore) Last(ctx context.Context) {
	s.request.Request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET.KV_fixture_bucket"})
}

type logged struct{ next Requester }

func (l logged) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return l.next.Request(ctx, msg)
}

func Wrap(r Requester) Requester { return logged{r} }
`)
	rows := natsRows(w)
	r := natsRowAt(t, rows, `s.request.Request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET.KV_fixture_bucket"})`)
	if got := fmt.Sprintf("%s %v", r.Via[0].Role, natsViaNames(r)); got != "request [$JS.API.STREAM.MSG.GET.KV_fixture_bucket]" {
		t.Fatalf("the store's read: got %q (via %+v)", got, r.Via)
	}
	for _, r := range rows {
		if r.Kind == "nats" && len(r.From) == 1 && r.From[0].Expr == "l.next.Request(ctx, msg)" {
			t.Fatalf("the forwarding Requester made a row: %+v", r)
		}
	}
}

// (av) The bus names its JetStream API subjects with jsAPI(kind, names...)
// (internal/bus/refusal_reads.go:17-23), a loop over its variadic names. The loop runs once for
// each name the call passes, but its value was taken as either the value before the loop or one
// with a repeating hole, so jsAPI("STREAM.INFO", "KV_"+bucket) was named $JS.API.STREAM.INFO, a
// subject the call never sends (kv_copied.go:81, kv_create.go:113).
func TestNATSFaultLoopOverAFixedListRunsOncePerItem(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import (
	"time"

	"github.com/nats-io/nats.go"
)

func jsAPI(kind string, names ...string) string {
	subject := "$JS.API." + kind
	for _, name := range names {
		subject += "." + name
	}
	return subject
}

func StreamInfo(nc *nats.Conn) { nc.Request(jsAPI("STREAM.INFO", "KV_fixture"), nil, time.Second) }

func ConsumerInfo(nc *nats.Conn) { nc.Request(jsAPI("CONSUMER.INFO", "FIXTURE", "durable"), nil, time.Second) }

func StreamNames(nc *nats.Conn) { nc.Request(jsAPI("STREAM.NAMES"), nil, time.Second) }
`)
	rows := natsRows(w)
	for expr, want := range map[string][]string{
		`nc.Request(jsAPI("STREAM.INFO", "KV_fixture"), nil, time.Second)`:           {"$JS.API.STREAM.INFO.KV_fixture"},
		`nc.Request(jsAPI("CONSUMER.INFO", "FIXTURE", "durable"), nil, time.Second)`: {"$JS.API.CONSUMER.INFO.FIXTURE.durable"},
		`nc.Request(jsAPI("STREAM.NAMES"), nil, time.Second)`:                        {"$JS.API.STREAM.NAMES"},
	} {
		if got := natsViaNames(natsRowAt(t, rows, expr)); !slices.Equal(got, want) {
			t.Errorf("%s: names %q, want %q", expr, got, want)
		}
	}
}

// (aw) A linked world indexes its own program. natsIndex and natsFieldUsesOf took the program of
// the function that a map walk of w.functions met last or first. After natsCompilationWorlds a
// world also holds bodies borrowed from other worlds' programs, so in some runs the index walked a
// borrowed body's program and held none of the world's own field writes: two runs at one commit
// differed in four daemon rows, and intake/consume.go:516, :531 and :549 lost their stream
// ENVOY_NOTIFICATIONS to "field stream of fixedNaming is never assigned in the analyzed code".
func TestNATSFaultLinkedWorldIndexesItsOwnProgram(t *testing.T) {
	const contract = "github.com/sjawhar/envoy/fixture"
	var lib, calls strings.Builder
	for i := range 40 {
		fmt.Fprintf(&lib, "func F%02d() int { return %d }\n", i, i)
		fmt.Fprintf(&calls, " + fixture.F%02d()", i)
	}
	libWorld := fixtureModule(t, contract, "", lib.String())
	app := fixtureModule(t, "example.org/app", "require "+contract+" v0.0.0\nreplace "+contract+" => "+natsFixtureDir(t, libWorld)+"\n", `
import "github.com/sjawhar/envoy/fixture"

type holder struct{ name string }

func Make() *holder { return &holder{name: "fixture.kept"} }

func Name(h *holder) string { return h.name }

func Use() int { return 0`+calls.String()+` }
`)
	var holder *types.TypeName
	for obj, fn := range app.functions {
		if obj.Name() == "Make" {
			holder, _ = fn.Pkg.Pkg.Scope().Lookup("holder").(*types.TypeName)
		}
	}
	if holder == nil {
		t.Fatal("the app fixture has no holder type")
	}
	key := natsFieldKey{holder, 0}
	for range 20 {
		w := natsCompilationWorlds([]*world{libWorld, app})[1]
		borrowed := 0
		for obj, fn := range w.functions {
			if fn.Object() != obj {
				borrowed++
			}
		}
		if borrowed != 40 {
			t.Fatalf("the app world borrowed %d bodies, want the 40 library bodies", borrowed)
		}
		if got := len(w.natsIndex().fields[key]); got != 1 {
			t.Fatalf("the app world's index holds %d writes of holder.name, want its one write in Make", got)
		}
		if use := w.natsFieldUsesOf()[key]; use == nil || len(use.reads) != 1 {
			t.Fatalf("the app world's uses of holder.name are %+v, want its one read in Name", use)
		}
	}
}
