//go:build unix

package topology_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"os"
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

func unsetenv(t *testing.T, key string) {
	t.Helper()
	t.Setenv(key, "")
	require.NoError(t, os.Unsetenv(key))
}

// lanesOwed is the record's entry for each keyed lane of ENVOY_NOTIFICATIONS, where the stream lacks them all.
func lanesOwed(t *testing.T) []map[string]string {
	t.Helper()
	var owed []map[string]string
	for _, lane := range rowOf(t, topology.Stream).HeldSubjects {
		owed = append(owed, map[string]string{"store": "ENVOY_NOTIFICATIONS", "field": "subjects", "subject": lane, "reason": "lane key"})
	}
	return owed
}

func rowOf(t *testing.T, name string) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == name {
			return store
		}
	}
	t.Fatalf("the table holds no row %s", name)
	return topology.Store{}
}

func durablesOf(store topology.Store) []string {
	durables := make([]string, 0, len(store.Consumers))
	for _, consumer := range store.Consumers {
		durables = append(durables, consumer.Config.Durable)
	}
	return durables
}

func (h *commandHub) streamOf(t *testing.T, name string) (nats.StreamConfig, bool) {
	t.Helper()
	info, err := h.admin.StreamInfo(name, nats.Context(testwait.Context(t)))
	if err != nil {
		require.ErrorIs(t, err, nats.ErrStreamNotFound)
		return nats.StreamConfig{}, false
	}
	return info.Config, true
}

func (h *commandHub) update(t *testing.T, name string, change func(*nats.StreamConfig)) {
	t.Helper()
	config, there := h.streamOf(t, name)
	require.True(t, there, "stream %s", name)
	change(&config)
	testnats.UpdateStream(t, h.admin, config)
}

func (h *commandHub) delete(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, h.admin.DeleteStream(name, nats.Context(testwait.Context(t))))
}

// without deletes each of the streams that the hub holds.
func (h *commandHub) without(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, there := h.streamOf(t, name); there {
			h.delete(t, name)
		}
	}
}

func heldLine(stdout, stream string) bool {
	return slices.ContainsFunc(lines(stdout), func(line string) bool { return strings.HasPrefix(line, "held stream "+stream+": ") })
}

func readRecordOf(t *testing.T, record *command.FakeRecord) readRecord {
	t.Helper()
	read, err := readAgreedRecord(record.Data)
	require.NoError(t, err, "%v", record.Data)
	return read
}

