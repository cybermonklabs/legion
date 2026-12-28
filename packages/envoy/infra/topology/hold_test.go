//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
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

func heldLine(stdout, stream string) bool {
	return slices.ContainsFunc(lines(stdout), func(line string) bool { return strings.HasPrefix(line, "held stream "+stream+": ") })
}

func readRecordOf(t *testing.T, record *command.FakeRecord) readRecord {
	t.Helper()
	read, err := readAgreedRecord(record.Data)
	require.NoError(t, err, "%v", record.Data)
	return read
}

// Under ENVOY_TOPOLOGY_HOLD unset or reserved, on a stack that has not cut, apply makes a reserved
// row's missing stream only where its create captures no protected family: given the fixture
// max_msg_size of ENVOY_NOTIFICATIONS, it makes nothing of that stream, prints it and its declared
// consumer owed, refuses neither, makes every other row, and exits 0, its record reading passed with
// the owed reasons waiting for the auth service and topology job.
// Once the operator has made the stream, as production holds it with no max_msg_size, the held
// apply makes the declared consumer it lacks, sends nothing for the stream, owes its keyed lanes,
// fast batches and max_msg_size, the last unresolved in its record, and refuses a raise it would
// make without the hold, exiting 0. Under off it makes the raise. The breaks it catches are a
// reserved stream made with its protected captures or changed under the hold, a missing declared
// consumer left unmade, an owed max_msg_size left out of the record, and a non-zero exit for the
// hold's skip.
func applyHoldsTheReservedRows(t *testing.T, h *commandHub) {
	h.delete(t, topology.Stream)
	t.Setenv("ENVOY_TOPOLOGY_REPORT", "envoy/envoy-topology-report")
	unsetenv(t, "ENVOY_TOPOLOGY_HOLD")
	row := rowOf(t, topology.Stream)
	record := &command.FakeRecord{}
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply", fixtureMsgSizeArgs()...), &stdout, &stderr, record), stderr.String())
	require.False(t, heldLine(stdout.String(), topology.Stream), stdout.String())
	_, there := h.streamOf(t, topology.Stream)
	require.False(t, there, "the held apply made the reserved stream with its protected captures")
	_, there = h.streamOf(t, topology.MeasureStream)
	require.True(t, there, "the held apply left another row unmade")
	require.Contains(t, stdout.String(), "left stream ENVOY_NOTIFICATIONS unmade: waiting for the auth service: ")
	require.Contains(t, stdout.String(), "left consumer clickhouse-notifications on stream ENVOY_NOTIFICATIONS unmade: ")
	read := readRecordOf(t, record)
	require.Equal(t, "passed", read.result)
	require.Empty(t, read.refused)
	require.Equal(t, []map[string]string{
		{"store": "ENVOY_NOTIFICATIONS", "reason": "waiting for the auth service"},
		{"store": "ENVOY_NOTIFICATIONS", "consumer": "clickhouse-notifications", "reason": "topology job"},
	}, slices.DeleteFunc(read.owed, func(owed map[string]string) bool { return owed["store"] != topology.Stream }))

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
	testnats.AwaitConsumerCopies(t, h.admin, topology.Stream, topology.ClickHouseNotificationsDurable, made.Replicas)
	for _, subject := range watch.take(t) {
		require.True(t, strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.clickhouse-notifications"),
			"the held apply sent %s, want only the create of the reserved stream's missing consumer", subject)
	}
	require.Equal(t, []string{
		`ENVOY_NOTIFICATIONS allow_batched true`,
		`ENVOY_NOTIFICATIONS subjects "notifications.envoy.brokerwake.>"`,
		`ENVOY_NOTIFICATIONS subjects "notifications.envoy.notice.>"`,
		fmt.Sprintf("ENVOY_NOTIFICATIONS max_msg_size at least %d", 87_791+topology.FastBatchRequestInfoHeaderMaxBytes),
	}, owedFields(stdout.String()))
	read = readRecordOf(t, record)
	require.Equal(t, "passed", read.result)
	require.Contains(t, read.owed, map[string]string{"store": "ENVOY_NOTIFICATIONS", "field": "max_msg_size", "reason": "unresolved"})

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

// A limit above its row is refused and keeps the hub's value while the store's other fields
// apply; the run exits 0 under the hold and 1 under off. The break it catches is an exit that does
// not follow the hold.
func applyExitsByTheHoldAfterARefusal(t *testing.T, h *commandHub) {
	for _, row := range []struct {
		hold string
		code int
	}{{"reserved", 0}, {"off", 1}} {
		h.update(t, topology.MeasureStream, func(config *nats.StreamConfig) {
			config.MaxBytes, config.Duplicates = 2<<20, time.Minute
		})
		t.Setenv("ENVOY_TOPOLOGY_HOLD", row.hold)
		var stdout, stderr bytes.Buffer
		require.Equal(t, row.code, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), "%s: %s", row.hold, stderr.String())
		require.Contains(t, stderr.String(), "stream ENVOY_MEASURE: max_bytes is 2097152, declared 1048576")
		config, _ := h.streamOf(t, topology.MeasureStream)
		require.EqualValues(t, 2<<20, config.MaxBytes, row.hold)
		require.Equal(t, 2*time.Minute, config.Duplicates, "%s: the store's other field did not apply", row.hold)
	}
}

