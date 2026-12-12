//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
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

// calloutBinary builds from the Envoy module's root, including under Bazel runfiles.
func calloutBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: testcheckout.In(t, "../.."), Target: "./internal/testnats/cmd/calloutd"})
}

// writeFile writes a credential readable only by this test and returns its path.
func writeFile(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(value+"\n"), 0o600))
	return path
}

// startHub starts calloutd after preparing check's clean topology, when requested, so its
// refusal interval starts immediately before the command rather than before the admin's writes.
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
	cluster := testnats.LargeFileStoreLimit.StartClusterWithCallout(t, 3, keys,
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

// settle waits for each declared stream's copies and each declared durable's, in fresh mode every
// one but Dispatch's, which that mode leaves to Dispatch.
func (h *commandHub) settle(t *testing.T, mode reconcile.ConsumerNames) {
	t.Helper()
	for _, store := range topology.Declared() {
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
		for _, consumer := range store.Consumers {
			if mode == reconcile.FreshNames && consumer.Config.Durable == topology.DispatchCIRevisionsDurable {
				continue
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

// Check reports every missing store and durable, sends no mutation, and becomes clean after Apply.
func TestTopologyCheckSendsNoWrite(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, missingLines(), lines(stdout.String()))
	require.Equal(t, []string{copiesLog("check", 3)}, lines(stderr.String()), "check on a clustered hub logs the table's three copies")
	require.Empty(t, watch.take(t), "check must not send a create, update or delete")
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	h.settle(t, reconcile.FixedNames)
	require.Len(t, watch.take(t), len(madeLines(reconcile.FixedNames)), "the same watcher must see Apply's writes")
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
	info, err = h.admin.StreamInfo(topology.MeasureStream)
	require.NoError(t, err)
	require.EqualValues(t, 4<<20, info.Config.MaxBytes)
	require.EqualValues(t, 3, info.State.Msgs)

	t.Run("each_refusal_gets_a_line", func(t *testing.T) {
		info, err := h.admin.StreamInfo("KV_legion_tasks")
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

// requireRefusals checks the logged server text, timestamp and fixed ten-second retry spacing.
func requireRefusals(t *testing.T, text string, times []time.Time) {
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
	for i := 1; i < len(times); i++ {
		require.InDelta(t, 10, times[i].Sub(times[i-1]).Seconds(), 1, "retry spacing")
		require.InDelta(t, 10, stamps[i].Sub(stamps[i-1]).Seconds(), 1, "logged retry spacing")
	}
}

// Each admission state is exercised for both words, on the real callout service. Only the
// successful check rows start provisioned; refusal rows must send no topology write.
func TestTopologyApplyWaitsForItsAdmissionAndThenFails(t *testing.T) {
	// Not parallel: A3's 10-second spacing and A4's 25-to-37-second bound are wall-clock bounds.
	binary := calloutBinary(t)
	for _, word := range []string{"apply", "check"} {
		t.Run(word, func(t *testing.T) {
			for _, row := range []string{"A1", "A2", "A2b", "A3", "A4", "A5", "A6"} {
				t.Run(row, func(t *testing.T) {
					refuseFor := time.Duration(0)
					if row == "A3" {
						refuseFor = 20 * time.Second
					}
					var h *commandHub
					var watch *writeWatch
					if row == "A5" {
						h = &commandHub{tokenFile: writeFile(t, t.TempDir(), listedAccount, listedToken)}
					} else {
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
					switch row {
					case "A2b":
						args = append(args, "--admit-wait", "0")
					case "A3":
						args = append(args, "--admit-wait", "1m")
						wantCode = 0
					case "A4":
						args = append(args, "--admit-wait", "25s")
					case "A5":
						url := "nats://" + testport.Refused(t)
						args = []string{word, "--servers", url, "--token-file", h.tokenFile, "--admit-wait", "1m"}
						// A retry-every-error fault must fail this row without making the test wait a minute.
						var stop context.CancelFunc
						ctx, stop = context.WithTimeout(ctx, 6*time.Second)
						defer stop()
					case "A6":
						args = append(args, "--admit-wait", "1m")
						stderr.cancel = cancel
					}
					started := time.Now()
					code := run(ctx, args, "", &stdout, stderr)
					elapsed := time.Since(started)
					text, times := stderr.snapshot()
					t.Logf("command elapsed %s; stderr:\n%s", elapsed, text)
					require.Equal(t, wantCode, code, text)
					require.NotContains(t, stdout.String()+text, listedToken)
					require.NotContains(t, stdout.String()+text, unlistedToken)
					requireRefusals(t, text, times)
					switch row {
					case "A1":
						require.Empty(t, besideCopiesLog(text))
						require.Empty(t, times)
					case "A2", "A2b":
						require.Less(t, elapsed, 5*time.Second)
						require.Len(t, times, 1)
						require.Contains(t, text, "connect: "+serverAuthorizationRefusal)
					case "A3":
						require.GreaterOrEqual(t, elapsed, 19*time.Second)
						// The wait ends at the admission: at most three refusals 10±1 seconds apart put the
						// admitting attempt within 33 seconds, and the first line after it follows at once.
						// The apply's own writes on the cluster come after and are not the wait's.
						admitted := stderr.admitted()
						require.False(t, admitted.IsZero(), "no line after the admission")
						require.LessOrEqual(t, admitted.Sub(started), 35*time.Second)
						require.GreaterOrEqual(t, len(times), 2)
						require.LessOrEqual(t, len(times), 3)
					case "A4":
						require.GreaterOrEqual(t, elapsed, 25*time.Second)
						require.LessOrEqual(t, elapsed, 37*time.Second)
						require.GreaterOrEqual(t, len(times), 3)
						require.LessOrEqual(t, len(times), 4)
						require.Contains(t, text, "last refusal: "+serverAuthorizationRefusal)
					case "A5":
						require.Less(t, elapsed, 5*time.Second)
						require.Empty(t, times)
						require.Contains(t, text, "connect:")
						require.Contains(t, text, nats.ErrNoServers.Error())
					case "A6":
						require.Less(t, elapsed, 5*time.Second)
						require.Len(t, times, 1)
						require.Contains(t, text, context.Canceled.Error())
					}
					if wantCode == 0 && word == "apply" {
						require.Equal(t, madeLines(reconcile.FixedNames), lines(stdout.String()))
						h.settle(t, reconcile.FixedNames)
						require.Len(t, watch.take(t), len(madeLines(reconcile.FixedNames)))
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

// Help describes both words and every credential and admission flag, including per-word help.
// Invalid words and flag values are not echoed, since they may be pasted credentials.
func TestTopologyHelpNamesEveryWord(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"apply", "--help"}, {"check", "--help"}, {"list", "--help"}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, run(context.Background(), args, "", &stdout, &stderr))
		require.Empty(t, stdout.String())
		for _, text := range []string{"apply", "check", "list", "--servers", "--token-file", "--seed-file", "--no-credential", "--admit-wait", "--session-max-age", "--json"} {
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

// Fresh-mode Apply makes every stream and every durable but Dispatch's, and Check owes Dispatch's
// missing durable to Dispatch. The write watch catches a command that accidentally uses
// FixedNames for either word.
func TestTopologyApplyMakesNoDurableInTheFreshMode(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "fresh", &stdout, &stderr), stderr.String())
	require.Equal(t, madeLines(reconcile.FreshNames), lines(stdout.String()))
	h.settle(t, reconcile.FreshNames)
	writes := watch.take(t)
	require.Len(t, writes, len(madeLines(reconcile.FreshNames)))
	for _, subject := range writes {
		require.NotContains(t, subject, topology.DispatchCIRevisionsDurable, "fresh-mode Apply made Dispatch's durable")
	}
	_, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrConsumerNotFound)
	for consumer := range h.admin.ConsumersInfo(topology.CIRevisionsStream, nats.Context(testwait.Context(t))) {
		t.Errorf("fresh-mode Apply made consumer %s", consumer.Name)
	}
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
