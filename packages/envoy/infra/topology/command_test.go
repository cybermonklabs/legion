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
	"runtime"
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
// connect. A grants directory, where not empty, holds the grants calloutd answers in place of each
// kind's own (-service-grants).
func startHub(t *testing.T, binary string, refusal time.Duration, prepare bool, grants string) *commandHub {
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
	args := []string{"-keys", keysDir, "-nats", url, "-services", "topology/-/*=" + listedAccount,
		"-service-tokens", tokensDir, "-refuse-services-for", refusal.String()}
	if grants != "" {
		args = append(args, "-service-grants", grants)
	}
	process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary, args...))
	process.WaitForOutput(t, "calloutd: ready")
	return h
}

// settle waits for each declared stream's copies and the copies of each declared durable the mode
// makes: every one in fixed mode, and in fresh mode each one Dispatch does not name afresh.
func (h *commandHub) settle(t *testing.T, mode reconcile.ConsumerNames) {
	t.Helper()
	for _, store := range topology.Declared() {
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
		for _, consumer := range store.Consumers {
			if mode == reconcile.FixedNames || !consumer.FreshlyNamed {
				copies := consumer.Config.Replicas
				if copies == 0 {
					copies = store.Config().Replicas
				}
				testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, copies)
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

// madeLines lists the changes an empty fixed-mode hub requires, in table order.
func madeLines() []string {
	return []string{
		"made stream ENVOY_CI_REVISIONS",
		"made consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS",
		"made stream KV_envoy_listener",
		"made stream ENVOY_MEASURE",
		"made stream KV_legion_tasks",
		"made stream KV_envoy_private_projects",
		"made stream ENVOY_CI_EVENTS",
		"made consumer clickhouse-ci on stream ENVOY_CI_EVENTS",
		"made stream ENVOY_INTAKE_DELIVERIES",
		"made consumer envoy-intake-github on stream ENVOY_INTAKE_DELIVERIES",
		"made consumer envoy-intake-slack on stream ENVOY_INTAKE_DELIVERIES",
		"made stream OBJ_envoy_intake_bodies",
		"made stream KV_envoy_merge_state",
		"made stream KV_envoy_webhook_redelivery",
		"made stream KV_envoy_presence",
	}
}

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

// Check reports each missing item, sends no mutation, and becomes clean after Apply.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyCheckSendsNoWrite(t *testing.T) {
	h := startHub(t, calloutBinary(t), 0, false, "")
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, run(testwait.Context(t), h.args("check"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, []string{
		"stream ENVOY_CI_REVISIONS is missing",
		"consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is missing",
		"stream KV_envoy_listener is missing",
		"stream ENVOY_MEASURE is missing",
		"stream KV_legion_tasks is missing",
		"stream KV_envoy_private_projects is missing",
		"stream ENVOY_CI_EVENTS is missing",
		"consumer clickhouse-ci on stream ENVOY_CI_EVENTS is missing",
		"stream ENVOY_INTAKE_DELIVERIES is missing",
		"consumer envoy-intake-github on stream ENVOY_INTAKE_DELIVERIES is missing",
		"consumer envoy-intake-slack on stream ENVOY_INTAKE_DELIVERIES is missing",
		"stream OBJ_envoy_intake_bodies is missing",
		"stream KV_envoy_merge_state is missing",
		"stream KV_envoy_webhook_redelivery is missing",
		"stream KV_envoy_presence is missing",
	}, lines(stdout.String()))
	require.Empty(t, stderr.String())
	require.Empty(t, watch.take(t), "check must not send a create, update or delete")
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	h.settle(t, reconcile.FixedNames)
	require.Len(t, watch.take(t), len(madeLines()), "the same watcher must see Apply's writes")
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("check"), "fixed", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
	require.Empty(t, stderr.String())
	require.Empty(t, watch.take(t))
}

// Apply prints every change, does nothing on a second run, and reports each limit it refuses.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyPrintsEachChange(t *testing.T) {
	h := startHub(t, calloutBinary(t), 0, false, "")
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr), stderr.String())
	require.Equal(t, madeLines(), lines(stdout.String()))
	require.Empty(t, stderr.String())
	require.NotContains(t, stdout.String()+stderr.String(), listedToken)
	h.settle(t, reconcile.FixedNames)
	watch := h.watchWrites(t)
	stdout.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "fixed", &stdout, &stderr), stderr.String())
	require.Empty(t, stdout.String())
	require.Empty(t, watch.take(t))
	info, err := h.admin.StreamInfo(topology.MeasureStream, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	info.Config.MaxBytes = 2 << 20
	testnats.UpdateStream(t, h.admin, info.Config)
	watch.take(t)
	require.Equal(t, 1, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr))
	require.Empty(t, stdout.String())
	require.Len(t, lines(stderr.String()), 1)
	for _, text := range []string{"ENVOY_MEASURE", "max_bytes", "2097152", "1048576", "never lowers a byte limit"} {
		require.Contains(t, stderr.String(), text)
	}
	require.Empty(t, watch.take(t), "a refusal must send no update")
	info, err = h.admin.StreamInfo(topology.MeasureStream, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.EqualValues(t, 2<<20, info.Config.MaxBytes)

	t.Run("each_refusal_gets_a_line", func(t *testing.T) {
		info, err := h.admin.StreamInfo(topology.CIRevisionsStream, nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		info.Config.MaxBytes += 1 << 20
		testnats.UpdateStream(t, h.admin, info.Config)
		watch.take(t)
		stdout.Reset()
		stderr.Reset()
		require.Equal(t, 1, run(testwait.Context(t), h.args("apply"), "", &stdout, &stderr))
		require.Empty(t, stdout.String())
		require.Len(t, lines(stderr.String()), 2)
		require.Contains(t, stderr.String(), "ENVOY_CI_REVISIONS: max_bytes")
		require.Contains(t, stderr.String(), "ENVOY_MEASURE: max_bytes")
		require.Empty(t, watch.take(t))
	})
}

type brokenStdout struct{}

func (brokenStdout) Write([]byte) (int, error) {
	return 0, errors.New("write /dev/stdout: no space left on device")
}

func TestTopologyReportsLinesItCannotPrint(t *testing.T) {
	// Not parallel: each three-member cluster runs alone in the shared issue pod.
	h := startHub(t, calloutBinary(t), 0, false, "")
	var stderr bytes.Buffer
	require.Equal(t, 1, run(testwait.Context(t), h.args("check"), "", brokenStdout{}, &stderr), stderr.String())
	require.Contains(t, stderr.String(), "no space left on device")
	stderr.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "", brokenStdout{}, &stderr), stderr.String())
	require.Contains(t, stderr.String(), "no space left on device")
	h.settle(t, reconcile.FixedNames)
	stderr.Reset()
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "fixed", brokenStdout{}, &stderr), stderr.String())
	require.Empty(t, stderr.String(), "an apply that changed nothing has no line to print")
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
//
//nolint:paralleltest // each row plants a recorder in the package's admission timer.
func TestTopologyApplyWaitsForItsAdmissionAndThenFails(t *testing.T) {
	binary := calloutBinary(t)
	for _, word := range []string{"apply", "check"} {
		t.Run(word, func(t *testing.T) {
			var refusalHub *commandHub
			// The unlisted-account rows leave their hub unchanged. Start that hub after the
			// successful rows, so it can serve every refusal without another cluster beside it.
			for _, row := range []string{"A1", "A3", "A2", "A2b", "A4", "A6", "A5"} {
				if row == "A2" {
					refusalHub = startHub(t, binary, 0, false, "")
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
						h = startHub(t, binary, refuseFor, word == "check" && (row == "A1" || row == "A3"), "")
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
						// A port the test holds bound and never listening: every dial to it is refused,
						// and no other process can take the port and answer (testport.Refused).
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
						require.Empty(t, text)
						require.Empty(t, times)
					case "A2", "A2b":
						require.Len(t, times, 1)
						require.Contains(t, text, "connect: "+serverAuthorizationRefusal)
					case "A3":
						// Admission comes at the first request at least 2*retrySpacing after the first
						// one: a slow connect can make the second request that one, so one refusal or two.
						require.GreaterOrEqual(t, elapsed, 2*retrySpacing)
						require.NotEmpty(t, times)
						require.LessOrEqual(t, len(times), 2)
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
						require.Equal(t, madeLines(), lines(stdout.String()))
						h.settle(t, reconcile.FixedNames)
						require.Len(t, watch.take(t), len(madeLines()))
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
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyConnectsWithASeedFile(t *testing.T) {
	h := startHub(t, calloutBinary(t), 0, false, "")
	for _, word := range []string{"apply", "check"} {
		var stdout, stderr bytes.Buffer
		args := []string{word, "--servers", h.url, "--seed-file", h.seedFile}
		require.Equal(t, 0, run(testwait.Context(t), args, "fixed", &stdout, &stderr), stderr.String())
		if word == "apply" {
			require.Equal(t, madeLines(), lines(stdout.String()))
			h.settle(t, reconcile.FixedNames)
		} else {
			require.Empty(t, stdout.String())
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
	for _, args := range [][]string{{"--help"}, {"apply", "--help"}, {"check", "--help"}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, run(context.Background(), args, "", &stdout, &stderr))
		require.Empty(t, stdout.String())
		for _, text := range []string{"apply", "check", "--servers", "--token-file", "--seed-file", "--admit-wait", "--placement-wait"} {
			require.Contains(t, stderr.String(), text)
		}
	}
	seed, _ := testnats.User(t)
	for _, args := range [][]string{{seed}, {"apply", "--" + seed}, {"check", "--admit-wait", seed}, {"apply", seed}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, run(context.Background(), args, "", &stdout, &stderr))
		require.NotContains(t, stdout.String()+stderr.String(), seed)
	}
}

// The fresh-mode apply omits only Dispatch's durable; Check owes it to Dispatch.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyMakesNoFreshlyNamedDurableInTheFreshMode(t *testing.T) {
	h := startHub(t, calloutBinary(t), 0, false, "")
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(testwait.Context(t), h.args("apply"), "fresh", &stdout, &stderr), stderr.String())
	freshLines := madeLines()
	freshLines = append(freshLines[:1], freshLines[2:]...)
	require.Equal(t, freshLines, lines(stdout.String()))
	h.settle(t, reconcile.FreshNames)
	writes := watch.take(t)
	require.Len(t, writes, len(freshLines))
	for _, subject := range writes {
		require.True(t, strings.HasPrefix(subject, "$JS.API.STREAM.CREATE.") ||
			strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+topology.CIEventsStream+"."+topology.ClickHouseCIDurable+".") ||
			strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+topology.IntakeDeliveriesStream+"."+topology.IntakeGitHubDurable+".") ||
			strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+topology.IntakeDeliveriesStream+"."+topology.IntakeSlackDurable+"."), subject)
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
	require.Empty(t, stderr.String())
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