// apply makes no bucket a listener copies: it names each missing one, envoy_roles as any other, with
// the repair that ENVOY_COPIED_BUCKET_REPAIR selects; it applies every other row and exits 1 under
// every hold value. Once the buckets are made, it exits 0. Any other value of the variable exits 2.
// The breaks it catches are an apply that makes a copied bucket again, empty, a repair that names a
// command the hub cannot run, and a repair on check's line: the deployment's reader of check's
// output knows a missing row by that whole line, and reads a longer one as no verdict.
func applyNamesTheRepairOfAMissingCopiedBucket(t *testing.T, h *commandHub) {
	interests, roles := "KV_"+topology.InterestBucket, "KV_"+topology.RoleClaimBucket
	for _, name := range []string{interests, roles, topology.MeasureStream} {
		h.delete(t, name)
	}
	for _, repair := range []struct{ value, want string }{
		{"", "make it with `envoy-infra buckets create`, with `--break-glass` until the auth service's cutover, by the runbook at packages/envoy/infra/README.md#envoy-infra-buckets"},
		{"create", "make it with plain `envoy-infra buckets create`, by the runbook at packages/envoy/infra/README.md#envoy-infra-buckets"},
		{"restore", "follow Recovery of the hub in the hub's manual, packages/envoy/infra/docs/nats-hub.md#recovery-of-the-hub"},
	} {
		for _, hold := range []string{"reserved", "off"} {
			t.Run("repair "+repair.value+", hold "+hold, func(t *testing.T) {
				if repair.value == "" {
					unsetenv(t, "ENVOY_COPIED_BUCKET_REPAIR")
				} else {
					t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", repair.value)
				}
				t.Setenv("ENVOY_TOPOLOGY_HOLD", hold)
				var stdout, stderr bytes.Buffer
				require.Equal(t, 1, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), stderr.String())
				for _, bucket := range []string{interests, roles} {
					require.True(t, slices.ContainsFunc(lines(stderr.String()), func(line string) bool {
						return strings.Contains(line, "stream "+bucket+" is missing") && strings.Contains(line, repair.want)
					}), "no line names %s missing with %q: %s", bucket, repair.want, stderr.String())
					_, there := h.streamOf(t, bucket)
					require.False(t, there, "apply made the copied bucket %s", bucket)
				}
				if repair.value == "restore" {
					require.NotContains(t, stderr.String(), "envoy-infra buckets", "the repair names a command that this hub cannot run")
				}
				_, there := h.streamOf(t, topology.MeasureStream)
				require.True(t, there, "apply stopped at a missing copied bucket")
			})
		}
	}
	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "restore")
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, command.Command(testwait.Context(t), h.args("check"), &stdout, &stderr), stderr.String())
	for _, bucket := range []string{interests, roles} {
		require.Contains(t, lines(stdout.String()), "stream "+bucket+" is missing")
	}

	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "recreate")
	require.Equal(t, 2, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr))
	require.Contains(t, stderr.String(), "ENVOY_COPIED_BUCKET_REPAIR")

	t.Setenv("ENVOY_COPIED_BUCKET_REPAIR", "create")
	for _, name := range []string{interests, roles} {
		h.makeCopied(t, rowOf(t, name))
	}
	h.settle(t)
	stderr.Reset()
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), stderr.String())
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
	t.Setenv("ENVOY_TOPOLOGY_AUTH_SWITCH", "off")
	t.Setenv("ENVOY_TOPOLOGY_CUT_STATE", "set")
	t.Setenv("ENVOY_TOPOLOGY_AUTH_GENERATIONS", "envoy/envoy-broker=7,legion/cipherd=3")
	t.Setenv("ENVOY_TOPOLOGY_HOLD", hold)
}

