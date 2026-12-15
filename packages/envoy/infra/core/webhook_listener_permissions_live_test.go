//go:build natslive

package core_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	webhookMachineID    = "example-webhook-listener"
	webhookClientUser   = "example-webhook-test-client"
	webhookSecret       = "example-webhook-secret"
	webhookCheckRunHead = "1111111111111111111111111111111111111111"
)

func TestWebhookListenerPermissionsOnRealServers(t *testing.T) {
	t.Parallel()
	listener := buildEnvoyCommand(t, "listener")
	delivery, err := os.ReadFile(testcheckout.In(t, filepath.Join("..", "..", "scripts", "fixtures", "github", "check-run-first.json")))
	require.NoError(t, err)
	for _, image := range testnats.Images {
		t.Run(image.Name, func(t *testing.T) {
			t.Parallel()
			t.Run("the GitHub route records a check run under the grant alone", func(t *testing.T) {
				t.Parallel()
				live := startLiveWebhookListener(t, listener, image.Ref, core.WebhookListenerHostPermissions(webhookMachineID))
				reader, err := cistore.OpenReader(live.conn, live.js)
				require.NoError(t, err)
				_, found, err := reader.Head(t.Context(), "example-org", "example-repo", "42", webhookCheckRunHead)
				require.NoError(t, err)
				require.False(t, found, "the CI bucket holds a record of the head before its delivery")

				status, answer := postLiveCheckRun(t, live.port, delivery)
				requireOnlyLiveViolations(t, live.server)
				require.Equal(t, http.StatusOK, status, "POST /webhook/github: %s\n%s", answer, live.process.Output.String())
				testwait.Until(t, "the webhook listener to record check run 2001 of the delivery", func() (cistore.State, bool) {
					requireOnlyLiveViolations(t, live.server)
					state, found, err := reader.Head(t.Context(), "example-org", "example-repo", "42", webhookCheckRunHead)
					require.NoError(t, err)
					build := state.Checks["build"]
					return state, found && uint64(build.CheckRunID) == 2001 && build.Status == "completed" && build.Conclusion == "success"
				})

				// A deliberate refusal proves this run reads the server log.
				require.NoError(t, live.conn.Publish("outside.example", nil))
				requireViolation(t, live.conn, live.errs, `Publish to "outside.example"`)
				for _, violation := range violationsOnceLogged(t, live.server, "outside.example") {
					require.Equal(t, "outside.example", violation[2], "the server refused what the grant needs: %s", violation[0])
				}
			})
			t.Run("without the CI-state key writes the delivery is not recorded", func(t *testing.T) {
				t.Parallel()
				grant := core.WebhookListenerHostPermissions(webhookMachineID)
				before := len(grant.Publish.Allow)
				grant.Publish.Allow = slices.DeleteFunc(grant.Publish.Allow, func(subject string) bool { return subject == ciStateWrites })
				require.Len(t, grant.Publish.Allow, before-1, "the grant does not hold %s", ciStateWrites)
				live := startLiveWebhookListener(t, listener, image.Ref, grant)

				postLiveCheckRun(t, live.port, delivery)
				requireOnlyCIStateWritesRefused(t, live.server)
				reader, err := cistore.OpenReader(live.conn, live.js)
				require.NoError(t, err)
				_, found, err := reader.Head(t.Context(), "example-org", "example-repo", "42", webhookCheckRunHead)
				require.NoError(t, err)
				require.False(t, found, "the webhook listener recorded the delivery despite its refused writes")
			})
		})
	}
}

type liveWebhookListener struct {
	server  natsServer
	process *cmdtest.Process
	port    int
	conn    *natsgo.Conn
	errs    <-chan error
	js      natsgo.JetStreamContext
}

func startLiveWebhookListener(t *testing.T, binary, image string, grant core.Permissions) liveWebhookListener {
	t.Helper()
	seed, key := testnats.User(t)
	clientSeed, clientKey := testnats.User(t)
	client := core.HostPermissions(webhookClientUser)
	topologySeed, topologyUser := liveTopologyUser(t)
	operatorSeed, operator := liveOperator(t)
	config, err := core.Authorization{Users: []core.User{
		{Name: webhookMachineID, NKey: key, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
		{Name: webhookClientUser, NKey: clientKey, Publish: &client.Publish, Subscribe: &client.Subscribe, HasSeed: true},
		topologyUser, operator,
	}}.Render(nil)
	require.NoError(t, err)
	server, uri := testnats.StartImageConfig(t, image, config, hubServerArgs, false)
	applyLiveTopology(t, uri, topologySeed)
	provisionAsOperator(t, uri, operatorSeed)

	held := cmdtest.HoldPort(t)
	env, err := core.ListenerConfig{MachineID: webhookMachineID, Port: held.Port}.Env([]string{uri})
	require.NoError(t, err)
	cmd := exec.Command(binary)
	cmd.Env = append(env, core.EnvNATSSeed+"="+seed,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+webhookSecret, "ENVOY_REVIEWER_APP_ID=1")
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	process := cmdtest.Start(t, "the webhook listener", cmd)
	requireHealthy(t, process, held.Port, liveHealthWindow, listenerHealthy)

	conn, errs := connect(t, uri, clientSeed)
	js, err := conn.JetStream()
	require.NoError(t, err)
	return liveWebhookListener{server: server, process: process, port: held.Port, conn: conn, errs: errs, js: js}
}

func postLiveCheckRun(t *testing.T, port int, body []byte) (int, string) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write(body)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(port)+"/webhook/github", bytes.NewReader(body))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Delivery", "example-check-run-delivery")
	request.Header.Set("X-GitHub-Event", "check_run")
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	client := http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return response.StatusCode, string(answer)
}

// Fail in the wait that met a refusal so the subject is reported before any later timeout.
func requireOnlyLiveViolations(t *testing.T, server natsServer, subjects ...string) {
	t.Helper()
	for _, violation := range serverViolation.FindAllStringSubmatch(serverLog(t, server), -1) {
		require.Contains(t, subjects, violation[2], "the server refused what the serving grant needs: %s", violation[0])
	}
}

func requireOnlyCIStateWritesRefused(t *testing.T, server natsServer) {
	t.Helper()
	writes := strings.TrimSuffix(ciStateWrites, ">")
	refusedWrite := func(violation []string) bool {
		return violation[1] == "Publish" && strings.HasPrefix(violation[2], writes)
	}
	logged := testwait.Until(t, "the server to refuse a key write of "+bus.CIStateBucket, func() ([][]string, bool) {
		logged := serverViolation.FindAllStringSubmatch(serverLog(t, server), -1)
		return logged, slices.ContainsFunc(logged, refusedWrite)
	})
	for _, violation := range logged {
		require.True(t, refusedWrite(violation), "the server refused something else: %s", violation[0])
	}
}
