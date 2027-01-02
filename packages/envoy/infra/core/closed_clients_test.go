package core_test

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const rawValueConstruct = "a raw value other than an integer, a size, true, false or enabled"

func requireUnreadable(t *testing.T, err error, file string, line int, construct string) {
	t.Helper()
	var fault *core.RenderedHubConfigError
	require.ErrorAs(t, err, &fault)
	require.NotContains(t, err.Error(), "max_closed_clients", "an unreadable text names what made it unreadable, not the closed-limit setting")
	require.ErrorContains(t, err, "generated hub configuration is unreadable")
	var refusal *natslayout.ConfRefusal
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, construct, refusal.Construct)
	require.Equal(t, line, refusal.Line)
	require.Equal(t, file, refusal.File)
}

func requireClosedLimit(t *testing.T, err error, limit string) {
	t.Helper()
	var fault *core.RenderedHubConfigError
	require.ErrorAs(t, err, &fault)
	require.EqualError(t, err, "generated hub configuration: max_closed_clients "+limit+"; require 10000")
	var input *core.InputError
	require.False(t, errors.As(err, &input))
}

func TestEveryHubRenderRefusesAnUnsafeClosedLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		text      string
		limit     string
		line      int
		construct string
	}{
		{name: "default", text: "port: 4222\n"},
		{name: "explicit default", text: "max_closed_clients: 10000\n"},
		{name: "case insensitive", text: "MAX_CLOSED_CLIENTS: 10000\n"},
		{name: "too small", text: "max_closed_clients: 9999\n", limit: "9999"},
		{name: "mixed case duplicate refuses unsafe", text: "max_closed_clients: 10000\nMAX_CLOSED_CLIENTS: 9999\n", limit: "9999"},
		{name: "too large", text: "max_closed_clients: 10001\n", limit: "10001"},
		{name: "zero", text: "max_closed_clients: 0\n", limit: "0"},
		{name: "quoted", text: "max_closed_clients: \"10000\"\n", limit: "is not an integer"},
		{name: "array", text: "max_closed_clients: [\n  10000\n]\n", limit: "is not an integer"},
		{name: "comment", text: "# max_closed_clients: 9999\nport: 4222\n"},
		{name: "quoted user text", text: "authorization {users: [{user: \"max_closed_clients: 9999\", password: \"include /private/config $SECRET\"}]}\n"},
		{name: "include without an allowed file", text: "include auth.conf;\n", line: 1, construct: "an include of a file the allowance does not name"},
		{name: "arbitrary include", text: "include /private/config;\n", line: 1, construct: "an include of a file the allowance does not name"},
		{name: "expression", text: "LIMIT: 9999\nmax_closed_clients: $LIMIT\n", line: 2, construct: "a variable reference"},
		{name: "known variable is opaque as a limit", text: "max_closed_clients: $SERVER_NAME\n", line: 1, construct: "a variable reference"},
		{name: "ambient variable", text: "server_name: $UNEXPECTED\n", line: 1, construct: "a variable reference"},
		{name: "a comment after a negative number", text: "ping_max: -1# x \"\ninclude /private/config\n# \"\n", line: 1, construct: "a # or // after other text on its line"},
		{name: "its twin with the comment on a line of its own", text: "ping_max: -1\n# x \"\n# include /private/config\n# \"\n"},
		{name: "a carriage return ending a comment", text: "# x\rmax_closed_clients: 9999\n", line: 1, construct: "a carriage return"},
		{name: "its twin with a line feed", text: "# x\nmax_closed_clients: 9999\n", limit: "9999"},
		{name: "an unquoted string", text: "server_name: hub-0\n", line: 1, construct: rawValueConstruct},
		{name: "its twin quoted", text: "server_name: \"hub-0\"\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := core.RenderedHubConfigRefusal(row.text, nil)
			switch {
			case row.construct != "":
				requireUnreadable(t, err, "", row.line, row.construct)
				require.NotContains(t, err.Error(), "/private/config")
				require.NotContains(t, err.Error(), "$UNEXPECTED")
			case row.limit != "":
				requireClosedLimit(t, err, row.limit)
			default:
				require.NoError(t, err)
			}
		})
	}
	t.Run("an integer nats-server cannot hold", func(t *testing.T) {
		t.Parallel()
		err := core.RenderedHubConfigRefusal("max_closed_clients: 99999999999999999999\n", nil)
		var fault *core.RenderedHubConfigError
		require.ErrorAs(t, err, &fault)
		require.ErrorContains(t, err, "generated hub configuration is unreadable: nats-server's parser refuses it: ")
		require.NotContains(t, err.Error(), "max_closed_clients")
	})
}

