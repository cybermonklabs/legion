//go:build unix

package topology_test

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	newStoresInGlobal = "ENVOY_NEW_STORES_IN_GLOBAL"
	waitingStream     = "KV_" + topology.SessionRecordsBucket
	madeWaiting       = "made stream " + waitingStream
)

// waitingStreams are written out, so that a mark for $G on a row that must wait fails these tests.
var waitingStreams = []string{waitingStream, "KV_envoy_fanout", "KV_envoy_fanout_liveness"}

func madeRow(row string) string { return "made " + row }

func leftRow(row string) string { return "left " + row + " unmade: " + reconcile.AwaitedAccounts }

func owedRow(row string) string { return row + " is missing: owed, " + reconcile.AwaitedAccounts }

func onStream(line string, streams []string) bool {
	return slices.ContainsFunc(streams, func(stream string) bool { return strings.HasSuffix(line, "stream "+stream) })
}

func everyLine() []string { return append(madeUnder(0, defaultRows()), readerLines()...) }

func rowsBut(streams []string) []topology.Store {
	return slices.DeleteFunc(defaultRows(), func(row topology.Store) bool { return slices.Contains(streams, row.Name()) })
}

// linesOf is line of each stream of streams and of each consumer that apply makes on it, in apply's order.
func linesOf(line func(row string) string, streams ...string) []string {
	var got []string
	for _, made := range everyLine() {
		if onStream(made, streams) {
			got = append(got, line(strings.TrimPrefix(made, "made ")))
		}
	}
	return got
}

func madeLinesInGlobal() []string {
	got := everyLine()
	for i, made := range got {
		if onStream(made, waitingStreams) {
			got[i] = leftRow(strings.TrimPrefix(made, "made "))
		}
	}
	return got
}

func requireRun(t *testing.T, args, stdout []string) {
	t.Helper()
	var out, errs bytes.Buffer
	require.Equal(t, 0, command.Command(testwait.Context(t), args, &out, &errs), "%s\n%s", out.String(), errs.String())
	require.Equal(t, stdout, lines(out.String()), "the lines of topology %s", args[0])
	require.Empty(t, errs.String())
}

// On a hub without accounts, apply makes every store but those that the table marks for no place in
// $G: it sends no create of one or of a consumer on it, names each and exits 0, and a check after it
// names them and exits 0. The log's readers stand on a store that stays in $G, so apply makes them, and
// check misses one that is gone. The setting that names a store lets apply make it, and from then on it
// is a store like any other.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod, and this test sets the environment.
func TestTopologyApplyLeavesANewStoreUnmadeOnAHubWithoutAccounts(t *testing.T) {
	h := startHub(t, calloutBinary(t), false, "")
	watch := h.watchWrites(t)
	t.Setenv(newStoresInGlobal, "")
	requireRun(t, h.args("apply", "--set", "one"), madeLinesInGlobal())
	created, owed := watch.take(t), linesOf(owedRow, waitingStreams...)
	require.Len(t, created, len(everyLine())-len(owed))
	for _, stream := range waitingStreams {
		require.NotContains(t, created, "$JS.API.STREAM.CREATE."+stream)
		_, err := h.admin.StreamInfo(stream, nats.Context(testwait.Context(t)))
		require.ErrorIs(t, err, nats.ErrStreamNotFound)
	}
	h.settle(t, rowsBut(waitingStreams)...)
	requireRun(t, h.args("check", "--set", "one"), owed)

	gone := topology.FanoutLogReaders()[0]
	require.NoError(t, h.admin.DeleteConsumer(gone.Stream, gone.Consumer.Config.Durable, nats.Context(testwait.Context(t))))
	reader := "consumer " + gone.Consumer.Config.Durable + " on stream " + gone.Stream
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, command.Command(testwait.Context(t), h.args("check", "--set", "one"), &stdout, &stderr), stderr.String())
	require.Equal(t, append(owed, reader+" is missing"), lines(stdout.String()))

	still := waitingStreams[1:]
	t.Setenv(newStoresInGlobal, topology.MeasureStream+","+waitingStream)
	requireRun(t, h.args("apply", "--set", "one"), slices.Concat([]string{madeWaiting}, linesOf(leftRow, still...), []string{madeRow(reader)}))
	h.settle(t, rowsBut(still)...)
	t.Setenv(newStoresInGlobal, "")
	requireRun(t, h.args("check", "--set", "one"), linesOf(owedRow, still...))
	requireRun(t, h.args("apply", "--set", "one"), linesOf(leftRow, still...))
}

