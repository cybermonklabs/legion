package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func natsFixtureDir(t *testing.T, w *world) string {
	t.Helper()
	for tf, f := range w.files {
		if f.name == "fixture.go" {
			return filepath.Dir(tf.Name())
		}
	}
	t.Fatal("the fixture world has no fixture.go")
	return ""
}

// A Redpanda Connect config reads JetStream through its nats_jetstream inputs. The event store
// reader (packages/envoy/internal/dispatch/telemetry/reader/redpanda-connect.yaml:27 and :39)
// binds the durables clickhouse-notifications and clickhouse-ci with no subject, and no row gave
// those durables a reader, so the messages they select drew nothing. Each input is one subscribe
// row: its code end is the input block, whose subscriber is the outside program redpanda-connect,
// and its to is open, as no code of the repository reads the messages. A bound durable with no
// subject takes the filters of the Go consumer definitions of that durable on that stream; with no
// definition, or definitions that disagree, the filter stays open. A publish whose subject a filter
// covers lists the input block as a reader end, without the subscriber (the joiner refuses one on
// a to end). A YAML file that is not a Redpanda Connect config gives no row.
func TestNATSRedpandaConnectInputsReadTheirDurables(t *testing.T) {
	w := fixture(t, natsResourceDeps, `
import "github.com/nats-io/nats.go"

func define(js nats.JetStreamContext) {
	js.AddConsumer("FIXTURE_EVENTS", &nats.ConsumerConfig{Durable: "store-events", FilterSubjects: []string{"fixture.events.a.>", "fixture.events.b.*"}})
	js.AddConsumer("FIXTURE_OTHER", &nats.ConsumerConfig{Durable: "store-events", FilterSubject: "fixture.other.>"})
	js.AddConsumer("FIXTURE_CI", &nats.ConsumerConfig{Durable: "store-ci", FilterSubject: "fixture.ci.>"})
	js.AddConsumer("FIXTURE_EVENTS", &nats.ConsumerConfig{Durable: "store-split", FilterSubject: "fixture.events.a.>"})
	js.AddConsumer("FIXTURE_EVENTS", &nats.ConsumerConfig{Durable: "store-split", FilterSubject: "fixture.events.b.*"})
}

func send(js nats.JetStreamContext) {
	js.Publish("fixture.events.a.one", nil)
	js.Publish("fixture.ci.run", nil)
	js.Publish("fixture.unread.one", nil)
}
`)
	dir := natsFixtureDir(t, w)
	for name, text := range map[string]string{
		"reader/connect.yaml": `# the store's reader
input:
  broker:
    inputs:
      - label: events
        nats_jetstream:
          urls: [ "${URLS}" ]
          stream: FIXTURE_EVENTS
          durable: store-events
          bind: true
      - label: ci
        nats_jetstream:
          urls: [ "${URLS}" ]
          stream: FIXTURE_CI
          durable: store-ci
          bind: true
output:
  drop: {}
`,
		"reader/more.yml": `input:
  broker:
    inputs:
      - nats_jetstream:
          stream: FIXTURE_EVENTS
          durable: store-split
          bind: true
      - nats_jetstream:
          stream: FIXTURE_EVENTS
          durable: store-missing
          bind: true
      - nats_jetstream:
          subject: fixture.events.b.x
          durable: plain
`,
		"deploy/configmap.yaml": `kind: ConfigMap
data:
  nats_jetstream:
    stream: FIXTURE_EVENTS
    durable: store-events
    bind: true
inputs:
  - nats_jetstream:
      subject: fixture.events.a.>
`,
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rows := natsRows(w)
	inputs := map[string][]row{}
	for _, r := range rows {
		if file := r.From[0].File; strings.HasSuffix(file, ".yaml") || strings.HasSuffix(file, ".yml") {
			inputs[file] = append(inputs[file], r)
		}
	}
	for _, file := range []string{"reader/connect.yaml", "reader/more.yml"} {
		slices.SortFunc(inputs[file], func(a, b row) int { return a.From[0].Line - b.From[0].Line })
	}
	if got := len(inputs["reader/connect.yaml"]); got != 2 {
		t.Fatalf("reader/connect.yaml has two nats_jetstream inputs, so two rows; got %d: %+v", got, inputs["reader/connect.yaml"])
	}
	if got := inputs["deploy/configmap.yaml"]; len(got) != 0 {
		t.Fatalf("deploy/configmap.yaml is no Redpanda Connect config, so no row; got %+v", got)
	}
	subscribed := func(r row) bool {
		from, err := json.Marshal(r.From[0])
		return err == nil && strings.Contains(string(from), `"subscriber":"thing:outside|redpanda-connect"`)
	}
	outside := func(r row) bool {
		open, ok := r.To.(openEnd)
		return subscribed(r) && ok && strings.Contains(open.Reason, "thing:outside|redpanda-connect")
	}
	for i, want := range []struct {
		line            int
		stream, durable string
		names           []string
	}{
		{6, "FIXTURE_EVENTS", "store-events", []string{"fixture.events.a.>", "fixture.events.b.*"}},
		{12, "FIXTURE_CI", "store-ci", []string{"fixture.ci.>"}},
	} {
		r := inputs["reader/connect.yaml"][i]
		if at := r.From[0]; at.Line != want.line || at.Col != 9 || !strings.HasPrefix(at.Expr, "nats_jetstream:") {
			t.Fatalf("input %d's code end is %s:%d:%d %q, want the nats_jetstream block at line %d, column 9", i, at.File, at.Line, at.Col, at.Expr, want.line)
		}
		if !outside(r) {
			t.Fatalf("input %d's from end must name the subscriber thing:outside|redpanda-connect and its to must be open naming it: from %+v, to %+v", i, r.From[0], r.To)
		}
		got := natsViaNames(r)
		slices.Sort(got)
		if !slices.Equal(got, want.names) {
			t.Fatalf("input %d (durable %s) reads %v, want its definition's filters on %s, %v: %+v", i, want.durable, got, want.stream, want.names, r.Via)
		}
		for _, v := range r.Via {
			if v.Medium != "jetstream" || v.Store != want.stream || v.Role != "subscribe" || !strings.Contains(v.How, `durable "`+want.durable+`"`) {
				t.Fatalf("input %d's via is %+v, want a jetstream subscribe on %s that names durable %s", i, v, want.stream, want.durable)
			}
		}
	}
	more := inputs["reader/more.yml"]
	if len(more) != 3 {
		t.Fatalf("reader/more.yml has three nats_jetstream inputs, so three rows; got %d: %+v", len(more), more)
	}
	for i, why := range []string{"give different filters", "no consumer definition"} {
		if open, ok := more[i].To.(openEnd); !ok || !strings.Contains(open.Reason, why) || more[i].Via[0].Name != "" || !subscribed(more[i]) {
			t.Fatalf("input %d of reader/more.yml must stay open (%s), with its subscriber still named: %+v", i, why, more[i])
		}
	}
	if got := natsViaNames(more[2]); !outside(more[2]) || !slices.Equal(got, []string{"fixture.events.b.x"}) || more[2].Via[0].Store != "" {
		t.Fatalf("an input with a subject reads that subject: %+v", more[2])
	}
	for expr, line := range map[string]int{`js.Publish("fixture.events.a.one", nil)`: 6, `js.Publish("fixture.ci.run", nil)`: 12} {
		ends, ok := natsRowAt(t, rows, expr).To.([]end)
		if !ok || !slices.ContainsFunc(ends, func(e end) bool { return e.File == "reader/connect.yaml" && e.Line == line }) {
			t.Fatalf("%s must list the input at reader/connect.yaml:%d as its reader: %+v", expr, line, natsRowAt(t, rows, expr).To)
		}
		to, err := json.Marshal(ends)
		if err != nil || strings.Contains(string(to), `"subscriber"`) {
			t.Fatalf("%s lists a to end with a subscriber, which the joiner refuses: %s (%v)", expr, to, err)
		}
	}
	if _, ok := natsRowAt(t, rows, `js.Publish("fixture.unread.one", nil)`).To.(openEnd); !ok {
		t.Fatal("a publish no filter covers stays open")
	}
}