// Under ENVOY_TOPOLOGY_HOLD unset, apply makes no ENVOY_NOTIFICATIONS where the hub lacks it and the
// create word names every other store: it names the stream as missing with its repair, makes every other
// row and exits 1, its record reading refused.
// Once the stream stands, the held apply makes each declared consumer it lacks, sends nothing for the
// stream, owes the held row and its keyed lanes, and refuses a raise it would make
// without the hold, exiting 0. Under off it makes the raise. The breaks it catches are a lost message
// log that passes as a normal deploy, a reserved stream changed under the hold, a missing declared
// consumer left unmade, and a non-zero exit for the hold's skip.
func applyHoldsTheReservedRows(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	t.Setenv("ENVOY_TOPOLOGY_REPORT", "envoy/envoy-topology-report")
	unsetenv(t, "ENVOY_TOPOLOGY_HOLD")
	var others []string
	for _, store := range defaultRows() {
		if name := store.Name(); name != topology.Stream {
			others = append(others, strings.TrimPrefix(strings.TrimPrefix(name, "KV_"), "OBJ_"))
		}
	}
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create:"+strings.Join(others, ","))
	row := rowOf(t, topology.Stream)
	record := &command.FakeRecord{}
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), stdout.String())
	require.NotContains(t, stdout.String(), "stream ENVOY_NOTIFICATIONS")
	_, there := h.streamOf(t, topology.Stream)
	require.False(t, there, "the apply made the lost stream again, empty")
	_, there = h.streamOf(t, topology.MeasureStream)
	require.True(t, there, "the held apply left another row unmade")
	require.Len(t, lines(stderr.String()), 1)
	require.Contains(t, stderr.String(), "stream ENVOY_NOTIFICATIONS is missing: ")
	require.Contains(t, stderr.String(), "create:ENVOY_NOTIFICATIONS")
	require.Contains(t, stderr.String(), "packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub")
	read := readRecordOf(t, record)
	require.Equal(t, "refused", read.result)
	require.Equal(t, []map[string]string{{"store": "ENVOY_NOTIFICATIONS", "consumer": "", "field": "", "hub": "absent", "row": "declared"}}, read.refused)
	require.False(t, slices.ContainsFunc(read.owed, func(owed map[string]string) bool { return owed["store"] == topology.Stream }), "%v", read.owed)
	require.Nil(t, read.lanes, "the record lists the lanes of a log that the hub does not hold")

	made := row.CreateConfig().StreamConfig
	made.Metadata[topology.StreamIDMetadataKey] = "0123456789abcdef0123456789abcdef"
	_, err := h.admin.AddStream(&made, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	testnats.AwaitStreamCopies(t, h.admin, topology.Stream, made.Replicas)
	watch := h.watchWrites(t)
	t.Setenv("ENVOY_TOPOLOGY_HOLD", "reserved")
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), stderr.String())
	require.Empty(t, stderr.String())
	h.settle(t, row)
	for _, subject := range watch.take(t) {
		require.True(t, strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."),
			"the held apply sent %s, want only creates of the reserved stream's missing consumers", subject)
	}
	require.Equal(t, []string{
		`ENVOY_NOTIFICATIONS subjects "notifications.envoy.deadletter.*.*"`,
		`ENVOY_NOTIFICATIONS subjects "notifications.envoy.brokerwake.>"`,
		`ENVOY_NOTIFICATIONS subjects "notifications.envoy.notice.>"`,
		`ENVOY_NOTIFICATIONS subjects "notifications.envoy.list.*"`,
		`ENVOY_NOTIFICATIONS subjects "private.*.notifications.legion.wake"`,
	}, owedFields(stdout.String()))
	read = readRecordOf(t, record)
	require.Equal(t, "passed", read.result)
	require.ElementsMatch(t, append(lanesOwed(t), map[string]string{"store": "ENVOY_NOTIFICATIONS", "reason": "topology hold"}), slices.DeleteFunc(read.owed, func(owed map[string]string) bool { return owed["store"] != topology.Stream }))

	h.update(t, topology.Stream, func(config *nats.StreamConfig) { config.MaxBytes = 64 << 20 })
	watch.take(t)
	stdout.Reset()
	require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), stderr.String())
	require.Empty(t, watch.take(t), "the held apply updated the reserved stream")
	config, _ := h.streamOf(t, topology.Stream)
	require.EqualValues(t, 64<<20, config.MaxBytes)
	require.Contains(t, stderr.String(), "stream ENVOY_NOTIFICATIONS: max_bytes is 67108864")
	read = readRecordOf(t, record)
	require.Equal(t, "refused", read.result)
	require.Contains(t, read.refused, map[string]string{"store": "ENVOY_NOTIFICATIONS", "consumer": "", "field": "max_bytes",
		"hub": "67108864", "row": strconv.FormatInt(row.Config().MaxBytes, 10)})

	t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), stderr.String())
	require.False(t, heldLine(stdout.String(), topology.Stream), "off held the reserved row")
	config, _ = h.streamOf(t, topology.Stream)
	require.Equal(t, row.Config().MaxBytes, config.MaxBytes)
	require.Equal(t, "passed", readRecordOf(t, record).result)
}

// A setting apply may not change is refused and keeps the hub's value while the store's other fields
// apply; the run exits 0 under the hold and 1 under off. The break it catches is an exit that does
// not follow the hold.
func applyExitsByTheHoldAfterARefusal(t *testing.T, h *commandHub) {
	for _, row := range []struct {
		hold string
		code int
	}{{"reserved", 0}, {"off", 1}} {
		h.update(t, topology.MeasureStream, func(config *nats.StreamConfig) {
			config.AllowMsgTTL, config.Duplicates = true, time.Minute
		})
		t.Setenv("ENVOY_TOPOLOGY_HOLD", row.hold)
		var stdout, stderr bytes.Buffer
		require.Equal(t, row.code, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), "%s: %s", row.hold, stderr.String())
		require.Contains(t, stderr.String(), "stream ENVOY_MEASURE: allow_msg_ttl is true, declared false")
		config, _ := h.streamOf(t, topology.MeasureStream)
		require.True(t, config.AllowMsgTTL, row.hold)
		require.Equal(t, 2*time.Minute, config.Duplicates, "%s: the store's other field did not apply", row.hold)
	}
}

