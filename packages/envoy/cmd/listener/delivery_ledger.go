package main

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
)

const deliveryHandlingLimit = 30 * time.Second

const ledgerTakeoverMargin = 5 * time.Second

const (
	ledgerReconnectWait = 5 * time.Second
	ledgerReconnectPoll = 50 * time.Millisecond
)

func ledgerConnected(current func() *lease) func(ctx context.Context) bool {
	if current == nil {
		return nil
	}
	connected := func() bool {
		l := current()
		return l != nil && l.bucket().Conn().IsConnected()
	}
	return func(ctx context.Context) bool {
		ctx, cancel := context.WithTimeout(ctx, ledgerReconnectWait)
		defer cancel()
		poll := time.NewTicker(ledgerReconnectPoll)
		defer poll.Stop()
		for !connected() {
			select {
			case <-ctx.Done():
				return connected()
			case <-poll.C:
			}
		}
		return true
	}
}

func newDeliveryLedger(deliveryLease *lease, machineID string, requestLimit time.Duration) (dedupe.Ledger, *dedupe.Joining) {
	if deliveryLease == nil {
		joining := dedupe.NewJoining(requestLimit + ledgerTakeoverMargin)
		return joining, joining
	}
	return leaseLedger(deliveryLease, machineID, requestLimit), nil
}

func leaseLedger(l *lease, machineID string, requestLimit time.Duration) *dedupe.KV {
	return dedupe.NewKV(l.bucket, dedupe.KVConfig{
		Durable:       bus.ListenerDurable(machineID),
		Boot:          l.boot,
		TakeoverAfter: requestLimit + ledgerTakeoverMargin,
		GoneBoot:      l.FormerHolder,
	})
}
