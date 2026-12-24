//go:build unix

package topology_test

import (
	"bytes"
	"context"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	"errors"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	"encoding/json"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	"runtime"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	"slices"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// TestMain owns calloutd's cached build and removes it when the tests end.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// The listed service and an account no entry lists each have a token file, so an unlisted
// account's refusal is distinct from a token calloutd cannot read.
const (
	listedAccount   = "system:serviceaccount:envoy:topology"
	listedToken     = "token-of-the-topology-account"
	unlistedAccount = "system:serviceaccount:envoy:unlisted-topology"
	unlistedToken   = "token-of-the-unlisted-topology-account"
)

// serverAuthorizationRefusal is the server's connect error text, whose capitalization nats.go
// preserves even though errors.Is identifies it with the lowercase ErrAuthorization sentinel.
const serverAuthorizationRefusal = "nats: Authorization Violation"

// commandHub owns a three-member callout hub, its admin connection and the command's files.
// Both connections use member zero, where the write watcher observes every API request.
type commandHub struct {
	url, tokenFile, unlistedFile, seedFile, seed string
	adminConn                                    *nats.Conn
	admin                                        nats.JetStreamContext
}

// calloutBinary is calloutd: the build Bazel declares (cmdtest's ENVOY_TEST_BINARIES), else a go
// build from the Envoy module's root, which cmdtest names from the test's own package (Dir).
func calloutBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: filepath.Join("..", ".."), Target: "./internal/testnats/cmd/calloutd"})
}

// writeFile writes a credential readable only by this test and returns its path.
func writeFile(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(value+"\n"), 0o600))
	return path
}

// startHub starts calloutd, after preparing check's clean topology when requested, refusing every
// service for refusal after its first service request (-refuse-services-for): the command's first
// connect.
func startHub(t *testing.T, binary string, refusal time.Duration, prepare bool) *commandHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	keysDir, tokensDir := t.TempDir(), t.TempDir()
	require.NoError(t, (testnats.CalloutKeys{
		ServiceSeed: keys.ServiceSeed + "\n",
		IssuerSeed:  keys.IssuerSeed + "\n",
		XKeySeed:    keys.XKeySeed + "\n",
	}).WriteSeeds(keysDir))
	adminSeed, adminKey := testnats.User(t)
	seed, public := testnats.User(t)
	grant := natsgrant.Topology()
	// These tests do not restart members. On Linux, keep their file stores in memory so an
	// election does not wait on the host's disk.
	startCluster := testnats.LargeFileStoreLimit.StartClusterWithCallout
	if runtime.GOOS == "linux" {
		startCluster = testnats.LargeFileStoreLimit.StartClusterWithCalloutOnMemoryFilesystem
	}
	cluster := startCluster(t, 3, keys,
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe})
	url := cluster.Servers[0].URL()
	conn, err := testnats.ConnectSeed(t, url, adminSeed, nats.Name(t.Name()+"/admin"))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	h := &commandHub{url: url, adminConn: conn, admin: js, seed: seed,
		tokenFile:    writeFile(t, tokensDir, listedAccount, listedToken),
		unlistedFile: writeFile(t, tokensDir, unlistedAccount, unlistedToken),
		seedFile:     writeFile(t, t.TempDir(), "topology.seed", seed)}
	if prepare {
		_, err = reconcile.Apply(testwait.Context(t), conn, topology.Declared(), reconcile.FixedNames)
		require.NoError(t, err)
		h.settle(t, reconcile.FixedNames)
	}
	process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary,
		"-keys", keysDir, "-nats", url, "-services", "topology/-/*="+listedAccount,
		"-service-tokens", tokensDir, "-refuse-services-for", refusal.String()))
	process.WaitForOutput(t, "calloutd: ready")
	return h
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// settle waits for each declared stream's copies and the copies of each declared durable the mode
// makes: every one in fixed mode, and in fresh mode each one Dispatch does not name afresh.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// settle waits for each declared stream's copies and, in fixed mode, the durable's copies.
=======
// settle waits for each declared stream's copies and each declared durable's, in fresh mode every
// one but Dispatch's, which that mode leaves to Dispatch.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func (h *commandHub) settle(t *testing.T, mode reconcile.ConsumerNames) {
	t.Helper()
	for _, store := range topology.Declared() {
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		for _, consumer := range store.Consumers {
			if mode == reconcile.FixedNames || !consumer.FreshlyNamed {
				copies := consumer.Config.Replicas
				if copies == 0 {
					copies = store.Config().Replicas
				}
				testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, copies)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		if mode == reconcile.FixedNames {
			for _, consumer := range store.Consumers {
				testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumer.Config.Replicas)
=======
		for _, consumer := range store.Consumers {
			if mode == reconcile.FreshNames && consumer.Config.Durable == topology.DispatchCIRevisionsDurable {
				continue
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			}
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumer.Config.Replicas)
		}
	}
}

// args is one command that connects through calloutd as the listed topology service.
func (h *commandHub) args(word string, extra ...string) []string {
	return append([]string{word, "--servers", h.url, "--token-file", h.tokenFile}, extra...)
}