// On a hub whose login is in an account of its own, apply makes every store with the setting unset. A
// run that gets no answer about its account leaves those stores unmade as in $G, says why and exits 0.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod, and this test sets the environment.
func TestTopologyApplyMakesEveryStoreInAnAccountOfTheHub(t *testing.T) {
	seed, public := testnats.User(t)
	cluster := testnats.StartClusterConfigWithSeed(t, 3, fmt.Sprintf(
		"jetstream { max_file_store: %d }\naccounts { ENVOY { jetstream: enabled, users: [ { nkey: %q } ] } }\n",
		int64(testnats.LargeFileStoreLimit), public), seed)
	seedFile := writeFile(t, t.TempDir(), "topology.seed", seed)
	t.Setenv(newStoresInGlobal, "")

	url := cluster.Servers[0].URL()
	conn, err := testnats.ConnectSeed(t, url, seed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	h := &commandHub{admin: js}
	addNotifications(t, js)

	silent := testnats.StartProxy(t, url)
	for _, run := range []struct {
		word string
		want []string
	}{{"apply", madeLinesInGlobal()}, {"check", linesOf(owedRow, waitingStreams...)}} {
		withheld := silent.Withhold(natsgrant.LoginSubject, "")
		var stdout, stderr bytes.Buffer
		code := command.Command(testwait.Context(t), []string{run.word, "--set", "one", "--servers", silent.URL(), "--seed-file", seedFile}, &stdout, &stderr)
		withheld.Release()
		require.Equal(t, 0, code, stderr.String())
		require.Equal(t, run.want, lines(stdout.String()))
		require.Len(t, lines(stderr.String()), 1)
		require.Contains(t, stderr.String(), natsgrant.LoginSubject)
		require.Contains(t, stderr.String(), "treats this account as $G")
		h.settle(t, rowsBut(waitingStreams)...)
	}
	requireRun(t, []string{"apply", "--set", "one", "--servers", url, "--seed-file", seedFile}, linesOf(madeRow, waitingStreams...))
}

// A grant that refuses the question about the account is no server that stays silent: apply names the
// refused subject and waits for the grant within --admit-wait, as for every other refused request.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod, and this test sets the environment.
func TestTopologyApplyWaitsForTheGrantOfItsQuestion(t *testing.T) {
	full := natsgrant.Topology()
	h, file := startGrantHub(t, calloutBinary(t), withoutOwnLogin(full))
	t.Setenv(newStoresInGlobal, "")
	r := applyWithin(t, h.args("apply", "--set", "one"), time.Minute, 0, func(string) {
		if err := file.write(full); err != nil {
			t.Errorf("widen the grant: %v", err)
		}
	}, nil)
	require.Equal(t, []refusedLine{{0, natsgrant.LoginSubject}}, r.refused)
	require.Equal(t, madeLinesInGlobal(), lines(r.stdout))
}

//nolint:paralleltest // this test sets the environment.
func TestTopologyRefusesANewStoreTheTableDoesNotDeclare(t *testing.T) {
	seed, _ := testnats.User(t)
	seedFile := writeFile(t, t.TempDir(), "topology.seed", seed)
	for _, value := range []string{"KV_envoy_nothing", waitingStream + ",", "ALL"} {
		t.Setenv(newStoresInGlobal, value)
		for _, word := range []string{"apply", "check"} {
			var stdout, stderr bytes.Buffer
			args := []string{word, "--servers", "nats://" + testport.Refused(t), "--seed-file", seedFile}
			require.Equal(t, 2, command.Command(testwait.Context(t), args, &stdout, &stderr), stderr.String())
			require.Contains(t, stderr.String(), fmt.Sprintf("%s is %q", newStoresInGlobal, value))
			require.Empty(t, stdout.String())
		}
	}
}

// A run on a connection that names no account leaves a store unmade that the next run, on one that does,
// makes. The command lists the store once, as made.
func TestTopologyApplyListsAStoreItLeftAndThenMadeOnce(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 19, 5, 0, 0, 0, time.UTC)
	made := reconcile.Change{Stream: waitingStream}
	left := reconcile.Change{Stream: waitingStream, Owed: reconcile.AwaitedAccounts}
	last := reconcile.Change{Stream: topology.CIReceiptsStream}
	apply := &standIn{answers: []applyRun{
		{made: []reconcile.Change{left}, err: noPlacement("no suitable peers for placement, peer offline")},
		{made: []reconcile.Change{made, last}},
	}}
	fake := clocktest.New(start)
	returned := startWait(testwait.Context(t), fake, io.Discard, 0, apply.apply)
	fake.AwaitArmedAt(t, "the pause before the second apply", start.Add(command.MomentaryPause))
	fake.Set(start.Add(command.MomentaryPause))
	got := testwait.Receive(t, "the wait's return after the second apply", returned)
	require.NoError(t, got.err)
	require.Equal(t, []reconcile.Change{made, last}, got.made)
}
