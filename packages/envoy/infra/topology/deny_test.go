//go:build unix

package topology_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/staticcensus"
	"github.com/sjawhar/envoy/topology"
)

// notificationFamilies are the protected families a create of ENVOY_NOTIFICATIONS captures: each
// of its added captures but the two keyed lanes, which no create carries.
var notificationFamilies = []string{
	"private.*.notifications.legion.*.wake",
	"notifications.envoy.agentinput.cut",
	"notifications.envoy.context.>",
	"notifications.envoy.retire.*",
	"notifications.envoy.fanout.owner.>",
	"notifications.envoy.authority.>",
	"notifications.envoy.deadletter.*.*",
	"notifications.envoy.deadletter.r.*.*",
	"notifications.envoy.catchup.visibility",
	"notifications.envoy.catchup.witness",
	"notifications.envoy.hold.barrier",
	"notifications.envoy.mark.owner.>",
	"notifications.envoy.ownerwake.>",
}

const topologyKey = "UTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTT"

func denyFixture() command.Fixture {
	fixture := command.Fixture{
		Builders: map[string]natsgrant.Permissions{"Topology": natsgrant.Topology()},
		ConfigMaps: map[string]*command.FakeRecord{
			"envoy/envoy-topology-report": {},
			"envoy/envoy-nats-config": {Data: map[string]string{"auth.conf": "authorization {\n  users: [\n    # topology\n    {\"nkey\": \"" + topologyKey +
				"\", \"permissions\": {\"publish\": {\"allow\": [\"$JS.API.>\"]}, \"subscribe\": {\"allow\": [\"_INBOX.>\"]}}}\n  ]\n}\n"}},
		},
	}
	for _, family := range command.GatedFamilies {
		fixture.Families = append(fixture.Families, staticcensus.Family{Capture: family, Writers: []string{"kind:fixture-writer"}})
	}
	return fixture
}

func denyInput(t *testing.T, hold string) {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_HOLD", hold)
	t.Setenv("ENVOY_TOPOLOGY_REPORT", "envoy/envoy-topology-report")
	t.Setenv("ENVOY_TOPOLOGY_AUTH_CONF", "envoy/envoy-nats-config")
	t.Setenv("ENVOY_TOPOLOGY_ACCOUNTS_BLOCK", "none")
}

func waitingFor(families string) string {
	return "waiting for the auth service: this release cannot read that it denies " + families
}

func familyLines(format string, families []string) []string {
	formatted := make([]string, len(families))
	for i, family := range families {
		formatted[i] = strings.ReplaceAll(format, "<family>", family)
	}
	return formatted
}

// Under the hold, before the stack's cut, apply makes nothing of ENVOY_NOTIFICATIONS, which the hub
// lacks, while its create captures protected families: it prints the stream owed to the auth
// service, naming each family, and its declared consumer owed to the topology Job, exits 0, and
// records the absent stream refused. It does so whatever deny-check finds: with no fault to find,
// under the release's empty family table, and with an input unset that deny-check refuses, and it
// reads neither the static users nor the layout's record. The breaks it catches are a protected
// capture made, a wait that exits 1 or is recorded as passed, and a judgment of deny-check's that
// changes apply.
func applyWithholdsProtectedCaptures(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	empty := denyFixture()
	empty.Families, empty.Builders = nil, nil
	for _, row := range []struct {
		name    string
		fixture command.Fixture
		unset   string
	}{
		{"no fault to find", denyFixture(), ""},
		{"the release's empty family table", empty, ""},
		{"an unset layout input", denyFixture(), "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK"},
	} {
		t.Run(row.name, func(t *testing.T) {
			denyInput(t, "reserved")
			if row.unset != "" {
				unsetenv(t, row.unset)
			}
			var stdout, stderr bytes.Buffer
			code := row.fixture.Command(testwait.Context(t), h.args("apply", fixtureMsgSizeArgs()...), &stdout, &stderr)
			require.Equal(t, 0, code, stderr.String())
			require.Equal(t, []string{"envoy-infra topology apply: stream ENVOY_NOTIFICATIONS is missing: the row is reserved, and its first creation waits for the deny read to admit its captures"}, lines(stderr.String()))
			_, there := h.streamOf(t, topology.Stream)
			require.False(t, there, "apply made ENVOY_NOTIFICATIONS with its protected captures")
			require.Contains(t, stdout.String(), "left stream ENVOY_NOTIFICATIONS unmade: "+waitingFor(strings.Join(notificationFamilies, ", ")))
			require.Contains(t, lines(stdout.String()), "left consumer clickhouse-notifications on stream ENVOY_NOTIFICATIONS unmade: its stream waits for its admission, and only the topology Job makes this consumer, once it makes the stream")
			read := readRecordOf(t, row.fixture.ConfigMaps["envoy/envoy-topology-report"])
			require.Equal(t, "refused", read.result)
			require.Equal(t, []map[string]string{{"store": "ENVOY_NOTIFICATIONS", "consumer": "", "field": "", "hub": "absent", "row": "declared"}}, read.refused)
			require.Equal(t, []map[string]string{
				{"store": "ENVOY_NOTIFICATIONS", "reason": "waiting for the auth service"},
				{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "reason": "topology job"},
			}, slices.DeleteFunc(read.owed, func(owed map[string]string) bool { return owed["store"] != topology.Stream || owed["field"] != "" }))
			require.Zero(t, row.fixture.ConfigMaps["envoy/envoy-nats-config"].Reads, "apply read the static users")
		})
	}
}