// apply records its run in the ConfigMap ENVOY_TOPOLOGY_REPORT names. Its first write replaces the
// shared fields, a fresh run id, the digest of the listing that list --json prints, no result,
// refused, owed or failure, with job-hold, and keeps every other key; its end write sets the
// result: passed, ENVOY_CONTROL and ENVOY_NOTIFICATIONS' max_msg_size left owed as unresolved;
// refused, naming the difference; failed, naming the error. Outside the stand-up input, on a stack
// with a callout, generations that are empty or missing write no job-hold and fail the run, naming
// the input; under the stand-up input and on a stack with no callout the run writes no job-hold,
// no failure for it, and passes. A run whose id another run's replaced writes no result, and so
// does an end write that meets another write: under another run's id it exits by its other rules,
// under its own it exits 1. A first write that another run's write meets ends the run, which leaves
// that run's record and the hub as they are. A run with the variable unset reads and writes no
// record.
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
			"owed": "[]", "failure": "earlier", "job-hold": "earlier", "kept": "a key of another writer"}}
		code, stderr := apply(t, record)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, "envoy/envoy-topology-report", record.Named)
		require.Equal(t, 2, record.Writes)
		read := readRecordOf(t, record)
		require.NotEqual(t, other, read.runID)
		require.Equal(t, digest, read.digest)
		require.Equal(t, "passed", read.result)
		require.False(t, read.hasRefused)
		require.Contains(t, read.owed, map[string]string{"store": "ENVOY_CONTROL", "reason": "unresolved"})
		require.Contains(t, read.owed, map[string]string{"store": "ENVOY_NOTIFICATIONS", "field": "max_msg_size", "reason": "unresolved"})
		require.Equal(t, &heldJob{Hold: "off", RunID: read.runID, Generations: map[string]int64{"envoy/envoy-broker": 7, "legion/cipherd": 3}}, read.jobHold)
		require.Equal(t, "a key of another writer", record.Data["kept"])
		require.True(t, liftable(read, digest))
	})

	t.Run("its first write over an earlier run's record", func(t *testing.T) {
		recordInput(t, "off")
		var started map[string]string
		record := &command.FakeRecord{
			Data: map[string]string{"run-id": other, "digest": digest, "result": "passed",
				"job-hold": `{"hold":"reserved","runId":"` + other + `","generations":{"envoy/envoy-broker":6}}`},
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
		require.Equal(t, &heldJob{Hold: "off", RunID: read.runID, Generations: map[string]int64{"envoy/envoy-broker": 7, "legion/cipherd": 3}}, read.jobHold)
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

	for _, row := range []struct {
		name string
		env  map[string]string
		code int
	}{
		{"empty generations with the switch read", map[string]string{"ENVOY_TOPOLOGY_AUTH_GENERATIONS": ""}, 1},
		{"missing generations with the switch read", nil, 1},
		{"no generations under the stand-up input", map[string]string{"ENVOY_TOPOLOGY_STAND_UP": "1", "ENVOY_TOPOLOGY_CUT_STATE": "unset", "ENVOY_TOPOLOGY_AUTH_SWITCH": ""}, 0},
		{"no generations on a stack with no callout", map[string]string{"ENVOY_TOPOLOGY_CUT_STATE": "unset", "ENVOY_TOPOLOGY_AUTH_SWITCH": ""}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			recordInput(t, "off")
			unsetenv(t, "ENVOY_TOPOLOGY_AUTH_GENERATIONS")
			for key, value := range row.env {
				t.Setenv(key, value)
			}
			record := &command.FakeRecord{Data: map[string]string{"job-hold": `{"hold":"off"}`}}
			code, stderr := apply(t, record)
			require.Equal(t, row.code, code, stderr)
			require.Equal(t, `{"hold":"off"}`, record.Data["job-hold"], "a run with no generations wrote job-hold")
			if row.code == 0 {
				require.Equal(t, "passed", record.Data["result"])
				require.NotContains(t, record.Data, "failure")
				return
			}
			require.Equal(t, "failed", record.Data["result"])
			require.Contains(t, record.Data["failure"], "ENVOY_TOPOLOGY_AUTH_GENERATIONS names no auth-service Deployment")
		})
	}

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
		h.update(t, topology.MeasureStream, func(config *nats.StreamConfig) { config.MaxBytes = 2 << 20 })
		record := &command.FakeRecord{}
		code, stderr := apply(t, record)
		require.Equal(t, 0, code, stderr)
		read := readRecordOf(t, record)
		require.Equal(t, "refused", read.result)
		require.Contains(t, read.refused, map[string]string{"store": "ENVOY_MEASURE", "consumer": "", "field": "max_bytes", "hub": "2097152", "row": "1048576"})
		require.Equal(t, "reserved", read.jobHold.Hold)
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
	})
}

