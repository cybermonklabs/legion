package main

import "testing"

func setTakeoverFaults(t testing.TB, cfg listenerDeliveryHandlerConfig, faults takeoverFaultSet) {
	t.Helper()
	if cfg.takeoverFaults == nil {
		t.Fatal("this listener configuration holds no takeover fault seams (newListenerDeliveryHarnessOn gives one)")
	}
	cfg.takeoverFaults.set.Store(&faults)
	t.Cleanup(func() { cfg.takeoverFaults.set.Store(nil) })
}
