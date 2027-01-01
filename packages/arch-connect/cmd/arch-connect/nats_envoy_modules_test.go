package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func natsEnvoyModules(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	var modules []string
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if filepath.Base(name) == "go.mod" {
			modules = append(modules, filepath.Dir(path))
		}
	}
	slices.Sort(modules)
	for _, module := range modules {
		cmd := exec.Command("go", "mod", "tidy")
		cmd.Dir = module
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("resolve fixture dependencies in %s: %v\n%s", module, err, log)
		}
	}
	return dir
}

const natsEnvoyBus = `package bus

import "github.com/nats-io/nats.go"

const Stream = "FIXTURE_NOTIFICATIONS"

type Envelope struct{ Topic string }

type Sender interface {
	PublishAsync(Envelope) <-chan error
	PublishStoredAsync(string, Envelope, string) <-chan error
}

type window struct{ nc *nats.Conn }

func NewSender(nc *nats.Conn) Sender { return &window{nc: nc} }

func (w *window) send(subject string) <-chan error {
	w.nc.PublishMsg(&nats.Msg{Subject: subject, Header: nats.Header{nats.ExpectedStreamHdr: []string{Stream}}})
	return nil
}

func (w *window) PublishAsync(item Envelope) <-chan error { return w.send(item.Topic) }

func (w *window) PublishStoredAsync(subject string, item Envelope, id string) <-chan error {
	return w.send(subject)
}
`

// The outbox's copy branch (internal/dispatch/outbox/batch.go:932-933) sends only where
// subjectnames.OldForm changes the topic, which the code does not decide for the topics the
// outbox sends. Its header names the stream, but it does not end at the stream as a second
// send of the stream's line. It keeps its open end; the other branch, whose
// send always runs, still ends at the stream its header names.
func TestNATSOutboxCopyBranchIsNotDecided(t *testing.T) {
	dir := natsEnvoyModules(t, map[string]string{
		"go.mod":              "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\n" + natsResourceDeps + "\n",
		"internal/bus/bus.go": natsEnvoyBus,
		"internal/dispatch/subjectnames/names.go": `package subjectnames

import "strings"

func OldForm(subject string) string {
	if rest, ok := strings.CutPrefix(subject, "fixture.new."); ok {
		return "fixture.old." + rest
	}
	return subject
}
`,
		"internal/dispatch/outbox/batch.go": `package outbox

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

func publishCopy(sender bus.Sender, item bus.Envelope) <-chan error {
	old := item
	if old.Topic = subjectnames.OldForm(item.Topic); old.Topic != item.Topic {
		return sender.PublishStoredAsync(item.Topic, item, old.Topic)
	}
	return sender.PublishAsync(item)
}

func Send(sender bus.Sender, topic string) <-chan error {
	return publishCopy(sender, bus.Envelope{Topic: topic})
}
`,
	})
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	rows := natsRows(w)
	always := natsRowAt(t, rows, "sender.PublishAsync(item)")
	if to, ok := always.To.(natsThingEnd); !ok || to.Thing != "nats|stream:FIXTURE_NOTIFICATIONS" {
		t.Fatalf("the send that always runs ends at the stream its header names, got %+v", always.To)
	}
	copied := natsRowAt(t, rows, "sender.PublishStoredAsync(item.Topic, item, old.Topic)")
	open, ok := copied.To.(openEnd)
	if !ok || !strings.Contains(open.Reason, "subjectnames.OldForm changes the topic") || !strings.Contains(open.Reason, "not decided") {
		t.Fatalf("the copy branch must keep an open end that says why, got %+v", copied.To)
	}
}