// A row that makes something smaller than the hub holds is named with both values and sent no update,
// under the hold and under off: the run passes, records it owed, and still sets the store's
// other field, and check exits 0 for it. The breaks it catches are a lowering sent, and one that keeps
// every run from passing.
func applyNamesWhatMakesSomethingSmallerAndPasses(t *testing.T, h *commandHub) {
	for _, hold := range []string{"reserved", "off"} {
		recordInput(t, hold)
		h.update(t, topology.MeasureStream, func(config *nats.StreamConfig) {
			config.MaxBytes, config.Duplicates = 2<<20, time.Minute
		})
		record := &command.FakeRecord{}
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), "%s: %s", hold, stderr.String())
		require.Empty(t, stderr.String())
		require.Contains(t, stdout.String(), "left stream ENVOY_MEASURE: max_bytes is 2097152, declared 1048576: owed, ")
		config, _ := h.streamOf(t, topology.MeasureStream)
		require.EqualValues(t, 2<<20, config.MaxBytes, hold)
		require.Equal(t, 2*time.Minute, config.Duplicates, "%s: the store's other field did not apply", hold)
		read := readRecordOf(t, record)
		require.Equal(t, "passed", read.result)
		require.False(t, read.hasRefused)
		require.Contains(t, read.owed, map[string]string{"store": "ENVOY_MEASURE", "field": "max_bytes", "reason": "smaller value"})
	}
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("check"), &stdout, &stderr), stderr.String())
	require.Contains(t, stdout.String(), "stream ENVOY_MEASURE: max_bytes is 2097152, declared 1048576: owed, ")
}

// ENVOY_COPIED_BUCKET_REPAIR says which stores that the hub lacks apply may make, under every hold value.
// Unset and under restore, apply sends no create of one, names each with both repairs and exits 1. Under
// create it makes each and exits 0. Any other value exits 2. check names the repairs on stderr, and its
// line on stdout stays as it is: the deployment's reader of check's output knows a missing row by that
// whole line. The break it catches is a store made again, empty, with nobody told.
func applyNamesOrMakesAMissingStore(t *testing.T, h *commandHub) {
	missing := []string{"KV_" + topology.InterestBucket, "KV_" + topology.RoleClaimBucket, topology.MeasureStream, "KV_" + topology.ListenerStateBucket}
	requireNamed := func(t *testing.T, stderr string) {
		t.Helper()
		named := lines(stderr)
		require.Len(t, named, len(missing))
		for _, name := range missing {
			repair := "name it in ENVOY_COPIED_BUCKET_REPAIR as create:" + strings.TrimPrefix(name, "KV_") + "; if not, it is lost: bring it back from its copy"
			require.True(t, slices.ContainsFunc(named, func(line string) bool {
				return strings.Contains(line, "stream "+name+" is missing") && strings.Contains(line, repair)
			}), "no line names %s missing with %q: %s", name, repair, stderr)
		}
	}
	h.without(t, missing...)
	for _, repair := range []string{"", "restore"} {
		for _, hold := range []string{"reserved", "off"} {
			t.Run("repair "+repair+", hold "+hold, func(t *testing.T) {
				if repair == "" {
					unsetenv(t, "ENVOY_COPIED_BUCKET_REPAIR")
				} else {
					t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", repair)
				}
				t.Setenv("ENVOY_TOPOLOGY_HOLD", hold)
				watch := h.watchWrites(t)
				var stdout, stderr bytes.Buffer
				require.Equal(t, 1, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), stderr.String())
				requireNamed(t, stderr.String())
				require.Empty(t, watch.take(t), "apply sent a write")
			})
		}
	}
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, command.Command(testwait.Context(t), h.args("check"), &stdout, &stderr), stderr.String())
	requireNamed(t, stderr.String())
	for _, name := range missing {
		require.Contains(t, lines(stdout.String()), "stream "+name+" is missing")
	}

	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "recreate")
	require.Equal(t, 2, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr))
	require.Contains(t, stderr.String(), "ENVOY_COPIED_BUCKET_REPAIR")

	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	for _, hold := range []string{"reserved", "off"} {
		t.Setenv("ENVOY_TOPOLOGY_HOLD", hold)
		h.without(t, missing...)
		stdout.Reset()
		stderr.Reset()
		require.Equal(t, 0, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), stderr.String())
		require.Empty(t, stderr.String())
		for _, name := range missing {
			require.Contains(t, lines(stdout.String()), "made stream "+name, hold)
			_, there := h.streamOf(t, name)
			require.True(t, there, "%s: apply left %s missing", hold, name)
		}
	}
	h.settle(t)
}

