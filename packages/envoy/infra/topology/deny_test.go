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
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

// notificationFamilies are the protected families a create of ENVOY_NOTIFICATIONS captures: each
// of its added captures but the two keyed lanes, which no create carries, in the order of
// natsgrant.ProtectedFamilies.
var notificationFamilies = []string{
	"notifications.envoy.agentinput.cut",
	"notifications.envoy.deadletter.*.*",
}

const (
	topologyKey = command.UserA
	otherKey    = command.UserB
)

func denyFixture(users ...string) command.Fixture {
	users = append(users, command.GrantedUser("topology", topologyKey, natsgrant.Topology()))
	return command.Fixture{ConfigMaps: map[string]*command.FakeRecord{
		"envoy/envoy-topology-report": {},
		"envoy/envoy-nats-config":     {Data: map[string]string{"auth.conf": command.AuthConfOf(users...)}},
	}}
}

const agentInputCut = "notifications.envoy.agentinput.cut"

func cutPublisher() string {
	return command.GrantedUser("edge-b", otherKey, natsgrant.Permissions{Publish: []string{agentInputCut}})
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

// Under the hold, an apply that may make ENVOY_NOTIFICATIONS, which the hub lacks, makes it without the
// protected families of its row, and its declared consumer: it prints each family as owed to the auth
// service, exits 0, and records them owed and nothing refused. It does so whatever deny-check finds: with
// no fault to find, with a static user that deny-check refuses, and with an input unset that it refuses,
// and it reads neither the static users nor the layout's record. The breaks it catches are a protected
// capture made, a hub that gets no message log at all while a family waits, and a judgment of
// deny-check's that changes apply.
func applyWithholdsProtectedCaptures(t *testing.T, h *commandHub) {
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	config := rowOf(t, topology.Stream).CreateConfig()
	open := slices.DeleteFunc(config.Subjects, func(subject string) bool { return slices.Contains(notificationFamilies, subject) })
	for _, row := range []struct {
		name    string
		fixture command.Fixture
		unset   string
	}{
		{"no fault to find", denyFixture(), ""},
		{"a static user that can publish on one family", denyFixture(cutPublisher()), ""},
		{"an unset layout input", denyFixture(), "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.delete(t, topology.Stream)
			denyInput(t, "reserved")
			if row.unset != "" {
				unsetenv(t, row.unset)
			}
			var stdout, stderr bytes.Buffer
			code := row.fixture.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr)
			require.Equal(t, 0, code, stderr.String())
			require.Empty(t, stderr.String())
			made, there := h.streamOf(t, topology.Stream)
			require.True(t, there, "apply made no ENVOY_NOTIFICATIONS")
			require.ElementsMatch(t, open, made.Subjects)
			require.Contains(t, lines(stdout.String()), "made stream ENVOY_NOTIFICATIONS")
			require.Contains(t, lines(stdout.String()), "made consumer clickhouse-notifications on stream ENVOY_NOTIFICATIONS")
			require.ElementsMatch(t, notificationFamilies, withheldBy(stdout.String()))
			read := readRecordOf(t, row.fixture.ConfigMaps["envoy/envoy-topology-report"])
			require.Equal(t, "passed", read.result)
			require.Empty(t, read.refused)
			require.ElementsMatch(t, []map[string]string{
				{"store": "ENVOY_NOTIFICATIONS", "field": "subjects", "reason": "waiting for the auth service"},
				{"store": "ENVOY_NOTIFICATIONS", "field": "subjects", "reason": "lane key"},
			}, slices.DeleteFunc(read.owed, func(owed map[string]string) bool { return owed["store"] != topology.Stream }))
			require.Zero(t, row.fixture.ConfigMaps["envoy/envoy-nats-config"].Reads, "apply read the static users")
		})
	}
}

// withheldBy is the families of ENVOY_NOTIFICATIONS that an apply's output names as owed to the auth
// service.
func withheldBy(stdout string) []string {
	var families []string
	for _, line := range lines(stdout) {
		rest, ok := strings.CutPrefix(line, "left stream ENVOY_NOTIFICATIONS: subjects is absent, declared ")
		if !ok {
			continue
		}
		subject, why, _ := strings.Cut(rest, ": owed, ")
		if family := strings.Trim(subject, `"`); why == waitingFor(family) {
			families = append(families, family)
		}
	}
	return families
}

