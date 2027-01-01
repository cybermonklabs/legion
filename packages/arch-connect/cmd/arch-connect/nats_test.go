package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, deps, source string) *world {
	return fixtureModule(t, "example.org/fixture", deps, source)
}

func fixtureModule(t *testing.T, module, deps, source string) *world {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module " + module + "\n\ngo 1.27.3\n" + deps, "fixture.go": "package fixture\n" + source} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if deps != "" {
		cmd := exec.Command("go", "mod", "tidy")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if log, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("resolve fixture dependencies: %v\n%s", err, log)
		}
	}
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestNATSJoinsOnlyResolvedSubjects(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import "github.com/nats-io/nats.go"
const prefix = "events."
func subject(suffix string) string { return prefix + suffix }
func handle(*nats.Msg) {}
func use(nc *nats.Conn, runtime string) {
 nc.Subscribe(prefix+"*", handle)
 nc.Subscribe(prefix+">", handle)
 nc.Subscribe("events", handle)
 nc.Publish(subject("ready"), nil)
 nc.Publish("events", nil)
 nc.Publish(runtime, nil)
 nc.PublishMsg(&nats.Msg{Subject: subject("done")})
}
`)
	rows := w.nats()
	want := map[string]int{"events.ready": 2, "events.done": 2, "events": 1}
	var dynamic bool
	for _, r := range rows {
		if r.Kind != "nats" || len(r.From) != 1 {
			t.Fatalf("unexpected row: %+v", r)
		}
		if !strings.Contains(r.From[0].Expr, ".Publish") {
			continue
		}
		if n, ok := want[r.Name]; ok {
			ends, ok := r.To.([]end)
			if !ok || len(ends) != n {
				t.Fatalf("%s has %v, want %d callbacks", r.Name, r.To, n)
			}
			for _, e := range ends {
				if !strings.Contains(e.Symbol, "handle") {
					t.Fatalf("wrong callback: %+v", e)
				}
			}
			delete(want, r.Name)
		} else if r.From[0].Expr == "nc.Publish(runtime, nil)" {
			_, dynamic = r.To.(openEnd)
			encoded, err := json.Marshal(r)
			if err != nil || r.Name != "(runtime subject)" || !strings.Contains(string(encoded), `"call":"Publish"`) {
				t.Fatalf("runtime publish should keep the method separate from the subject: %s (%v)", encoded, err)
			}
		} else {
			t.Fatalf("unexpected publication: %+v", r)
		}
	}
	if len(want) > 0 || !dynamic {
		t.Fatalf("missing publications %v, runtime open %v", want, dynamic)
	}
}

func TestNATSFollowsCallbackThroughTypedWrapper(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import "github.com/nats-io/nats.go"
func recv(*nats.Msg) {}
func subscribe(nc *nats.Conn, callback nats.MsgHandler) { nc.Subscribe("events.watch",callback) }
func use(nc *nats.Conn) { subscribe(nc,recv) }
`)
	rows := w.nats()
	if len(rows) != 1 {
		t.Fatalf("unexpected subscription rows: %+v", rows)
	}
	ends, ok := rows[0].To.([]end)
	if !ok || len(ends) != 1 || !strings.Contains(ends[0].Symbol, "recv") {
		t.Fatalf("callback not traced: %+v", rows[0])
	}
}