// A module nested under the envoy module (packages/envoy/infra, module github.com/sjawhar/envoy/infra)
// may import envoy's internal packages, and the generator does not analyze it. Its call of
// bus.ServedStreamConfig with "KV_"+bucket (infra/buckets/buckets.go:514) was hidden, so the
// helper's stream-info request named only the stream of the one analyzed caller. A function of the same package that no other module uses keeps its callers' names.
func TestNATSOutsideModuleCallerHidesInternalCallers(t *testing.T) {
	dir := natsEnvoyModules(t, map[string]string{
		"go.mod": "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\n" + natsResourceDeps + "\n",
		"internal/bus/info.go": `package bus

import "github.com/nats-io/nats.go"

func ServedStreamConfig(conn *nats.Conn, stream string) {
	conn.Request("$JS.API.STREAM.INFO."+stream, nil, 0)
}

func Names(conn *nats.Conn, stream string) {
	conn.Request("fixture.names."+stream, nil, 0)
}
`,
		"internal/bustest/provision.go": `package bustest

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func Provision(conn *nats.Conn) {
	bus.ServedStreamConfig(conn, "FIXTURE_EVENTS")
	bus.Names(conn, "EVENTS")
}
`,
		"infra/go.mod": "module github.com/sjawhar/envoy/infra\n\ngo 1.27.3\n\nrequire github.com/sjawhar/envoy v0.0.0\n\nreplace github.com/sjawhar/envoy => ../\n",
		"infra/main.go": `package main

import (
	"os"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func main() {
	conn, _ := nats.Connect(os.Args[1])
	bus.ServedStreamConfig(conn, "KV_"+os.Args[2])
}
`,
	})
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	rows := natsRows(w)
	info := natsRowAt(t, rows, `conn.Request("$JS.API.STREAM.INFO."+stream, nil, 0)`)
	if got := natsViaNames(info); slices.Contains(got, "$JS.API.STREAM.INFO.FIXTURE_EVENTS") {
		t.Fatalf("the helper a module outside the analyzed code calls must not take the one analyzed caller's stream, got %v", got)
	}
	if len(info.Via) == 0 || !strings.Contains(info.Via[0].How, "module github.com/sjawhar/envoy/infra at infra/main.go:13") {
		t.Fatalf("the via must name the outside caller: %+v", info.Via)
	}
	if _, open := info.To.(openEnd); !open {
		t.Fatalf("a stream-info request that names no one stream stays open, got %+v", info.To)
	}
	names := natsRowAt(t, rows, `conn.Request("fixture.names."+stream, nil, 0)`)
	if got := natsViaNames(names); !slices.Equal(got, []string{"fixture.names.EVENTS"}) {
		t.Fatalf("a function no other module uses keeps its callers' names, got %v", got)
	}
}

const natsEnvoyDialBus = `package bus

import "github.com/nats-io/nats.go"

type connectOpts struct {
	name       string
	background bool
}

type ConnectOption interface{ apply(*connectOpts) }

type DialOption func(*connectOpts)

func (o DialOption) apply(opts *connectOpts) { o(opts) }

func WithConnectInBackground() DialOption {
	return func(o *connectOpts) { o.background = true }
}

func WithName(name string) DialOption {
	return func(o *connectOpts) { o.name = name }
}

func parse[O ConnectOption](options []O) connectOpts {
	var opts connectOpts
	for _, o := range options {
		o.apply(&opts)
	}
	return opts
}

func PrepareDial(url string, options ...DialOption) (func() (*nats.Conn, error), error) {
	opts := parse(options)
	next := nats.GetDefaultOptions()
	next.Url, next.Name = url, opts.name
	if opts.background {
		next.RetryOnFailedConnect = true
	}
	return func() (*nats.Conn, error) { return next.Connect() }, nil
}

func Dial(url string, options ...DialOption) (*nats.Conn, error) {
	dial, err := PrepareDial(url, options...)
	if err != nil {
		return nil, err
	}
	return dial()
}

func Connect(urls []string, options ...ConnectOption) (*nats.Conn, error) {
	opts := parse(options)
	next := nats.GetDefaultOptions()
	next.Servers, next.Name = urls, opts.name
	return next.Connect()
}

func ConnectRequester(url string, options ...DialOption) (*nats.Conn, error) {
	options = append([]DialOption{WithConnectInBackground()}, options...)
	return Dial(url, options...)
}
`