func listingDigest(t *testing.T) string {
	t.Helper()
	var listed, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(testwait.Context(t), []string{"list", "--json"}, &listed, &stderr), stderr.String())
	sum := sha256.Sum256(listed.Bytes())
	return hex.EncodeToString(sum[:])
}

func recordInput(t *testing.T, hold string) {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_REPORT", "envoy/envoy-topology-report")
	t.Setenv("ENVOY_TOPOLOGY_HOLD", hold)
}

// apply records its run in the ConfigMap ENVOY_TOPOLOGY_REPORT names. Its first write replaces the
// shared fields, a fresh run id, the digest of the listing that list --json prints for its set, no result,
// refused, owed, failure, created or lanes, and no job-hold of an earlier release, and keeps every other key;
// its end write sets the lanes that the log captures, and the result: passed, the keyed lanes left owed; refused, naming the
// difference; failed, naming the error. A run whose id another run's replaced writes no result, and
// so does an end write that meets another write: under another run's id it exits by its other
// rules, under its own it exits 1. A first write that another run's write meets ends the run, which
// leaves that run's record and the hub as they are. A run with the variable unset reads and writes
// no record.
func applyWritesItsRecord(t *testing.T, h *commandHub) {
	digest := listingDigest(t)
	other := strings.Repeat("e", 32)
	apply := func(t *testing.T, record *command.FakeRecord) (int, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record)
		return code, stderr.String()
	}

	t.Run("passed", func(t *testing.T) {
		recordInput(t, "off")
		record := &command.FakeRecord{Data: map[string]string{"run-id": other, "digest": digest, "result": "refused", "refused": "[]",
			"owed": "[]", "failure": "earlier", "created": "earlier", "lanes": "[]", "job-hold": "earlier", "kept": "a key of another writer"}}
		code, stderr := apply(t, record)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, "envoy/envoy-topology-report", record.Named)
		require.Equal(t, 2, record.Writes)
		read := readRecordOf(t, record)
		require.NotEqual(t, other, read.runID)
		require.Equal(t, digest, read.digest)
		require.Equal(t, "passed", read.result)
		require.False(t, read.hasRefused)
		require.Subset(t, read.owed, lanesOwed(t))
		log, _ := h.streamOf(t, topology.Stream)
		require.Equal(t, slices.DeleteFunc(log.Subjects, func(subject string) bool { return !strings.HasPrefix(subject, "notifications.envoy.") }), read.lanes)
		require.Nil(t, read.created, "a run without a create word keeps an earlier word's list")
		require.Equal(t, "a key of another writer", record.Data["kept"])
		require.True(t, liftable(read, digest))
	})

	t.Run("its first write over an earlier run's record", func(t *testing.T) {
		recordInput(t, "off")
		var started map[string]string
		record := &command.FakeRecord{
			Data: map[string]string{"run-id": other, "digest": digest, "result": "passed", "owed": "[]", "lanes": "[]", "job-hold": "earlier"},
			BeforeWrite: func(f *command.FakeRecord, write int) {
				if write == 2 {
					started = maps.Clone(f.Data)
				}
			},
		}
		code, stderr := apply(t, record)
		require.Equal(t, 0, code, stderr)
		read, err := readAgreedRecord(started)
		require.NoError(t, err)
		require.NotEqual(t, other, read.runID)
		require.Empty(t, read.result, "a run stopped here leaves the earlier run's result")
		require.NotContains(t, started, "lanes")
	})

	t.Run("another run's write at the start", func(t *testing.T) {
		recordInput(t, "off")
		h.delete(t, topology.MeasureStream)
		watch := h.watchWrites(t)
		first := map[string]string{"run-id": other, "digest": digest}
		record := &command.FakeRecord{BeforeWrite: func(f *command.FakeRecord, write int) {
			if write == 1 {
				f.Data = maps.Clone(first)
				f.Version++
			}
		}}
		code, stderr := apply(t, record)
		require.Equal(t, 1, code, stderr)
		require.Equal(t, first, record.Data)
		require.Empty(t, watch.take(t), "the run wrote to the hub though it holds no record")
	})

	t.Run("another run's id at the end", func(t *testing.T) {
		recordInput(t, "off")
		record := &command.FakeRecord{BeforeRead: func(f *command.FakeRecord, read int) {
			if read == 2 {
				f.Data["run-id"] = other
				f.Version++
			}
		}}
		code, stderr := apply(t, record)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, 1, record.Writes)
		require.NotContains(t, record.Data, "result")
		require.Contains(t, stderr, "another run's id stands")
	})

	for _, row := range []struct {
		name  string
		runID string
		code  int
	}{{"a conflicting write under another run's id", other, 0}, {"a conflicting write under its own id", "", 1}} {
		t.Run(row.name, func(t *testing.T) {
			recordInput(t, "off")
			record := &command.FakeRecord{BeforeWrite: func(f *command.FakeRecord, write int) {
				if write == 2 {
					if row.runID != "" {
						f.Data["run-id"] = row.runID
					}
					f.Data["kept"] = "another writer's"
					f.Version++
				}
			}}
			code, stderr := apply(t, record)
			require.Equal(t, row.code, code, stderr)
			require.Equal(t, 1, record.Writes)
			require.NotContains(t, record.Data, "result")
		})
	}

	t.Run("unset", func(t *testing.T) {
		recordInput(t, "off")
		unsetenv(t, "ENVOY_TOPOLOGY_REPORT")
		record := &command.FakeRecord{}
		code, stderr := apply(t, record)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, command.FakeRecord{}, *record)
	})

	t.Run("refused", func(t *testing.T) {
		recordInput(t, "reserved")
		h.update(t, topology.MeasureStream, func(config *nats.StreamConfig) { config.AllowMsgTTL = true })
		record := &command.FakeRecord{}
		code, stderr := apply(t, record)
		require.Equal(t, 0, code, stderr)
		read := readRecordOf(t, record)
		require.Equal(t, "refused", read.result)
		require.Contains(t, read.refused, map[string]string{"store": "ENVOY_MEASURE", "consumer": "", "field": "allow_msg_ttl", "hub": "true", "row": "false"})
		require.Contains(t, read.owed, map[string]string{"store": "ENVOY_NOTIFICATIONS", "reason": "topology hold"})
		require.False(t, liftable(read, digest))
	})

	t.Run("failed", func(t *testing.T) {
		recordInput(t, "off")
		h.delete(t, topology.MeasureStream)
		_, err := h.admin.AddStream(&nats.StreamConfig{Name: "PLANTED", Subjects: []string{"envoy-measure.>"}, Storage: nats.FileStorage, Replicas: 3, MaxBytes: 1 << 20},
			nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		record := &command.FakeRecord{}
		code, stderr := apply(t, record)
		require.Equal(t, 1, code, stderr)
		read := readRecordOf(t, record)
		require.Equal(t, "failed", read.result)
		require.Contains(t, record.Data["failure"], "ENVOY_MEASURE")
		require.NotEmpty(t, read.lanes, "the record of a failed run leaves out the lanes of a log that it could read")
	})
}

