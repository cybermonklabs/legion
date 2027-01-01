package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNATSHeldDurableRegistration(t *testing.T) {
	w := heldDurableFixture(t)
	rows := w.nats()

	t.Run("registered filter and handler", func(t *testing.T) {
		r := heldDurableRow(t, rows, "delivery.NewHeldDurable(client, nil, consumerConfig, in.messageKey, in.deliver, nil, nil)")
		if len(r.Via) != 1 {
			t.Fatalf("want one crossing from the held durable registration, got %+v", r.Via)
		}
		v := r.Via[0]
		if r.Name != "fixture.state.>" || v.Name != r.Name || v.Medium != "jetstream" ||
			v.Role != "subscribe" || v.Waits || !v.Pattern || v.Open != "" || v.Store != "FIXTURE_HELD" ||
			!strings.Contains(v.How, "fixture-durable") {
			t.Fatalf("incorrect held durable subscription: %+v", r)
		}
		ends, ok := r.To.([]end)
		if !ok || len(ends) != 1 || ends[0].File != "internal/dispatch/legion/intake.go" || !strings.HasSuffix(ends[0].Symbol, ".deliver") {
			t.Fatalf("want the registered Intake.deliver handler, got %+v", r.To)
		}

		publish := heldDurableRow(t, rows, `nc.Publish("fixture.state.updated", nil)`)
		ends, ok = publish.To.([]end)
		if !ok || len(ends) != 1 || !strings.HasSuffix(ends[0].Symbol, ".deliver") ||
			len(publish.Via) != 1 || publish.Via[0].Role != "publish" {
			t.Fatalf("publication did not join the held durable's handler: %+v", publish)
		}
	})

	t.Run("unknown configs keep an open subject and their reader", func(t *testing.T) {
		for _, expr := range []string{
			"delivery.NewHeldDurable(client, nil, runtimeConfig, in.messageKey, in.deliver, nil, nil)",
			"delivery.NewHeldDurable(client, nil, config, in.messageKey, in.deliver, nil, nil)",
		} {
			r := heldDurableRow(t, rows, expr)
			ends, ok := r.To.([]end)
			if !ok || len(ends) != 1 || !strings.HasSuffix(ends[0].Symbol, ".deliver") || r.Name != "(runtime subject)" || len(r.Via) != 1 {
				t.Fatalf("want one subscription with an open subject, read by Intake.deliver, for %s, got %+v", expr, r)
			}
			v := r.Via[0]
			if v.Name != "" || v.Pattern || v.Open == "" || v.Medium != "jetstream" ||
				v.Store != "FIXTURE_HELD" || v.Role != "subscribe" || v.Waits {
				t.Fatalf("incorrect open subscription for %s: %+v", expr, v)
			}
		}
	})
}

func heldDurableRow(t *testing.T, rows []row, expr string) row {
	t.Helper()
	var matches []row
	for _, r := range rows {
		if r.Kind == "nats" && len(r.From) == 1 && r.From[0].Expr == expr {
			matches = append(matches, r)
		}
	}
	if len(matches) != 1 {
		t.Fatalf("want one NATS row for %s, got %d: %+v", expr, len(matches), matches)
	}
	return matches[0]
}

func heldDurableFixture(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	for name, source := range map[string]string{
		"go.mod": "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\n" + subjectNATSRequire + "\n",
		"internal/bus/bus.go": `package bus

import "github.com/nats-io/nats.go"

const Stream = "FIXTURE_OTHER"

type Client struct { js nats.JetStreamContext }

func (c *Client) Subscribe(subject, stream, durable string, handle nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	return c.js.Subscribe(subject, handle, append(opts, nats.Bind(stream, durable))...)
}

func (c *Client) ReleaseFailed(string) {}
`,
		"internal/dispatch/delivery/held_durable_export.go": `package delivery

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

const heldStream = "FIXTURE_HELD"

type DurableLeases interface{}
type HeldMessage struct { Msg *nats.Msg }
type intakeTuning struct{}
type intakeMessage struct { msg *nats.Msg }
type IntakeOption func(*intakeTuning)

type heldDurable struct {
	client *bus.Client
	config func(*intakeTuning) nats.ConsumerConfig
	handle func(intakeMessage)
}

type HeldDurable struct { heldDurable }

func NewHeldDurable(client *bus.Client, _ DurableLeases, config func() nats.ConsumerConfig, _ func(*nats.Msg) string, handle func(HeldMessage), _, _ func(), _ ...IntakeOption) *HeldDurable {
	consumer := func(*intakeTuning) nats.ConsumerConfig { return config() }
	return &HeldDurable{newHeldDurable(client, consumer, func(message intakeMessage) {
		handle(HeldMessage{Msg: message.msg})
	})}
}

func newHeldDurable(client *bus.Client, config func(*intakeTuning) nats.ConsumerConfig, handle func(intakeMessage)) heldDurable {
	return heldDurable{client: client, config: config, handle: handle}
}

func (h *HeldDurable) Run() { h.subscribeWith() }

func (d *heldDurable) subscribeWith() {
	wanted := d.config(nil)
	receive := func(msg *nats.Msg) { d.handle(intakeMessage{msg: msg}) }
	if _, err := subscribeDurable(d.client, wanted, receive); err != nil {
		d.client.ReleaseFailed(wanted.FilterSubject)
	}
}

func subscribeDurable(client *bus.Client, wanted nats.ConsumerConfig, receive nats.MsgHandler) (*nats.Subscription, error) {
	return client.Subscribe(wanted.FilterSubject, heldStream, wanted.Durable, receive, nats.ManualAck())
}

func SubscribeOther(client *bus.Client) {
	_, _ = client.Subscribe("fixture.other", bus.Stream, "other-durable", func(*nats.Msg) {})
}
`,
		"internal/dispatch/legion/intake.go": `package legion

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const StateSubject = "fixture.state.>"
const StateDurable = "fixture-durable"

type Intake struct{}

func (in *Intake) messageKey(*nats.Msg) string { return "fixture" }
func (in *Intake) deliver(delivery.HeldMessage) {}

func consumerConfig() nats.ConsumerConfig {
	return nats.ConsumerConfig{Durable: StateDurable, FilterSubject: StateSubject, DeliverSubject: nats.NewInbox()}
}

func Start(client *bus.Client, in *Intake) {
	delivery.NewHeldDurable(client, nil, consumerConfig, in.messageKey, in.deliver, nil, nil).Run()
}

func StartRuntime(client *bus.Client, in *Intake, runtimeConfig func() nats.ConsumerConfig, subject string) {
	delivery.NewHeldDurable(client, nil, runtimeConfig, in.messageKey, in.deliver, nil, nil).Run()
	config := func() nats.ConsumerConfig { return nats.ConsumerConfig{Durable: StateDurable, FilterSubject: subject} }
	delivery.NewHeldDurable(client, nil, config, in.messageKey, in.deliver, nil, nil).Run()
}

func Publish(nc *nats.Conn) { _ = nc.Publish("fixture.state.updated", nil) }
`,
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "mod", "tidy")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if log, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("resolve fixture dependencies: %v\n%s", err, log)
	}
	w, err := load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}
