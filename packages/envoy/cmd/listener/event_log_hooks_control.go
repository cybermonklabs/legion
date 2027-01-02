//go:build envoy_observation_test

package main

import (
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
)

const eventLogWriterHold = "event-log-writer"

var heldEventLog struct {
	sync.Mutex
	release chan struct{}
}

var servedV1Socket atomic.Pointer[net.Listener]

func init() {
	observeEventLogStart = observeEventLogStartControl
	observeV1Socket = func(ln net.Listener) { servedV1Socket.Store(&ln) }
}

func observeEventLogStartControl(lookup func(string) (string, bool)) {
	value, _ := lookup(observationHoldSetting)
	for _, hold := range strings.Split(value, ",") {
		if strings.TrimSpace(hold) == eventLogWriterHold {
			holdEventLog()
			return
		}
	}
}

func holdEventLog() (reached <-chan struct{}, ok bool) {
	heldEventLog.Lock()
	defer heldEventLog.Unlock()
	if heldEventLog.release != nil {
		return nil, false
	}
	heldEventLog.release = make(chan struct{})
	at := make(chan struct{})
	eventline.HoldWriter(heldEventLog.release, func() { close(at) })
	return at, true
}

func releaseEventLog() bool {
	heldEventLog.Lock()
	defer heldEventLog.Unlock()
	if heldEventLog.release == nil {
		return false
	}
	close(heldEventLog.release)
	heldEventLog.release = nil
	return true
}

func eventLogRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /test/event-log/hold", func(w http.ResponseWriter, r *http.Request) {
		reached, ok := holdEventLog()
		if !ok {
			writeObservationError(w, http.StatusConflict, errors.New("the event Log's writer is held already"))
			return
		}
		select {
		case <-reached:
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("POST /test/event-log/release", func(w http.ResponseWriter, _ *http.Request) {
		if !releaseEventLog() {
			writeObservationError(w, http.StatusConflict, errors.New("no hold of the event Log's writer stands"))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /test/event-log/held", func(w http.ResponseWriter, _ *http.Request) {
		heldEventLog.Lock()
		defer heldEventLog.Unlock()
		if heldEventLog.release == nil {
			writeObservationError(w, http.StatusConflict, errors.New("no hold of the event Log's writer stands"))
			return
		}
		writeJSON(w, http.StatusOK, eventline.Held())
	})
	mux.HandleFunc("POST /test/v1-socket/close", func(w http.ResponseWriter, _ *http.Request) {
		ln := servedV1Socket.Load()
		if ln == nil {
			writeObservationError(w, http.StatusServiceUnavailable, errors.New("the listener has not bound the socket /v1 is served on"))
			return
		}
		_ = (*ln).Close()
		w.WriteHeader(http.StatusNoContent)
	})
}
