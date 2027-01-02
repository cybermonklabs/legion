package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/legionregistry"
	"github.com/sjawhar/envoy/internal/listener/legionregistrytest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestAStoreWhoseConnectionIsReplacedBeforeItsHookMovesToTheNewOne(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
	client := parttest.ConnectOn(t, testnats.URL(t), logger)
	opened := client.Connection()
	registry := legionregistry.Open(opened, logger, legionagents.WithReplicas(1))
	t.Cleanup(func() { registry.Close(context.Background()) })
	routes := http.NewServeMux()
	registry.Register(answer.Routes{Mux: routes}, "", logger)
	listener := &legionregistrytest.Listener{Routes: routes}
	const session = "/v1/legion/agents/sessions/ses-tester"
	entry := legionregistrytest.Entry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	listener.Want(t, http.StatusOK, http.MethodPut, session, entry)
	parttest.ReplaceConnection(t, client)

	startup.FollowOpenedStore(t.Context(), client, logger, "legion agent registry", opened, registry.Reconnect)
	listener.Want(t, http.StatusOK, http.MethodPut, session, entry)
}
