package main

import (
	"slices"
	"testing"
)

// A consumer config copied from a value the trace does not follow (the server's
// ConsumerInfo.Config) gives no filter when FilterSubject and FilterSubjects are written after
// the copy on every path: the listener's correctListenerDurable (cmd/listener/durable.go:163-175)
// left the consumer's filters open, and with them its durable bind (durable.go:120). The copy
// stays open where the filter is not written, is written only on one branch, or is used first.
func TestNATSOverwrittenFilterDropsTheCopiedConfig(t *testing.T) {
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

func applyMaybe(config *nats.ConsumerConfig, subjects []string, now bool) {
	if now {
		config.FilterSubject = ""
		config.FilterSubjects = subjects
	}
}

func correct(c *Client, info *nats.ConsumerInfo, subjects []string) error {
	corrected := info.Config
	applyPolicy(&corrected, subjects)
	_, err := c.JS().UpdateConsumer(Stream, &corrected)
	return err
}

func ensureDurable(c *Client, consumer string, subjects []string) error {
	info, err := c.JS().ConsumerInfo(Stream, consumer)
	if err != nil {
		config := nats.ConsumerConfig{Durable: consumer}
		applyPolicy(&config, subjects)
		_, err := c.JS().AddConsumer(Stream, &config)
		return err
	}
	return correct(c, info, subjects)
}

func start(c *Client, consumer string, handler nats.MsgHandler) (*nats.Subscription, error) {
	if err := ensureDurable(c, consumer, StreamSubjects()); err != nil {
		return nil, err
	}
	return c.Subscribe("", Stream, consumer, handler, nats.ManualAck())
}

func onEvent(*nats.Msg) {}

func run(c *Client) { start(c, "listener", onEvent) }

func copyOnly(c *Client, info *nats.ConsumerInfo) error {
	kept := info.Config
	kept.AckPolicy = nats.AckExplicitPolicy
	_, err := c.JS().UpdateConsumer(Stream, &kept)
	return err
}

func branch(c *Client, info *nats.ConsumerInfo, subjects []string, now bool) error {
	maybe := info.Config
	applyMaybe(&maybe, subjects, now)
	_, err := c.JS().UpdateConsumer(Stream, &maybe)
	return err
}

func usedFirst(c *Client, info *nats.ConsumerInfo, subjects []string) error {
	first := info.Config
	_, err := c.JS().UpdateConsumer(Stream, &first)
	applyPolicy(&first, subjects)
	return err
}

func later(c *Client, info *nats.ConsumerInfo, subjects []string) error {
	deferred := info.Config
	defer applyPolicy(&deferred, subjects)
	_, err := c.JS().UpdateConsumer(Stream, &deferred)
	return err
}
`)
	rows := natsRows(w)
	want := []string{"fixture.agent.>", "fixture.slack.>"}
	for _, expr := range []string{
		`c.JS().UpdateConsumer(Stream, &corrected)`,
		`c.Subscribe("", Stream, consumer, handler, nats.ManualAck())`,
	} {
		r := natsRowAt(t, rows, expr)
		got := natsViaNames(r)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: names %v, want %v: %+v", expr, got, want, r.Via)
		}
		for _, v := range r.Via {
			if v.Open != "" {
				t.Fatalf("%s: the copied config's filter is written on every path, yet a via stays open: %+v", expr, v)
			}
		}
	}
	for _, expr := range []string{
		`c.JS().UpdateConsumer(Stream, &kept)`,
		`c.JS().UpdateConsumer(Stream, &maybe)`,
		`c.JS().UpdateConsumer(Stream, &first)`,
		`c.JS().UpdateConsumer(Stream, &deferred)`,
	} {
		r := natsRowAt(t, rows, expr)
		if !slices.ContainsFunc(r.Via, func(v via) bool { return v.Open != "" }) {
			t.Fatalf("%s: the copied config's filter is not written on every path before the call, so a via must stay open: %+v", expr, r.Via)
		}
	}
}