func TestNATSDoesNotCountSubscriptionQueueReads(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import ("context"; "time"; "github.com/nats-io/nats.go")
func read(ctx context.Context, nc *nats.Conn, js nats.JetStreamContext) {
 sub, _ := nc.SubscribeSync("fixture.live")
 sub.NextMsgWithContext(ctx)
 sub.NextMsg(time.Second)
 pull, _ := js.PullSubscribe("fixture.pulls", "durable")
 pull.Fetch(1)
}
`)
	want := map[string]bool{
		`nc.SubscribeSync("fixture.live")`:             true,
		`js.PullSubscribe("fixture.pulls", "durable")`: true,
		`pull.Fetch(1)`: true,
	}
	for _, r := range w.nats() {
		expr := r.From[0].Expr
		if !want[expr] {
			t.Errorf("unexpected NATS crossing %q", expr)
		}
		delete(want, expr)
	}
	if len(want) != 0 {
		t.Fatalf("missing NATS crossings: %v", want)
	}
}

func TestNATSFetchUsesPullSubscriptionFilter(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import "github.com/nats-io/nats.go"
const filter = "fixture.copies.>"
func fetch(js nats.JetStreamContext, subject string) {
 sub, _ := js.PullSubscribe(filter, "fixed")
 defer func() { _ = sub.Unsubscribe() }()
 sub.Fetch(1)
 dynamic, _ := js.PullSubscribe(subject, "dynamic")
 dynamic.Fetch(1)
}
`)
	want := map[string]string{"sub.Fetch(1)": "fixture.copies.>", "dynamic.Fetch(1)": "(runtime subject)"}
	for _, r := range w.nats() {
		expr := r.From[0].Expr
		if name, ok := want[expr]; ok {
			if r.Name != name {
				t.Errorf("%s name = %q, want %q", expr, r.Name, name)
			}
			if expr == "sub.Fetch(1)" {
				open, ok := r.To.(openEnd)
				if !ok || !strings.Contains(open.Reason, "returns the result to its caller") {
					t.Errorf("expected an open reason about the returned result, got %+v", r.To)
				}
			}
			delete(want, expr)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing fetch rows: %v", want)
	}
}

func TestNATSFetchLeavesReassignedSubscriptionOpen(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import "github.com/nats-io/nats.go"
func fetch(js nats.JetStreamContext, replacement *nats.Subscription) {
 sub, _ := js.PullSubscribe("fixture.initial.>", "fixed")
 replace := func() { sub = replacement }
 replace()
 sub.Fetch(1)
}
`)
	for _, r := range w.nats() {
		if r.From[0].Expr == "sub.Fetch(1)" {
			if r.Name != "(runtime subject)" {
				t.Fatalf("reassigned subscription resolved to %q", r.Name)
			}
			return
		}
	}
	t.Fatal("missing fetch row")
}

func TestNATSJetStreamQueueReadsAreNotCrossings(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import "github.com/nats-io/nats.go/jetstream"
func read(consumer jetstream.Consumer) {
 batch, _ := consumer.Fetch(1)
 batch.Messages()
 messages, _ := consumer.Messages()
 messages.Next()
 consumer.Next()
}
`)
	want := map[string]bool{"consumer.Fetch(1)": true, "consumer.Messages()": true, "consumer.Next()": true}
	for _, r := range w.nats() {
		expr := r.From[0].Expr
		if !want[expr] {
			t.Errorf("unexpected NATS crossing %q", expr)
		}
		delete(want, expr)
	}
	if len(want) != 0 {
		t.Fatalf("missing NATS crossings: %v", want)
	}
}

