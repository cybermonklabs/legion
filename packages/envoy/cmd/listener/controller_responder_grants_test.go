package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// A listener starts a controller responder, a core queue subscription, only where the grant that
// the hub gives its kind (infra/core KindGrant) holds that subscription. The server refuses a
// subscription the grant does not hold after bus.Client.SubscribeCore has returned without an
// error, so the start condition is the only place that can keep a listener from starting a
// responder that never answers. The hub's own listeners (natsgrant.Listener and the grants built on
// it) hold both responders' subscriptions and start both; a host's listener (natsgrant.Host), the
// listener beside Dispatch under Dispatch's user (natsgrant.Dispatch) or its own
// (natsgrant.DispatchListener), and an edge's listener (natsgrant.Edge) hold neither and start
// neither.
func TestAListenerStartsOnlyTheControllerRespondersItsGrantHolds(t *testing.T) {
	t.Parallel()
	const machine = "responder-grants"
	edgePermissions, err := natsgrant.Edge(machine, []string{"PRIV"})
	if err != nil {
		t.Fatalf("the edge grant: %v", err)
	}
	responders := []struct {
		name, subject, queue string
		starts               func(cfg config.Service, edge *edgeGrant, brokerTokens bool) bool
	}{
		{"the edge controller claims", bus.EdgeControllerClaimPrefix + "*.*", bus.EdgeControllerClaimQueue,
			func(cfg config.Service, edge *edgeGrant, _ bool) bool {
				return edgeControllerClaimsServed(true, cfg, edge)
			}},
		{"the controller feed intake", bus.ControllerFeedIntakePrefix + "*.*", bus.ControllerFeedIntakeQueue, controllerFeedIntakeServed},
	}
	beside := config.Service{NoSessionConsumerGrant: true}
	for _, kind := range []struct {
		name         string
		cfg          config.Service
		edge         *edgeGrant
		brokerTokens bool
		grant        natsgrant.Permissions
		serves       bool
	}{
		{"the hub's listener (natsgrant.Listener)", config.Service{}, nil, true, natsgrant.Listener(machine, storeWords), true},
		{"the hub's listener that reads the notifications (natsgrant.ListenerHost)", config.Service{}, nil, true, natsgrant.ListenerHost(machine, storeWords), true},
		{"the listener that receives GitHub's webhook (natsgrant.WebhookListener)", config.Service{}, nil, true, natsgrant.WebhookListener(machine, storeWords), true},
		{"a host's listener (natsgrant.Host)", config.Service{HostListener: true}, nil, true, natsgrant.Host(machine), false},
		{"the listener beside Dispatch under Dispatch's user (natsgrant.Dispatch)", beside, nil, false, natsgrant.Dispatch(machine, storeWords), false},
		{"the listener beside Dispatch under its own kind (natsgrant.DispatchListener)", beside, nil, false, natsgrant.DispatchListener(machine, storeWords), false},
		{"an edge's listener (natsgrant.Edge)", config.Service{}, &edgeGrant{}, true, edgePermissions, false},
	} {
		for _, responder := range responders {
			held := subscriptionHeld(kind.grant, responder.subject, responder.queue)
			if held != kind.serves {
				t.Fatalf("%s's grant holds %s's subscription to %q in %q: %v, want %v", kind.name, responder.name, responder.subject, responder.queue, held, kind.serves)
			}
			started := responder.starts(kind.cfg, kind.edge, kind.brokerTokens)
			if started && !held {
				t.Errorf("%s starts %s, a subscription to %q in %q that its grant does not hold: the server refuses it, and that listener answers no request of it", kind.name, responder.name, responder.subject, responder.queue)
			}
			if held && !started {
				t.Errorf("%s, whose grant holds %s's subscription, does not start it", kind.name, responder.name)
			}
		}
	}
	if edgeControllerClaimsServed(false, config.Service{}, nil) {
		t.Errorf("the hub's listener starts %s with the controller delivery gate off", responders[0].name)
	}
}

// subscriptionHeld reports whether grant lets a connection subscribe to subject in queue group
// queue: an allow entry that covers subject, with no queue group or with queue, and no deny that
// meets subject.
func subscriptionHeld(grant natsgrant.Permissions, subject, queue string) bool {
	for _, denied := range grant.SubscribeDeny {
		pattern, _, _ := strings.Cut(denied, " ")
		if natsgrant.SubjectsOverlap(pattern, subject) {
			return false
		}
	}
	for _, entry := range grant.Subscribe {
		pattern, group, grouped := strings.Cut(entry, " ")
		if (!grouped || group == queue) && subjectCovers(pattern, subject) {
			return true
		}
	}
	return false
}

// subjectCovers reports whether every subject that subject matches also matches pattern.
func subjectCovers(pattern, subject string) bool {
	patterns, subjects := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range patterns {
		if token == ">" {
			return len(subjects) > i
		}
		if i >= len(subjects) || subjects[i] == ">" || token != "*" && token != subjects[i] {
			return false
		}
	}
	return len(patterns) == len(subjects)
}