// run invokes the command with an environment owned by this call rather than changing the
// process environment, which other tests can read concurrently.
func run(ctx context.Context, args []string, mode string, stdout, stderr io.Writer) int {
	return command.Command(ctx, args, stdout, stderr, func(name string) string {
		if name == core.EnvConsumerNames {
			return mode
		}
		return ""
	})
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// madeLines lists the changes an empty fixed-mode hub requires, in table order.
func madeLines() []string {
	return []string{
		"made stream ENVOY_CI_REVISIONS",
		"made consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS",
		"made stream KV_envoy_listener",
		"made stream ENVOY_MEASURE",
		"made stream KV_legion_tasks",
		"made stream ENVOY_CI_EVENTS",
		"made consumer clickhouse-ci on stream ENVOY_CI_EVENTS",
		"made stream ENVOY_INTAKE_DELIVERIES",
		"made consumer envoy-intake-github on stream ENVOY_INTAKE_DELIVERIES",
		"made consumer envoy-intake-slack on stream ENVOY_INTAKE_DELIVERIES",
		"made stream OBJ_envoy_intake_bodies",
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// madeLines are the five exact change lines an empty fixed-mode hub requires, in table order.
func madeLines() []string {
	return []string{
		"made stream ENVOY_CI_REVISIONS",
		"made consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS",
		"made stream KV_envoy_listener",
		"made stream ENVOY_MEASURE",
		"made stream KV_legion_tasks",
=======
// madeLines are the exact change lines an empty hub requires in the consumer-name mode, in table
// order: each store, then each of its declared durables the mode makes, every one in fixed mode
// and all but Dispatch's in fresh mode.
func madeLines(mode reconcile.ConsumerNames) []string {
	var made []string
	for _, store := range topology.Declared() {
		made = append(made, "made stream "+store.Name())
		for _, consumer := range store.Consumers {
			if mode == reconcile.FreshNames && consumer.Config.Durable == topology.DispatchCIRevisionsDurable {
				continue
			}
			made = append(made, "made consumer "+consumer.Config.Durable+" on stream "+store.Name())
		}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	return made
}

// missingLines are the exact lines a fixed-mode check of an empty hub prints, in table order.
func missingLines() []string {
	var missing []string
	for _, store := range topology.Declared() {
		missing = append(missing, "stream "+store.Name()+" is missing")
		for _, consumer := range store.Consumers {
			missing = append(missing, "consumer "+consumer.Config.Durable+" on stream "+store.Name()+" is missing")
		}
	}
	return missing
}

// lines splits command output without manufacturing an empty line for empty output.
func lines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// copiesLog is the line apply or check (word) logs once connected: the copies of every store it
// takes, one on a server in no cluster and the table's three on a server in a cluster.
func copiesLog(word string, copies int) string {
	if copies == 1 {
		return "envoy-infra topology " + word + ": 1 copy of every store (the server is in no cluster)"
	}
	return fmt.Sprintf("envoy-infra topology %s: %d copies of every store (the server is in a cluster)", word, copies)
}

// besideCopiesLog are text's lines but each copies line apply and check log (copiesLog): the
// lines the runs that wrote text logged beside it.
func besideCopiesLog(text string) []string {
	logged := []string{copiesLog("apply", 1), copiesLog("apply", 3), copiesLog("check", 1), copiesLog("check", 3)}
	var beside []string
	for _, line := range lines(text) {
		if !slices.Contains(logged, line) {
			beside = append(beside, line)
		}
	}
	return beside
}

// writeSubjects cover stream creates, updates and deletes, and consumer creates and deletes.
var writeSubjects = []string{
	"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>",
	"$JS.API.CONSUMER.CREATE.>",
	"$JS.API.CONSUMER.DURABLE.CREATE.>", "$JS.API.CONSUMER.DELETE.>",
}

// writeWatch watches on member zero, which takes every request the command sends.
type writeWatch struct {
	conn     *nats.Conn
	messages chan *nats.Msg
}

// watchWrites establishes the admin's subscriptions before the command connects.
func (h *commandHub) watchWrites(t *testing.T) *writeWatch {
	t.Helper()
	w := &writeWatch{conn: h.adminConn, messages: make(chan *nats.Msg, 256)}
	for _, subject := range writeSubjects {
		sub, err := w.conn.ChanSubscribe(subject, w.messages)
		require.NoError(t, err)
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	require.NoError(t, w.conn.FlushWithContext(testwait.Context(t)))
	return w
}

// take flushes queued copies after the command received its replies, then drains the watch.
func (w *writeWatch) take(t *testing.T) []string {
	t.Helper()
	require.NoError(t, w.conn.FlushWithContext(testwait.Context(t)))
	var subjects []string
	for {
		select {
		case msg := <-w.messages:
			subjects = append(subjects, msg.Subject)
		default:
			return subjects
		}
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Check reports each missing item, sends no mutation, and becomes clean after Apply.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Check reports all five missing items, sends no mutation, and becomes clean after Apply.
=======
// Check reports every missing store and durable, sends no mutation, and becomes clean after Apply.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestTopologyCheckSendsNoWrite(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	require.Equal(t, []string{
		"stream ENVOY_CI_REVISIONS is missing",
		"consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is missing",
		"stream KV_envoy_listener is missing",
		"stream ENVOY_MEASURE is missing",
		"stream KV_legion_tasks is missing",
		"stream ENVOY_CI_EVENTS is missing",
		"consumer clickhouse-ci on stream ENVOY_CI_EVENTS is missing",
		"stream ENVOY_INTAKE_DELIVERIES is missing",
		"consumer envoy-intake-github on stream ENVOY_INTAKE_DELIVERIES is missing",
		"consumer envoy-intake-slack on stream ENVOY_INTAKE_DELIVERIES is missing",
		"stream OBJ_envoy_intake_bodies is missing",
	}, lines(stdout.String()))
	require.Empty(t, stderr.String())
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	require.Equal(t, []string{
		"stream ENVOY_CI_REVISIONS is missing",
		"consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is missing",
		"stream KV_envoy_listener is missing",
		"stream ENVOY_MEASURE is missing",
		"stream KV_legion_tasks is missing",
	}, lines(stdout.String()))
	require.Empty(t, stderr.String())
=======
	require.Equal(t, missingLines(), lines(stdout.String()))
	require.Equal(t, []string{copiesLog("check", 3)}, lines(stderr.String()), "check on a clustered hub logs the table's three copies")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	require.Empty(t, watch.take(t), "check must not send a create, update or delete")
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	h.settle(t, reconcile.FixedNames)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	require.Len(t, watch.take(t), len(madeLines()), "the same watcher must see Apply's writes")
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	require.Len(t, watch.take(t), 5, "the same watcher must see Apply's writes")
=======
	require.Len(t, watch.take(t), len(madeLines(reconcile.FixedNames)), "the same watcher must see Apply's writes")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "fixed", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
	require.Empty(t, besideCopiesLog(stderr.String()))
	require.Empty(t, watch.take(t))
}

// Apply on an empty hub makes every declared store and durable, prints one line for each in the
// table's order and sends one create for each; every store then holds its row's settings, so
// check prints nothing, and a second apply prints and sends nothing.
func TestTopologyApplyWritesEveryRow(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, madeLines(reconcile.FixedNames), lines(stdout.String()))
	require.Equal(t, []string{copiesLog("apply", 3)}, lines(stderr.String()), "apply on a clustered hub logs the table's three copies")
	h.settle(t, reconcile.FixedNames)
	writes := watch.take(t)
	require.Len(t, writes, len(madeLines(reconcile.FixedNames)))
	for _, store := range topology.Declared() {
		require.Contains(t, writes, "$JS.API.STREAM.CREATE."+store.Name())
	}
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
	require.Empty(t, besideCopiesLog(stderr.String()))
	require.Empty(t, watch.take(t))
}

// Apply prints every change, does nothing on a second run, lowers a byte limit the stored bytes
// fit under, and reports each limit it refuses: a byte limit below the stored bytes, naming them.
func TestTopologyApplyPrintsEachChange(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, madeLines(reconcile.FixedNames), lines(stdout.String()))
	require.Empty(t, besideCopiesLog(stderr.String()))
	require.NotContains(t, stdout.String()+stderr.String(), listedToken)
	h.settle(t, reconcile.FixedNames)
	watch := h.watchWrites(t)
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "fixed", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
	require.Empty(t, watch.take(t))
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	info, err := h.admin.StreamInfo(topology.MeasureStream, nats.Context(testwait.Context(t)))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	info, err := h.admin.StreamInfo(topology.MeasureStream)
=======

	raise := func() {
		info, err := h.admin.StreamInfo(topology.MeasureStream)
		require.NoError(t, err)
		info.Config.MaxBytes = 4 << 20
		testnats.UpdateStream(t, h.admin, info.Config)
		watch.take(t)
	}
	raise()
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{"stream ENVOY_MEASURE: set max_bytes from 4194304 to 1048576"}, lines(stdout.String()))
	require.Len(t, watch.take(t), 1)

	raise()
	for i := range 3 {
		_, err := h.admin.Publish(fmt.Sprintf("envoy-measure.stored.%d", i), bytes.Repeat([]byte{'s'}, 512<<10))
		require.NoError(t, err)
	}
	info, err := h.admin.StreamInfo(topology.MeasureStream)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	require.NoError(t, err)
	stored := info.State.Bytes
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 1, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr))
	require.Empty(t, stdout.String())
	require.Len(t, besideCopiesLog(stderr.String()), 1)
	for _, text := range []string{"ENVOY_MEASURE", "max_bytes", "4194304", "1048576", fmt.Sprint(stored), "below the stored bytes"} {
		require.Contains(t, stderr.String(), text)
	}
	require.Empty(t, watch.take(t), "a refusal must send no update")
	info, err = h.admin.StreamInfo(topology.MeasureStream, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.EqualValues(t, 4<<20, info.Config.MaxBytes)
	require.EqualValues(t, 3, info.State.Msgs)

	t.Run("each_refusal_gets_a_line", func(t *testing.T) {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		info, err := h.admin.StreamInfo(topology.CIRevisionsStream, nats.Context(testwait.Context(t)))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		info, err := h.admin.StreamInfo(topology.CIRevisionsStream)
=======
		info, err := h.admin.StreamInfo("KV_legion_tasks")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		require.NoError(t, err)
		info.Config.MaxMsgsPerSubject = 2
		testnats.UpdateStream(t, h.admin, info.Config)
		watch.take(t)
		stdout.Reset()
		stderr.Reset()
		require.Equal(t, 1, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr))
		require.Empty(t, stdout.String())
		require.Len(t, besideCopiesLog(stderr.String()), 2)
		require.Contains(t, stderr.String(), "ENVOY_MEASURE: max_bytes")
		require.Contains(t, stderr.String(), "KV_legion_tasks: max_msgs_per_subject")
		require.Empty(t, watch.take(t))
	})
}

// Check names each difference on its own line: a missing store, a drifted setting and, run for
// another session age than the hub was applied for, the session bucket's age and the inputs'
// digest on every store, in the table's order. It exits 1 and sends no write.
func TestTopologyCheckNamesEachDifference(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, true)
	require.NoError(t, h.admin.DeleteStream("KV_legion_tasks"))
	info, err := h.admin.StreamInfo(topology.MeasureStream)
	require.NoError(t, err)
	info.Config.MaxBytes = 2 << 20
	testnats.UpdateStream(t, h.admin, info.Config)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, run(testwait.Context(t), h.args("check", "--session-max-age", "1h"), "", &stdout, &stderr), stderr.String())
	applied, checked := topology.InputsDigest(topology.DefaultInputs()), topology.InputsDigest(topology.Inputs{SessionMaxAge: time.Hour})
	var want []string
	for _, store := range topology.DeclaredFor(topology.Inputs{SessionMaxAge: time.Hour}) {
		switch store.Name() {
		case "KV_legion_tasks":
			want = append(want, "stream KV_legion_tasks is missing")
			continue
		case "KV_" + topology.SessionBucket:
			want = append(want, "stream KV_envoy_sessions: max_age is 2h0m0s, declared 1h0m0s")
		case topology.MeasureStream:
			want = append(want, "stream ENVOY_MEASURE: max_bytes is 2097152, declared 1048576")
		}
		want = append(want, fmt.Sprintf("stream %s: metadata.%s is %q, declared %q", store.Name(), topology.InputsMetadataKey, applied, checked))
	}
	require.Equal(t, want, lines(stdout.String()))
	require.Empty(t, besideCopiesLog(stderr.String()))
	require.Empty(t, watch.take(t))
}

