package singlenodetest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	fanout "github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	declared "github.com/sjawhar/envoy/topology"
)

// environment is what the Compose file gives the service name, with the hub and the directories of
// this test in place of the setup's.
func (m machine) environment(t *testing.T, name, hub string) []string {
	t.Helper()
	run := m.services[name]
	var environ []string
	for key, value := range run.Environment {
		value = strings.ReplaceAll(value, "nats://nats:4222", hub)
		for _, mounted := range run.Volumes {
			if rest, found := strings.CutPrefix(value, mounted.Target+"/"); found {
				value = filepath.Join(m.volumes[mounted.Source], rest)
			}
		}
		environ = append(environ, key+"="+value)
	}
	return environ
}

// run starts a program of the setup and returns what its page /readyz says.
func (m machine) run(t *testing.T, name, hub string) (ready func() (int, string)) {
	t.Helper()
	log := &logtest.Buffer{}
	logger := slog.New(slog.NewJSONHandler(log, nil))
	environ := m.environment(t, name, hub)
	start := func(run func(context.Context) error) {
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan error, 1)
		go func() { ended <- run(ctx) }()
		t.Cleanup(func() {
			stop()
			require.NoError(t, <-ended, "%s:\n%s", name, log)
		})
	}
	page := func(handler http.Handler) func() (int, string) {
		return func() (int, string) {
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			return answer.Code, answer.Body.String()
		}
	}
	switch name {
	case "role-service":
		values, err := server.ReadSettings(environ)
		require.NoError(t, err)
		values.Listen = "127.0.0.1:0"
		start(func(ctx context.Context) error { return server.Run(ctx, values, logger) })
		url := testwait.Until(t, "the role service serves its pages", func() (string, bool) { return listens(log.String()) })
		return func() (int, string) {
			answer, err := http.Get(url + "/readyz")
			if err != nil {
				return 0, err.Error()
			}
			defer func() { _ = answer.Body.Close() }()
			var body bytes.Buffer
			_, _ = body.ReadFrom(answer.Body)
			return answer.StatusCode, body.String()
		}
	case "fanout":
		values, err := fanout.ReadSettings(environ)
		require.NoError(t, err)
		service := fanout.New(values, logger, clock.Real(), fanout.Copying(values))
		start(service.Run)
		return page(service.Handler())
	case "read-service":
		values, err := catchup.ReadSettings(environ)
		require.NoError(t, err)
		service := catchup.New(values, logger, clock.Real())
		start(service.Run)
		return page(service.Handler())
	}
	t.Fatalf("no program for the service %s", name)
	return nil
}

func listens(log string) (url string, started bool) {
	for line := range strings.Lines(log) {
		var said struct{ Msg, Listen string }
		if json.Unmarshal([]byte(line), &said) == nil && said.Msg == "role service started" {
			return "http://" + said.Listen, true
		}
	}
	return "", false
}

// makeRoleStores makes those stores of the role service that the topology does not declare, on a hub that
// takes a connection without a credential.
func makeRoleStores(t *testing.T, hub string) {
	t.Helper()
	conn := testnats.Connect(t, hub)
	defer conn.Close()
	js, err := conn.JetStream()
	require.NoError(t, err)
	missing := rolestoretest.Configs()
	for _, store := range declared.Declared() {
		delete(missing, store.Name())
	}
	for _, config := range missing {
		config.Replicas, config.Metadata = 1, map[string]string{bus.StreamIDMetadataKey: id.New()}
		_, err := js.AddStream(&config)
		require.NoError(t, err)
	}
	listener := roles.Group{Side: roles.GroupListener}
	rolestoretest.Serve(t, conn, listener, listener)
}

//nolint:paralleltest // natsserver.ConfigureOptions writes nats-server's package-level FlagSnapshot.
func TestTheServicesSignInAndAreReady(t *testing.T) {
	setup := newMachine(t)
	earlier := machine{services: readCompose(t, "testdata/earlier.compose.yml").Services, volumes: setup.volumes}
	server, stop := startHub(t, earlier.command(t, "nats"))
	makeRoleStores(t, server.ClientURL())
	stop()

	setup.init(t)
	server, _ = startHub(t, setup.command(t, "nats"))
	hub := server.ClientURL()
	var out bytes.Buffer
	stores := append(setup.command(t, "stores"), "--servers="+hub)
	for name, value := range setup.services["stores"].Environment {
		t.Setenv(name, value)
	}
	require.Zero(t, topology.Command(t.Context(), stores[1:], &out, &out), "%s", &out)

	signIn := startSignIn(t, hub, setup.volumes["login-keys"], readCompose(t, "testdata/sign-in.compose.yml").Services["login"].Environment["BROKER_NATS_SERVICES"])

	for _, name := range []string{"role-service", "fanout", "read-service"} {
		require.NoError(t, os.WriteFile(filepath.Join(setup.volumes[name+"-token"], "token"), []byte(signIn.token(t, name)), 0o600))
		ready := setup.run(t, name, hub)
		testwait.Until(t, fmt.Sprintf("%s is ready", name), func() (string, bool) {
			code, said := ready()
			return said, code == http.StatusOK
		})
	}
}
