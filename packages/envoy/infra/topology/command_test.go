//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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
		stores, err := topology.Provision(topology.Declared(), []string{topology.CIEventsStream})
		require.NoError(t, err)
		_, _, err = reconcile.Apply(testwait.Context(t), conn, stores, reconcile.FixedNames)
		require.NoError(t, err)
		h.settle(t, reconcile.FixedNames)
	}
	process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary,
		"-keys", keysDir, "-nats", url, "-services", "topology/-/*="+listedAccount,
		"-service-tokens", tokensDir, "-refuse-services-for", refusal.String()))
	process.WaitForOutput(t, "calloutd: ready")
	return h
}

// settle waits for each declared stream's copies and, in fixed mode, the durable's copies. A
// pending stream (topology.Store.Pending) the hub lacks has none to wait for.
func (h *commandHub) settle(t *testing.T, mode reconcile.ConsumerNames) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Pending != "" {
			if _, err := h.admin.StreamInfo(store.Name(), nats.Context(testwait.Context(t))); errors.Is(err, nats.ErrStreamNotFound) {
				continue
			}
		}
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
		if mode == reconcile.FixedNames {
			for _, consumer := range store.Consumers {
				testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, consumer.Config.Replicas)
			}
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

// madeLines are the five exact change lines an empty fixed-mode hub requires, in table order:
// every store but the pending CI events stream, which apply reports as pendingLine.
func madeLines() []string {
	return []string{
		"made stream ENVOY_CI_REVISIONS",
		"made consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS",
		"made stream KV_envoy_listener",
		"made stream ENVOY_MEASURE",
		"made stream KV_legion_tasks",
	}
}

// pendingLine is the line apply and check print for the CI events stream while the hub lacks it
// and no --provision names it.
const pendingLine = "stream ENVOY_CI_EVENTS is pending (its byte limit waits for the combined load proof); apply makes it only with --provision ENVOY_CI_EVENTS"

// lines splits command output without manufacturing an empty line for empty output.
func lines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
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

// Check reports the five missing items and the pending CI events stream, sends no mutation, and
// after Apply reports the pending stream alone, which it counts as no difference.
func TestTopologyCheckSendsNoWrite(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{
		"stream ENVOY_CI_REVISIONS is missing",
		"consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is missing",
		"stream KV_envoy_listener is missing",
		"stream ENVOY_MEASURE is missing",
		"stream KV_legion_tasks is missing",
		pendingLine,
	}, lines(stdout.String()))
	require.Empty(t, stderr.String())
	require.Empty(t, watch.take(t), "check must not send a create, update or delete")
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	h.settle(t, reconcile.FixedNames)
	require.Len(t, watch.take(t), 5, "the same watcher must see Apply's writes")
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "fixed", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{pendingLine}, lines(stdout.String()))
	require.Empty(t, stderr.String())
	require.Empty(t, watch.take(t))
}

// Apply prints every change, does nothing on a second run, and reports each limit it refuses.
func TestTopologyApplyPrintsEachChange(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, append(madeLines(), pendingLine), lines(stdout.String()))
	require.Empty(t, stderr.String())
	require.NotContains(t, stdout.String()+stderr.String(), listedToken)
	h.settle(t, reconcile.FixedNames)
	watch := h.watchWrites(t)
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "fixed", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{pendingLine}, lines(stdout.String()))
	require.Empty(t, watch.take(t))
	info, err := h.admin.StreamInfo(topology.MeasureStream)
	require.NoError(t, err)
	info.Config.MaxBytes = 2 << 20
	testnats.UpdateStream(t, h.admin, info.Config)
	watch.take(t)
	stdout.Reset()
	require.Equal(t, 1, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr))
	require.Equal(t, []string{pendingLine}, lines(stdout.String()))
	require.Len(t, lines(stderr.String()), 1)
	for _, text := range []string{"ENVOY_MEASURE", "max_bytes", "2097152", "1048576", "never lowers a byte limit"} {
		require.Contains(t, stderr.String(), text)
	}
	require.Empty(t, watch.take(t), "a refusal must send no update")
	info, err = h.admin.StreamInfo(topology.MeasureStream)
	require.NoError(t, err)
	require.EqualValues(t, 2<<20, info.Config.MaxBytes)

	t.Run("each_refusal_gets_a_line", func(t *testing.T) {
		info, err := h.admin.StreamInfo(topology.CIRevisionsStream)
		require.NoError(t, err)
		info.Config.MaxBytes += 1 << 20
		testnats.UpdateStream(t, h.admin, info.Config)
		watch.take(t)
		stdout.Reset()
		stderr.Reset()
		require.Equal(t, 1, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr))
		require.Equal(t, []string{pendingLine}, lines(stdout.String()))
		require.Len(t, lines(stderr.String()), 2)
		require.Contains(t, stderr.String(), "ENVOY_CI_REVISIONS: max_bytes")
		require.Contains(t, stderr.String(), "ENVOY_MEASURE: max_bytes")
		require.Empty(t, watch.take(t))
	})
}