// Apply takes the session bucket's age from --session-max-age: on an empty hub an apply for 90
// minutes makes the bucket at that age and every store with those inputs' digest, so a check for
// 90 minutes prints nothing and one for the default age names the age and every store's digest;
// an apply for 3 hours then raises the age and sets the digest on every store, a line for each.
func TestApplyTakesTheSessionAgeFromItsInput(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	sessions := "KV_" + topology.SessionBucket
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply", "--session-max-age", "90m"), "", &stdout, &stderr), stderr.String())
	h.settle(t, reconcile.FixedNames)
	digest := topology.InputsDigest(topology.Inputs{SessionMaxAge: 90 * time.Minute})
	for _, store := range topology.Declared() {
		info, err := h.admin.StreamInfo(store.Name())
		require.NoError(t, err)
		require.Equal(t, digest, info.Config.Metadata[topology.InputsMetadataKey], store.Name())
		if store.Name() == sessions {
			require.Equal(t, 90*time.Minute, info.Config.MaxAge)
		}
	}
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check", "--session-max-age", "90m"), "", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
	require.Equal(t, 1, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Contains(t, lines(stdout.String()), "stream KV_envoy_sessions: max_age is 1h30m0s, declared 2h0m0s")
	require.Len(t, lines(stdout.String()), len(topology.Declared())+1)

	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply", "--session-max-age", "3h"), "", &stdout, &stderr), stderr.String())
	raised := topology.InputsDigest(topology.Inputs{SessionMaxAge: 3 * time.Hour})
	var want []string
	for _, store := range topology.Declared() {
		if store.Name() == sessions {
			want = append(want, "stream KV_envoy_sessions: set max_age from 1h30m0s to 3h0m0s")
		}
		want = append(want, fmt.Sprintf("stream %s: set metadata.%s from %q to %q", store.Name(), topology.InputsMetadataKey, digest, raised))
	}
	require.Equal(t, want, lines(stdout.String()))
	info, err := h.admin.StreamInfo(sessions)
	require.NoError(t, err)
	require.Equal(t, 3*time.Hour, info.Config.MaxAge)
}

// Apply stamps the table's version and the inputs' digest on every store it makes, streams,
// buckets and object stores alike; on a stream, a bucket and an object store an older table
// stamped it sets both, a line for each, and check then prints nothing.
func TestApplyStampsTheVersionAndTheInputsOnEveryStore(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	h.settle(t, reconcile.FixedNames)
	digest := topology.InputsDigest(topology.DefaultInputs())
	for _, store := range topology.Declared() {
		info, err := h.admin.StreamInfo(store.Name())
		require.NoError(t, err)
		require.Equal(t, topology.Version, info.Config.Metadata[topology.VersionMetadataKey], store.Name())
		require.Equal(t, digest, info.Config.Metadata[topology.InputsMetadataKey], store.Name())
	}
	stale := []string{topology.MeasureStream, "KV_" + topology.InterestBucket, topology.ObjectStoreStream(topology.IntakeBodiesObjectStore)}
	for _, name := range stale {
		info, err := h.admin.StreamInfo(name)
		require.NoError(t, err)
		info.Config.Metadata[topology.VersionMetadataKey] = "1"
		info.Config.Metadata[topology.InputsMetadataKey] = "sha256:00"
		testnats.UpdateStream(t, h.admin, info.Config)
	}
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	var want []string
	for _, store := range topology.Declared() {
		if slices.Contains(stale, store.Name()) {
			want = append(want,
				fmt.Sprintf("stream %s: set metadata.%s from %q to %q", store.Name(), topology.InputsMetadataKey, "sha256:00", digest),
				fmt.Sprintf("stream %s: set metadata.%s from %q to %q", store.Name(), topology.VersionMetadataKey, "1", topology.Version))
		}
	}
	require.Equal(t, want, lines(stdout.String()))
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
}

// Apply preserves existing stream and bucket identities, correcting versions even when it refuses
// and preserves an unrelated metadata key. A clean identity alone causes no difference or write.
func TestApplyKeepsTheStreamID(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	h.settle(t, reconcile.FixedNames)
	info, err := h.admin.StreamInfo(topology.Stream)
	require.NoError(t, err)
	require.NotEmpty(t, info.Config.Metadata[topology.StreamIDMetadataKey], "the apply made %s with no identity", topology.Stream)

	names := []string{topology.Stream, "KV_" + topology.SessionBucket}
	var wantChanges []string
	for _, name := range names {
		info, err := h.admin.StreamInfo(name)
		require.NoError(t, err)
		info.Config.Metadata[topology.StreamIDMetadataKey] = "existing-" + name
		info.Config.Metadata[topology.VersionMetadataKey] = "1"
		testnats.UpdateStream(t, h.admin, info.Config)
		wantChanges = append(wantChanges, fmt.Sprintf("stream %s: set metadata.%s from %q to %q", name, topology.VersionMetadataKey, "1", topology.Version))
	}
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, wantChanges, lines(stdout.String()))
	require.Empty(t, besideCopiesLog(stderr.String()))
	for _, name := range names {
		info, err := h.admin.StreamInfo(name)
		require.NoError(t, err)
		require.Equal(t, "existing-"+name, info.Config.Metadata[topology.StreamIDMetadataKey], name)
		require.Equal(t, topology.Version, info.Config.Metadata[topology.VersionMetadataKey], name)
		if name == topology.Stream {
			require.Equal(t, topology.StreamGeneration, info.Config.Metadata[topology.StreamGenerationMetadataKey])
		}
	}
	for _, word := range []string{"apply", "check"} {
		stdout.Reset()
		stderr.Reset()
		require.Equal(t, 0, run(testwait.Context(t), h.args(word), "", &stdout, &stderr), stderr.String())
		require.Empty(t, stdout.String())
		require.Empty(t, besideCopiesLog(stderr.String()))
	}

	for _, name := range names {
		info, err := h.admin.StreamInfo(name)
		require.NoError(t, err)
		info.Config.Metadata["envoy-test.kept"] = "kept"
		info.Config.Metadata[topology.VersionMetadataKey] = "1"
		testnats.UpdateStream(t, h.admin, info.Config)
	}
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 1, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, wantChanges, lines(stdout.String()))
	refusals := besideCopiesLog(stderr.String())
	require.Len(t, refusals, len(names))
	var wantDifferences []string
	for i, name := range names {
		difference := fmt.Sprintf("stream %s: metadata.envoy-test.kept is %q, declared absent", name, "kept")
		require.Contains(t, refusals[i], difference)
		wantDifferences = append(wantDifferences, difference)
		info, err := h.admin.StreamInfo(name)
		require.NoError(t, err)
		require.Equal(t, "existing-"+name, info.Config.Metadata[topology.StreamIDMetadataKey], name)
		require.Equal(t, "kept", info.Config.Metadata["envoy-test.kept"], name)
		require.Equal(t, topology.Version, info.Config.Metadata[topology.VersionMetadataKey], name)
	}
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 1, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, wantDifferences, lines(stdout.String()))
	require.Empty(t, besideCopiesLog(stderr.String()))
}

