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

const (
	appliedBlock = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherBlock   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	topologyKey  = "UTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTTT"
)

func denyFixture(proofs map[string]string) command.Fixture {
	fixture := command.Fixture{
		Builders: map[string]natsgrant.Permissions{"Topology": natsgrant.Topology()},
		ConfigMaps: map[string]*command.FakeRecord{
			"envoy/envoy-topology-report": {},
			"envoy/envoy-nats-config": {Data: map[string]string{"auth.conf": "authorization {\n  users: [\n    # topology\n    {\"nkey\": \"" + topologyKey +
				"\", \"permissions\": {\"publish\": {\"allow\": [\"$JS.API.>\"]}, \"subscribe\": {\"allow\": [\"_INBOX.>\"]}}}\n  ]\n}\n"}},
		},
	}
	if proofs != nil {
		fixture.ConfigMaps["envoy/envoy-deny-proofs"] = &command.FakeRecord{Data: proofs}
	}
	for _, family := range command.GatedFamilies {
		fixture.Families = append(fixture.Families, staticcensus.Family{Capture: family, Writers: []string{"kind:fixture-writer"}})
	}
	return fixture
}

func deniedAll(t *testing.T, but ...string) {
	t.Helper()
	denied := slices.DeleteFunc(slices.Clone(command.GatedFamilies), func(family string) bool { return slices.Contains(but, family) })
	slices.Sort(denied)
	t.Setenv("ENVOY_TOPOLOGY_DENIED_FAMILIES", strings.Join(denied, ","))
}

func denyInput(t *testing.T, hold string) {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_HOLD", hold)
	t.Setenv("ENVOY_TOPOLOGY_REPORT", "envoy/envoy-topology-report")
	t.Setenv("ENVOY_TOPOLOGY_AUTH_CONF", "envoy/envoy-nats-config")
	t.Setenv("ENVOY_TOPOLOGY_ACCOUNTS_BLOCK", "none")
	deniedAll(t)
}

func familyLines(format string, families []string) []string {
	formatted := make([]string, len(families))
	for i, family := range families {
		formatted[i] = strings.ReplaceAll(format, "<family>", family)
	}
	return formatted
}

