//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-9444
//envoyboundary:allow handle bus.Client.Connection dispatch://INFRA-9444
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-9444
package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var laterWaiting, laterServed atomic.Bool

func waitForLaterAfterReadiness(client *bus.Client, logger *slog.Logger) {
	laterWaiting.Store(true)
	go func() {
		for {
			_, err := bus.OpenKeyValue(context.Background(), client.Connection(), client.JS(), "envoy_storeaudit_later")
			if err == nil {
				laterWaiting.Store(false)
				return
			}
			logger.Warn("waiting for the bucket envoy_storeaudit_later after readiness", "error", err)
			time.Sleep(2 * time.Second)
		}
	}()
}

func laterGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if laterWaiting.Load() && laterServed.Swap(true) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		next(w, r)
	}
}
