//go:build unix

package topology_test

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const nativeRecords = "KV_" + topology.SessionRecordsBucket

// everyRow are the rows that a command takes with --set one alone.
func everyRow() []topology.Store {
	return slices.DeleteFunc(topology.Declared(), func(row topology.Store) bool { return row.Name() == "KV_"+topology.WebhookHandledBucket })
}

func rowsOn(servers topology.ServerSet) []topology.Store {
	return slices.DeleteFunc(everyRow(), func(row topology.Store) bool {
		on, err := topology.ServersOf(row.Name())
		return err != nil || on != servers
	})
}

func namesOf(rows []topology.Store) []string {
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name())
	}
	return names
}

func madeUnder(limit int64, rows []topology.Store) []string {
	var made []string
	for _, row := range rows {
		line := "made stream " + row.Name()
		if declared := row.Config().MaxBytes; limit > 0 && declared > limit {
			line += fmt.Sprintf(" with max_bytes %d, below the declared %d", limit, declared)
		}
		made = append(made, line)
		for _, durable := range durablesOf(row) {
			made = append(made, "made consumer "+durable+" on stream "+row.Name())
		}
	}
	return made
}

// startNamedHub starts a hub of that name. An apply on it may make every store.
func startNamedHub(t *testing.T, name string) *commandHub {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	seed, key := testnats.User(t)
	cluster := testnats.LargeFileStoreLimit.StartNamedCluster(t, name, 3, fmt.Sprintf("authorization { users: [ { nkey: %q } ] }\n", key), seed)
	url := cluster.Servers[0].URL()
	conn, err := testnats.ConnectSeed(t, url, seed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	return &commandHub{url: url, adminConn: conn, admin: js, seedFile: writeFile(t, t.TempDir(), "topology.seed", seed)}
}

type setRun struct {
	code   int
	stdout []string
	stderr string
}

// run leaves out the lines of what is owed: a run on every hub prints the same ones.
func (h *commandHub) run(t *testing.T, word string, flags ...string) setRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	args := append([]string{word, "--servers", h.url, "--seed-file", h.seedFile}, flags...)
	code := command.Command(testwait.Context(t), args, &stdout, &stderr)
	printed := slices.DeleteFunc(unowedLines(stdout.String()), func(line string) bool { return strings.Contains(line, " unmade: ") })
	if len(printed) == 0 {
		printed = nil
	}
	return setRun{code: code, stdout: printed, stderr: stderr.String()}
}

func (h *commandHub) streams(t *testing.T) []string {
	t.Helper()
	var names []string
	for name := range h.admin.StreamNames(nats.Context(testwait.Context(t))) {
		names = append(names, name)
	}
	return names
}

func (h *commandHub) refusesOtherSets(t *testing.T, watch *writeWatch, cluster string, others ...[]string) {
	t.Helper()
	before := h.streams(t)
	for _, set := range others {
		for _, word := range []string{"apply", "check"} {
			got := h.run(t, word, set...)
			require.Equal(t, 1, got.code, "%s %v: %s", word, set, got.stderr)
			require.Empty(t, got.stdout)
			require.Contains(t, got.stderr, fmt.Sprintf("%q", cluster))
		}
	}
	require.Empty(t, watch.take(t))
	require.Equal(t, before, h.streams(t))
}