// listed is list's JSON as a reader decodes it.
type listed struct {
	Version       string `json:"version"`
	SessionMaxAge string `json:"sessionMaxAge"`
	InputsDigest  string `json:"inputsDigest"`
	FileStore     int64  `json:"fileStore"`
	Stores        []struct {
		Name      string   `json:"name"`
		Kind      string   `json:"kind"`
		Owner     string   `json:"owner"`
		MaxBytes  int64    `json:"maxBytes"`
		MaxMsgs   int64    `json:"maxMsgs"`
		MaxAge    string   `json:"maxAge"`
		Replicas  int      `json:"replicas"`
		BackedUp  bool     `json:"backedUp"`
		Consumers []string `json:"consumers"`
	} `json:"stores"`
}

// listJSON runs list --json with extra, requires it to succeed, and decodes what it printed,
// refusing a key the reader does not know.
func listJSON(t *testing.T, extra ...string) listed {
	t.Helper()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(context.Background(), append([]string{"list", "--json"}, extra...), "", &stdout, &stderr), stderr.String())
	require.Empty(t, stderr.String())
	decoder := json.NewDecoder(&stdout)
	decoder.DisallowUnknownFields()
	var out listed
	require.NoError(t, decoder.Decode(&out))
	return out
}

// list prints every declared store, in the table's order, with its kind, owner, limits, copies,
// backup and durables, for the session age --session-max-age gives, and the version and inputs'
// digest; it needs no --servers or credential, takes neither, and requires --json.
func TestTopologyListPrintsEveryStore(t *testing.T) {
	t.Parallel()
	for _, inputs := range []topology.Inputs{topology.DefaultInputs(), {SessionMaxAge: 90 * time.Minute}} {
		out := listJSON(t, "--session-max-age", inputs.SessionMaxAge.String())
		require.Equal(t, topology.Version, out.Version)
		require.Equal(t, inputs.SessionMaxAge.String(), out.SessionMaxAge)
		require.Equal(t, topology.InputsDigest(inputs), out.InputsDigest)
		rows := topology.DeclaredFor(inputs)
		require.Len(t, out.Stores, len(rows))
		for i, row := range rows {
			config, got := row.Config(), out.Stores[i]
			kind := "stream"
			switch {
			case row.Bucket != nil:
				kind = "bucket"
			case row.ObjectStore != nil:
				kind = "objectStore"
			}
			consumers := []string{}
			for _, consumer := range row.Consumers {
				consumers = append(consumers, consumer.Config.Durable)
			}
			require.Equal(t, row.Name(), got.Name)
			require.Equal(t, kind, got.Kind, row.Name())
			require.Equal(t, row.Owner, got.Owner, row.Name())
			require.Equal(t, config.MaxBytes, got.MaxBytes, row.Name())
			require.Equal(t, config.MaxMsgs, got.MaxMsgs, row.Name())
			require.Equal(t, config.MaxAge.String(), got.MaxAge, row.Name())
			require.Equal(t, config.Replicas, got.Replicas, row.Name())
			require.Equal(t, row.BackedUp, got.BackedUp, row.Name())
			require.Equal(t, consumers, got.Consumers, row.Name())
		}
	}
	defaults := listJSON(t)
	require.Equal(t, topology.InputsDigest(topology.DefaultInputs()), defaults.InputsDigest, "list with no --session-max-age lists the default inputs")
	url, finish := connectionProbe(t)
	for _, args := range [][]string{
		{"list"},
		{"list", "--json", "--servers", url},
		{"list", "--json", "--token-file", "not-read"},
		{"list", "--json", "--session-max-age", "0s"},
	} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, run(context.Background(), args, "", &stdout, &stderr), args)
		require.Empty(t, stdout.String())
	}
	finish()
}

// list prints the file store each hub member needs: the sum of every printed store's byte limit
// with 10% above it for the raft logs, rounded up to a byte, reconcile.FileStore's figure. The
// control drops each store from the sum in turn, and the printed figure is above each such one.
func TestTopologyListPrintsTheFileStoreTheHubNeeds(t *testing.T) {
	t.Parallel()
	out := listJSON(t)
	withHeadroom := func(sum int64) int64 { return sum + (sum+9)/10 }
	var sum int64
	for _, store := range out.Stores {
		require.Positive(t, store.MaxBytes, "%s has no byte limit", store.Name)
		sum += store.MaxBytes
	}
	require.Equal(t, withHeadroom(sum), out.FileStore)
	require.Equal(t, reconcile.FileStore(topology.Declared()), out.FileStore)
	for _, store := range out.Stores {
		require.Less(t, withHeadroom(sum-store.MaxBytes), out.FileStore, "control: without %s", store.Name)
	}
}

// refusalLog records when each timestamped refusal was written. cancel ends A6's context in
// response to that event, not after a guessed sleep.
type refusalLog struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	times  []time.Time
	other  time.Time
	cancel context.CancelFunc
}

func (l *refusalLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if strings.Contains(string(p), "refused: ") {
		l.times = append(l.times, time.Now())
		if l.cancel != nil {
			l.cancel()
		}
	} else if l.other.IsZero() {
		l.other = time.Now()
	}
	return l.buffer.Write(p)
}

// admitted is when the first line that is no refusal arrived, or zero when none did.
func (l *refusalLog) admitted() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.other
}

// snapshot reads a completed command's log and the arrival times of its refusal lines.
func (l *refusalLog) snapshot() (string, []time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buffer.String(), append([]time.Time(nil), l.times...)
}

// retrySpacing is the wait between authorization refusals the usage text promises ("retried every
// 10 seconds"), written here rather than read from the code, so a wrong interval fails.
const retrySpacing = 10 * time.Second

// requireRefusals checks each logged refusal's server text and timestamp, and the retry spacing the
// loop planned (waits, from command.RecordAdmissionWaits): every wait between refusals is
// retrySpacing, save the last, which the admission wait's end may cut short, and together they fit
// in admitWait, the row's --admit-wait. A refusal is followed by a wait unless the loop ends there.
// A wait never ends early, so each gap between two refusals, as written and as logged, is at least
// the wait planned between them; the gap also holds the next connect attempt, which a loaded
// machine stretches, so it has no upper bound here.
func requireRefusals(t *testing.T, text string, times []time.Time, waits []time.Duration, admitWait time.Duration) {
	t.Helper()
	var stamps []time.Time
	for _, line := range lines(text) {
		stamp, refusal, ok := strings.Cut(line, " refused: ")
		if !ok {
			continue
		}
		when, err := time.Parse(time.RFC3339Nano, stamp)
		require.NoError(t, err, "each refusal must have its time: %s", line)
		require.Equal(t, serverAuthorizationRefusal, refusal)
		stamps = append(stamps, when)
	}
	require.Len(t, stamps, len(times))
	if len(times) == 0 {
		require.Empty(t, waits)
		return
	}
	require.GreaterOrEqual(t, len(waits), len(times)-1, "a refusal the loop retried without a wait: %v", waits)
	require.LessOrEqual(t, len(waits), len(times), "a wait with no refusal before it: %v", waits)
	var planned time.Duration
	for i, wait := range waits {
		if i < len(waits)-1 {
			require.Equal(t, retrySpacing, wait, "planned retry spacing")
		} else {
			require.Positive(t, wait, "planned retry spacing")
			require.LessOrEqual(t, wait, retrySpacing, "planned retry spacing")
		}
		planned += wait
	}
	require.LessOrEqual(t, planned, admitWait, "planned waits %v past the admission wait", waits)
	for i := 1; i < len(times); i++ {
		require.GreaterOrEqual(t, times[i].Sub(times[i-1]), waits[i-1], "a retry before its planned wait ended")
		require.GreaterOrEqual(t, stamps[i].Sub(stamps[i-1]), waits[i-1], "a logged retry before its planned wait ended")
	}
}

