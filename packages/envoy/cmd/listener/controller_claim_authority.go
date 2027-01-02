package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// edgeControllerClaimsServed reports whether this listener answers the edges' controller claims,
// a queue subscription (bus.EdgeControllerClaimQueue) that serveEdgeControllerClaims starts: with
// the controller delivery gate on, in a listener whose grant holds that subscription, the hub's own
// listeners (natsgrant.Listener and the grants built on it). An edge's listener, a host's listener
// (natsgrant.Host) and the listener beside Dispatch (natsgrant.Dispatch or
// natsgrant.DispatchListener) hold none, and the server would refuse it after the start.
func edgeControllerClaimsServed(gate bool, cfg config.Service, edge *edgeGrant) bool {
	return gate && edge == nil && !cfg.HostListener && !cfg.NoSessionConsumerGrant
}

func serveEdgeControllerClaims(ctx context.Context, client *bus.Client, registry *store.Registry, sessions *session.SessionRegistry, logger *slog.Logger) (*nats.Subscription, error) {
	return client.SubscribeCore(bus.EdgeControllerClaimPrefix+"*.*", func(message *nats.Msg) {
		project, machine, scoped := strings.Cut(strings.TrimPrefix(message.Subject, bus.EdgeControllerClaimPrefix), ".")
		if !scoped || !bus.ConcreteSubject(project) || !bus.ConcreteSubject(machine) || strings.Contains(machine, ".") ||
			!bus.ControllerDeliveryReplyMatches(message.Reply, bus.EdgeControllerClaimReplyPrefix+machine+".") {
			return
		}
		request, cancel := context.WithTimeout(ctx, 2*bus.PublishBound)
		defer cancel()
		var answer bus.ControllerDeliveryAnswer
		if project == bus.EdgeControllerStateProject {
			answer = edgeControllerState(request, client, sessions, machine, message.Data)
		} else {
			answer = applyEdgeControllerClaim(request, registry, sessions, project, machine, message.Data)
		}
		body, err := json.Marshal(answer)
		if err == nil {
			err = message.Respond(body)
		}
		if err != nil && ctx.Err() == nil {
			logger.Warn("answer the edge controller claim", "project", project, "error", err)
		}
	}, bus.EdgeControllerClaimQueue)
}

func applyEdgeControllerClaim(ctx context.Context, registry *store.Registry, sessions *session.SessionRegistry, project, machine string, data []byte) bus.ControllerDeliveryAnswer {
	var change listenerwire.ControllerClaimChange
	if err := json.Unmarshal(data, &change); err != nil {
		return bus.ControllerDeliveryAnswer{Error: "invalid controller claim"}
	}
	if change.Delete {
		if change.OldHolder == "" || change.NewHolder != "" || change.Revision == 0 {
			return bus.ControllerDeliveryAnswer{Error: "invalid controller release"}
		}
	} else {
		entry, written, err := sessions.StoredByWriter(ctx, change.NewHolder)
		if err != nil {
			return bus.ControllerDeliveryAnswer{Error: err.Error()}
		}
		if !written || entry.SessionID != change.NewHolder || bus.ListenerSpelling(entry.MachineID) != machine || !slices.Contains(entry.Projects, project) {
			return bus.ControllerDeliveryAnswer{Error: "controller claimant has no admission from this edge in this project"}
		}
	}
	revision, err := registry.ApplyEdgeControllerClaim(ctx, project, change)
	if bus.IsCASConflict(err) {
		return bus.ControllerDeliveryAnswer{Code: "contended", Error: err.Error()}
	}
	if err != nil {
		return bus.ControllerDeliveryAnswer{Error: err.Error()}
	}
	encoded, _ := json.Marshal(revision)
	return bus.ControllerDeliveryAnswer{Value: encoded}
}

func startControllerClaimRecovery(ctx context.Context, registry *store.Registry, logger *slog.Logger) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(bus.PublishBound)
		defer ticker.Stop()
		for {
			attempt, cancel := context.WithTimeout(ctx, 2*bus.PublishBound)
			err := registry.RecoverControllerClaimChanges(attempt)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.Warn("recover pending controller claims", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return done
}
