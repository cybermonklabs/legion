package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

func TestTheReadAndSendHandOversHaveIndependentGrantsAndGauges(t *testing.T) {
	t.Parallel()
	for _, denied := range []string{native.RolePassReadSubject, native.RolePassSubject} {
		t.Run(denied, func(t *testing.T) {
			hub := startPassHubDeciding(t, testnatscallout.WithoutSubscription(denied), passListener, passRoleService)
			environment := hub.environment(t, passListener)
			client, err := bus.Connect([]string{hub.URL()}, bustest.Answered(t, bus.WithEnvironment(environment))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			logs, met := &logtest.Buffer{}, metrics.New()
			logger := logging.NewWithWriter("listener", logs)
			deps := &listenerDeps{client: client, delivery: &listenerDeliveryHandlerConfig{}}
			requests := newListenerRequests(met)
			send := startRolePass(deps, environment, newRolePassGauge(met), requests, logger)
			read := startRoleQuestion(deps, environment, newRoleQuestionGauge(met), requests, logger)
			t.Cleanup(func() {
				send.drain()
				read.drain()
				send.await(testwait.Context(t))
				read.await(testwait.Context(t))
			})
			for _, pass := range []*rolePass{send, read} {
				if pass.stands.Load() != (pass.subject != denied) {
					t.Fatalf("%s stands %t when only %s was denied", pass.subject, pass.stands.Load(), denied)
				}
			}
			if ready := readyOf(t, client); ready != passServing {
				t.Fatalf("a refused hand-over changed readiness: %+v", ready)
			}
			if !strings.Contains(logs.String(), "upgrade the secrets broker") {
				t.Fatal("the refusal did not name the required auth-service upgrade")
			}
			service := hub.roleService(t)
			if denied == native.RolePassReadSubject {
				if _, err := service.service.RequestWithContext(testwait.Context(t), denied, []byte(`{}`)); !errors.Is(err, nats.ErrNoResponders) {
					t.Fatalf("the refused read was taken: %v", err)
				}
				if answer, err := service.ask(testwait.Context(t), []byte(`{}`)); err != nil || answer.status != http.StatusBadRequest {
					t.Fatalf("the standing send answered %+v (%v)", answer, err)
				}
			} else {
				if answer := askRoleQuestionBody(t, service.service, []byte(`{}`)); answer.Result != native.LeaseResultUnavailable {
					t.Fatalf("the standing read answered %+v", answer)
				}
				if _, err := service.ask(testwait.Context(t), []byte(`{}`)); !errors.Is(err, nats.ErrNoResponders) {
					t.Fatalf("the refused send was taken: %v", err)
				}
			}
		})
	}
}
