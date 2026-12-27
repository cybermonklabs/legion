//go:build natslive

package gcp_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var floorCensusReaderAddress = regexp.MustCompile(`"addr":"([^"]+)"`)

// A client of a private project is connected to the hub, subscribed to a subject of its project, and
// the pods that the hub admits to the reader learn nothing of it.
func TestAPrivateHubPodsFloorCensusReaderAnswersNothingOfAPrivateProjectsConnection(t *testing.T) {
	t.Parallel()
	args := privateClusteredHub()
	args.FloorCensus = floorCensus()
	render := renderClusteredHubArgs(t, liveHubKeys{}, args)
	require.Contains(t, render.container(t, "nats")["ports"], map[string]any{"name": "monitor", "containerPort": 8222})
	reader := render.container(t, "floor-census")
	require.Equal(t, []string{"/usr/local/bin/envoy-floor-census"}, stringList(t, reader["command"]))
	require.Equal(t, []any{map[string]any{"name": "floor-census", "containerPort": 7778}}, reader["ports"])
	require.Equal(t, map[string]any{
		"ENVOY_FLOOR_CENSUS_SERVERS": "http://localhost:8222", "ENVOY_FLOOR_CENSUS_READER_ADDR": ":7778",
	}, containerEnv(t, reader))

	server, uri := testnats.StartConfig(t, `authorization { users = [
  {user: "listener/example", password: "example"}
  {user: "session/ses_private", password: "example"}
] }`, []string{"-js"}, false)
	connect := func(user, name string) *natsgo.Conn {
		conn, err := natsgo.Connect(uri, natsgo.UserInfo(user, "example"), natsgo.Name(name), natsgo.NoReconnect())
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return conn
	}
	connect("listener/example", "envoy-listener pod-1")
	private := connect("session/ses_private", "omp-ses_private")
	_, err := private.SubscribeSync("notifications.dispatch.PRIV.ses_private.>")
	require.NoError(t, err)
	require.NoError(t, private.Flush())

	cmd := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-floor-census", Dir: filepath.Join("..", "..", "cmd", "envoy-floor-census")}))
	cmd.Env = []string{"ENVOY_FLOOR_CENSUS_SERVERS=" + server.MonitorURL(), "ENVOY_FLOOR_CENSUS_READER_ADDR=127.0.0.1:0"}
	var addr string
	_, err = startReady(t, "the floor census's reader", cmd, func(p *cmdtest.Process) error {
		found := floorCensusReaderAddress.FindStringSubmatch(p.Output.String())
		if found == nil {
			return errors.New("it names no address yet")
		}
		addr = found[1]
		return nil
	})
	require.NoError(t, err)

	answer := testwait.Until(t, "the reader to read its server's two connections", func() (map[string]any, bool) {
		status, body := liveListenerAnswer(t, addr, "/connections", addr)
		require.Equal(t, http.StatusOK, status, "%s", body)
		var answer map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &answer))
		return answer, answer["total"] == 2.0
	})
	require.NotEmpty(t, answer["server_id"])
	delete(answer, "server_id")
	connections := answer["connections"].([]any)
	require.Len(t, connections, 1, "%v", connections)
	require.Positive(t, connections[0].(map[string]any)["cid"])
	delete(connections[0].(map[string]any), "cid")
	require.Equal(t, map[string]any{
		"total": 2.0, "read": 2.0,
		"connections": []any{map[string]any{"name": "envoy-listener pod-1", "authorized_user": "listener/example"}},
	}, answer, "the reader answers its server's counts and the listener's connection, and nothing more")
}