// Each admission state is exercised for both words, on the real callout service. Only the
// successful check rows start provisioned; refusal rows must send no topology write.
func TestTopologyApplyWaitsForItsAdmissionAndThenFails(t *testing.T) {
	// Not parallel: each row plants a recorder in the package's admission timer.
	binary := calloutBinary(t)
	for _, word := range []string{"apply", "check"} {
		t.Run(word, func(t *testing.T) {
			var refusalHub *commandHub
			// The unlisted-account rows leave their hub unchanged. Start that hub after the
			// successful rows, so it can serve every refusal without another cluster beside it.
			for _, row := range []string{"A1", "A3", "A2", "A2b", "A4", "A6", "A5"} {
				if row == "A2" {
					refusalHub = startHub(t, binary, 0, false)
				}
				t.Run(row, func(t *testing.T) {
					refuseFor := time.Duration(0)
					if row == "A3" {
						refuseFor = 2 * retrySpacing
					}
					var h *commandHub
					var watch *writeWatch
					switch row {
					case "A5":
						h = &commandHub{tokenFile: writeFile(t, t.TempDir(), listedAccount, listedToken)}
					case "A2", "A2b", "A4", "A6":
						h = refusalHub
						watch = h.watchWrites(t)
					default:
						h = startHub(t, binary, refuseFor, word == "check" && (row == "A1" || row == "A3"))
						watch = h.watchWrites(t)
					}
					args := h.args(word)
					ctx, cancel := context.WithCancel(testwait.Context(t))
					defer cancel()
					stderr := &refusalLog{}
					var stdout bytes.Buffer
					wantCode := 1
					switch row {
					case "A1":
						wantCode = 0
					case "A2", "A2b", "A4", "A6":
						args = []string{word, "--servers", h.url, "--token-file", h.unlistedFile}
					}
					// admit adds the row's --admit-wait and keeps it for requireRefusals.
					var admitWait time.Duration
					admit := func(d time.Duration) {
						admitWait = d
						args = append(args, "--admit-wait", d.String())
					}
					switch row {
					case "A2b":
						admit(0)
					case "A3":
						admit(time.Minute)
						wantCode = 0
					case "A4":
						admit(25 * time.Second)
					case "A5":
						url := "nats://" + testport.Refused(t)
						args = []string{word, "--servers", url, "--token-file", h.tokenFile}
						admit(time.Minute)
						// A retry-every-error fault plans a wait: the recorder below cancels the run at
						// its first, and requireRefusals finds that wait with no refusal before it.
					case "A6":
						admit(time.Minute)
						stderr.cancel = cancel
					}
					var waits []time.Duration
					record := func(d time.Duration) { waits = append(waits, d) }
					switch row {
					case "A5":
						command.RecordAdmissionWaits(t, func(d time.Duration) { record(d); cancel() })
					case "A6":
						// The wait never ends of itself, so a loop that does not watch its context while
						// it waits never returns.
						command.HoldAdmissionWaits(t, record)
					default:
						command.RecordAdmissionWaits(t, record)
					}
					started := time.Now()
					code := run(ctx, args, "", &stdout, stderr)
					elapsed := time.Since(started)
					text, times := stderr.snapshot()
					t.Logf("command elapsed %s; stderr:\n%s", elapsed, text)
					require.Equal(t, wantCode, code, text)
					require.NotContains(t, stdout.String()+text, listedToken)
					require.NotContains(t, stdout.String()+text, unlistedToken)
					requireRefusals(t, text, times, waits, admitWait)
					switch row {
					case "A1":
						require.Empty(t, besideCopiesLog(text))
						require.Empty(t, times)
					case "A2", "A2b":
						require.Len(t, times, 1)
						require.Contains(t, text, "connect: "+serverAuthorizationRefusal)
					case "A3":
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
						// Admission comes at the first request at least 2*retrySpacing after the first
						// one: a slow connect can make the second request that one, so one refusal or two.
						require.GreaterOrEqual(t, elapsed, 2*retrySpacing)
						require.NotEmpty(t, times)
						require.LessOrEqual(t, len(times), 2)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
						require.GreaterOrEqual(t, elapsed, 19*time.Second)
						require.LessOrEqual(t, elapsed, 40*time.Second)
						require.GreaterOrEqual(t, len(times), 2)
						require.LessOrEqual(t, len(times), 3)
=======
						require.GreaterOrEqual(t, elapsed, 19*time.Second)
						// The wait ends at the admission: at most three refusals 10±1 seconds apart put the
						// admitting attempt within 33 seconds, and the first line after it follows at once.
						// The apply's own writes on the cluster come after and are not the wait's.
						admitted := stderr.admitted()
						require.False(t, admitted.IsZero(), "no line after the admission")
						require.LessOrEqual(t, admitted.Sub(started), 35*time.Second)
						require.GreaterOrEqual(t, len(times), 2)
						require.LessOrEqual(t, len(times), 3)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
					case "A4":
						require.GreaterOrEqual(t, elapsed, 25*time.Second)
						require.NotEmpty(t, times)
						// The loop connects at most three times in 25 s: at 0, after 10 s and after 20 s.
						require.LessOrEqual(t, len(times), 3)
						require.Contains(t, text, "admission wait of 25s ended; last refusal: "+serverAuthorizationRefusal)
					case "A5":
						require.Empty(t, times)
						require.Contains(t, text, "connect:")
						require.Contains(t, text, nats.ErrNoServers.Error())
						// A dial error ends the command at once; a loop that retried it until the
						// admission wait ended says so.
						require.NotContains(t, text, "admission wait of")
					case "A6":
						require.Len(t, times, 1)
						require.Contains(t, text, context.Canceled.Error())
					}
					if wantCode == 0 && word == "apply" {
						require.Equal(t, madeLines(reconcile.FixedNames), lines(stdout.String()))
						h.settle(t, reconcile.FixedNames)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
						require.Len(t, watch.take(t), len(madeLines()))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
						require.Len(t, watch.take(t), 5)
=======
						require.Len(t, watch.take(t), len(madeLines(reconcile.FixedNames)))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
					} else {
						require.Empty(t, stdout.String())
						if row != "A5" {
							require.Empty(t, watch.take(t))
						}
					}
				})
			}
		})
	}
}

// The static topology user's seed works beside the callout, with only Topology's inbox grant.
func TestTopologyApplyConnectsWithASeedFile(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	for _, word := range []string{"apply", "check"} {
		var stdout, stderr bytes.Buffer
		args := []string{word, "--servers", h.url, "--seed-file", h.seedFile}
		require.Equal(t, 0, run(testwait.Context(t), args, "fixed", &stdout, &stderr), stderr.String())
		if word == "apply" {
			require.Equal(t, madeLines(reconcile.FixedNames), lines(stdout.String()))
			h.settle(t, reconcile.FixedNames)
		} else {
			require.Empty(t, stdout.String())
		}
		require.Empty(t, besideCopiesLog(stderr.String()))
		require.NotContains(t, stdout.String()+stderr.String(), h.seed)
	}
	for _, flag := range []string{"--seed-file", "--token-file"} {
		t.Run(flag+"_read_error", func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			// A seed pasted in the path is not a path the error is allowed to repeat.
			require.Equal(t, 1, run(testwait.Context(t), []string{"apply", "--servers", h.url, flag, h.seed}, "", &stdout, &stderr))
			require.Contains(t, stderr.String(), flag)
			require.Contains(t, stderr.String(), "no such file or directory")
			require.NotContains(t, stdout.String()+stderr.String(), h.seed)
		})
	}
}