// Under the hold, before the stack's cut, the topology Job makes ENVOY_NOTIFICATIONS, which the
// hub lacks, at the fixture max_msg_size in place of the one production's measurement owes, only
// once the deny read and the layout gate pass the protected families its create captures. Under
// wait it makes nothing of the stream, prints it owed and exits 0, its record refused, naming the
// absent stream, and owing the stream to the auth service; a list that lacks one family refuses,
// as an unset layout input, an absent key and a key naming another accounts block do: each makes
// nothing of the stream, prints it owed and exits 1, its record refused and owing a deny read. A
// key naming the applied block, and the no-block value with no key, let it make the stream and its
// declared consumer, exiting 0 with its record passed. The breaks it catches are a gate skipped or
// misread, a refusal that exits 0, a wait that exits 1, and a wait recorded as passed.
func applyMakesAReservedStreamOnlyPastTheDenyRead(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	denyInput(t, "reserved")
	apply := func(t *testing.T, fixture command.Fixture) (int, string, string, readRecord) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := fixture.Command(testwait.Context(t), h.args("apply", fixtureMsgSizeArgs()...), &stdout, &stderr)
		return code, stdout.String(), stderr.String(), readRecordOf(t, fixture.ConfigMaps["envoy/envoy-topology-report"])
	}
	notificationsOwed := func(read readRecord) []map[string]string {
		return slices.DeleteFunc(read.owed, func(owed map[string]string) bool { return owed["store"] != topology.Stream || owed["field"] != "" })
	}
	requireUnmade := func(t *testing.T, stdout string) {
		t.Helper()
		_, there := h.streamOf(t, topology.Stream)
		require.False(t, there, "apply made ENVOY_NOTIFICATIONS past the gate")
		require.Contains(t, lines(stdout), "left consumer clickhouse-notifications on stream ENVOY_NOTIFICATIONS unmade: its stream waits for its admission, and only the topology Job makes this consumer, once it makes the stream")
	}

	absent := []map[string]string{{"store": "ENVOY_NOTIFICATIONS", "consumer": "", "field": "", "hub": "absent", "row": "declared"}}
	const missing = "envoy-infra topology apply: stream ENVOY_NOTIFICATIONS is missing: the row is reserved, and its first creation waits for the deny read to admit its captures"
	t.Run("wait", func(t *testing.T) {
		t.Setenv("ENVOY_TOPOLOGY_DENIED_FAMILIES", "wait")
		code, stdout, stderr, read := apply(t, denyFixture(nil))
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{missing}, lines(stderr))
		requireUnmade(t, stdout)
		require.Contains(t, stdout, "left stream ENVOY_NOTIFICATIONS unmade: waiting for the auth service: ENVOY_TOPOLOGY_DENIED_FAMILIES is wait, so the deny of "+strings.Join(notificationFamilies, ", ")+" is not read yet")
		require.Equal(t, "refused", read.result)
		require.Equal(t, absent, read.refused)
		require.Equal(t, []map[string]string{
			{"store": "ENVOY_NOTIFICATIONS", "reason": "waiting for the auth service"},
			{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "reason": "topology job"},
		}, notificationsOwed(read))
	})
	refused := []struct {
		name, env, value string
		proofs           map[string]string
		reason           string
	}{
		{"a list that lacks a family", "ENVOY_TOPOLOGY_DENIED_FAMILIES", "", nil,
			"notifications.envoy.hold.barrier: the auth service does not deny notifications.envoy.hold.barrier: ENVOY_TOPOLOGY_DENIED_FAMILIES lacks it"},
		{"neither the digest nor the no-block value", "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK", "<unset>", map[string]string{"layout": appliedBlock},
			"the layout gate refuses: ENVOY_TOPOLOGY_ACCOUNTS_BLOCK is unset, so the run enables no capture"},
		{"the key layout absent", "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK", appliedBlock, map[string]string{},
			"the layout gate refuses: the key layout of the ConfigMap envoy/envoy-deny-proofs is absent"},
		{"the key layout naming another block", "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK", appliedBlock, map[string]string{"layout": otherBlock},
			"the layout gate refuses: the key layout of the ConfigMap envoy/envoy-deny-proofs names the accounts block " + otherBlock + ", not the applied " + appliedBlock},
	}
	for _, row := range refused {
		t.Run(row.name, func(t *testing.T) {
			switch {
			case row.env == "ENVOY_TOPOLOGY_DENIED_FAMILIES":
				deniedAll(t, "notifications.envoy.hold.barrier")
			case row.value == "<unset>":
				unsetenv(t, row.env)
			default:
				t.Setenv(row.env, row.value)
			}
			code, stdout, stderr, read := apply(t, denyFixture(row.proofs))
			require.Equal(t, 1, code, stderr)
			requireUnmade(t, stdout)
			require.Contains(t, stderr, "envoy-infra topology apply: makes nothing of stream ENVOY_NOTIFICATIONS: the deny read refuses the captures of ENVOY_NOTIFICATIONS: ")
			require.Contains(t, stderr, row.reason)
			require.Contains(t, lines(stderr), missing)
			require.Equal(t, "refused", read.result)
			require.Equal(t, absent, read.refused)
			require.Equal(t, []map[string]string{
				{"store": "ENVOY_NOTIFICATIONS", "reason": "deny read"},
				{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "reason": "topology job"},
			}, notificationsOwed(read))
		})
	}
	for _, row := range []struct {
		name, block string
		proofs      map[string]string
	}{
		{"the key layout naming the applied block", appliedBlock, map[string]string{"layout": appliedBlock}},
		{"the no-block value with no key", "none", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("ENVOY_TOPOLOGY_ACCOUNTS_BLOCK", row.block)
			t.Cleanup(func() {
				if _, there := h.streamOf(t, topology.Stream); there {
					h.delete(t, topology.Stream)
				}
			})
			code, stdout, stderr, read := apply(t, denyFixture(row.proofs))
			require.Equal(t, 0, code, stderr)
			stderrLines := lines(stderr)
			require.Len(t, stderrLines, 2, stderr)
			require.Equal(t, "envoy-infra topology apply: waiting 20m0s for old grants to expire before protected capture", stderrLines[0])
			require.True(t, strings.HasPrefix(stderrLines[1], "envoy-infra topology apply: old-grant retirement deadline ") &&
				strings.HasSuffix(stderrLines[1], " from the command's start"), stderr)
			require.Contains(t, lines(stdout), "made stream ENVOY_NOTIFICATIONS")
			require.Contains(t, lines(stdout), "made consumer clickhouse-notifications on stream ENVOY_NOTIFICATIONS")
			require.Equal(t, "passed", read.result)
			_, there := h.streamOf(t, topology.Stream)
			require.True(t, there, "apply left ENVOY_NOTIFICATIONS unmade past both gates")
		})
	}
}