func TestClosedLimitNormalizesKeysAsNATSServerDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		key   string
		limit int
	}{
		{"canonical default", "max_closed_clients", 10000},
		{"canonical unsafe", "max_closed_clients", 9999},
		{"Unicode default", "max_closed_clİents", 10000},
		{"Unicode unsafe", "max_closed_clİents", 9999},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			text := fmt.Sprintf("%q: %d\n", row.key, row.limit)
			var options natsserver.Options
			require.NoError(t, options.ProcessConfigString(text))
			require.Equal(t, row.limit, options.MaxClosedClients)
			err := core.RenderedHubConfigRefusal(text, nil)
			if row.limit == 10000 {
				require.NoError(t, err)
			} else {
				requireClosedLimit(t, err, strconv.Itoa(options.MaxClosedClients))
			}
		})
	}
}

func TestHubConfigAllowanceDoesNotShareVariableBindings(t *testing.T) {
	t.Parallel()
	first := core.HubConfigAllowance(nil)
	first.Variables["server_name"] = natslayout.ConfVariable{Name: "OTHER", Value: `"changed"`}
	delete(first.Variables, "cluster.routes")
	require.NoError(t, core.RenderedHubConfigRefusal("server_name: $SERVER_NAME\ncluster {routes: $NATS_ROUTE_URLS}\n", nil))
}

// The closed-limit check reads no file and no process variable, even where a reading of its own
// would take the include or the variable for text: nats-server's own parser, run on each row,
// reads max_closed_clients 9999 from a file or a variable, and the check refuses the text naming
// the construct, never a limit it could only have read from there. Each twin is the same text
// with the construct gone, from which nats-server reads neither, and the check passes it.
func TestTheClosedLimitCheckReadsNoFileAndNoVariable(t *testing.T) {
	// Not parallel: t.Chdir and t.Setenv.
	t.Chdir(t.TempDir())
	require.NoError(t, os.WriteFile("limit.conf", []byte("max_closed_clients: 9999\n"), 0o600))
	t.Setenv("ENVOY_CLOSED_LIMIT_TEST", "9999")
	limitRead := func(t *testing.T, text string) any {
		t.Helper()
		parsed, err := conf.ParseWithChecks(text)
		require.NoError(t, err)
		limit := parsed["max_closed_clients"]
		if token, ok := limit.(interface{ Value() any }); ok {
			return token.Value()
		}
		return limit
	}
	for _, row := range []struct {
		name, text, twin string
		construct        string
	}{
		{"the review's probe", "ping_max: -1# x \"\ninclude limit.conf\n# \"\n", "ping_max: -1\n# x \"\n# include limit.conf\n# \"\n", "a # or // after other text on its line"},
		{"the review's probe with a variable", "ping_max: -1# x \"\nmax_closed_clients: $ENVOY_CLOSED_LIMIT_TEST\n# \"\n", "ping_max: -1\n# x \"\n# max_closed_clients: $ENVOY_CLOSED_LIMIT_TEST\n# \"\n", "a # or // after other text on its line"},
		{"a carriage return ending a comment", "# x\rinclude limit.conf\n", "# x include limit.conf\n", "a carriage return"},
		{"a carriage return before a variable", "# x\rmax_closed_clients: $ENVOY_CLOSED_LIMIT_TEST\n", "# x max_closed_clients: $ENVOY_CLOSED_LIMIT_TEST\n", "a carriage return"},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.Nil(t, limitRead(t, row.twin), "nats-server reads no limit from the twin")
			require.NoError(t, core.RenderedHubConfigRefusal(row.twin, map[string]string{"auth.conf": ""}))
			require.EqualValues(t, 9999, limitRead(t, row.text), "nats-server reads the limit from the file or the variable")
			requireUnreadable(t, core.RenderedHubConfigRefusal(row.text, map[string]string{"auth.conf": ""}), "", 1, row.construct)
		})
	}
}