func (h *commandHub) streamNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for name := range h.admin.StreamNames(nats.Context(testwait.Context(t))) {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// The Job changes stores after its stack's cut as before it, in the whole environment a deployment gives
// it there: it makes a missing store, raises a limit, and records no failure. The break it catches is a
// rule that differs by the cut.
func applyChangesStoresInACutStacksOwnEnvironment(t *testing.T, h *commandHub) {
	for key, value := range map[string]string{
		"ENVOY_COPIED_BUCKET_REPAIR": "create", "ENVOY_SESSION_MAX_AGE": "2h",
		"ENVOY_TOPOLOGY_STAND_UP": "1", "ENVOY_TOPOLOGY_HOLD": "off", "ENVOY_TOPOLOGY_REPORT": "envoy/envoy-topology-report",
	} {
		t.Setenv(key, value)
	}
	h.delete(t, topology.MeasureStream)
	tasks := rowOf(t, "KV_legion_tasks")
	h.update(t, tasks.Name(), func(config *nats.StreamConfig) { config.MaxBytes = tasks.Config().MaxBytes / 2 })
	record := &command.FakeRecord{}
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), stderr.String())
	require.Empty(t, stderr.String())
	_, there := h.streamOf(t, topology.MeasureStream)
	require.True(t, there, "the run made no missing store")
	config, _ := h.streamOf(t, tasks.Name())
	require.Equal(t, tasks.Config().MaxBytes, config.MaxBytes, "the run raised no limit")
	require.Equal(t, "passed", readRecordOf(t, record).result)
}