func TestNATSRequestWaitsForHandler(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import ("context"; "github.com/nats-io/nats.go")
func serve(msg *nats.Msg) { msg.Respond(nil) }
func use(ctx context.Context, nc *nats.Conn) {
 nc.Subscribe("fixture.request", serve)
 nc.RequestMsgWithContext(ctx, &nats.Msg{Subject:"fixture.request"})
 nc.RequestWithContext(ctx, "$JS.API.INFO", nil)
 nc.PublishRequest("fixture.request", "fixture.reply", nil)
}
`)
	want := map[string]struct {
		role    string
		waits   bool
		handler bool
	}{
		"RequestMsgWithContext": {"request", true, true},
		"RequestWithContext":    {"request", true, false},
		"PublishRequest":        {"request", false, false},
		"Respond":               {"reply", false, false},
	}
	for _, r := range w.nats() {
		for method, expected := range want {
			if !strings.Contains(r.From[0].Expr, "."+method+"(") {
				continue
			}
			if len(r.Via) != 1 || r.Via[0].Medium != "nats" || r.Via[0].Role != expected.role || r.Via[0].Waits != expected.waits {
				t.Errorf("%s has wrong transport: %+v", method, r.Via)
			}
			if expected.handler {
				ends, ok := r.To.([]end)
				if !ok || len(ends) != 1 || !strings.HasSuffix(ends[0].Symbol, ".serve") {
					t.Errorf("request did not join the handler: %+v", r)
				}
			}
			delete(want, method)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing request or reply rows: %v", want)
	}
}

func TestNATSWindowSenderPublishesToNotificationStream(t *testing.T) {
	w := fixtureModule(t, busPkg, "", `
const Stream = "FIXTURE_EVENTS"
type Envelope struct { Topic string }
type Sender interface {
 PublishAsync(Envelope) <-chan error
 PublishStoredAsync(string, Envelope, string) <-chan error
}
func publish(sender Sender) {
 sender.PublishAsync(Envelope{Topic: "events.ordinary"})
 sender.PublishStoredAsync("events.moved", Envelope{Topic: "discarded"}, "id")
}
`)
	want := map[string]bool{"events.ordinary": true, "events.moved": true}
	for _, r := range w.nats() {
		if len(r.Via) != 1 || r.Via[0].Medium != "jetstream" || r.Via[0].Store != "FIXTURE_EVENTS" ||
			r.Via[0].Role != "publish" || r.Via[0].Waits || !want[r.Name] {
			t.Errorf("wrong async send: %+v", r)
		}
		delete(want, r.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing async sends: %v", want)
	}
}

func TestNATSPatternSendJoinsCoveringSubscriber(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import "github.com/nats-io/nats.go"
func all(*nats.Msg) {}
func one(*nats.Msg) {}
func subject(tail string) string { return "fixture.events." + tail }
func use(nc *nats.Conn, tail string) {
 nc.Subscribe("fixture.events.>", all)
 nc.Subscribe("fixture.events.one", one)
 nc.Publish(subject(tail), nil)
}
`)
	for _, r := range w.nats() {
		if r.From[0].Expr != "nc.Publish(subject(tail), nil)" {
			continue
		}
		ends, ok := r.To.([]end)
		if !ok || len(ends) != 1 || !strings.HasSuffix(ends[0].Symbol, ".all") {
			t.Fatalf("expected only the subscriber covering the send pattern, got %+v", r)
		}
		if len(r.Via) != 1 || r.Via[0].Name != "fixture.events.>" || !r.Via[0].Pattern || r.Via[0].Open != "" {
			t.Fatalf("expected the known prefix and the runtime tail as >, got %+v", r.Via)
		}
		return
	}
	t.Fatal("missing patterned publication")
}

func TestNATSJetStreamExpectStreamJoinsOnlyMatchedStore(t *testing.T) {
	w := fixture(t, `require github.com/nats-io/nats.go v1.56.1-0.20261214110948-3817e088bf1f`, `
import (
 "github.com/nats-io/nats.go"
 "github.com/nats-io/nats.go/jetstream"
)
func expected(*nats.Msg) {}
func other(*nats.Msg) {}
func use(pub jetstream.Publisher, sub nats.JetStreamContext) {
 sub.Subscribe("fixture.events", expected, nats.BindStream("FIXTURE"))
 sub.Subscribe("fixture.events", other, nats.BindStream("OTHER"))
 pub.PublishAsync("fixture.events", nil, jetstream.WithExpectStream("FIXTURE"))
}
`)
	for _, r := range w.nats() {
		if !strings.HasPrefix(r.From[0].Expr, "pub.PublishAsync(") {
			continue
		}
		if len(r.Via) != 1 || r.Via[0].Medium != "jetstream" || r.Via[0].Store != "FIXTURE" || r.Via[0].Waits {
			t.Fatalf("wrong JetStream publication: %+v", r)
		}
		ends, ok := r.To.([]end)
		if !ok || len(ends) != 1 || !strings.HasSuffix(ends[0].Symbol, ".expected") {
			t.Fatalf("the publish must only join its stream's subscriber: %+v", r.To)
		}
		return
	}
	t.Fatal("missing JetStream publication")
}