// apply's first request probes the grant: the pre-cut grant answers the probe's create with a
// JetStream error, and a grant without that create refuses it. A run goes on only where the probe
// shows the grant its pod input expects, and otherwise exits 1 without acting: it writes no
// record and sends no write. The break it catches is a run that acts under a grant it did not
// expect.
func applyGoesOnOnlyUnderTheGrantItsPodInputExpects(t *testing.T, h *commandHub) {
	preCut := h.args("apply")
	postCut := []string{"apply", "--servers", h.url, "--seed-file", h.postCutSeedFile}
	for _, row := range []struct {
		name, switchValue string
		args              []string
		shows             string
	}{
		{"the topology grant, expecting it", "off", preCut, ""},
		{"the topology grant, expecting the post-cut grant", "on", preCut, "the pre-cut grant"},
		{"the post-cut grant, expecting it", "on", postCut, ""},
		{"the post-cut grant, expecting the pre-cut grant", "off", postCut, "the post-cut grant"},
	} {
		t.Run(row.name, func(t *testing.T) {
			recordInput(t, "reserved")
			t.Setenv("ENVOY_TOPOLOGY_AUTH_SWITCH", row.switchValue)
			watch := h.watchWrites(t)
			record := &command.FakeRecord{}
			var stdout, stderr bytes.Buffer
			code := command.CommandWithRecord(testwait.Context(t), row.args, &stdout, &stderr, record)
			if row.shows == "" {
				require.Equal(t, 0, code, stderr.String())
				require.Equal(t, 2, record.Writes)
				return
			}
			require.Equal(t, 1, code, stderr.String())
			require.Contains(t, stderr.String(), "exits without acting: the probe shows "+row.shows)
			require.Equal(t, command.FakeRecord{}, *record)
			require.Empty(t, stdout.String())
			require.Empty(t, watch.take(t))
		})
	}
}

// The run has a second URL, and the hub still takes connections when the run's own ends, so nothing
// but the client's own setting keeps the run from going on over another.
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
	require.Equal(t, "failed", record.Data["result"])
}