// A run without --set is for the servers that hold the log. What belongs on the native ones, it neither
// makes nor misses, and where such a store stands on these servers, the run names it and leaves it.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyOnTodaysServersKeepsToTheirStores(t *testing.T) {
	h := startNamedHub(t, "envoy-test")
	watch := h.watchWrites(t)
	today, native := rowsOn(topology.LogServers), rowsOn(topology.NativeServers)
	require.Contains(t, namesOf(native), nativeRecords)

	t.Run("the_native_run_ends_before_any_change", func(t *testing.T) {
		h.refusesOtherSets(t, watch, "envoy-test", []string{"--set", "native"})
	})
	t.Run("makes_no_native_store", func(t *testing.T) {
		require.Equal(t, setRun{stdout: madeUnder(0, today)}, h.run(t, "apply"))
		require.ElementsMatch(t, namesOf(today), h.streams(t))
	})
	h.settle(t, today...)
	t.Run("misses_no_native_store", func(t *testing.T) {
		require.Equal(t, setRun{}, h.run(t, "check"))
		require.Equal(t, setRun{}, h.run(t, "check", "--set", "today"))
	})
	t.Run("names_a_native_store_that_stands_here_and_leaves_it", func(t *testing.T) {
		stray, err := h.admin.AddStream(&nats.StreamConfig{Name: nativeRecords, Subjects: []string{"stray.>"}, Storage: nats.FileStorage, Replicas: 3})
		require.NoError(t, err)
		testnats.AwaitStreamCopies(t, h.admin, nativeRecords, 3)
		watch.take(t)
		for _, word := range []string{"apply", "check"} {
			require.Equal(t, setRun{stdout: []string{"stream " + nativeRecords + " stands here and belongs on the native servers: left as it is"}}, h.run(t, word), word)
		}
		require.Empty(t, watch.take(t))
		left, err := h.admin.StreamInfo(nativeRecords, nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		require.Equal(t, stray.Config, left.Config)
		require.Equal(t, 1, h.run(t, "check", "--set", "one").code, "the store differs from its row, so a run that judges it must say so")
		require.NoError(t, h.admin.DeleteStream(nativeRecords, nats.Context(testwait.Context(t))))
	})
	t.Run("one_set_of_servers_takes_every_row", func(t *testing.T) {
		require.Equal(t, setRun{stdout: madeUnder(0, native)}, h.run(t, "apply", "--set", "one"))
		h.settle(t, slices.Concat(today, native)...)
		require.Equal(t, setRun{}, h.run(t, "check", "--set", "one"))
	})
	t.Run("a_lost_store_of_its_own_is_missing", func(t *testing.T) {
		require.NoError(t, h.admin.DeleteStream(topology.MeasureStream, nats.Context(testwait.Context(t))))
		got := h.run(t, "check")
		require.Equal(t, 1, got.code)
		require.Contains(t, got.stdout, "stream ENVOY_MEASURE is missing")
	})
	t.Run("the_cap_lowers_a_limit_only_where_the_store_is_made", func(t *testing.T) {
		measure := func(word, limit string) setRun {
			return h.run(t, word, "--stores", topology.MeasureStream, "--max-store-bytes", limit)
		}
		require.Equal(t, setRun{stdout: []string{"made stream ENVOY_MEASURE with max_bytes 524288, below the declared 1048576"}}, measure("apply", "524288"))
		testnats.AwaitStreamCopies(t, h.admin, topology.MeasureStream, 3)
		require.Equal(t, setRun{}, measure("check", "524288"))
		require.Equal(t, setRun{code: 1, stdout: []string{"stream ENVOY_MEASURE: max_bytes is 524288, declared 1048576"}}, measure("check", "0"))
		require.Equal(t, setRun{stdout: []string{"stream ENVOY_MEASURE: set max_bytes from 524288 to 786432, below the declared 1048576"}}, measure("apply", "786432"))
		watch.take(t)
		require.Equal(t, setRun{}, measure("apply", "524288"))
		require.Empty(t, watch.take(t))
		require.Equal(t, setRun{stdout: []string{"stream ENVOY_MEASURE: set max_bytes from 786432 to 1048576"}}, measure("apply", "0"))
	})
}

