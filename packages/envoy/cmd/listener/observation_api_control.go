//go:build envoy_observation_test

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

var observationAPIBank atomic.Pointer[bus.JetStreamAPIBank]
var observationAPIClients = struct {
	sync.Mutex
	clients map[string]*bus.APIObservationClient
	calls   map[string]context.CancelFunc
}{clients: make(map[string]*bus.APIObservationClient), calls: make(map[string]context.CancelFunc)}

func startAPIObservation() { bus.SetAPIObservation(observeAPIEvent) }

func observeAPIEvent(api bus.APIObservation) {
	if api.Bank != nil {
		observationAPIBank.CompareAndSwap(nil, api.Bank)
	}
	point := observationPoint{Family: api.Family, Origin: api.Origin, Caller: api.Caller, Source: api.Source}
	if api.Offset != nil {
		point.Offset = strconv.Itoa(*api.Offset)
	}
	report := observedAPI{Family: api.Family, Origin: api.Origin, Caller: api.Caller, Code: api.Code, Kind: api.Kind, Outcome: api.Outcome, Offset: api.Offset, Error: api.Error, CallbackID: api.CallbackID, DeliverSubject: api.DeliverSubject,
		Source: api.Source, Subject: api.Subject, CutAt: api.CutAt, Epoch: api.Epoch, AnsweredEpoch: api.AnsweredEpoch}
	if len(api.Owned) > 0 {
		report.Owned = make([]observedAPIOwned, len(api.Owned))
		for i, owned := range api.Owned {
			report.Owned[i] = observedAPIOwned(owned)
		}
	}
	describe := func(event *observationEvent) { event.API = &report }
	switch api.Boundary {
	case barrierAPIResetRequestParked:
		listenerObservation.record(observationEvent{Kind: "api-reset-request-arrived", Barrier: barrierAPIResetRequestParked, observationPoint: point, API: &report})
		if reach := listenerObservation.reach(barrierAPIResetRequestParked, point, describe); reach != nil {
			select {
			case <-reach.released():
			default:
				listenerObservation.record(reach.event("api-reset-request-parked"))
			}
			reach.await(context.Background())
		}
		listenerObservation.wait(context.Background(), barrierAPIResetBeforeAccounting, point, describe)
		return
	case "api-reset-request-hook-returned":
		listenerObservation.record(observationEvent{Kind: "api-reset-request-hook-returned", observationPoint: point, API: &report})
		return
	}
	if !listenerObservation.wait(context.Background(), api.Boundary, point, describe) {
		listenerObservation.record(observationEvent{Kind: observationPassed, Barrier: api.Boundary, observationPoint: point, API: &report})
	}
}

// apiObservationRoutes adds only observation-build routes. All request/error
// results below come from the native client; the observer supplies no refusals.
func apiObservationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /test/jsapi", func(w http.ResponseWriter, r *http.Request) {
		var command struct {
			Action    string `json:"action"`
			Client    string `json:"client"`
			Call      string `json:"call"`
			URL       string `json:"url"`
			Prefix    string `json:"prefix"`
			Seed      string `json:"seed"`
			Method    string `json:"method"`
			Stream    string `json:"stream"`
			Name      string `json:"name"`
			Oversized bool   `json:"oversized"`
			Timeout   string `json:"timeout"`
		}
		if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
			writeObservationError(w, http.StatusBadRequest, err)
			return
		}
		if command.Action == "open" {
			bank := observationAPIBank.Load()
			if bank == nil {
				writeObservationError(w, http.StatusConflict, fmt.Errorf("the process has not made its first API request"))
				return
			}
			client, err := bus.NewAPIObservationClient(command.URL, command.Prefix, command.Seed, bank)
			if err != nil {
				writeObservationError(w, http.StatusBadRequest, err)
				return
			}
			observationAPIClients.Lock()
			_, exists := observationAPIClients.clients[command.Client]
			if !exists {
				observationAPIClients.clients[command.Client] = client
			}
			observationAPIClients.Unlock()
			if exists {
				client.Client.Close()
				writeObservationError(w, http.StatusConflict, fmt.Errorf("client %s already exists", command.Client))
				return
			}
			writeObservationJSON(w, http.StatusOK, map[string]any{"opened": true, "subjects_read": client.SubjectsRead})
			return
		}
		observationAPIClients.Lock()
		client := observationAPIClients.clients[command.Client]
		cancel := observationAPIClients.calls[command.Call]
		observationAPIClients.Unlock()
		if command.Action == "cancel" {
			if cancel == nil {
				writeObservationError(w, http.StatusNotFound, fmt.Errorf("call %s is not pending", command.Call))
				return
			}
			cancel()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if client == nil {
			writeObservationError(w, http.StatusNotFound, fmt.Errorf("no client %s", command.Client))
			return
		}
		switch command.Action {
		case "status":
			writeObservationJSON(w, http.StatusOK, map[string]any{"status": client.Conn.Status().String(), "subscription_closed": client.SubscriptionClosed(), "num_subscriptions": client.Conn.NumSubscriptions()})
		case "close":
			client.Conn.Close()
			w.WriteHeader(http.StatusNoContent)
		case "drain":
			if err := client.Conn.Drain(); err != nil {
				writeObservationError(w, http.StatusConflict, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "flush":
			if err := client.Conn.FlushTimeout(10 * time.Second); err != nil {
				writeObservationError(w, http.StatusConflict, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "stop":
			client.Client.Close()
			w.WriteHeader(http.StatusNoContent)
		case "call":
			ctx, stop := context.WithCancel(r.Context())
			defer stop()
			if command.Timeout != "" {
				d, err := time.ParseDuration(command.Timeout)
				if err != nil || d <= 0 {
					writeObservationError(w, http.StatusBadRequest, fmt.Errorf("invalid fixture deadline %q", command.Timeout))
					return
				}
				var end context.CancelFunc
				ctx, end = context.WithTimeout(ctx, d)
				defer end()
			}
			observationAPIClients.Lock()
			observationAPIClients.calls[command.Call] = stop
			observationAPIClients.Unlock()
			defer func() {
				observationAPIClients.Lock()
				delete(observationAPIClients.calls, command.Call)
				observationAPIClients.Unlock()
			}()
			result := client.Call(ctx, command.Method, command.Stream, command.Name, command.Oversized)
			listenerObservation.record(observationEvent{Kind: "api-native-call-settled", Reason: command.Call, API: &observedAPI{Error: result.Error}})
			writeObservationJSON(w, http.StatusOK, result)
		default:
			writeObservationError(w, http.StatusBadRequest, fmt.Errorf("no fixture action %q", command.Action))
		}
	})
}
