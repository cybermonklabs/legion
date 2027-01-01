package main

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/nats-io/nats.go"
)

func boundedContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, bus.RequestTimeout)
}

func durableInfo(ctx context.Context, client *bus.Client, durable string) (*nats.ConsumerInfo, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	info, err := client.JS().ConsumerInfo(bus.Stream, durable, nats.Context(ctx))
	eventline.APIError("durableInfo", "CONSUMER.INFO", err)
	return info, err
}

func durableInfoCounted(ctx context.Context, client *bus.Client, durable string) (info *nats.ConsumerInfo, counting bool, err error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	return client.ConsumerInfoCounted(bus.Stream, durable, nats.Context(ctx))
}

func durableInfoWithTime(ctx context.Context, client *bus.Client, durable string) (*nats.ConsumerInfo, time.Time, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	return client.ConsumerInfoWithTime(bus.Stream, durable, nats.Context(ctx))
}

var durableReadRepeatsAfter = [...]time.Duration{time.Second, 3 * time.Second, 7 * time.Second}

type durableAnswer struct {
	info *nats.ConsumerInfo
	at   time.Time
	err  error
}

func readDurableAgain(ctx context.Context, read func(context.Context) (*nats.ConsumerInfo, time.Time, error)) (*nats.ConsumerInfo, time.Time, error) {
	ctx, cancel := boundedContext(ctx)
	defer cancel()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	answers := make(chan durableAnswer, 1+len(durableReadRepeatsAfter))
	send := func() {
		info, at, err := read(ctx)
		answers <- durableAnswer{info: info, at: at, err: err}
	}
	began := time.Now()
	go send()
	for _, after := range durableReadRepeatsAfter {
		repeat := time.NewTimer(time.Until(began.Add(after)))
		select {
		case answer := <-answers:
			repeat.Stop()
			return answer.info, answer.at, answer.err
		case <-repeat.C:
			go send()
		}
	}
	answer := <-answers
	return answer.info, answer.at, answer.err
}