// The run has a second URL, and the hub still takes connections when the run's own ends, so nothing
// but the client's own setting keeps the run from going on over another. The log cannot be read over the
// ended connection, so the record has no lanes, and the run says so.
func applyConnectsOnce(t *testing.T, h *commandHub) {
	recordInput(t, "off")
	proxy := testnats.StartProxy(t, h.url)
	relay := testnats.StartStallRelay(t, proxy.URL())
	record := &command.FakeRecord{BeforeWrite: func(_ *command.FakeRecord, write int) {
		if write == 1 {
			proxy.Cut()
			proxy.Restore()
		}
	}}
	var stdout, stderr bytes.Buffer
	args := []string{"apply", "--servers", relay.URL() + "," + relay.URL(), "--token-file", h.tokenFile}
	require.Equal(t, 1, command.CommandWithRecord(testwait.Context(t), args, &stdout, &stderr, record), stderr.String())
	require.Equal(t, 1, relay.Accepted(), "the connections the run made")
	read := readRecordOf(t, record)
	require.Equal(t, "failed", read.result)
	require.Nil(t, read.lanes, "the record lists the lanes of a log that the run could not read")
	require.Contains(t, stderr.String(), "the record envoy/envoy-topology-report names no lanes: ")
}

// A deployed ENVOY_NOTIFICATIONS captures these fifteen subjects. Each other subject of its row needs a login
// level that denies it to other logins, and a run reads no level. So without ENVOY_TOPOLOGY_ADD_LANES a run
// that raises the stream's limit adds no subject, and owes each other one as a lane.
func applyAddsNoSubjectWithoutTheLanesSetting(t *testing.T, h *commandHub) {
	deployed := []string{
		"notifications.agent.>", "notifications.dispatch.>", "notifications.github.>", "notifications.slack.>",
		"notifications.legion.>", "notifications.ghostwispr.>", "notifications.whatsapp.>", "notifications.team.>",
		"notifications.envoy.exceptions.notifications.agent.>", "notifications.envoy.exceptions.notifications.team.>",
		"notifications.envoy.kept.>", "notifications.envoy.resume.>", "notifications.envoy.takeover.>",
		"envoy.private.direct_send.>", "notifications.envoy.github_rate.>",
	}
	row := rowOf(t, topology.Stream)
	h.update(t, topology.Stream, func(config *nats.StreamConfig) {
		config.Subjects, config.MaxBytes = slices.Clone(deployed), row.Config().MaxBytes/2
	})
	recordInput(t, "off")
	record := &command.FakeRecord{}
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), stderr.String())
	config, _ := h.streamOf(t, topology.Stream)
	require.Equal(t, row.Config().MaxBytes, config.MaxBytes, "the run left the stream's limit")
	require.ElementsMatch(t, deployed, config.Subjects)
	var owed []string
	for _, entry := range readRecordOf(t, record).owed {
		if entry["store"] == topology.Stream {
			require.Equal(t, "lane key", entry["reason"], "%v", entry)
			owed = append(owed, entry["subject"])
		}
	}
	require.ElementsMatch(t, row.Config().Subjects, append(owed, deployed...))
}