// connectionProbe counts every TCP connection accepted, including one closed before the
// command returns. Closing and joining it proves no connect without a guessed quiet interval.
func connectionProbe(t *testing.T) (string, func()) {
	t.Helper()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	count := make(chan int, 1)
	go func() {
		n := 0
		for {
			conn, err := listener.Accept()
			if err != nil {
				count <- n
				return
			}
			n++
			_ = conn.Close()
		}
	}()
	var once sync.Once
	finish := func() {
		once.Do(func() {
			require.NoError(t, listener.Close())
			require.Zero(t, testwait.Receive(t, "the connection probe to stop", count), "invalid input must connect to no server")
		})
	}
	t.Cleanup(finish)
	return "nats://" + listener.Addr().String(), finish
}

// Exactly one of --token-file, --seed-file and --no-credential is required by either word, before
// it connects or reads either file: none, any two and all three are each a usage error naming the
// three.
func TestTopologyRefusesTwoCredentialsOrNone(t *testing.T) {
	t.Parallel()
	token, seed, none := []string{"--token-file", "unread-token"}, []string{"--seed-file", "unread-seed"}, []string{"--no-credential"}
	for _, word := range []string{"apply", "check"} {
		for name, credentials := range map[string][]string{
			"none":                       nil,
			"token_and_seed":             slices.Concat(token, seed),
			"token_and_no_credential":    slices.Concat(token, none),
			"seed_and_no_credential":     slices.Concat(seed, none),
			"all_three":                  slices.Concat(token, seed, none),
			"no_credential_set_to_true":  slices.Concat(token, []string{"--no-credential=true"}),
			"no_credential_set_to_false": {"--no-credential=false"},
		} {
			t.Run(word+"/"+name, func(t *testing.T) {
				url, finish := connectionProbe(t)
				var stdout, stderr bytes.Buffer
				args := append([]string{word, "--servers", url}, credentials...)
				require.Equal(t, 2, run(testwait.Context(t), args, "", &stdout, &stderr))
				require.Empty(t, stdout.String())
				require.Contains(t, stderr.String(), "exactly one of --token-file, --seed-file and --no-credential is required")
				finish()
			})
		}
	}
}

func TestTopologyTreatsBlankCredentialFlagsAsUnset(t *testing.T) {
	for _, word := range []string{"apply", "check"} {
		for _, args := range [][]string{
			{"--token-file", "token", "--seed-file="},
			{"--seed-file", "seed", "--token-file="},
		} {
			t.Run(word+"/"+args[0], func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				// No server is supplied: the command must get past credential selection,
				// without reading a file or dialing a server.
				require.Equal(t, 2, run(t.Context(), append([]string{word}, args...), "", &stdout, &stderr))
				require.Contains(t, stderr.String(), "--servers is required")
			})
		}
	}
	t.Run("apply/blank Google audience", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		args := []string{"apply", "--token-file", "token", "--google-audience", " "}
		require.Equal(t, 2, run(t.Context(), args, "", &stdout, &stderr))
		require.Contains(t, stderr.String(), "--servers is required")
	})
}

// --placement-wait is apply's alone and never negative: either word refuses a value it cannot take
// as a usage error, before it connects or reads its credential.
func TestTopologyRefusesAPlacementWaitItCannotTake(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args    []string
		problem string
	}{
		{[]string{"check", "--placement-wait", "0"}, "--placement-wait is a flag of apply alone"},
		{[]string{"apply", "--placement-wait", "-1s"}, "--placement-wait must be 0 or greater"},
	} {
		t.Run(strings.Join(row.args, " "), func(t *testing.T) {
			url, finish := connectionProbe(t)
			var stdout, stderr bytes.Buffer
			args := append([]string{row.args[0], "--servers", url, "--token-file", "unread-token"}, row.args[1:]...)
			require.Equal(t, 2, run(testwait.Context(t), args, "", &stdout, &stderr))
			require.Empty(t, stdout.String())
			require.Contains(t, stderr.String(), row.problem)
			finish()
		})
	}
}

// Help describes both words and every credential and admission flag, including per-word help.
// Invalid words and flag values are not echoed, since they may be pasted credentials.
func TestTopologyHelpNamesEveryWord(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"apply", "--help"}, {"check", "--help"}, {"list", "--help"}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, run(context.Background(), args, "", &stdout, &stderr))
		require.Empty(t, stdout.String())
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		for _, text := range []string{"apply", "check", "--servers", "--token-file", "--seed-file", "--admit-wait", "--placement-wait"} {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		for _, text := range []string{"apply", "check", "--servers", "--token-file", "--seed-file", "--admit-wait"} {
=======
		for _, text := range []string{"apply", "check", "list", "--servers", "--token-file", "--seed-file", "--no-credential", "--admit-wait", "--session-max-age", "--json"} {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			require.Contains(t, stderr.String(), text)
		}
	}
	seed, _ := testnats.User(t)
	for _, args := range [][]string{{seed}, {"apply", "--" + seed}, {"check", "--admit-wait", seed}, {"apply", seed}, {"list", "--" + seed}, {"apply", "--session-max-age", seed}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, run(context.Background(), args, "", &stdout, &stderr))
		require.NotContains(t, stdout.String()+stderr.String(), seed)
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The fresh-mode apply omits only Dispatch's durable; Check owes it to Dispatch.
func TestTopologyApplyMakesNoFreshlyNamedDurableInTheFreshMode(t *testing.T) {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Fresh-mode Apply makes only four streams, and Check owes the missing durable to Dispatch.
// The write watch catches a command that accidentally uses FixedNames for either word.
func TestTopologyApplyMakesNoDurableInTheFreshMode(t *testing.T) {
=======
// Fresh-mode Apply makes every stream and every durable but Dispatch's, and Check owes Dispatch's
// missing durable to Dispatch. The write watch catches a command that accidentally uses
// FixedNames for either word.
func TestTopologyApplyMakesNoDurableInTheFreshMode(t *testing.T) {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "fresh", &stdout, &stderr), stderr.String())
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	freshLines := madeLines()
	freshLines = append(freshLines[:1], freshLines[2:]...)
	require.Equal(t, freshLines, lines(stdout.String()))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	require.Equal(t, []string{"made stream ENVOY_CI_REVISIONS", "made stream KV_envoy_listener", "made stream ENVOY_MEASURE", "made stream KV_legion_tasks"}, lines(stdout.String()))
=======
	require.Equal(t, madeLines(reconcile.FreshNames), lines(stdout.String()))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	h.settle(t, reconcile.FreshNames)
	writes := watch.take(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	require.Len(t, writes, len(freshLines))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	require.Len(t, writes, 4)
=======
	require.Len(t, writes, len(madeLines(reconcile.FreshNames)))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	for _, subject := range writes {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		require.True(t, strings.HasPrefix(subject, "$JS.API.STREAM.CREATE.") ||
			strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+topology.CIEventsStream+"."+topology.ClickHouseCIDurable+".") ||
			strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+topology.IntakeDeliveriesStream+"."+topology.IntakeGitHubDurable+".") ||
			strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+topology.IntakeDeliveriesStream+"."+topology.IntakeSlackDurable+"."), subject)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		require.True(t, strings.HasPrefix(subject, "$JS.API.STREAM.CREATE."), subject)
=======
		require.NotContains(t, subject, topology.DispatchCIRevisionsDurable, "fresh-mode Apply made Dispatch's durable")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	_, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrConsumerNotFound)
	// The list's requests and its channel both end with ctx, and a list that ends early reports why
	// (Err), so a list that drew no answer does not pass as one that found no consumer.
	ctx := testwait.Context(t)
	js, err := jetstream.New(h.adminConn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	revisions, err := js.Stream(ctx, topology.CIRevisionsStream)
	require.NoError(t, err)
	consumers := revisions.ConsumerNames(ctx)
	for name := range consumers.Name() {
		t.Errorf("fresh-mode Apply made consumer %s", name)
	}
	require.NoError(t, consumers.Err())
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "fresh", &stdout, &stderr), stderr.String())
	require.Equal(t, "consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is owed to its fresh-mode creator, Dispatch\n", stdout.String())
	require.Empty(t, besideCopiesLog(stderr.String()))
	require.Empty(t, watch.take(t))
}

