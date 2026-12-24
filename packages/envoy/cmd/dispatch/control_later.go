package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var laterWaiting atomic.Bool

func waitForLaterAfterReadiness(client *bus.Client, logger *slog.Logger) {
	go func() {
		time.Sleep(5 * time.Second)
		laterWaiting.Store(true)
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
		if laterWaiting.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		next(w, r)
	}
}
