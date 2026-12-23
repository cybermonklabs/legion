package core_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

func TestEveryHubRenderRefusesAnUnsafeClosedLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		text    string
		refusal string
	}{
		{"default", "port: 4222\n", ""},
		{"explicit default", "max_closed_clients: 10000\n", ""},
		{"case insensitive", "MAX_CLOSED_CLIENTS: 10000\n", ""},
		{"too small", "max_closed_clients: 9999\n", "9999"},
		{"mixed case duplicate refuses unsafe", "max_closed_clients: 10000\nMAX_CLOSED_CLIENTS: 9999\n", "9999"},
		{"include without map", "include auth.conf;\n", "unreadable"},
		{"too large", "max_closed_clients: 10001\n", "10001"},
		{"zero", "max_closed_clients: 0\n", "0"},
		{"quoted", "max_closed_clients: \"10000\"\n", "unreadable"},
		{"expression", "LIMIT: 9999\nmax_closed_clients: $LIMIT\n", "unreadable"},
		{"known variable is opaque as a limit", "max_closed_clients: $SERVER_NAME\n", "unreadable"},
		{"unreadable", "max_closed_clients: [10000]\n", "unreadable"},
		{"comment", "# max_closed_clients: 9999\nport: 4222\n", ""},
		{"quoted user text", "authorization {users: [{user: \"max_closed_clients: 9999\", password: \"include /private/config $SECRET\"}]}\n", ""},
		{"arbitrary include", "include /private/config;\n", "unreadable"},
		{"ambient variable", "server_name: $UNEXPECTED\n", "unreadable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := core.RenderedHubConfigRefusal(row.text, nil)
			if row.refusal == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, "max_closed_clients")
			require.ErrorContains(t, err, row.refusal)
			var fault *core.RenderedHubConfigError
			require.ErrorAs(t, err, &fault)
			var input *core.InputError
			require.False(t, errors.As(err, &input))
			require.NotContains(t, err.Error(), "/private/config")
			require.NotContains(t, err.Error(), "$UNEXPECTED")
		})
	}
}

func TestClosedLimitIncludesAndRouteVariablesStayInMemory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		nats    string
		auth    string
		refusal string
	}{
		{"include", "server_name: $SERVER_NAME\ninclude auth.conf;\n", "authorization {users: []}\n", ""},
		{"env route stage", "server_name: $SERVER_NAME\ncluster {routes: [nats://hub-0:6222,nats://hub-1:6222]}\ninclude auth.conf;\n", "", ""},
		{"routes stage", "server_name: $SERVER_NAME\ncluster {routes: $NATS_ROUTE_URLS}\ninclude auth.conf;\n", "", ""},
		{"authorization stage", "server_name: $SERVER_NAME\ncluster {routes: $NATS_ROUTE_URLS, authorization {user: route, password: $NATS_ROUTE_PASSWORD}}\ninclude auth.conf;\n", "", ""},
		{"included unsafe", "include auth.conf;\n", "max_closed_clients: 9999\n", "9999"},
		{"main overrides include", "include auth.conf;\nmax_closed_clients: 9999\n", "max_closed_clients: 10000\n", "9999"},
		{"include overrides main", "max_closed_clients: 9999\ninclude auth.conf;\n", "max_closed_clients: 10000\n", ""},
		{"unsafe final include", "max_closed_clients: 10000\ninclude auth.conf;\n", "max_closed_clients: 9999\n", "9999"},
		{"missing include", "include auth.conf;\n", "", ""},
		{"helm wrapped authorization stage", "{\n  include auth.conf;\n  \"cluster\": {\n    \"authorization\": {\n      \"password\": $NATS_ROUTE_PASSWORD,\n      \"user\": \"route\"\n    },\n    \"name\": \"envoy-nats\",\n    \"no_advertise\": true,\n    \"port\": 6222,\n    \"routes\": $NATS_ROUTE_URLS\n  },\n  \"http_port\": 8222,\n  \"jetstream\": {\n    \"max_file_store\": 9Gi,\n    \"max_memory_store\": 0,\n    \"store_dir\": \"/data\"\n  },\n  \"port\": 4222,\n  \"server_name\": $SERVER_NAME\n}\n", "authorization {\n  users: []\n  timeout: 2\n}\n", ""},
		{"helm wrapped unsafe nats.conf", "{\n  include auth.conf;\n  \"max_closed_clients\": 9999,\n  \"server_name\": $SERVER_NAME\n}\n", "authorization {\n  users: []\n}\n", "9999"},
		{"helm wrapped unsafe auth.conf", "{\n  include auth.conf;\n  \"server_name\": $SERVER_NAME\n}\n", "authorization {\n  users: []\n}\nmax_closed_clients: 9999\n", "9999"},
		{"nested include", "include auth.conf;\n", "include auth.conf;\n", "unreadable"},
		{"unsupported include", "include other.conf;\n", "", "unreadable"},
		{"unsupported reference", "cluster {routes: $OTHER_ROUTES}\ninclude auth.conf;\n", "", "unreadable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := core.RenderedHubConfigRefusal(row.nats, map[string]string{"auth.conf": row.auth})
			if row.refusal == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, row.refusal)
			}
		})
	}
}