// deny-check reads what the topology Job's run would add and looks for a fault in each protected
// family it covers, without a write: it names each family with none as not judged, waiting for the
// auth service, and exits 0; a static user that can publish on one family refuses that family alone
// and exits 1; a hub's listener that lacks the families' denies is refused by name on each family
// its grant reaches, and on none with them; and an unset layout input refuses. It names the
// families an apply withholds, for a stream that a create word names as for one that create makes, and
// none for a stream that the run may not make. A stream the hub holds without one of its captures adds that capture
// under off, and nothing under the hold, whatever the input. The breaks it catches are a fault that exits 0, a wait that exits 1,
// a read of what the run adds that misses an update's capture, a deny-check that reads the rows
// other than its apply, and one that judges by none of the release's rows.
func denyCheckJudgesEachFamilyTheRunWouldCapture(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	denyInput(t, "reserved")
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	watch := h.watchWrites(t)
	check := func(t *testing.T, fixture command.Fixture) (int, []string, []string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := fixture.Command(testwait.Context(t), h.args("deny-check"), &stdout, &stderr)
		return code, lines(stdout.String()), lines(stderr.String())
	}
	waiting := familyLines("family <family> of stream ENVOY_NOTIFICATIONS: not judged: "+waitingFor("<family>"), notificationFamilies)
	const refused = "envoy-infra topology deny-check: family <family> of stream ENVOY_NOTIFICATIONS refused: "

	code, stdout, stderr := check(t, denyFixture())
	require.Equal(t, 0, code, stderr)
	require.Equal(t, waiting, stdout)
	require.Empty(t, stderr)

	t.Run("a static user that can publish on one family", func(t *testing.T) {
		code, stdout, stderr := check(t, denyFixture(cutPublisher()))
		require.Equal(t, 1, code)
		require.Equal(t, slices.DeleteFunc(slices.Clone(waiting), func(line string) bool { return strings.Contains(line, agentInputCut) }), stdout)
		require.Equal(t, familyLines(refused+"the static user edge-b, no writer of <family>, can publish on it", []string{agentInputCut}), stderr)
	})
	undenied := natsgrant.Listener("example-host", natslayout.StoreAccountWords())
	t.Run("a hub's listener without the families' denies", func(t *testing.T) {
		code, stdout, stderr := check(t, denyFixture(command.GrantedUser("gke", otherKey, undenied)))
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Equal(t, familyLines(refused+"the static user gke, no writer of <family>, can publish on it", notificationFamilies), stderr)
	})
	t.Run("that listener with them", func(t *testing.T) {
		code, stdout, stderr := check(t, denyFixture(command.GrantedUser("gke", otherKey, natsgrant.FamilyDeny(undenied, natsgrant.FamilyGrantListener))))
		require.Equal(t, 0, code, stderr)
		require.Equal(t, waiting, stdout)
		require.Empty(t, stderr)
	})
	t.Run("neither the digest nor the no-block value", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK")
		code, stdout, stderr := check(t, denyFixture())
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Equal(t, familyLines(refused+"the layout gate refuses: ENVOY_TOPOLOGY_ACCOUNTS_BLOCK is unset, so the run enables no capture", notificationFamilies), stderr)
	})
	t.Run("a create word that names the stream", func(t *testing.T) {
		t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create:ENVOY_NOTIFICATIONS")
		code, stdout, stderr := check(t, denyFixture())
		require.Equal(t, 0, code, stderr)
		require.Equal(t, waiting, stdout)
	})
	t.Run("a stream that the run may not make", func(t *testing.T) {
		unsetenv(t, "ENVOY_COPIED_BUCKET_REPAIR")
		code, stdout, stderr := check(t, denyFixture(cutPublisher()))
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"the run adds no capture of a protected family"}, stdout)
	})
	require.Empty(t, watch.take(t), "deny-check sent a write")

	t.Run("the families an apply withholds", func(t *testing.T) {
		var applied, stderr bytes.Buffer
		require.Equal(t, 0, denyFixture().Command(testwait.Context(t), h.args("apply"), &applied, &stderr), stderr.String())
		withheld := withheldBy(applied.String())
		require.NotEmpty(t, withheld, applied.String())
		h.delete(t, topology.Stream)
		code, stdout, _ := check(t, denyFixture())
		require.Equal(t, 0, code)
		judged := make([]string, 0, len(stdout))
		for _, line := range stdout {
			family, _, _ := strings.Cut(strings.TrimPrefix(line, "family "), " of stream ENVOY_NOTIFICATIONS: not judged")
			judged = append(judged, family)
		}
		require.ElementsMatch(t, withheld, judged, "deny-check names the families the apply withholds")
	})

	h.makeReserved(t, rowOf(t, topology.Stream))
	h.update(t, topology.Stream, func(config *nats.StreamConfig) {
		config.Subjects = slices.DeleteFunc(config.Subjects, func(subject string) bool { return subject == agentInputCut })
	})
	watch.take(t)
	t.Run("a stream the hub holds without a capture, under the hold", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK")
		code, stdout, stderr := check(t, denyFixture())
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"the run adds no capture of a protected family"}, stdout)
		require.Empty(t, stderr)
	})
	t.Run("a stream the hub holds without a capture, under off", func(t *testing.T) {
		t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
		code, stdout, stderr := check(t, denyFixture())
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"family " + agentInputCut + " of stream ENVOY_NOTIFICATIONS: not judged: " + waitingFor(agentInputCut)}, stdout)
		require.Empty(t, stderr)
		code, stdout, stderr = check(t, denyFixture(cutPublisher()))
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Equal(t, familyLines(refused+"the static user edge-b, no writer of <family>, can publish on it", []string{agentInputCut}), stderr)
	})
	require.Empty(t, watch.take(t), "deny-check sent a write")
}
