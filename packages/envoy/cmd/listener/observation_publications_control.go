//go:build envoy_observation_test

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// These controls borrow the real producer and, for internal-copy regressions, an
// active HTTP request's existing context. They create no accounting operation,
// acknowledgement, identity or clock of their own.
var observedPublicationReady atomic.Pointer[listenerDeps]
var observedPublicationContexts = struct {
	sync.Mutex
	byKey map[string]*observedPublicationContext
}{byKey: make(map[string]*observedPublicationContext)}

type observedPublicationContext struct{ context context.Context }

func observePublicationFixturesControl(ready *listenerDeps) { observedPublicationReady.Store(ready) }

func observePublicationContextControl(ctx context.Context, key string) {
	if key == "" || observedPublicationReady.Load() == nil {
		return
	}
	capture := &observedPublicationContext{context: ctx}
	observedPublicationContexts.Lock()
	observedPublicationContexts.byKey[key] = capture
	observedPublicationContexts.Unlock()
	context.AfterFunc(ctx, func() {
		observedPublicationContexts.Lock()
		if observedPublicationContexts.byKey[key] == capture {
			delete(observedPublicationContexts.byKey, key)
		}
		observedPublicationContexts.Unlock()
		listenerObservation.record(observationEvent{Kind: "publication-context-ended", Reason: key})
	})
}

func publicationObservationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /test/publications", func(w http.ResponseWriter, r *http.Request) {
		var command struct {
			Action   string `json:"action"`
			Key      string `json:"key"`
			Subject  string `json:"subject"`
			Sequence uint64 `json:"sequence"`
			Role     string `json:"role"`
			Holder   string `json:"holder"`
		}
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			writeObservationError(w, http.StatusBadRequest, err)
			return
		}
		d := observedPublicationReady.Load()
		if d == nil {
			writeObservationError(w, http.StatusConflict, fmt.Errorf("the listener's producer fixtures are not ready"))
			return
		}
		if command.Action == "reconnect" {
			if err := d.client.Connection().ForceReconnect(); err != nil {
				writeObservationError(w, http.StatusConflict, err)
				return
			}
			writeObservationJSON(w, http.StatusOK, map[string]bool{"requested": true})
			return
		}
		ctx := r.Context()
		if command.Key != "" {
			observedPublicationContexts.Lock()
			capture := observedPublicationContexts.byKey[command.Key]
			observedPublicationContexts.Unlock()
			if capture == nil || capture.context.Err() != nil {
				writeObservationError(w, http.StatusConflict, fmt.Errorf("no active producer request for key %s", command.Key))
				return
			}
			ctx = capture.context
		}
		stored, err := d.client.NextStoredMessage(ctx, command.Subject, command.Sequence)
		if err != nil {
			writeObservationError(w, http.StatusBadRequest, err)
			return
		}
		if stored.Sequence != command.Sequence || stored.Subject != command.Subject {
			writeObservationError(w, http.StatusBadRequest, fmt.Errorf("the native frame does not match its exact subject and sequence"))
			return
		}
		var frame contracts.Envelope
		if err := json.Unmarshal(stored.Data, &frame); err != nil {
			writeObservationError(w, http.StatusBadRequest, err)
			return
		}
		if err := frame.Validate(); err != nil {
			writeObservationError(w, http.StatusBadRequest, err)
			return
		}
		var result struct {
			Withdrawn  bool   `json:"withdrawn,omitempty"`
			Sequence   uint64 `json:"sequence,omitempty"`
			Duplicate  bool   `json:"duplicate,omitempty"`
			StreamFull bool   `json:"stream_full,omitempty"`
			Error      string `json:"error,omitempty"`
		}
		switch command.Action {
		case "withdraw":
			result.Withdrawn, err = withdrawLateForward(ctx, *d.delivery, command.Role, command.Holder, frame, stored.Sequence, stored.Keep)
		case "takeover":
			var ack bus.StoredAck
			ack, err = keepTakenRoleFrame(ctx, *d.delivery, command.Role, frame, stored.Sequence, stored.Keep)
			result.Sequence, result.Duplicate = ack.Sequence, ack.Duplicate
		default:
			writeObservationError(w, http.StatusBadRequest, fmt.Errorf("no publication fixture action %q", command.Action))
			return
		}
		if err != nil {
			result.Error = err.Error()
			result.StreamFull = errors.Is(err, bus.ErrStreamFull)
		}
		writeObservationJSON(w, http.StatusOK, result)
	})
}