// The rows run in order on one three-member hub. The first takes the hub as startHub leaves it
// unprepared, with only the copied buckets and the reserved streams made; each later one takes it
// as startHub's prepare leaves it (prepare). The session age's row runs last: its apply restamps
// every store, which prepare would undo only by making every store again.
//
//nolint:paralleltest // it sets the environment, and each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyOnOneHub(t *testing.T) {
	h := startHub(t, calloutBinary(t), false, "")
	t.Run("apply holds the reserved rows", func(t *testing.T) { applyHoldsTheReservedRows(t, h) })
	for _, row := range []struct {
		name string
		run  func(t *testing.T, h *commandHub)
	}{
		{"apply adds no subject without the lanes setting", applyAddsNoSubjectWithoutTheLanesSetting},
		{"apply exits by the hold after a refusal", applyExitsByTheHoldAfterARefusal},
		{"apply names what makes something smaller and passes", applyNamesWhatMakesSomethingSmallerAndPasses},
		{"apply names or makes a missing store", applyNamesOrMakesAMissingStore},
		{"apply writes its record", applyWritesItsRecord},
		{"apply changes stores in a cut stack's own environment", applyChangesStoresInACutStacksOwnEnvironment},
		{"apply connects once", applyConnectsOnce},
		{"apply takes the session age from the environment", takesTheSessionAgeFromTheEnvironment},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.prepare(t)
			row.run(t, h)
		})
	}
}

// prepare makes the hub as startHub's prepare leaves it, whatever the row before left: it deletes
// each stream that is none of defaultRows and each of those that differs from its row in anything
// its row does not owe, a setting that no apply sets among them, applies the table and waits for every
// copy.
func (h *commandHub) prepare(t *testing.T) {
	t.Helper()
	rows := defaultRows()
	declared := map[string]bool{}
	for _, store := range rows {
		declared[store.Name()] = true
	}
	differences, err := reconcile.Check(testwait.Context(t), h.adminConn, rows, reconcile.Options{})
	require.NoError(t, err)
	stale := map[string]bool{}
	for _, difference := range differences {
		switch difference.Owing {
		case 0, reconcile.OwedSmaller, reconcile.OwedFirstLimit, reconcile.OwedFirstAge, reconcile.OwedNewerRelease:
			stale[difference.Stream] = true
		}
	}
	for _, name := range h.streamNames(t) {
		if !declared[name] || stale[name] {
			h.delete(t, name)
		}
	}
	_, err = reconcile.Apply(testwait.Context(t), h.adminConn, rows, reconcile.Options{MakeMissing: true})
	require.NoError(t, err)
	h.settle(t)
	differences, err = reconcile.Check(testwait.Context(t), h.adminConn, rows, reconcile.Options{})
	require.NoError(t, err)
	for _, difference := range differences {
		require.NotEmpty(t, difference.Owed, "after its preparation the hub holds %v, which its row does not owe", difference)
	}
}

// A malformed pod input exits 2 before apply connects.
//
//nolint:paralleltest // it sets the environment.
func TestTopologyApplyReadsItsPodInputBeforeItConnects(t *testing.T) {
	for _, row := range []struct {
		name, key, value string
	}{
		{"a hold of another value", "ENVOY_TOPOLOGY_HOLD", "on"},
		{"a repair of another value", "ENVOY_COPIED_BUCKET_REPAIR", "recreate"},
		{"a create word without a record", "ENVOY_COPIED_BUCKET_REPAIR", "create:envoy_interests"},
		{"a malformed record name", "ENVOY_TOPOLOGY_REPORT", "envoy-topology-report"},
		{"a stand-up of another value", "ENVOY_TOPOLOGY_STAND_UP", "0"},
		{"an empty stand-up", "ENVOY_TOPOLOGY_STAND_UP", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, key := range []string{"ENVOY_TOPOLOGY_HOLD", "ENVOY_COPIED_BUCKET_REPAIR", "ENVOY_TOPOLOGY_REPORT", "ENVOY_TOPOLOGY_STAND_UP"} {
				unsetenv(t, key)
			}
			t.Setenv(row.key, row.value)
			url, finish := connectionProbe(t)
			var stdout, stderr bytes.Buffer
			require.Equal(t, 2, command.Command(testwait.Context(t), []string{"apply", "--servers", url, "--token-file", "unread-token"}, &stdout, &stderr))
			require.Empty(t, stdout.String())
			require.Contains(t, stderr.String(), row.key)
			finish()
		})
	}
}
