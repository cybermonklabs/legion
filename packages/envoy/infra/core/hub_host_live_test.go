//go:build natslive

package core_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const hubTailnetDNSName = "example-tailnet.ts.net"

const subscribeBody = `{"session_id":"` + liveSession + `","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"live-epoch"}}`

func TestHubListenerServesItsTailnetName(t *testing.T) {
	t.Parallel()
	listener := buildEnvoyCommand(t, "listener")
	own := core.TailnetHostName(liveMachineID, hubTailnetDNSName)
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			seed, _, uri := startSplitServer(t, image.Ref)
			held := cmdtest.HoldPort(t)
			served := core.ListenerConfig{
				MachineID:    liveMachineID,
				ListenHost:   "127.0.0.1",
				AllowedHosts: []string{own},
			}
			process := startListenerConfig(t, listener, uri, seed, held, served)
			t.Logf("healthy /healthz body: %s", requireHealthy(t, process, held.Port, listenerHealthy))

			status, body := postListenerHost(t, held.Port, "/v1/interests/subscribe", subscribeBody, own)
			require.Equal(t, http.StatusOK, status,
				"the hub's listener refused its own tailnet address %s: %s\n%s", own, body, process.Output.String())

			other := "other." + hubTailnetDNSName
			status, body = postListenerHost(t, held.Port, "/v1/interests/subscribe", subscribeBody, other)
			require.Equal(t, http.StatusMisdirectedRequest, status,
				"the listener served a Host it was never told, %s: %s\n%s", other, body, process.Output.String())
			require.Contains(t, body, "ENVOY_ALLOWED_HOSTS",
				"the refusal does not name the list that would have served %s", other)

			bugSeed, _, bugURI := startSplitServer(t, image.Ref)
			bugHeld := cmdtest.HoldPort(t)
			unserved := served
			unserved.AllowedHosts = nil
			bug := startListenerConfig(t, listener, bugURI, bugSeed, bugHeld, unserved)
			t.Logf("healthy /healthz body of the listener without the list: %s",
				requireHealthy(t, bug, bugHeld.Port, listenerHealthy))

			status, body = postListenerHost(t, bugHeld.Port, "/v1/interests/subscribe", subscribeBody, own)
			require.Equal(t, http.StatusMisdirectedRequest, status,
				"a listener without ENVOY_ALLOWED_HOSTS served the hub's own address %s: %s\n%s", own, body, bug.Output.String())
			require.Contains(t, body, "ENVOY_ALLOWED_HOSTS",
				"the refusal does not name the list the hub failed to render")

			loopback := "127.0.0.1:" + strconv.Itoa(bugHeld.Port)
			status, body = postListenerHost(t, bugHeld.Port, "/v1/interests/subscribe", subscribeBody, loopback)
			require.Equal(t, http.StatusOK, status,
				"the listener without the list refused loopback too, so its refusal of %s proves nothing: %s\n%s",
				own, body, bug.Output.String())
		})
	}
}