// refusalLog records when each timestamped refusal was written. cancel ends A6's context in
// response to that event, not after a guessed sleep.
type refusalLog struct {
	mu     sync.Mutex
	buffer bytes.Buffer
	times  []time.Time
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
	}
	return l.buffer.Write(p)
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
						// A port the test holds bound and never listening: every dial to it is refused,
						// and no other process can take the port and answer (testport.Refused).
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
						require.Empty(t, text)
						require.Empty(t, times)
					case "A2", "A2b":
						require.Less(t, elapsed, 5*time.Second)
						require.Len(t, times, 1)
						require.Contains(t, text, "connect: "+serverAuthorizationRefusal)
					case "A3":
						require.GreaterOrEqual(t, elapsed, 19*time.Second)
						require.LessOrEqual(t, elapsed, 40*time.Second)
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
						require.Equal(t, append(madeLines(), pendingLine), lines(stdout.String()))
						h.settle(t, reconcile.FixedNames)
						require.Len(t, watch.take(t), 5)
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
			require.Equal(t, append(madeLines(), pendingLine), lines(stdout.String()))
			h.settle(t, reconcile.FixedNames)
		} else {
			require.Equal(t, []string{pendingLine}, lines(stdout.String()))
		}
		require.Empty(t, stderr.String())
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
// command returns, at a loopback address of its own (testport.ListenLoopback), which no client
// another test left dialing reaches. Closing and joining it proves no connect without a guessed
// quiet interval.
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

// Exactly one credential is required by either word, before it connects or reads either file.
func TestTopologyRefusesTwoCredentialsOrNone(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"apply", "check"} {
		for _, credentials := range [][]string{nil, {"--token-file", "unread-token", "--seed-file", "unread-seed"}} {
			t.Run(fmt.Sprintf("%s/%d_flags", word, len(credentials)/2), func(t *testing.T) {
				url, finish := connectionProbe(t)
				var stdout, stderr bytes.Buffer
				args := append([]string{word, "--servers", url}, credentials...)
				require.Equal(t, 2, run(testwait.Context(t), args, "", &stdout, &stderr))
				require.Empty(t, stdout.String())
				require.Contains(t, stderr.String(), "--token-file")
				require.Contains(t, stderr.String(), "--seed-file")
				finish()
			})
		}
	}
}

// Help describes both words and every credential and admission flag, including per-word help.
// Invalid words and flag values are not echoed, since they may be pasted credentials.
func TestTopologyHelpNamesEveryWord(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"apply", "--help"}, {"check", "--help"}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, run(context.Background(), args, "", &stdout, &stderr))
		require.Empty(t, stdout.String())
		for _, text := range []string{"apply", "check", "--servers", "--token-file", "--seed-file", "--admit-wait", "--provision"} {
			require.Contains(t, stderr.String(), text)
		}
	}
	seed, _ := testnats.User(t)
	for _, args := range [][]string{{seed}, {"apply", "--" + seed}, {"check", "--admit-wait", seed}, {"apply", seed}, {"apply", "--servers", "nats://127.0.0.1:1", "--token-file", "unread", "--provision", seed}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, run(context.Background(), args, "", &stdout, &stderr))
		require.NotContains(t, stdout.String()+stderr.String(), seed)
	}
}

