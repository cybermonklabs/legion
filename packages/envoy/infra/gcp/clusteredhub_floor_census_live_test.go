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

func TestAPrivateHubPodsFloorCensusReaderNamesNoOtherConnectionOfItsServer(t *testing.T) {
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
  {user: "session/ses_example", password: "example"}
] }`, []string{"-js"}, false)
	for user, name := range map[string]string{"listener/example": "envoy-listener pod-1", "session/ses_example": "omp-ses_example"} {
		conn, err := natsgo.Connect(uri, natsgo.UserInfo(user, "example"), natsgo.Name(name), natsgo.NoReconnect())
		require.NoError(t, err)
		t.Cleanup(conn.Close)
	}

	cmd := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-floor-census", Dir: filepath.Join("..", "..", "cmd", "envoy-floor-census")}))
	cmd.Env = []string{"ENVOY_FLOOR_CENSUS_SERVERS=" + server.MonitorURL(), "ENVOY_FLOOR_CENSUS_READER_ADDR=127.0.0.1:0"}
	var addr string
	_, err := startReady(t, "the floor census's reader", cmd, func(p *cmdtest.Process) error {
		found := floorCensusReaderAddress.FindStringSubmatch(p.Output.String())
		if found == nil {
			return errors.New("it names no address yet")
		}
		addr = found[1]
		return nil
	})
	require.NoError(t, err)

	type connection struct {
		Name  string `json:"name"`
		User  string `json:"authorized_user"`
		Other bool   `json:"other"`
	}
	type readerPage struct {
		Total       int          `json:"total"`
		Connections []connection `json:"connections"`
	}
	page := testwait.Until(t, "the reader to count its server's two connections", func() (readerPage, bool) {
		status, body := liveListenerAnswer(t, addr, "/connz?offset=0&limit=1024", addr)
		require.Equal(t, http.StatusOK, status, "%s", body)
		require.NotContains(t, body, "ses_example", "the reader names a session's connection to the pods of the census's namespace")
		var page readerPage
		require.NoError(t, json.Unmarshal([]byte(body), &page))
		return page, page.Total == 2
	})
	require.ElementsMatch(t, []connection{{Name: "envoy-listener pod-1", User: "listener/example"}, {Other: true}}, page.Connections)
}
