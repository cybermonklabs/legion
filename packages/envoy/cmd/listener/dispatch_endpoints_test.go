package main

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/dispatchendpoints"
	"github.com/sjawhar/envoy/internal/listener/dispatchendpointstest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheEndpointsForDispatchRefuseAStaticNATSUser(t *testing.T) {
	t.Parallel()
	for login, refused := range map[string]bool{
		natscred.NkeySeedEnvVar: true, natscred.NkeySeedFileEnvVar: true,
		natscred.ServiceTokenFileEnvVar: false, natscred.ServiceGoogleAudienceEnvVar: false,
	} {
		for setting, wantOn := range map[string]bool{"on": true, "off": false, "": false} {
			env := map[string]string{dispatchendpoints.EnvDispatchEndpoints: setting, login: "a login"}
			on, err := dispatchEndpointsSetting(func(name string) (string, bool) { value, set := env[name]; return value, set })
			if refused && wantOn {
				require.ErrorContains(t, err, dispatchendpoints.EnvDispatchEndpoints+"=on with "+login+" set")
				require.ErrorContains(t, err, natscred.ServiceTokenFileEnvVar)
				continue
			}
			require.NoError(t, err, "%s with %s", setting, login)
			require.Equal(t, wantOn, on, "%s with %s", setting, login)
		}
	}
	_, err := dispatchEndpointsSetting(func(string) (string, bool) { return "yes", true })
	require.ErrorContains(t, err, dispatchendpoints.EnvDispatchEndpoints)
}

func TestAListenerServesDispatchOnlyWhereItsSettingSaysSo(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	unfollow := map[string]any{"session_id": "ses_a", "topics": []string{"notifications.team.deploy"}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson}}
	start := func(t *testing.T, setting string) (*nats.Conn, func() *bool) {
		t.Helper()
		url := testnats.URL(t)
		listener := startListenerProcess(t, binary, url, dispatchendpointstest.Machine, dispatchendpoints.EnvDispatchEndpoints+"="+setting)
		listener.waitHealthy(t)
		conn := testnats.Connect(t, url, nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(dispatchendpointstest.Machine)))
		t.Cleanup(conn.Close)
		return conn, func() *bool {
			t.Helper()
			status, body := callListener(t, listener.port, http.MethodGet, "/healthz", "")
			require.Equal(t, http.StatusOK, status, body)
			var health listenerwire.Health
			require.NoError(t, json.Unmarshal([]byte(body), &health))
			return health.DispatchEndpoints
		}
	}
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		conn, said := start(t, "off")
		require.Nil(t, said())
		_, err := conn.RequestWithContext(testnats.Context(t), dispatchendpointstest.Subject(t, native.DispatchEndpointInterestsUnfollow), dispatchendpointstest.Body(t, unfollow))
		require.ErrorIs(t, err, nats.ErrNoResponders)
	})
	t.Run("on", func(t *testing.T) {
		t.Parallel()
		conn, said := start(t, "on")
		testwait.Eventually(t, "/healthz to say that the endpoints are served", func() bool {
			served := said()
			return served != nil && *served
		})
		require.Equal(t, listenerwire.DispatchOutcomeRemoved, dispatchendpointstest.Ask(t, conn, native.DispatchEndpointInterestsUnfollow, unfollow).Outcome)
	})
	t.Run("on with a static NATS user", func(t *testing.T) {
		t.Parallel()
		seed, _ := testnats.User(t)
		listener := startListenerProcessAsIs(t, binary, testnats.URL(t), dispatchendpointstest.Machine, dispatchendpoints.EnvDispatchEndpoints+"=on", natscred.NkeySeedEnvVar+"="+seed)
		listener.WaitExit(t, "it was started with "+dispatchendpoints.EnvDispatchEndpoints+"=on and an nkey seed, which it must refuse")
		require.False(t, listener.Cmd.ProcessState.Success())
		require.Contains(t, listener.Output.String(), dispatchendpoints.EnvDispatchEndpoints+"=on with "+natscred.NkeySeedEnvVar+" set")
	})
}