// Fresh-mode Apply makes only the four made-like-any-other streams, and Check owes the missing
// durable to Dispatch. The write watch catches a command that accidentally uses FixedNames for
// either word.
func TestTopologyApplyMakesNoDurableInTheFreshMode(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "fresh", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{"made stream ENVOY_CI_REVISIONS", "made stream KV_envoy_listener", "made stream ENVOY_MEASURE", "made stream KV_legion_tasks", pendingLine}, lines(stdout.String()))
	h.settle(t, reconcile.FreshNames)
	writes := watch.take(t)
	require.Len(t, writes, 4)
	for _, subject := range writes {
		require.True(t, strings.HasPrefix(subject, "$JS.API.STREAM.CREATE."), subject)
	}
	_, err := h.admin.ConsumerInfo(topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrConsumerNotFound)
	for consumer := range h.admin.ConsumersInfo(topology.CIRevisionsStream, nats.Context(testwait.Context(t))) {
		t.Errorf("fresh-mode Apply made consumer %s", consumer.Name)
	}
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "fresh", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{"consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is owed to its fresh-mode creator, Dispatch", pendingLine}, lines(stdout.String()))
	require.Empty(t, stderr.String())
	require.Empty(t, watch.take(t))
}

// The CI events stream is pending. An apply that names no store makes every other missing store
// and not that stream, which it prints as pending, and a check of that hub exits 0 and prints it
// as pending. An apply that names it with --provision makes it, and then a check compares it as
// any other store: a wrong setting on it is a difference, and check exits 1.
func TestTopologyMakesThePendingStreamOnlyWhenProvisioned(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, append(madeLines(), pendingLine), lines(stdout.String()))
	h.settle(t, reconcile.FixedNames)
	_, err := h.admin.StreamInfo(topology.CIEventsStream, nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrStreamNotFound, "apply without --provision made the pending stream")
	_, err = h.admin.StreamInfo(topology.MeasureStream, nats.Context(testwait.Context(t)))
	require.NoError(t, err, "apply without --provision must still make every other missing store")
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{pendingLine}, lines(stdout.String()))

	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply", "--provision", topology.CIEventsStream), "", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{"made stream ENVOY_CI_EVENTS"}, lines(stdout.String()))
	h.settle(t, reconcile.FixedNames)
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())

	info, err := h.admin.StreamInfo(topology.CIEventsStream, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	info.Config.MaxAge = time.Hour
	testnats.UpdateStream(t, h.admin, info.Config)
	stdout.Reset()
	require.Equal(t, 1, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Len(t, lines(stdout.String()), 1)
	require.Contains(t, stdout.String(), "stream ENVOY_CI_EVENTS: max_age is ")
	require.Empty(t, stderr.String())
}

// --provision is apply's alone, and names only a pending store: check with it, a store that is
// made like any other, and a misspelled name are each a usage error, before any connection.
func TestTopologyRefusesAProvisionThatNamesNoPendingStore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		word, provision, want string
	}{
		{"check", topology.CIEventsStream, "--provision is a flag of apply alone"},
		{"apply", topology.MeasureStream, "the pending stores are ENVOY_CI_EVENTS"},
		{"apply", "ENVOY_CI_EVENT", "the pending stores are ENVOY_CI_EVENTS"},
		{"apply", topology.CIEventsStream + "," + topology.MeasureStream, "the pending stores are ENVOY_CI_EVENTS"},
	} {
		t.Run(tc.word+"_"+tc.provision, func(t *testing.T) {
			url, finish := connectionProbe(t)
			var stdout, stderr bytes.Buffer
			args := []string{tc.word, "--servers", url, "--token-file", "unread-token", "--provision", tc.provision}
			require.Equal(t, 2, run(testwait.Context(t), args, "", &stdout, &stderr))
			require.Empty(t, stdout.String())
			require.Contains(t, stderr.String(), tc.want)
			finish()
		})
	}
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