// A probe that gets neither a JetStream answer nor the server's refusal within its wait, or any
// other outcome, such as no responder, ends the run without acting: it exits 1, sends no request
// after the probe and writes nothing.
//
//nolint:paralleltest // it sets the environment and the probe's wait.
func TestTopologyApplyExitsWithoutActingWhenItsProbeShowsNoGrant(t *testing.T) {
	todaysApply(t)
	t.Setenv("ENVOY_TOPOLOGY_REPORT", "envoy/envoy-topology-report")
	command.ShortenProbeWait(t, 200*time.Millisecond)
	_, url := testnats.StartConfig(t, "", nil, true)
	token := writeFile(t, t.TempDir(), listedAccount, listedToken)
	for _, row := range []struct {
		name, swallow, want string
	}{
		{"no answer within the wait", command.ProbeSubject, "had neither a JetStream answer nor the server's refusal within 200ms"},
		{"no responder", "", "no responders"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 30*time.Second)
			defer cancel()
			var watcher *nats.Conn
			var requests chan *nats.Msg
			if row.swallow != "" {
				var err error
				watcher, err = nats.Connect(url, nats.Name(t.Name()))
				require.NoError(t, err)
				t.Cleanup(watcher.Close)
				requests = make(chan *nats.Msg, 16)
				_, err = watcher.ChanSubscribe("$JS.API.>", requests)
				require.NoError(t, err)
				require.NoError(t, watcher.FlushWithContext(ctx))
			}
			record := &command.FakeRecord{}
			var stdout, stderr bytes.Buffer
			require.Equal(t, 1, command.CommandWithRecord(ctx, []string{"apply", "--servers", url, "--token-file", token}, &stdout, &stderr, record))
			require.Contains(t, stderr.String(), "exits without acting")
			require.Contains(t, stderr.String(), row.want)
			require.Equal(t, command.FakeRecord{}, *record)
			if watcher != nil {
				require.NoError(t, watcher.FlushWithContext(ctx))
				var subjects []string
				for len(requests) > 0 {
					subjects = append(subjects, (<-requests).Subject)
				}
				require.Equal(t, []string{command.ProbeSubject}, subjects)
			}
		})
	}
}

// The rows run in order on one three-member hub. The first takes the hub as startHub leaves it
// unprepared, with only the copied buckets and the reserved streams made; each later one takes it
// as startHub's prepare leaves it (prepare). The session age's row runs last: its apply restamps
// every store, which prepare would undo only by making every store again.
//
//nolint:paralleltest // it sets the environment, and each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyAndDenyCheckOnOneHub(t *testing.T) {
	h := startHub(t, calloutBinary(t), false)
	t.Run("apply holds the reserved rows", func(t *testing.T) { applyHoldsTheReservedRows(t, h) })
	for _, row := range []struct {
		name string
		run  func(t *testing.T, h *commandHub)
	}{
		{"apply withholds protected captures", applyWithholdsProtectedCaptures},
		{"deny-check judges each family the run would capture", denyCheckJudgesEachFamilyTheRunWouldCapture},
		{"apply judges a first creation by the login level", applyJudgesAFirstCreationByTheLoginLevel},
		{"apply reads the login level before each create", applyReadsTheLoginLevelBeforeEachCreate},
		{"a standing stream is widened by the login level", aStandingStreamIsWidenedByTheLoginLevel},
		{"apply makes no protected stream on a cut stack", applyMakesNoProtectedStreamOnACutStack},
		{"deny-check names what the level reaches", denyCheckNamesWhatTheLevelReaches},
		{"apply exits by the hold after a refusal", applyExitsByTheHoldAfterARefusal},
		{"apply names the repair of a missing copied bucket", applyNamesTheRepairOfAMissingCopiedBucket},
		{"apply writes its record", applyWritesItsRecord},
		{"apply goes on only under the grant its pod input expects", applyGoesOnOnlyUnderTheGrantItsPodInputExpects},
		{"apply connects once", applyConnectsOnce},
		{"apply leaves the control stream unmade and exits zero", applyLeavesTheControlStreamUnmadeAndExitsZero},
		{"apply takes the session age from the environment", takesTheSessionAgeFromTheEnvironment},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.prepare(t)
			row.run(t, h)
		})
	}
}