// Whether the shared bus's connect waits for a server is what its caller's options say: with
// WithConnectInBackground the bus connects with RetryOnFailedConnect and may return first
// (internal/bus/nats.go:257, :580). The row at the bus's own connect said it never waits for every
// program, and the rows of a program that dials in the background and also connects with a connect
// that waits shared one name, so the line took "waits" from whichever end had it. Each call of a dial entry outside the bus is now its own row: its options, followed
// through a helper's slice, append in a loop, and the entry's own additions, decide its name and
// waits; options the trace cannot follow leave it open; the bus's own connect is open.
func TestNATSDialEntryCallsDecideWhetherTheConnectWaits(t *testing.T) {
	dir := natsEnvoyModules(t, map[string]string{
		"go.mod":              "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\n" + natsResourceDeps + "\n",
		"internal/bus/bus.go": natsEnvoyDialBus,
		"cmd/server/main.go": `package main

import "github.com/sjawhar/envoy/internal/bus"

func serverOptions() []bus.DialOption {
	return []bus.DialOption{bus.WithName("server"), bus.WithConnectInBackground()}
}

func main() {
	bus.Dial("nats://one", serverOptions()...)
	bus.Dial("nats://one", bus.WithName("probe"))
	var opts []bus.ConnectOption
	for _, name := range []string{"a", "b"} {
		opts = append(opts, bus.WithName(name))
	}
	bus.Connect([]string{"nats://one"}, opts...)
	bus.ConnectRequester("nats://one")
}
`,
		"dialer/dialer.go": `package dialer

import "github.com/sjawhar/envoy/internal/bus"

func Open(options ...bus.DialOption) error {
	_, err := bus.Dial("nats://one", options...)
	return err
}
`,
	})
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	rows := natsRows(w)
	for expr, wantWaits := range map[string]bool{
		`bus.Dial("nats://one", serverOptions()...)`:    false,
		`bus.Dial("nats://one", bus.WithName("probe"))`: true,
		`bus.Connect([]string{"nats://one"}, opts...)`:  true,
		`bus.ConnectRequester("nats://one")`:            false,
	} {
		r := natsRowAt(t, rows, expr)
		wantName := natsConnectName
		if !wantWaits {
			wantName = natsConnectBackgroundName
		}
		if r.Name != wantName || len(r.Via) != 1 || r.Via[0].Name != wantName || r.Via[0].Waits != wantWaits || r.Via[0].Open != "" {
			t.Fatalf("%s: want %q that waits=%v, got %+v", expr, wantName, wantWaits, r)
		}
		if to, ok := r.To.(natsThingEnd); !ok || to.Thing != "nats" {
			t.Fatalf("%s: want the NATS server, got %+v", expr, r.To)
		}
		if !wantWaits && (!strings.Contains(r.Via[0].How, "WithConnectInBackground") || !strings.Contains(r.Via[0].How, "RetryOnFailedConnect")) {
			t.Fatalf("%s: a connect in the background cites the option and the retry: %q", expr, r.Via[0].How)
		}
	}
	unknown := natsRowAt(t, rows, `bus.Dial("nats://one", options...)`)
	if open, ok := unknown.To.(openEnd); !ok || !strings.Contains(open.Reason, "WithConnectInBackground") || unknown.Via[0].Waits {
		t.Fatalf("options from callers the code does not show leave the connect open, got %+v", unknown)
	}
	var busConnects int
	for _, r := range rows {
		if r.Kind != "nats" || len(r.From) != 1 || r.From[0].Expr != "next.Connect()" {
			continue
		}
		busConnects++
		if open, ok := r.To.(openEnd); !ok || !strings.Contains(open.Reason, "dial entry") || r.Via[0].Waits {
			t.Fatalf("the bus's own connect is open, got %+v", r)
		}
	}
	if busConnects != 2 {
		t.Fatalf("want the bus's two connects, got %d", busConnects)
	}
}