// The shared validator refuses unknown spellings, and a seed-bearing value is never echoed.
func TestTopologyRefusesAnUnknownConsumerNamesMode(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, word := range []string{"apply", "check"} {
		for _, mode := range []string{"Fresh", " fresh", "prefix-" + seed + "-suffix"} {
			name := mode
			if strings.Contains(mode, seed) {
				name = "seed_not_echoed"
			}
			t.Run(word+"/"+name, func(t *testing.T) {
				url, finish := connectionProbe(t)
				var stdout, stderr bytes.Buffer
				args := []string{word, "--servers", url, "--token-file", "not-read"}
				require.Equal(t, 2, run(testwait.Context(t), args, mode, &stdout, &stderr))
				require.Empty(t, stdout.String())
				require.Contains(t, stderr.String(), core.CheckConsumerNames(core.EnvConsumerNames, mode).Error())
				require.NotContains(t, stdout.String()+stderr.String(), seed)
				if strings.Contains(mode, seed) {
					require.Contains(t, stderr.String(), "not echoed")
				}
				finish()
			})
		}
	}
}

// applyRun is one run of an apply stand-in, or what the apply command's wait returned: the
// changes made and the error it ended on.
type applyRun struct {
	made []reconcile.Change
	err  error
}

// standIn is an apply that answers its runs in order, and every run past them as the last one;
// runs counts its runs.
type standIn struct {
	answers []applyRun
	runs    atomic.Int32
}

func (s *standIn) apply(context.Context) ([]reconcile.Change, error) {
	run := s.answers[min(int(s.runs.Add(1)), len(s.answers))-1]
	return run.made, run.err
}

// startWait runs the apply command's wait, with bound, over apply on c in a goroutine of its own,
// and returns the channel that receives what the wait returned.
func startWait(ctx context.Context, c *clocktest.Fake, stderr io.Writer, bound time.Duration, apply func(context.Context) ([]reconcile.Change, error)) <-chan applyRun {
	returned := make(chan applyRun, 1)
	go func() {
		made, err := command.ApplyWhileMomentary(ctx, c, stderr, bound, apply)
		returned <- applyRun{made, err}
	}()
	return returned
}

// endingClock ends a context in each Sleep and still reports that the pause's timer won, as a
// Sleep may when both are ready at once; each Sleep moves its time on by the pause.
type endingClock struct {
	now time.Time
	end context.CancelFunc
}

func (c *endingClock) Now() time.Time { return c.now }

func (c *endingClock) Sleep(_ context.Context, d time.Duration) error {
	c.end()
	c.now = c.now.Add(d)
	return nil
}

// noPlacement is a create of the revisions stream refused with nats-server's "no suitable peers
// for placement" answer whose description is description, as Apply returns it.
func noPlacement(description string) error {
	return fmt.Errorf("make stream %s: %w", topology.CIRevisionsStream,
		&reconcile.APIError{Code: 400, ErrCode: reconcile.ErrCodeNoSuitablePeers, Description: description})
}