// deny-check reads what the topology Job's run would add and judges each protected family it
// covers, without a write: each passes on a passing input, a list that lacks one family refuses
// that family alone and exits 1, wait names each family not judged and exits 0, an empty family
// table refuses every family, a row planted in the release's table is the one
// ReleasedFamilies returns and the one the command's own deny-check judges by, and an unset layout
// input refuses. Given the fixture max_msg_size, it judges the families an apply given the same
// fixture gates. A stream the hub holds without one of its captures adds that capture under off,
// and nothing under the hold, which passes whatever the input. A pod input under which apply exits
// without acting adds nothing. The breaks it catches are a refusal that exits 0, a wait that exits
// 1, a read of what the run adds that misses an update's capture, a deny-check that reads the rows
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
	fixture := func(proofs map[string]string) func([]string, *bytes.Buffer, *bytes.Buffer) int {
		return func(args []string, stdout, stderr *bytes.Buffer) int {
			return denyFixture(proofs).Command(testwait.Context(t), args, stdout, stderr)
		}
	}
	released := func(args []string, stdout, stderr *bytes.Buffer) int {
		return command.Command(testwait.Context(t), args, stdout, stderr)
	}
	passed := familyLines("family <family> of stream ENVOY_NOTIFICATIONS: passed", notificationFamilies)

	code, stdout, stderr := check(t, fixture(nil))
	require.Equal(t, 0, code, stderr)
	require.Equal(t, passed, stdout)
	require.Empty(t, stderr)

	t.Run("a list that lacks a family", func(t *testing.T) {
		deniedAll(t, "notifications.envoy.hold.barrier")
		code, stdout, stderr := check(t, fixture(nil))
		require.Equal(t, 1, code)
		require.Equal(t, slices.DeleteFunc(slices.Clone(passed), func(line string) bool { return strings.Contains(line, "hold.barrier") }), stdout)
		require.Equal(t, []string{"envoy-infra topology deny-check: family notifications.envoy.hold.barrier of stream ENVOY_NOTIFICATIONS refused: " +
			"the auth service does not deny notifications.envoy.hold.barrier: ENVOY_TOPOLOGY_DENIED_FAMILIES lacks it"}, stderr)
	})
	t.Run("wait", func(t *testing.T) {
		t.Setenv("ENVOY_TOPOLOGY_DENIED_FAMILIES", "wait")
		code, stdout, stderr := check(t, fixture(nil))
		require.Equal(t, 0, code, stderr)
		require.Equal(t, familyLines("family <family> of stream ENVOY_NOTIFICATIONS: not judged: waiting for the auth service: "+
			"ENVOY_TOPOLOGY_DENIED_FAMILIES is wait, so the deny of <family> is not read yet", notificationFamilies), stdout)
		require.Empty(t, stderr)
	})
	t.Run("an empty family table", func(t *testing.T) {
		command.PlantReleasedFamilies(t, []staticcensus.Family{}, nil)
		code, stdout, stderr := check(t, released)
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Equal(t, familyLines("envoy-infra topology deny-check: family <family> of stream ENVOY_NOTIFICATIONS refused: "+
			"the release's family table is empty, so it judges no family's writers", notificationFamilies), stderr)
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
		code, stdout, stderr := check(t, fixture(nil))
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

	t.Run("the families a fixture apply gates", func(t *testing.T) {
		t.Setenv("ENVOY_TOPOLOGY_DENIED_FAMILIES", "wait")
		var applied, stderr bytes.Buffer
		require.Equal(t, 0, denyFixture(nil).Command(testwait.Context(t), h.args("apply", fixtureMsgSizeArgs()...), &applied, &stderr), stderr.String())
		const waiting = "left stream ENVOY_NOTIFICATIONS unmade: waiting for the auth service: ENVOY_TOPOLOGY_DENIED_FAMILIES is wait, so the deny of "
		var gated []string
		for _, line := range lines(applied.String()) {
			if rest, ok := strings.CutPrefix(line, waiting); ok {
				families, _, _ := strings.Cut(rest, " is not read yet")
				gated = strings.Split(families, ", ")
			}
		}
		require.NotEmpty(t, gated, applied.String())
		code, stdout, _ := check(t, fixture(nil))
		require.Equal(t, 0, code)
		judged := make([]string, 0, len(stdout))
		for _, line := range stdout {
			family, _, _ := strings.Cut(strings.TrimPrefix(line, "family "), " of stream ENVOY_NOTIFICATIONS: not judged")
			judged = append(judged, family)
		}
		require.Equal(t, gated, judged, "deny-check given the fixture judges the families the fixture apply gates")
	})

	h.makeReserved(t, rowOf(t, topology.Stream))
	h.update(t, topology.Stream, func(config *nats.StreamConfig) {
		config.Subjects = slices.DeleteFunc(config.Subjects, func(subject string) bool { return subject == "notifications.envoy.hold.barrier" })
	})
	watch.take(t)
	t.Run("a stream the hub holds without a capture, under the hold", func(t *testing.T) {
		unsetenv(t, "ENVOY_TOPOLOGY_DENIED_FAMILIES")
		unsetenv(t, "ENVOY_TOPOLOGY_ACCOUNTS_BLOCK")
		code, stdout, stderr := check(t, released)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"the run adds no capture of a protected family"}, stdout)
		require.Empty(t, stderr)
	})
	t.Run("a stream the hub holds without a capture, under off", func(t *testing.T) {
		t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
		code, stdout, stderr := check(t, fixture(nil))
		require.Equal(t, 0, code, stderr)
		require.Equal(t, []string{"family notifications.envoy.hold.barrier of stream ENVOY_NOTIFICATIONS: passed"}, stdout)
		require.Empty(t, stderr)
		command.PlantReleasedFamilies(t, []staticcensus.Family{}, nil)
		code, stdout, stderr = check(t, released)
		require.Equal(t, 1, code)
		require.Empty(t, stdout)
		require.Equal(t, []string{"envoy-infra topology deny-check: family notifications.envoy.hold.barrier of stream ENVOY_NOTIFICATIONS refused: " +
			"the release's family table is empty, so it judges no family's writers"}, stderr)
	})
	require.Empty(t, watch.take(t), "deny-check sent a write")
}

