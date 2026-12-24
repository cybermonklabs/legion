//go:build envoy_observation_test

package main

import (
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/eventline"
)

// The observation build's holds of the event Log's writer and its close of the socket /v1 is
// served on: a test holds the writer, as for a standard error that takes nothing, while the
// listener's own log goes on, from the Log's start (eventLogWriterHold in ENVOY_OBSERVATION_HOLD)
// or on demand, and ends /v1's Serve with an error, as a socket that fails ends it.

// eventLogWriterHold is the hold of ENVOY_OBSERVATION_HOLD that holds the event Log's writer from
// the Log's start, before any line or census record is queued, until POST /test/event-log/release.
const eventLogWriterHold = "event-log-writer"

// heldEventLog is the release of the event Log's writer while a hold stands, nil while none does.
var heldEventLog struct {
	sync.Mutex
	release chan struct{}
}

// servedV1Socket is the socket /v1 is served on, nil before the listener binds it.
var servedV1Socket atomic.Pointer[net.Listener]

func init() {
	observeEventLogStart = observeEventLogStartControl
	observeV1Socket = func(ln net.Listener) { servedV1Socket.Store(&ln) }
}

// observeEventLogStartControl holds the event Log's writer where lookup's ENVOY_OBSERVATION_HOLD
// names eventLogWriterHold. startObservationControl reads the rest of the setting later, once the
// listener has its logger.
func observeEventLogStartControl(lookup func(string) (string, bool)) {
	value, _ := lookup(observationHoldSetting)
	for _, hold := range strings.Split(value, ",") {
		if strings.TrimSpace(hold) == eventLogWriterHold {
			holdEventLog()
			return
		}
	}
}

// holdEventLog holds the event Log's writer until releaseEventLog, and answers a channel closed
// once the writer has reached the hold, after writing what was queued before it; ok is false while
// a hold stands.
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

// releaseEventLog releases the hold that stands, and reports false where none does.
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

// eventLogRoutes serves the event Log's holds and the /v1 socket's close on the control server:
//
//	POST /test/event-log/hold      hold the Log's writer: 204 once the writer reaches the hold, 409 while one stands
//	POST /test/event-log/release   release the hold: 204, 409 while none stands
//	POST /test/v1-socket/close     close the socket /v1 is served on: 204, 503 before the listener binds it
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