// prepare makes the hub as startHub's prepare leaves it, whatever the row before left: it deletes
// each stream the table does not declare and each declared one that differs from its row, at the
// fixture max_msg_size, in anything its owners do not owe, makes each copied bucket and reserved
// stream the hub then lacks as startHub does, applies the table and waits for every copy.
func (h *commandHub) prepare(t *testing.T) {
	t.Helper()
	declared := map[string]bool{}
	var rows []topology.Store
	for _, store := range topology.Declared() {
		declared[store.Name()] = true
		rows = append(rows, atFixtureMsgSize(store))
	}
	differences, err := reconcile.Check(testwait.Context(t), h.adminConn, rows, nil)
	require.NoError(t, err)
	stale := map[string]bool{}
	for _, difference := range differences {
		if difference.Owed == "" {
			stale[difference.Stream] = true
		}
	}
	var names []string
	for name := range h.admin.StreamNames(nats.Context(testwait.Context(t))) {
		names = append(names, name)
	}
	for _, name := range names {
		if !declared[name] || stale[name] {
			h.delete(t, name)
		}
	}
	for _, store := range topology.Declared() {
		if _, there := h.streamOf(t, store.Name()); there {
			continue
		}
		switch {
		case store.Copied:
			h.makeCopied(t, store)
		case store.Reserved:
			h.makeReserved(t, store)
		}
	}
	_, err = reconcile.Apply(testwait.Context(t), h.adminConn, topology.Declared(), reconcile.Options{})
	require.NoError(t, err)
	h.settle(t)
	differences, err = reconcile.Check(testwait.Context(t), h.adminConn, rows, nil)
	require.NoError(t, err)
	for _, difference := range differences {
		require.NotEmpty(t, difference.Owed, "after its preparation the hub holds %v, which its owners do not owe", difference)
	}
}

// A malformed pod input exits 2 before apply connects; a pod input under which the run expects no
// grant exits 1 without acting, also before it connects.
//
//nolint:paralleltest // it sets the environment.
func TestTopologyApplyReadsItsPodInputBeforeItConnects(t *testing.T) {
	for _, row := range []struct {
		name string
		env  map[string]string
		code int
	}{
		{"a hold of another value", map[string]string{"ENVOY_TOPOLOGY_HOLD": "on", "ENVOY_TOPOLOGY_CUT_STATE": "unset"}, 2},
		{"a repair of another value", map[string]string{"ENVOY_COPIED_BUCKET_REPAIR": "recreate", "ENVOY_TOPOLOGY_CUT_STATE": "unset"}, 2},
		{"a malformed switch", map[string]string{"ENVOY_TOPOLOGY_AUTH_SWITCH": "yes"}, 2},
		{"a malformed record name", map[string]string{"ENVOY_TOPOLOGY_REPORT": "envoy-topology-report", "ENVOY_TOPOLOGY_CUT_STATE": "unset"}, 2},
		{"malformed generations", map[string]string{"ENVOY_TOPOLOGY_REPORT": "envoy/envoy-topology-report", "ENVOY_TOPOLOGY_AUTH_GENERATIONS": "envoy/envoy-broker", "ENVOY_TOPOLOGY_CUT_STATE": "unset"}, 2},
		{"the cut state set with no switch value", map[string]string{"ENVOY_TOPOLOGY_CUT_STATE": "set"}, 1},
		{"a render that predates the pod input", map[string]string{}, 1},
		{"the switch mixed", map[string]string{"ENVOY_TOPOLOGY_AUTH_SWITCH": "mixed", "ENVOY_TOPOLOGY_CUT_STATE": "set"}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, key := range []string{"ENVOY_TOPOLOGY_HOLD", "ENVOY_COPIED_BUCKET_REPAIR", "ENVOY_TOPOLOGY_REPORT", "ENVOY_TOPOLOGY_AUTH_GENERATIONS",
				"ENVOY_TOPOLOGY_AUTH_SWITCH", "ENVOY_TOPOLOGY_STAND_UP", "ENVOY_TOPOLOGY_CUT_STATE"} {
				unsetenv(t, key)
			}
			for key, value := range row.env {
				t.Setenv(key, value)
			}
			url, finish := connectionProbe(t)
			var stdout, stderr bytes.Buffer
			require.Equal(t, row.code, command.Command(testwait.Context(t), []string{"apply", "--servers", url, "--token-file", "unread-token"}, &stdout, &stderr))
			require.Empty(t, stdout.String())
			if row.code == 1 {
				require.Contains(t, stderr.String(), "exits without acting")
			}
			finish()
		})
	}
}