// The ConfigMap's auth.conf is the only include the check resolves, at the top level, and the
// chart's three route and server-name references the only variables, each at its own key. The
// route stages appear as the bundled chart writes them (nats.formatConfig quotes every string);
// each has a twin in the unquoted form no render or chart writes, which is refused naming it.
func TestClosedLimitIncludesAndRouteVariablesStayInMemory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		nats      string
		auth      string
		limit     string
		file      string
		line      int
		construct string
	}{
		{name: "include", nats: "server_name: $SERVER_NAME\ninclude auth.conf;\n", auth: "authorization {users: []}\n"},
		{name: "env route stage", nats: "{\n  include auth.conf;\n  \"cluster\": {\n    \"name\": \"envoy-nats\",\n    \"no_advertise\": true,\n    \"port\": 6222,\n    \"routes\": [\n      \"nats://hub-0:6222\",\n      \"nats://hub-1:6222\"\n    ]\n  },\n  \"server_name\": $SERVER_NAME\n}\n"},
		{name: "env route stage with unquoted route URLs", nats: "server_name: $SERVER_NAME\ncluster {routes: [nats://hub-0:6222,nats://hub-1:6222]}\ninclude auth.conf;\n", line: 2, construct: rawValueConstruct},
		{name: "routes stage", nats: "server_name: $SERVER_NAME\ncluster {routes: $NATS_ROUTE_URLS}\ninclude auth.conf;\n"},
		{name: "authorization stage", nats: "{\n  include auth.conf;\n  \"cluster\": {\n    \"authorization\": {\n      \"password\": $NATS_ROUTE_PASSWORD,\n      \"user\": \"route\"\n    },\n    \"routes\": $NATS_ROUTE_URLS\n  },\n  \"server_name\": $SERVER_NAME\n}\n"},
		{name: "authorization stage with an unquoted user", nats: "server_name: $SERVER_NAME\ncluster {routes: $NATS_ROUTE_URLS, authorization {user: route, password: $NATS_ROUTE_PASSWORD}}\ninclude auth.conf;\n", line: 2, construct: rawValueConstruct},
		{name: "included unsafe", nats: "include auth.conf;\n", auth: "max_closed_clients: 9999\n", limit: "9999"},
		{name: "main overrides include", nats: "include auth.conf;\nmax_closed_clients: 9999\n", auth: "max_closed_clients: 10000\n", limit: "9999"},
		{name: "include overrides main", nats: "max_closed_clients: 9999\ninclude auth.conf;\n", auth: "max_closed_clients: 10000\n"},
		{name: "unsafe final include", nats: "max_closed_clients: 10000\ninclude auth.conf;\n", auth: "max_closed_clients: 9999\n", limit: "9999"},
		{name: "empty include", nats: "include auth.conf;\n"},
		{name: "helm wrapped authorization stage", nats: "{\n  include auth.conf;\n  \"cluster\": {\n    \"authorization\": {\n      \"password\": $NATS_ROUTE_PASSWORD,\n      \"user\": \"route\"\n    },\n    \"name\": \"envoy-nats\",\n    \"no_advertise\": true,\n    \"port\": 6222,\n    \"routes\": $NATS_ROUTE_URLS\n  },\n  \"http_port\": 8222,\n  \"jetstream\": {\n    \"max_file_store\": 9Gi,\n    \"max_memory_store\": 0,\n    \"store_dir\": \"/data\"\n  },\n  \"port\": 4222,\n  \"server_name\": $SERVER_NAME\n}\n", auth: "authorization {\n  users: []\n  timeout: 2\n}\n"},
		{name: "helm wrapped unsafe nats.conf", nats: "{\n  include auth.conf;\n  \"max_closed_clients\": 9999,\n  \"server_name\": $SERVER_NAME\n}\n", auth: "authorization {\n  users: []\n}\n", limit: "9999"},
		{name: "helm wrapped unsafe auth.conf", nats: "{\n  include auth.conf;\n  \"server_name\": $SERVER_NAME\n}\n", auth: "authorization {\n  users: []\n}\nmax_closed_clients: 9999\n", limit: "9999"},
		{name: "nested include", nats: "include auth.conf;\n", auth: "include auth.conf;\n", file: "auth.conf", line: 1, construct: "an include of a file the allowance does not name"},
		{name: "unsupported include", nats: "include other.conf;\n", line: 1, construct: "an include of a file the allowance does not name"},
		{name: "unsupported reference", nats: "cluster {routes: $OTHER_ROUTES}\ninclude auth.conf;\n", line: 1, construct: "a variable reference"},
		{name: "a key that shadows a bound variable", nats: "include auth.conf;\nserver_name: $SERVER_NAME\n", auth: "SERVER_NAME: \"hub-0\"\n", file: "auth.conf", line: 1, construct: "a key spelled as a bound variable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := core.RenderedHubConfigRefusal(row.nats, map[string]string{"auth.conf": row.auth})
			switch {
			case row.construct != "":
				requireUnreadable(t, err, row.file, row.line, row.construct)
			case row.limit != "":
				requireClosedLimit(t, err, row.limit)
			default:
				require.NoError(t, err)
			}
		})
	}
}