// A run with --set native makes, judges and misses only what belongs on the native servers.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyOnTheNativeServersKeepsToTheirStores(t *testing.T) {
	h := startNamedHub(t, "envoy-native-test")
	watch := h.watchWrites(t)
	native := rowsOn(topology.NativeServers)

	t.Run("every_other_run_ends_before_any_change", func(t *testing.T) {
		h.refusesOtherSets(t, watch, "envoy-native-test", nil, []string{"--set", "today"}, []string{"--set", "one"})
	})
	const limit = 20_000_000_000
	capped := []string{"--set", "native", "--max-store-bytes", strconv.Itoa(limit)}
	t.Run("makes_only_native_stores", func(t *testing.T) {
		got := h.run(t, "apply", capped...)
		require.Equal(t, setRun{stdout: madeUnder(limit, native)}, got)
		require.Contains(t, got.stdout, "made stream "+nativeRecords+" with max_bytes 20000000000, below the declared 68719476736")
		require.ElementsMatch(t, namesOf(native), h.streams(t))
	})
	h.settle(t, native...)
	t.Run("makes_the_mailboxes_with_their_reader", func(t *testing.T) {
		made, err := h.admin.StreamInfo("ENVOY_MAILBOXES", nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		require.NotEmpty(t, made.Config.Metadata["envoy_stream_id"])
		made.Config.Metadata = nil
		require.Equal(t, nats.StreamConfig{
			Name: "ENVOY_MAILBOXES", Subjects: []string{"notifications.envoy.mailbox.session.>"},
			MaxBytes: 20_000_000_000, MaxAge: 72 * time.Hour, Duplicates: 2 * time.Minute, Discard: nats.DiscardNew, Replicas: 3,
			MaxConsumers: -1, MaxMsgs: -1, MaxMsgsPerSubject: -1, MaxMsgSize: -1,
			RePublish: &nats.RePublish{Source: "notifications.envoy.mailbox.session.>", Destination: "envoy.live.session.>"},
		}, made.Config)
		reader, err := h.admin.ConsumerInfo("ENVOY_MAILBOXES", "catchup-old-mail", nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		require.True(t, reader.Config.MemoryStorage)
		require.Equal(t, 3, reader.Config.Replicas)
	})
	t.Run("a_second_run_changes_nothing", func(t *testing.T) {
		watch.take(t)
		require.Equal(t, setRun{}, h.run(t, "apply", capped...))
		require.Empty(t, watch.take(t))
	})
	t.Run("misses_no_other_store", func(t *testing.T) {
		require.Equal(t, setRun{}, h.run(t, "check", capped...))
		require.Equal(t, setRun{}, h.run(t, "check", append(capped, "--stores", nativeRecords)...))
	})
	t.Run("names_a_store_of_todays_servers_that_no_flag_selects", func(t *testing.T) {
		_, err := h.admin.AddStream(&nats.StreamConfig{Name: webhookHandledStream, Subjects: []string{"stray.>"}, Storage: nats.FileStorage, Replicas: 3})
		require.NoError(t, err)
		testnats.AwaitStreamCopies(t, h.admin, webhookHandledStream, 3)
		require.Equal(t, setRun{stdout: []string{"stream " + webhookHandledStream + " stands here and belongs on today's servers: left as it is"}}, h.run(t, "check", capped...))
		require.NoError(t, h.admin.DeleteStream(webhookHandledStream, nats.Context(testwait.Context(t))))
	})
	t.Run("a_lost_store_of_its_own_is_missing", func(t *testing.T) {
		require.NoError(t, h.admin.DeleteStream(nativeRecords, nats.Context(testwait.Context(t))))
		got := h.run(t, "check", capped...)
		require.Equal(t, 1, got.code)
		require.Equal(t, []string{"stream " + nativeRecords + " is missing"}, got.stdout)
		requireRepairs(t, strings.Join(got.stdout, "\n"), got.stderr)
	})
}

func TestTopologyTellsTheNativeServersByAWordOfTheirClustersName(t *testing.T) {
	t.Parallel()
	for name, native := range map[string]bool{
		"": false, "envoy-nats": false, "nativehub": false, "envoy-nativehub": false, "envoy_native": false,
		"native": true, "envoy-native-nats": true, "native-nats": true, "nats-native": true,
	} {
		for set, takes := range map[string]bool{"today": !native, "one": !native, "native": native} {
			require.Equal(t, takes, command.RefuseCluster(set, name) == nil, "--set %s on the cluster %q", set, name)
		}
	}
}

func TestTopologyRefusesWhatIsNotOnItsSetBeforeItConnects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args []string
		says string
	}{
		{[]string{"--set", "both"}, "--set is today, native or one"},
		{[]string{"--set", ""}, "--set is today, native or one"},
		{[]string{"--stores", "ENVOY_MEASURE," + nativeRecords}, nativeRecords + " belongs on the native servers"},
		{[]string{"--set", "native", "--stores", "ENVOY_MEASURE"}, "ENVOY_MEASURE belongs on today's servers"},
		{[]string{"--set", "native", "--webhook-intake"}, webhookHandledStream + " belongs on today's servers"},
		{[]string{"--max-store-bytes", "-1"}, "--max-store-bytes must be 0 or greater"},
		{[]string{"--replicas", "-1"}, "--replicas must be from 1 to 5, or 0 for the table's own"},
		{[]string{"--replicas", "6"}, "--replicas must be from 1 to 5, or 0 for the table's own"},
		{[]string{"--webhook-intake", "--max-store-bytes", strconv.Itoa(topology.WebhookHandledMaxBytes - 1)}, "that the listener needs in " + webhookHandledStream},
		{[]string{"--stores", webhookHandledStream, "--webhook-intake", "--max-store-bytes", "1"}, "that the listener needs in " + webhookHandledStream},
	} {
		for _, word := range []string{"apply", "check"} {
			var stdout, stderr bytes.Buffer
			args := append([]string{word, "--servers", "nats://127.0.0.1:1", "--seed-file", "unread"}, row.args...)
			require.Equal(t, 2, command.Command(t.Context(), args, &stdout, &stderr), "%v: %s", args, stderr.String())
			require.Contains(t, stderr.String(), row.says)
			require.Empty(t, stdout.String())
		}
	}
	for _, flags := range [][]string{
		{"--webhook-intake", "--max-store-bytes", strconv.Itoa(topology.WebhookHandledMaxBytes)},
		{"--webhook-intake", "--stores", topology.MeasureStream, "--max-store-bytes", "1"},
	} {
		var stdout, stderr bytes.Buffer
		args := append([]string{"check", "--servers", "nats://127.0.0.1:1", "--seed-file", "unread"}, flags...)
		require.Equal(t, 1, command.Command(t.Context(), args, &stdout, &stderr), "%v: %s", args, stderr.String())
	}
	for says, flags := range map[string][]string{
		"--set is today, native or one":                      {"--set", "both"},
		webhookHandledStream + " belongs on today's servers": {"--set", "native", "--webhook-intake"},
	} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, command.Command(t.Context(), append([]string{"list", "--json"}, flags...), &stdout, &stderr))
		require.Contains(t, stderr.String(), says)
		require.Empty(t, stdout.String())
	}
}

func TestTopologyListCountsOnlyTheStoresOfItsSet(t *testing.T) {
	t.Parallel()
	retired := topology.Retired()
	for _, row := range []struct {
		flags   []string
		rows    []topology.Store
		retired []topology.RetiredStream
	}{
		{nil, rowsOn(topology.LogServers), retired},
		{[]string{"--set", "today"}, rowsOn(topology.LogServers), retired},
		{[]string{"--set", "native"}, rowsOn(topology.NativeServers), nil},
		{[]string{"--set", "one"}, everyRow(), retired},
		{[]string{"--set", "one", "--webhook-intake"}, topology.Declared(), retired},
	} {
		listed := listTopology(t, row.flags...)
		var names []string
		for _, store := range listed.Stores {
			names = append(names, store.Name)
		}
		require.Equal(t, namesOf(row.rows), names, "%v", row.flags)
		require.Len(t, listed.Retired, len(row.retired), "%v", row.flags)
		require.Equal(t, reconcile.FileStore(row.rows, row.retired), listed.FileStore, "%v", row.flags)
	}
}
