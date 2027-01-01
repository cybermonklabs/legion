package main

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func createRawConsumer(t *testing.T, conn *natsgo.Conn, config natsgo.ConsumerConfig, setting map[string]any) {
	t.Helper()
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]any{}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	maps.Copy(fields, setting)
	request, err := json.Marshal(map[string]any{"stream_name": bus.Stream, "config": fields, "action": "create"})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := conn.RequestWithContext(testnats.Context(t), "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+config.Durable, request)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Config map[string]any `json:"config"`
		Error  *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Error != nil {
		t.Fatalf("create %s with %v: %s, %v", config.Durable, setting, reply.Data, err)
	}
	for key := range setting {
		if _, ok := answer.Config[key]; !ok {
			t.Fatalf("control: the server made %s without %s: %s", config.Durable, key, reply.Data)
		}
	}
}

func TestTheListenersStoredDurableNeedsNoCorrection(t *testing.T) {
	t.Parallel()
	r := newDurableRig(t, consumernames.ModeFresh)
	ctx := testwait.Context(t)
	twoHoursAgo := time.Now().Add(-2 * time.Hour).UTC()
	for _, c := range []struct {
		name, suffix string
		setting      map[string]any
		startTime    *time.Time
		changed      bool
	}{
		{name: "as the listener creates it", suffix: "AS"},
		{name: "control: stored with max deliver 5", suffix: "CONTROL", setting: map[string]any{"max_deliver": 5}, changed: true},
		{name: "started by time, with max deliver 5", suffix: "TIME", setting: map[string]any{"max_deliver": 5}, startTime: &twoHoursAgo, changed: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			candidate := r.durable + "-" + c.suffix
			made := listenerDurableConfig(r.client, candidate)
			made.DeliverPolicy, made.OptStartSeq = natsgo.DeliverByStartSequencePolicy, 1
			if c.startTime != nil {
				made.DeliverPolicy, made.OptStartSeq, made.OptStartTime = natsgo.DeliverByStartTimePolicy, 0, c.startTime
			}
			createRawConsumer(t, r.conn, made, c.setting)
			info, err := r.client.JS().ConsumerInfo(bus.Stream, candidate, natsgo.Context(ctx))
			if err != nil {
				t.Fatal(err)
			}
			corrected, err := correctListenerDurable(ctx, r.client, info)
			if err != nil {
				t.Fatal(err)
			}
			if changed := corrected != info; changed != c.changed || anotherBuildsDurable(info) != c.changed {
				t.Fatalf("the correction of %s as the server stored it = changed %t, read as another build's %t, want %t:\nstored    %+v\ncorrected %+v",
					candidate, changed, anotherBuildsDurable(info), c.changed, info.Config, corrected.Config)
			}
			if corrected.Config.MaxDeliver != -1 {
				t.Fatalf("the corrected durable has max deliver %d, want -1, no limit", corrected.Config.MaxDeliver)
			}
			if at := corrected.Config.OptStartTime; corrected.Config.DeliverPolicy != made.DeliverPolicy || corrected.Config.OptStartSeq != made.OptStartSeq ||
				(at == nil) != (c.startTime == nil) || at != nil && !at.Equal(*c.startTime) {
				t.Fatalf("the corrected durable starts at %+v, want the start it was made with, %+v", corrected.Config, made)
			}
		})
	}
}

func TestTheHoldersCorrectionKeepsAPauseOnTheFixedDurable(t *testing.T) {
	t.Parallel()
	r := newDurableRig(t, consumernames.ModeFresh)
	ctx := testwait.Context(t)
	r.bind(t)
	current := r.durable
	legacy, err := r.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	drifted, err := legacy.ConsumerInfo(bus.Stream, current)
	if err != nil {
		t.Fatal(err)
	}
	config := drifted.Config
	config.MaxDeliver = 5
	if _, err := legacy.UpdateConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("drift %s's max deliver: %v", current, err)
	}
	js, err := jetstream.New(r.conn)
	if err != nil {
		t.Fatal(err)
	}
	pauseUntil := time.Now().Add(time.Hour).UTC()
	if _, err := js.PauseConsumer(ctx, bus.Stream, current, pauseUntil); err != nil {
		t.Fatalf("pause %s: %v", current, err)
	}
	info, err := listenerDurable(ctx, r.client, r.durable)
	if err != nil || info == nil || info.Name != current || info.Config.MaxDeliver != 5 {
		t.Fatalf("the holder's read of %s = %+v, %v; want the drifted current", current, info, err)
	}
	if _, err := correctListenerDurable(ctx, r.client, info); err != nil {
		t.Fatalf("the holder's correction of %s: %v", current, err)
	}
	reply, err := r.conn.RequestWithContext(ctx, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+current, nil)
	if err != nil {
		t.Fatal(err)
	}
	var read struct {
		Config jetstream.ConsumerConfig `json:"config"`
		Error  *jetstream.APIError      `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &read); err != nil || read.Error != nil {
		t.Fatalf("read %s after its correction: %s, %v", current, reply.Data, err)
	}
	after := read.Config
	if after.MaxDeliver != -1 {
		t.Fatalf("control: %s's max deliver after the correction = %d, want -1: the correction sent no update", current, after.MaxDeliver)
	}
	if after.PauseUntil == nil || !after.PauseUntil.Equal(pauseUntil) {
		t.Fatalf("%s's pause after the correction = %v, want %v: the correction unpaused it", current, after.PauseUntil, pauseUntil)
	}
}
