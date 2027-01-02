//go:build natslive

package gcp_test

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestDispatchListenerStartsWithItsRenderedSettingsAndRefusesAnEndedPod(t *testing.T) {
	t.Parallel()
	binary := buildLiveListener(t)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionURL(t, natsURL, 1)
	issuer, broker := oidctest.New(t), ciphertokentest.NewStubBroker(t)
	key := issuer.PublishKey(t, "dispatch-listener")
	account := filepath.Join(t.TempDir(), "agent-secrets-account-token")
	require.NoError(t, os.WriteFile(account, []byte("the-listener-account-token"), 0o600))

	m, err := runDispatch(t, dispatchArgsWith(setListenerAsksServiceEnds)(), true)
	require.NoError(t, err)
	rendered := listenerEnv(t, m)
	caller, ok := rendered["ENVOY_OIDC_ACCOUNTS"].(string)
	require.True(t, ok)
	audience, ok := rendered["ENVOY_OIDC_AUDIENCE"].(string)
	require.True(t, ok)
	envFor := func(port int, more ...string) []string {
		replaced := map[string]string{
			"PORT": strconv.Itoa(port), "ENVOY_LISTENER_PORT": strconv.Itoa(port), "NATS_URLS": natsURL, "ENVOY_API_TOKEN": "the-shared-token",
			"ENVOY_OIDC_ISSUER": issuer.URL(), "ENVOY_AGENT_SECRETS_URL": broker.Server.URL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": account,
		}
		env := more
		for name, value := range rendered {
			if name == "NATS_NKEY_SEED_FILE" || name == "ENVOY_NATS_SOCKS5_PROXY" {
				continue
			}
			text, replace := replaced[name]
			if !replace {
				text, ok = value.(string)
				require.True(t, ok, "%s is rendered from a Secret, which this machine cannot read", name)
			}
			env = append(env, name+"="+text)
		}
		return env
	}

	process, port := startReservedListener(t, "the listener beside Dispatch", binary, func(port int) []string { return envFor(port) })
	awaitListenerStatus(t, process, port, `"service_ends":true`)

	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	token := func(pod string) string {
		claims := issuer.Claims(caller, audience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": pod}}
		return issuer.Mint(t, key, claims)
	}
	broker.EndPod("the-ended-pod")
	for _, call := range []struct {
		pod    string
		status int
	}{{"the-ended-pod", http.StatusUnauthorized}, {"the-other-pod", http.StatusOK}} {
		status, body := liveListenerAnswerAs(t, addr, "/v1/sessions", addr, token(call.pod))
		require.Equal(t, call.status, status, "GET /v1/sessions by %s: %s\n%s", call.pod, body, process.Output.String())
	}

	control := exec.Command(binary)
	control.Env = envFor(reservePorts(t, 1)[0], "ENVOY_PUBLIC_URL=https://listener.example")
	refused := startLogged(t, "the same listener with an address for broker tokens", control)
	refused.WaitExit(t, "its check of the grant that broker tokens need")
	require.NotZero(t, refused.Cmd.ProcessState.ExitCode())
	require.NotZero(t, liveListenerLogLines(refused, "ENVOY_NO_SESSION_CONSUMER_GRANT"), "the refusal names no setting:\n%s", refused.Output.String())
}