// On a server in no cluster, own-release has deny-check take the denies from the release's own rows
// and builders and the static users from the render the pod input names, with no ConfigMap: each
// family passes and it exits 0. A row that a builder can publish under is not denied, so each
// family the row covers is refused and it exits 1, though the builder reaches none of those
// families. The breaks it catches are own-release read as a list of one family, and every row of
// the table taken as denied whatever the release's builders publish.
//
//nolint:paralleltest // it sets the environment, and each hub runs alone in the shared issue pod.
func TestTopologyDenyCheckTakesTheReleasesOwnDeniesOnAServerInNoCluster(t *testing.T) {
	h := startHubOn(t, calloutBinary(t), startServer, false)
	h.delete(t, topology.Stream)
	fixture := denyFixture(nil)
	render := fixture.ConfigMaps["envoy/envoy-nats-config"].Data["auth.conf"]
	fixture.ConfigMaps = nil
	denyInput(t, "reserved")
	unsetenv(t, "ENVOY_TOPOLOGY_REPORT")
	unsetenv(t, "ENVOY_TOPOLOGY_AUTH_CONF")
	t.Setenv("ENVOY_TOPOLOGY_SETUP", "compose")
	t.Setenv("ENVOY_TOPOLOGY_DENIED_FAMILIES", "own-release")
	t.Setenv("ENVOY_TOPOLOGY_AUTH_CONF_FILE", writeFile(t, t.TempDir(), "rendered.conf", render))
	check := func(t *testing.T) (int, []string, []string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := fixture.Command(testwait.Context(t), h.args("deny-check", fixtureMsgSizeArgs()...), &stdout, &stderr)
		verdicts := slices.DeleteFunc(lines(stdout.String()), func(line string) bool { return !strings.HasPrefix(line, "family ") })
		return code, verdicts, lines(stderr.String())
	}
	passed := familyLines("family <family> of stream ENVOY_NOTIFICATIONS: passed", notificationFamilies)

	code, stdout, stderr := check(t)
	require.Equal(t, 0, code, stderr)
	require.Equal(t, passed, stdout)
	require.Empty(t, stderr)

	inCatchup := func(text string) bool { return strings.Contains(text, "notifications.envoy.catchup.") }
	fixture.Families = append(slices.DeleteFunc(fixture.Families, func(family staticcensus.Family) bool { return inCatchup(family.Capture) }),
		staticcensus.Family{Capture: "notifications.envoy.catchup.>", Writers: []string{"kind:fixture-writer"}})
	fixture.Builders["Reaching"] = natsgrant.Permissions{Publish: []string{"notifications.envoy.catchup.other"}}
	code, stdout, stderr = check(t)
	require.Equal(t, 1, code, stderr)
	require.Equal(t, slices.DeleteFunc(slices.Clone(passed), inCatchup), stdout)
	require.Len(t, stderr, 2)
	for i, family := range []string{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.witness"} {
		require.Contains(t, stderr[i], "envoy-infra topology deny-check: family "+family+" of stream ENVOY_NOTIFICATIONS refused: "+
			"the auth service does not deny notifications.envoy.catchup.>")
	}
}