// deny-check reads what the topology Job's run would add and looks for a fault in each protected
// family it covers, without a write: it names each family with none as not judged, waiting for the
// auth service, and exits 0, under the release's empty family table too; a static user that can
// publish on one family refuses that family alone and exits 1; a row planted in the release's table
// is the one ReleasedFamilies returns and the one the command's own deny-check judges by; and an
// unset layout input refuses. Given the fixture max_msg_size, it names the families an apply given
// the same fixture withholds. A stream the hub holds without one of its captures adds that capture
// under off, and nothing under the hold, whatever the input. A pod input under which apply exits
// without acting adds nothing. The breaks it catches are a fault that exits 0, a wait that exits 1,
// a read of what the run adds that misses an update's capture, a deny-check that reads the rows
// other than its apply, and a ReleasedFamilies or a command default that holds a table of its own.
func denyCheckJudgesEachFamilyTheRunWouldCapture(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	denyInput(t, "reserved")
	watch := h.watchWrites(t)
	check := func(t *testing.T, run func(args []string, stdout, stderr *bytes.Buffer) int) (int, []string, []string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(h.args("deny-check", fixtureMsgSizeArgs()...), &stdout, &stderr)
		return code, lines(stdout.String()), lines(stderr.String())
	}
	fixture := func(args []string, stdout, stderr *bytes.Buffer) int {
		return denyFixture().Command(testwait.Context(t), args, stdout, stderr)
	}
	released := func(args []string, stdout, stderr *bytes.Buffer) int {
		return command.Command(testwait.Context(t), args, stdout, stderr)
	}
	waiting := familyLines("family <family> of stream ENVOY_NOTIFICATIONS: not judged: "+waitingFor("<family>"), notificationFamilies)

	code, stdout, stderr := check(t, fixture)
	require.Equal(t, 0, code, stderr)
	require.Equal(t, waiting, stdout)
	require.Empty(t, stderr)

	t.Run("a static user that can publish on one family", func(t *testing.T) {
		faulty := denyFixture()
		authConf := faulty.ConfigMaps["envoy/envoy-nats-config"].Data
		authConf["auth.conf"] = strings.Replace(authConf["auth.conf"], "$JS.API.>", "notifications.envoy.hold.barrier", 1)
		code, stdout, stderr := check(t, func(args []string, stdout, stderr *bytes.Buffer) int {
			return faulty.Command(testwait.Context(t), args, stdout, stderr)
		})
		require.Equal(t, 1, code)
		require.Equal(t, slices.DeleteFunc(slices.Clone(waiting), func(line string) bool { return strings.Contains(line, "hold.barrier") }), stdout)
		require.Equal(t, []string{"envoy-infra topology deny-check: family notifications.envoy.hold.barrier of stream ENVOY_NOTIFICATIONS refused: " +
			"the static user topology, no writer of notifications.envoy.hold.barrier, can publish on it"}, stderr)
	})
	t.Run("the release's empty family table", func(t *testing.T) {
		code, stdout, stderr := check(t, released)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, waiting, stdout)
		require.Empty(t, stderr)
	})
	t.Run("a row planted in the release's table, which ReleasedFamilies and the command's deny-check both read", func(t *testing.T) {
		planted := []staticcensus.Family{{Capture: "notifications.envoy.hold.barrier", Writers: []string{"kind:planted"}}}
		command.PlantReleasedFamilies(t, planted, map[string]natsgrant.Permissions{"Planted": {Publish: []string{"notifications.agent.>"}}})
		require.Equal(t, planted, staticcensus.ReleasedFamilies())
		unsetenv(t, "ENVOY_TOPOLOGY_AUTH_CONF")
		code, stdout, stderr := check(t, released)
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		const unread = "ENVOY_TOPOLOGY_AUTH_CONF is unset, so the hub's static users are not read"
		want := make([]string, len(notificationFamilies))
		for i, family := range notificationFamilies {
			want[i] = "envoy-infra topology deny-check: family " + family + " of stream ENVOY_NOTIFICATIONS refused: " + unread
			if family != planted[0].Capture {
				want[i] += "; no row of the release's family table covers it"
			}
		}
		require.Equal(t, want, stderr)
	})
	t.Run("neither the digest nor the no-block value", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK")
		code, stdout, stderr := check(t, fixture)
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Equal(t, familyLines("envoy-infra topology deny-check: family <family> of stream ENVOY_NOTIFICATIONS refused: "+
			"the layout gate refuses: ENVOY_TOPOLOGY_ACCOUNTS_BLOCK is unset, so the run enables no capture", notificationFamilies), stderr)
	})
	t.Run("a pod input under which apply exits without acting", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_CUT_STATE")
		code, stdout, stderr := check(t, released)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"the topology Job exits without acting, so the run adds no capture: the pod input passes no switch value, stand-up value or cut state, so its render predates them"}, stdout)
		require.Empty(t, stderr)
	})
	require.Empty(t, watch.take(t), "deny-check sent a write")

	t.Run("the families a fixture apply withholds", func(t *testing.T) {
		var applied, stderr bytes.Buffer
		require.Equal(t, 0, denyFixture().Command(testwait.Context(t), h.args("apply", fixtureMsgSizeArgs()...), &applied, &stderr), stderr.String())
		var withheld []string
		for _, line := range lines(applied.String()) {
			if rest, ok := strings.CutPrefix(line, "left stream ENVOY_NOTIFICATIONS unmade: "+waitingFor("")); ok {
				families, _, _ := strings.Cut(rest, ": ")
				withheld = strings.Split(families, ", ")
			}
		}
		require.NotEmpty(t, withheld, applied.String())
		code, stdout, _ := check(t, fixture)
		require.Equal(t, 0, code)
		judged := make([]string, 0, len(stdout))
		for _, line := range stdout {
			family, _, _ := strings.Cut(strings.TrimPrefix(line, "family "), " of stream ENVOY_NOTIFICATIONS: not judged")
			judged = append(judged, family)
		}
		require.Equal(t, withheld, judged, "deny-check given the fixture names the families the fixture apply withholds")
	})

	h.makeReserved(t, rowOf(t, topology.Stream))
	h.update(t, topology.Stream, func(config *nats.StreamConfig) {
		config.Subjects = slices.DeleteFunc(config.Subjects, func(subject string) bool { return subject == "notifications.envoy.hold.barrier" })
	})
	watch.take(t)
	t.Run("a stream the hub holds without a capture, under the hold", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK")
		code, stdout, stderr := check(t, released)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"the run adds no capture of a protected family"}, stdout)
		require.Empty(t, stderr)
	})
	t.Run("a stream the hub holds without a capture, under off", func(t *testing.T) {
		t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
		code, stdout, stderr := check(t, fixture)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"family notifications.envoy.hold.barrier of stream ENVOY_NOTIFICATIONS: not judged: " + waitingFor("notifications.envoy.hold.barrier")}, stdout)
		require.Empty(t, stderr)
	})
	require.Empty(t, watch.take(t), "deny-check sent a write")
}