// The apply command applies again while every error of a run is the meta leader's "peer offline"
// answer, the hub's "temporarily unavailable" answer or a read its own bound ended, after each
// pause, until a run is taken or its context ends, with no span of its own. A bound, where the
// caller sets one, also ends it with the last run's answer once it has passed since the first such
// end, its last pause cut short to end there. So a peer whose statistics come 12 s after its first
// such answer is taken with no bound and given up at a bound of 11 s. A "peer offline", a
// "temporarily unavailable" and an unanswered read that clear end in success, listing every change
// any run made once, in order. A context that ends during a pause, or as it ends, ends the wait
// with the context's error beside the answer, and one that ends during a later run, which then
// fails, with the answer beside that run's error. "No suitable peers" for another reason, or with a
// second reason, any of the three beside another refusal, a read the caller's deadline ended and
// any other error end it at the first run.
func TestTopologyApplyAppliesAgainWhileAnAnswerIsMomentary(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 19, 5, 0, 0, 0, time.UTC)
	revisions := reconcile.Change{Stream: topology.CIRevisionsStream}
	durable := reconcile.Change{Stream: topology.CIRevisionsStream, Consumer: topology.DispatchCIRevisionsDurable}
	listener := reconcile.Change{Stream: "KV_envoy_listener"}
	peerOffline := noPlacement("no suitable peers for placement, peer offline")
	unavailable := fmt.Errorf("read stream %s: %w", topology.CIRevisionsStream,
		&reconcile.APIError{Code: 503, ErrCode: reconcile.ErrCodeTemporarilyUnavailable, Description: "JetStream system temporarily unavailable"})
	unansweredRead := fmt.Errorf("read stream %s: %w", topology.CIRevisionsStream, &reconcile.UnansweredRead{Err: context.DeadlineExceeded})
	refusal := errors.New("stream ENVOY_MEASURE: max_bytes: a lower limit would cut stored messages")

	t.Run("a peer that stays offline past a bound", func(t *testing.T) {
		t.Parallel()
		const runTime = 300 * time.Millisecond
		fake := clocktest.New(start)
		laterPeerOffline := noPlacement("no suitable peers for placement, peer offline")
		apply := &standIn{answers: []applyRun{
			{made: []reconcile.Change{revisions, durable}, err: errors.Join(peerOffline)},
			{err: errors.Join(laterPeerOffline)},
		}}
		// Each run takes runTime, as a run against a hub takes time, and moves the fake on by it.
		// The test moves the fake only forward (Advance), so a run that the end of a pause wakes
		// first is never moved back.
		run := func(ctx context.Context) ([]reconcile.Change, error) {
			fake.Advance(runTime)
			return apply.apply(ctx)
		}
		var stderr bytes.Buffer
		const span = 11 * time.Second
		returned := startWait(testwait.Context(t), fake, &stderr, span, run)
		bound := start.Add(runTime + span)
		pauses := 0
		for at := start.Add(runTime); ; at = at.Add(command.MomentaryPause + runTime) {
			armed := fake.AwaitArmed(t, "the pause before the next apply", 1)
			want := at.Add(command.MomentaryPause)
			if want.After(bound) {
				want = bound
			}
			if len(armed) != 1 || !armed[0].Equal(want) {
				t.Fatalf("after %d pauses the wait armed %v, want one pause ending at %s", pauses, armed, want)
			}
			pauses++
			if want.Equal(bound) {
				require.True(t, at.Add(command.MomentaryPause).After(bound), "the last pause was a whole one, so this case shows no cut")
				break
			}
			fake.Advance(want.Sub(fake.Now()))
		}
		fake.Advance(bound.Sub(fake.Now()))
		got := testwait.Receive(t, "the wait's return at its bound", returned)
		if !errors.Is(got.err, laterPeerOffline) || errors.Is(got.err, peerOffline) {
			t.Fatalf("the wait at its bound returned %v, want the last run's peer-offline answer", got.err)
		}
		require.Equal(t, []reconcile.Change{revisions, durable}, got.made)
		require.EqualValues(t, pauses+1, apply.runs.Load())
		logged := lines(stderr.String())
		require.Len(t, logged, pauses)
		require.Contains(t, logged[0], peerOffline.Error()+"; applying again until "+bound.Format(time.RFC3339Nano))
	})
	// The member's statistics come 12 s after the first "peer offline" answer: the stand-in answers
	// so while the fake is before that moment. A bound of 11 s ends such a run with the answer; with
	// no bound the run at 12 s is taken.
	for _, row := range []struct {
		name   string
		bound  time.Duration
		pauses int
	}{
		{"statistics 12 s late with no bound", 0, 12},
		{"statistics 12 s late past a bound of 11 s", 11 * time.Second, 11},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(start)
			statistics := start.Add(12 * time.Second)
			var runs atomic.Int32
			run := func(context.Context) ([]reconcile.Change, error) {
				runs.Add(1)
				if fake.Now().Before(statistics) {
					return []reconcile.Change{revisions}, peerOffline
				}
				return []reconcile.Change{durable}, nil
			}
			var stderr bytes.Buffer
			returned := startWait(testwait.Context(t), fake, &stderr, row.bound, run)
			for pause := 1; pause <= row.pauses; pause++ {
				fake.AwaitArmedAt(t, fmt.Sprintf("pause %d", pause), start.Add(time.Duration(pause)*command.MomentaryPause))
				fake.Set(start.Add(time.Duration(pause) * command.MomentaryPause))
			}
			got := testwait.Receive(t, "the wait's return", returned)
			require.EqualValues(t, row.pauses+1, runs.Load())
			logged := lines(stderr.String())
			require.Len(t, logged, row.pauses)
			if row.bound == 0 {
				require.NoError(t, got.err)
				require.Equal(t, []reconcile.Change{revisions, durable}, got.made)
				require.Contains(t, logged[0], peerOffline.Error()+"; applying again until a run is taken or the command is stopped")
				return
			}
			require.ErrorIs(t, got.err, peerOffline)
			require.Equal(t, []reconcile.Change{revisions}, got.made)
		})
	}
	// A create answered "temporarily unavailable" may have been made: its change counts once a later
	// run is taken, which finds the stream made and reports nothing for it, and where the wait ends
	// on an error only when a later run made the stream itself.
	unansweredCreate := &reconcile.UnansweredWrite{Changes: []reconcile.Change{revisions}, Err: fmt.Errorf("make stream %s: %w", topology.CIRevisionsStream,
		&reconcile.APIError{Code: 503, ErrCode: reconcile.ErrCodeTemporarilyUnavailable, Description: "JetStream system temporarily unavailable"})}
	for _, row := range []struct {
		name string
		last applyRun
		want []reconcile.Change
	}{
		{"an unanswered create, then a run taken", applyRun{made: []reconcile.Change{durable}}, []reconcile.Change{revisions, durable}},
		{"an unanswered create, then a refusal", applyRun{made: []reconcile.Change{durable}, err: refusal}, []reconcile.Change{durable}},
		{"an unanswered create, made by the run that ends on a refusal", applyRun{made: []reconcile.Change{revisions, durable}, err: refusal}, []reconcile.Change{revisions, durable}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(start)
			apply := &standIn{answers: []applyRun{{err: unansweredCreate}, row.last}}
			returned := startWait(testwait.Context(t), fake, io.Discard, 0, apply.apply)
			fake.AwaitArmedAt(t, "the pause before the second apply", start.Add(command.MomentaryPause))
			fake.Set(start.Add(command.MomentaryPause))
			got := testwait.Receive(t, "the wait's return after the second apply", returned)
			if !errors.Is(got.err, row.last.err) {
				t.Fatalf("the wait returned %v, want the second run's %v", got.err, row.last.err)
			}
			require.Equal(t, row.want, got.made)
		})
	}
	t.Run("a peer offline, a leader election and an unanswered read, that clear", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(start)
		apply := &standIn{answers: []applyRun{
			{made: []reconcile.Change{revisions, durable}, err: peerOffline},
			{err: unavailable},
			{err: unansweredRead},
			{made: []reconcile.Change{revisions, listener}},
		}}
		var stderr bytes.Buffer
		returned := startWait(testwait.Context(t), fake, &stderr, 0, apply.apply)
		for pause := 1; pause <= 3; pause++ {
			fake.AwaitArmedAt(t, fmt.Sprintf("pause %d", pause), start.Add(time.Duration(pause)*command.MomentaryPause))
			fake.Set(start.Add(time.Duration(pause) * command.MomentaryPause))
		}
		got := testwait.Receive(t, "the wait's return after the fourth apply", returned)
		require.NoError(t, got.err)
		require.Equal(t, []reconcile.Change{revisions, durable, listener}, got.made)
		require.EqualValues(t, 4, apply.runs.Load())
		logged := lines(stderr.String())
		require.Len(t, logged, 3)
		require.Contains(t, logged[1], unavailable.Error()+"; applying again until a run is taken or the command is stopped")
		require.Contains(t, logged[2], unansweredRead.Error()+"; applying again until a run is taken or the command is stopped")
	})
	t.Run("a context that ends during a pause", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(start)
		apply := &standIn{answers: []applyRun{{err: peerOffline}}}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		returned := startWait(ctx, fake, io.Discard, 0, apply.apply)
		fake.AwaitArmed(t, "the pause before the second apply", 1)
		cancel()
		got := testwait.Receive(t, "the wait's return at its context's end", returned)
		if !errors.Is(got.err, peerOffline) || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("the wait whose context ended returned %v, want the peer-offline answer and context.Canceled", got.err)
		}
		require.EqualValues(t, 1, apply.runs.Load())
	})
	t.Run("a context that ends as its pause ends", func(t *testing.T) {
		t.Parallel()
		apply := &standIn{answers: []applyRun{{err: peerOffline}}}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		_, err := command.ApplyWhileMomentary(ctx, &endingClock{now: start, end: cancel}, io.Discard, 0, apply.apply)
		if !errors.Is(err, peerOffline) || !errors.Is(err, context.Canceled) {
			t.Fatalf("the wait whose context ended with its pause returned %v, want the peer-offline answer and context.Canceled", err)
		}
		require.EqualValues(t, 1, apply.runs.Load())
	})
	t.Run("a context that ends during a later run", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(start)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		var runs atomic.Int32
		run := func(ctx context.Context) ([]reconcile.Change, error) {
			if runs.Add(1) == 1 {
				return nil, peerOffline
			}
			// The caller's signal lands while this run's create waits for its answer.
			cancel()
			return nil, fmt.Errorf("make stream %s: %w", topology.CIRevisionsStream, ctx.Err())
		}
		returned := startWait(ctx, fake, io.Discard, 0, run)
		fake.AwaitArmedAt(t, "the pause before the second apply", start.Add(command.MomentaryPause))
		fake.Set(start.Add(command.MomentaryPause))
		got := testwait.Receive(t, "the wait's return after the second apply", returned)
		if !errors.Is(got.err, peerOffline) || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("the wait whose context ended during its second run returned %v, want the peer-offline answer and context.Canceled", got.err)
		}
		require.EqualValues(t, 2, runs.Load())
	})
	for _, row := range []struct {
		name string
		err  error
	}{
		{"insufficient storage", noPlacement("no suitable peers for placement, insufficient storage")},
		{"peer offline and insufficient storage", noPlacement("no suitable peers for placement, peer offline, insufficient storage")},
		{"peer offline beside a refusal", errors.Join(refusal, peerOffline)},
		{"jetstream not enabled", noPlacement("no suitable peers for placement, jetstream not enabled in cluster")},
		{"temporarily unavailable beside a refusal", errors.Join(refusal, unavailable)},
		{"an unanswered read beside a refusal", errors.Join(refusal, unansweredRead)},
		{"a read the caller's deadline ended", fmt.Errorf("read stream %s: %w", topology.CIRevisionsStream, context.DeadlineExceeded)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(start)
			// A wait that wrongly starts runs through its pauses at once up to its bound, so it fails
			// the checks below rather than holding the test until its context ends.
			fake.MoveAtEachArm(t)
			apply := &standIn{answers: []applyRun{{made: []reconcile.Change{revisions}, err: row.err}}}
			changes, err := command.ApplyWhileMomentary(testwait.Context(t), fake, io.Discard, time.Minute, apply.apply)
			if !errors.Is(err, row.err) || reconcile.IsMomentary(err) {
				t.Fatalf("the wait after %v returned %v, want that error", row.err, err)
			}
			require.Equal(t, []reconcile.Change{revisions}, changes)
			require.EqualValues(t, 1, apply.runs.Load())
			require.Zero(t, fake.Arms(), "the wait armed a pause")
		})
	}
}
