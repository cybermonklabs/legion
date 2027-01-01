package census

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

func readersCommand(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, problems bytes.Buffer
	code = Command(t.Context(), append([]string{"readers"}, args...), &out, &problems)
	return code, out.String(), problems.String()
}

func serverFlags(hub *testnats.Cluster) []string {
	var flags []string
	for i, member := range hub.Servers {
		flags = append(flags, "--server", hub.Name(i)+"="+member.MonitorURL())
	}
	return flags
}

func createDirectReader(t *testing.T, nc *nats.Conn, name, deliver string) {
	t.Helper()
	_, err := nc.SubscribeSync(deliver)
	require.NoError(t, err)
	testnats.CreateConsumerOn(t, nc, "ORDERS", server.ConsumerConfig{Name: name, DeliverSubject: deliver, Direct: true})
}

func TestTheReadersCommandNamesEachReaderOfALiveHubAndExitsZero(t *testing.T) {
	t.Parallel()
	hub := testnats.StartCluster(t, 3)
	nc := testnats.Connect(t, hub.URL())
	t.Cleanup(nc.Close)
	for _, config := range []nats.StreamConfig{
		{Name: "ORDERS", Subjects: []string{"orders.>"}, Storage: nats.MemoryStorage, Replicas: 3},
		{Name: "AUDIT", Subjects: []string{"audit.*"}, Storage: nats.MemoryStorage, Replicas: 3},
	} {
		testnats.CreateStreamOn(t, nc, config)
	}

	servers := serverFlags(hub)
	code, stdout, stderr := readersCommand(t, servers...)
	require.Zero(t, code, stderr)
	require.Empty(t, stderr)
	require.Equal(t, 3, strings.Count(stdout, "answered: server "), stdout)
	require.NotContains(t, stdout, "\nfound, ")
	require.Contains(t, stdout, "total: 0 found, 0 now and 0 only after the deploy\n")

	createDirectReader(t, nc, "tap", "audit.in")
	createDirectReader(t, nc, "early", "notifications.agent.reader")
	createDirectReader(t, nc, "measured", "envoy-measure.reader")
	code, stdout, stderr = readersCommand(t, servers...)
	require.Zero(t, code, stderr)
	require.Contains(t, stdout, "total: 2 found, 1 now and 1 only after the deploy\n", "a hub without the notification stream has no store that takes what the consumer early delivers")

	testnats.CreateStreamOn(t, nc, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.example.>"}, Storage: nats.MemoryStorage, Replicas: 3})
	code, stdout, stderr = readersCommand(t, servers...)
	require.Zero(t, code, stderr)
	require.Empty(t, stderr)
	for _, line := range []string{
		`found, now: account "$G", store "AUDIT" takes "audit.in", where the direct consumer "tap" of stream "ORDERS" delivers; seen on server "n`,
		fmt.Sprintf(`found, only after the deploy: account "$G", store %q takes "notifications.agent.reader", where the direct consumer "early" of stream "ORDERS" delivers; seen on server "n`, bus.Stream),
		`found, only after the deploy: account "$G", store "ENVOY_MEASURE" takes "envoy-measure.reader", where the direct consumer "measured" of stream "ORDERS" delivers; seen on server "n`,
		"total: 3 found, 1 now and 2 only after the deploy\n",
	} {
		require.Contains(t, stdout, line)
	}

	hub.Servers[1].Stop(t)
	code, stdout, stderr = readersCommand(t, servers...)
	require.Equal(t, 1, code)
	require.Empty(t, stdout)
	require.Contains(t, stderr, fmt.Sprintf("%q did not answer /healthz", hub.Name(1)))
	require.Contains(t, stderr, "the reading is not complete, so it says nothing of the consumers")
}

func TestTheReadersCommandTakesNoAnswerButTheServersOwn(t *testing.T) {
	t.Parallel()
	whole, err := json.Marshal(server.JSInfo{ID: "ID-n-0"})
	require.NoError(t, err)
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(whole) }))
	t.Cleanup(good.Close)
	code, stdout, stderr := readersCommand(t, "--server", "n-0="+good.URL)
	require.Zero(t, code, stderr)
	require.Equal(t, "answered: server \"n-0\", id \"ID-n-0\"\ntotal: 0 found, 0 now and 0 only after the deploy\n", stdout)

	for name, row := range map[string]struct {
		answer http.HandlerFunc
		says   string
	}{
		"a refusal": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write(whole)
		}, `"n-0" answered /jsz with the status 503`},
		"a redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, good.URL+"/jsz", http.StatusFound)
		}, `"n-0" answered /jsz with the status 302`},
		"a short body": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(len(whole)+1))
			_, _ = w.Write(whole)
		}, `"n-0" did not answer /jsz`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/jsz" {
					row.answer(w, r)
				}
			}))
			t.Cleanup(bad.Close)
			code, stdout, stderr := readersCommand(t, "--server", "n-0="+bad.URL)
			require.Equal(t, 1, code)
			require.Empty(t, stdout)
			require.Contains(t, stderr, row.says)
		})
	}

	t.Run("one server under two names", func(t *testing.T) {
		t.Parallel()
		code, stdout, stderr := readersCommand(t, "--server", "n-0="+good.URL, "--server", "n-1="+good.URL)
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Contains(t, stderr, `"n-0" and "n-1" are one server`)
	})

	t.Run("an output that cannot be written", func(t *testing.T) {
		t.Parallel()
		var stderr bytes.Buffer
		require.Equal(t, 1, Command(t.Context(), []string{"readers", "--server", "n-0=" + good.URL}, censusBrokenWriter{}, &stderr))
		require.Contains(t, stderr.String(), "could not write stdout")
	})
}

func TestTheReadersCommandRefusesArgumentsItCannotUse(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil,
		{"--server"},
		{"--server", "http://n-0:8222"},
		{"--server", "n-0"},
		{"--server", "=http://n-0:8222"},
		{"--server", "n-0=n-0:8222"},
		{"--server", "n-0=nats://n-0:4222"},
		{"--server", "n-0=http://:8222"},
		{"--server", "n-0=http://n-0:8222/jsz"},
		{"--server", "n-0=http://n-0:8222?acc=A"},
		{"--server", "n-0=http://user:canary@n-0:8222"},
		{"--server", "n-0=http://n-0:8222", "more"},
		{"--other"},
	} {
		code, stdout, stderr := readersCommand(t, args...)
		require.Equal(t, 2, code, "%q", args)
		require.Empty(t, stdout, "%q", args)
		require.Contains(t, stderr, "usage: envoy-infra census readers", "%q", args)
		require.NotContains(t, stderr, "canary")
	}
	code, stdout, stderr := readersCommand(t, "--help")
	require.Zero(t, code)
	require.Empty(t, stdout)
	require.Equal(t, readersUsage, stderr)
}
