//go:build unix

package topology_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	listedAccount   = "system:serviceaccount:envoy:topology"
	listedToken     = "token-of-the-topology-account"
	unlistedAccount = "system:serviceaccount:envoy:unlisted-topology"
	unlistedToken   = "token-of-the-unlisted-topology-account"
)

const serverAuthorizationRefusal = "nats: Authorization Violation"

type commandHub struct {
	url, tokenFile, unlistedFile, seedFile, seed string
	postCutSeedFile                              string
	adminConn                                    *nats.Conn
	admin                                        nats.JetStreamContext
}

func calloutBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: filepath.Join("..", ".."), Target: "./internal/testnats/cmd/calloutd"})
}

func writeFile(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(value+"\n"), 0o600))
	return path
}

// todaysApply sets the pod input under which apply applies every row with the pre-cut grant, as
// on a stack with no callout under ENVOY_TOPOLOGY_HOLD=off.
func todaysApply(t *testing.T) {
	t.Helper()
	t.Setenv("ENVOY_TOPOLOGY_CUT_STATE", "unset")
	t.Setenv("ENVOY_TOPOLOGY_HOLD", "off")
}

func startHub(t *testing.T, binary string, prepare bool) *commandHub {
	t.Helper()
	todaysApply(t)
	keys := testnats.NewCalloutKeys(t)
	keysDir, tokensDir := t.TempDir(), t.TempDir()
	require.NoError(t, (testnats.CalloutKeys{
		ServiceSeed: keys.ServiceSeed + "\n",
		IssuerSeed:  keys.IssuerSeed + "\n",
		XKeySeed:    keys.XKeySeed + "\n",
	}).WriteSeeds(keysDir))
	adminSeed, adminKey := testnats.User(t)
	seed, public := testnats.User(t)
	postCutSeed, postCutPublic := testnats.User(t)
	grant := natsgrant.Topology()
	postCut := slices.DeleteFunc(slices.Clone(grant.Publish), func(subject string) bool { return subject == command.ProbeSubject })
	cluster := testnats.LargeFileStoreLimit.StartClusterWithCallout(t, 3, keys,
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: public, Publish: grant.Publish, Subscribe: grant.Subscribe},
		testnats.StaticUser{NKey: postCutPublic, Publish: postCut, Subscribe: grant.Subscribe})
	url := cluster.Servers[0].URL()
	conn, err := testnats.ConnectSeed(t, url, adminSeed, nats.Name(t.Name()+"/admin"))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	h := &commandHub{url: url, adminConn: conn, admin: js, seed: seed,
		tokenFile:       writeFile(t, tokensDir, listedAccount, listedToken),
		unlistedFile:    writeFile(t, tokensDir, unlistedAccount, unlistedToken),
		seedFile:        writeFile(t, t.TempDir(), "topology.seed", seed),
		postCutSeedFile: writeFile(t, t.TempDir(), "post-cut.seed", postCutSeed)}
	h.makeHeld(t)
	if prepare {
		_, err = reconcile.Apply(testwait.Context(t), conn, topology.Declared(), reconcile.Options{})
		require.NoError(t, err)
		h.settle(t)
	}
	process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), binary,
		"-keys", keysDir, "-nats", url, "-services", "topology/-/*="+listedAccount,
		"-service-tokens", tokensDir))
	process.WaitForOutput(t, "calloutd: ready")
	return h
}

// makeHeld makes, at once, each copied bucket and each reserved stream of the table, as makeCopied
// and makeReserved make one: each is a store of its own.
func (h *commandHub) makeHeld(t *testing.T) {
	t.Helper()
	stores := topology.Declared()
	made := make(chan error, len(stores))
	making := 0
	for _, store := range stores {
		var create func(context.Context, *nats.Conn, topology.Store) error
		switch {
		case store.Copied:
			create = createCopied
		case store.Reserved:
			create = createReserved
		default:
			continue
		}
		making++
		go func() { made <- create(testwait.Context(t), h.adminConn, store) }()
	}
	for range making {
		require.NoError(t, <-made)
	}
}

func (h *commandHub) makeCopied(t *testing.T, store topology.Store) {
	t.Helper()
	require.NoError(t, createCopied(testwait.Context(t), h.adminConn, store))
}

// createCopied makes the copied bucket of store with its row's configuration, as the operator's
// buckets create does before a stack's first apply, since apply makes none.
func createCopied(ctx context.Context, conn *nats.Conn, store topology.Store) error {
	_, _, err := reconcile.CreateOnly(ctx, conn, store)
	return err
}

func (h *commandHub) makeReserved(t *testing.T, store topology.Store) {
	t.Helper()
	require.NoError(t, createReserved(testwait.Context(t), h.adminConn, store))
}

// createReserved makes the reserved stream of store as its first creation does where nothing
// withholds it, before the stack's cut: under off, which these tests apply under, the topology Job
// makes no reserved stream.
func createReserved(ctx context.Context, conn *nats.Conn, store topology.Store) error {
	_, err := reconcile.Apply(ctx, conn, []topology.Store{store}, reconcile.Options{Hold: true, BeforeCut: true})
	return err
}

func heldBeforeApply(store topology.Store) bool {
	return store.Copied || store.Reserved && !store.Unresolved()
}

func (h *commandHub) settle(t *testing.T) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Unresolved() {
			continue
		}
		testnats.AwaitStreamCopies(t, h.admin, store.Name(), store.Config().Replicas)
		for _, consumer := range store.Consumers {
			copies := consumer.Config.Replicas
			if copies == 0 {
				copies = store.Config().Replicas
			}
			testnats.AwaitConsumerCopies(t, h.admin, store.Name(), consumer.Config.Durable, copies)
		}
	}
}

func (h *commandHub) args(word string, extra ...string) []string {
	return append([]string{word, "--servers", h.url, "--token-file", h.tokenFile}, extra...)
}

func owedReason(store topology.Store) string {
	bounds := make([]string, 0, len(store.OwedBy()))
	for _, owner := range store.OwedBy() {
		bounds = append(bounds, owner+"'s capacity bound")
	}
	return "its byte limit waits for " + strings.Join(bounds, " and ") + ", so no apply makes it"
}

func applyLeavesTheControlStreamUnmadeAndExitsZero(t *testing.T, h *commandHub) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), stderr.String())
	require.Contains(t, lines(stdout.String()),
		"left stream ENVOY_CONTROL unmade: its byte limit waits for INFRA-8632's capacity bound and INFRA-8633's capacity bound, so no apply makes it")
	_, err := h.admin.StreamInfo(topology.ControlStream, nats.Context(testwait.Context(t)))
	require.ErrorIs(t, err, nats.ErrStreamNotFound)
}

func appliedLines() []string {
	var applied []string
	for _, store := range topology.Declared() {
		switch {
		case heldBeforeApply(store):
			continue
		case store.Unresolved():
			applied = append(applied, "left stream "+store.Name()+" unmade: "+owedReason(store))
			continue
		}
		applied = append(applied, "made stream "+store.Name())
		for _, consumer := range store.Consumers {
			applied = append(applied, "made consumer "+consumer.Config.Durable+" on stream "+store.Name())
		}
	}
	return applied
}

var owedFieldLine = regexp.MustCompile(`^left stream (\S+): (\S+) is (.*), declared (.*): owed, `)

var owedDifferenceLine = regexp.MustCompile(`^stream (\S+): (\S+) is (.*), declared (.*): owed, `)

func storeLines(stdout string) []string {
	return slices.DeleteFunc(lines(stdout), owedFieldLine.MatchString)
}

func owedFields(stdout string) []string {
	var owed []string
	for _, line := range lines(stdout) {
		if match := owedFieldLine.FindStringSubmatch(line); match != nil {
			owed = append(owed, match[1]+" "+match[2]+" "+match[4])
		}
	}
	return owed
}

func wantOwedFields() []string {
	var owed []string
	for _, store := range topology.Declared() {
		if store.Copied || store.Unresolved() {
			continue
		}
		if store.AllowBatched {
			owed = append(owed, store.Name()+" allow_batched true")
		}
		for _, subject := range store.HeldSubjects {
			owed = append(owed, store.Name()+` subjects "`+subject+`"`)
		}
	}
	return owed
}

func unmadeLines() []string {
	return slices.DeleteFunc(appliedLines(), func(line string) bool { return !strings.HasPrefix(line, "left ") })
}

func madeCount() int {
	return len(appliedLines()) - len(unmadeLines())
}

func missingLines() []string {
	var missing []string
	for _, store := range topology.Declared() {
		if heldBeforeApply(store) {
			continue
		}
		owed := ""
		if store.Unresolved() {
			owed = ": owed, " + owedReason(store)
		}
		missing = append(missing, "stream "+store.Name()+" is missing"+owed)
		for _, consumer := range store.Consumers {
			missing = append(missing, "consumer "+consumer.Config.Durable+" on stream "+store.Name()+" is missing"+owed)
		}
	}
	return missing
}

func requireOwedOnly(t *testing.T, stdout string) {
	t.Helper()
	for _, line := range lines(stdout) {
		require.Contains(t, line, ": owed, ")
	}
}

func lines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

var writeSubjects = []string{
	"$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>",
	"$JS.API.CONSUMER.CREATE.>",
	"$JS.API.CONSUMER.DURABLE.CREATE.>", "$JS.API.CONSUMER.DELETE.>",
}

type writeWatch struct {
	conn     *nats.Conn
	messages chan *nats.Msg
}

func (h *commandHub) watchWrites(t *testing.T) *writeWatch {
	t.Helper()
	w := &writeWatch{conn: h.adminConn, messages: make(chan *nats.Msg, 256)}
	for _, subject := range writeSubjects {
		sub, err := w.conn.ChanSubscribe(subject, w.messages)
		require.NoError(t, err)
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	require.NoError(t, w.conn.FlushWithContext(testnats.Context(t)))
	return w
}

// take leaves out the probe's create: nats-server cannot parse its body, so it writes nothing.
func (w *writeWatch) take(t *testing.T) []string {
	t.Helper()
	require.NoError(t, w.conn.FlushWithContext(testnats.Context(t)))
	var subjects []string
	for {
		select {
		case msg := <-w.messages:
			if msg.Subject != command.ProbeSubject || json.Valid(msg.Data) {
				subjects = append(subjects, msg.Subject)
			}
		default:
			return subjects
		}
	}
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyCheckSendsNoWrite(t *testing.T) {
	h := startHub(t, calloutBinary(t), false)
	watch := h.watchWrites(t)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 1, command.Command(testwait.Context(t), h.args("check"), &stdout, &stderr), stderr.String())
	require.Equal(t, missingLines(), slices.DeleteFunc(lines(stdout.String()), owedDifferenceLine.MatchString))
	require.Empty(t, stderr.String())
	require.Empty(t, watch.take(t), "check must not send a create, update or delete")
	stdout.Reset()
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), stderr.String())
	h.settle(t)
	require.Len(t, watch.take(t), madeCount(), "the same watcher must see Apply's writes")
	stdout.Reset()
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("check"), &stdout, &stderr), stderr.String())
	require.NotEmpty(t, stdout.String())
	requireOwedOnly(t, stdout.String())
	require.Empty(t, stderr.String())
	require.Empty(t, watch.take(t))
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyPrintsEachChange(t *testing.T) {
	h := startHub(t, calloutBinary(t), false)
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), stderr.String())
	require.Equal(t, appliedLines(), storeLines(stdout.String()))
	require.Equal(t, wantOwedFields(), owedFields(stdout.String()))
	require.Empty(t, stderr.String())
	require.NotContains(t, stdout.String()+stderr.String(), listedToken)
	h.settle(t)
	watch := h.watchWrites(t)
	stdout.Reset()
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr), stderr.String())
	require.Equal(t, unmadeLines(), storeLines(stdout.String()))
	require.Equal(t, wantOwedFields(), owedFields(stdout.String()))
	require.Empty(t, watch.take(t))
	info, err := h.admin.StreamInfo(topology.MeasureStream, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	info.Config.MaxBytes = 2 << 20
	testnats.UpdateStream(t, h.admin, info.Config)
	watch.take(t)
	stdout.Reset()
	require.Equal(t, 1, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr))
	require.Equal(t, unmadeLines(), storeLines(stdout.String()))
	require.Len(t, lines(stderr.String()), 1)
	for _, text := range []string{"ENVOY_MEASURE", "max_bytes", "2097152", "1048576", "never lowers a byte limit"} {
		require.Contains(t, stderr.String(), text)
	}
	require.Empty(t, watch.take(t), "a refusal must send no update")
	info, err = h.admin.StreamInfo(topology.MeasureStream, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.EqualValues(t, 2<<20, info.Config.MaxBytes)

	t.Run("each_refusal_gets_a_line", func(t *testing.T) {
		info, err := h.admin.StreamInfo(topology.CIEventsStream, nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		info.Config.MaxBytes += 1 << 20
		testnats.UpdateStream(t, h.admin, info.Config)
		watch.take(t)
		stdout.Reset()
		stderr.Reset()
		require.Equal(t, 1, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr))
		require.Equal(t, unmadeLines(), storeLines(stdout.String()))
		require.Len(t, lines(stderr.String()), 2)
		require.Contains(t, stderr.String(), "ENVOY_CI_EVENTS: max_bytes")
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
	h := startHub(t, calloutBinary(t), false)
	var stderr bytes.Buffer
	require.Equal(t, 1, command.Command(testwait.Context(t), h.args("check"), brokenStdout{}, &stderr), stderr.String())
	require.Contains(t, stderr.String(), "no space left on device")
	stderr.Reset()
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("apply"), brokenStdout{}, &stderr), stderr.String())
	require.Contains(t, stderr.String(), "no space left on device")
	h.settle(t)
	stderr.Reset()
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("apply"), brokenStdout{}, &stderr), stderr.String())
	require.Len(t, lines(stderr.String()), 1, "an apply that changed nothing has only the line of each store it leaves unmade to print")
	require.Contains(t, stderr.String(), "no space left on device")
}

type admissionClock struct {
	*clocktest.Fake
	waits  []time.Duration
	onWait func(context.Context, int)
}

func (c *admissionClock) Sleep(ctx context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	if c.onWait != nil {
		c.onWait(ctx, len(c.waits))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}

func refusalTimes(t *testing.T, stderr string, start time.Time) []time.Duration {
	t.Helper()
	var times []time.Duration
	for _, line := range lines(stderr) {
		stamp, refusal, ok := strings.Cut(line, " refused: ")
		if !ok {
			continue
		}
		when, err := time.Parse(time.RFC3339Nano, stamp)
		require.NoError(t, err, "each refusal must have its time: %s", line)
		require.Equal(t, serverAuthorizationRefusal, refusal)
		times = append(times, when.Sub(start))
	}
	return times
}

//nolint:paralleltest // run one three-member cluster at a time.
func TestTopologyApplyWaitsForItsAdmissionAndThenFails(t *testing.T) {
	binary := calloutBinary(t)
	for _, word := range []string{"apply", "check"} {
		t.Run(word, func(t *testing.T) {
			var shared *commandHub
			if word == "check" {
				shared = startHub(t, binary, true)
			}
			for _, row := range []string{"A1", "A3", "A2", "A2b", "A4", "A6", "A5"} {
				if word == "apply" && row == "A2" {
					shared = startHub(t, binary, false)
				}
				t.Run(row, func(t *testing.T) {
					h := shared
					var watch *writeWatch
					if row == "A5" {
						h = &commandHub{tokenFile: writeFile(t, t.TempDir(), listedAccount, listedToken)}
					} else {
						if h == nil {
							h = startHub(t, binary, false)
						}
						watch = h.watchWrites(t)
					}
					args := h.args(word)
					ctx, cancel := context.WithCancel(testwait.Context(t))
					defer cancel()
					var stderr bytes.Buffer
					start := time.Unix(0, 0).UTC()
					fake := &admissionClock{Fake: clocktest.New(start)}
					var wantRefusals, wantWaits []time.Duration
					var wantElapsed time.Duration
					const retry = 10 * time.Second
					var stdout bytes.Buffer
					wantCode := 1
					switch row {
					case "A1":
						wantCode = 0
					case "A2", "A2b", "A4", "A6":
						args = []string{word, "--servers", h.url, "--token-file", h.unlistedFile}
						wantRefusals = []time.Duration{0}
					}
					admit := func(d time.Duration) { args = append(args, "--admit-wait", d.String()) }
					switch row {
					case "A2b":
						admit(0)
					case "A3":
						dir := t.TempDir()
						path := writeFile(t, dir, "token", unlistedToken)
						args = []string{word, "--servers", h.url, "--token-file", path}
						admit(time.Minute)
						fake.onWait = func(_ context.Context, attempt int) {
							if attempt == 2 {
								writeFile(t, dir, "token", listedToken)
							}
						}
						wantRefusals = []time.Duration{0, retry}
						wantWaits = []time.Duration{retry, retry}
						wantElapsed = 2 * retry
						wantCode = 0
					case "A4":
						admit(25 * time.Second)
						wantRefusals = []time.Duration{0, retry, 2 * retry}
						wantWaits = []time.Duration{retry, retry, 5 * time.Second}
						wantElapsed = 25 * time.Second
					case "A5":
						url := "nats://" + testport.Refused(t)
						args = []string{word, "--servers", url, "--token-file", h.tokenFile}
						admit(time.Minute)
						fake.onWait = func(context.Context, int) {
							t.Fatal("a connection error other than authorization must not be retried")
						}
					case "A6":
						admit(time.Minute)
						wantWaits = []time.Duration{retry}
						fake.onWait = func(waitCtx context.Context, _ int) {
							cancel()
							require.ErrorIs(t, waitCtx.Err(), context.Canceled)
						}
					}
					code := command.CommandWithClock(ctx, args, &stdout, &stderr, fake)
					text := stderr.String()
					require.Equal(t, wantCode, code, text)
					require.NotContains(t, stdout.String()+text, listedToken)
					require.NotContains(t, stdout.String()+text, unlistedToken)
					require.Equal(t, wantRefusals, refusalTimes(t, text, start))
					require.Equal(t, wantWaits, fake.waits)
					require.Equal(t, wantElapsed, fake.Now().Sub(start))
					switch row {
					case "A1":
						require.Empty(t, text)
					case "A2", "A2b":
						require.Contains(t, text, "connect: "+serverAuthorizationRefusal)
					case "A4":
						require.Contains(t, text, "admission wait of 25s ended; last refusal: "+serverAuthorizationRefusal)
					case "A5":
						require.Contains(t, text, "connect:")
						require.Contains(t, text, nats.ErrNoServers.Error())
						require.NotContains(t, text, "admission wait of")
						require.NotContains(t, text, "may have been applied")
					case "A6":
						require.Contains(t, text, context.Canceled.Error())
					}
					switch {
					case wantCode == 0 && word == "apply":
						require.Equal(t, appliedLines(), storeLines(stdout.String()))
						h.settle(t)
						require.Len(t, watch.take(t), madeCount())
					case wantCode == 0:
						requireOwedOnly(t, stdout.String())
						require.Empty(t, watch.take(t))
					default:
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

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyConnectsWithASeedFile(t *testing.T) {
	h := startHub(t, calloutBinary(t), false)
	for _, word := range []string{"apply", "check"} {
		var stdout, stderr bytes.Buffer
		args := []string{word, "--servers", h.url, "--seed-file", h.seedFile}
		require.Equal(t, 0, command.Command(testwait.Context(t), args, &stdout, &stderr), stderr.String())
		if word == "apply" {
			require.Equal(t, appliedLines(), storeLines(stdout.String()))
			h.settle(t)
		} else {
			requireOwedOnly(t, stdout.String())
		}
		require.Empty(t, stderr.String())
		require.NotContains(t, stdout.String()+stderr.String(), h.seed)
	}
	for _, flag := range []string{"--seed-file", "--token-file"} {
		t.Run(flag+"_read_error", func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			require.Equal(t, 1, command.Command(testwait.Context(t), []string{"apply", "--servers", h.url, flag, h.seed}, &stdout, &stderr))
			require.Contains(t, stderr.String(), flag)
			require.Contains(t, stderr.String(), "no such file or directory")
			require.NotContains(t, stdout.String()+stderr.String(), h.seed)
		})
	}
}

func takesTheSessionAgeFromTheEnvironment(t *testing.T, h *commandHub) {
	digest := listingDigest(t)
	recordInput(t, "off")
	t.Setenv("ENVOY_SESSION_MAX_AGE", "4h")
	record := &command.FakeRecord{}
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.CommandWithRecord(testwait.Context(t), h.args("apply"), &stdout, &stderr, record), stderr.String())
	require.Equal(t, digest, record.Data["digest"], "the record's digest follows the session age")
	h.settle(t)
	inputs := topology.Inputs{SessionMaxAge: 4 * time.Hour}
	for _, store := range topology.DeclaredFor(inputs) {
		if store.Unresolved() {
			continue
		}
		info, err := h.admin.StreamInfo(store.Name(), nats.Context(testwait.Context(t)))
		require.NoError(t, err)
		require.Equal(t, topology.InputsDigest(inputs), info.Config.Metadata[topology.InputsMetadataKey], store.Name())
		require.Equal(t, topology.Version, info.Config.Metadata[topology.VersionMetadataKey], store.Name())
		if store.Name() == "KV_"+topology.SessionBucket {
			require.Equal(t, 4*time.Hour, info.Config.MaxAge)
		}
	}
	stdout.Reset()
	require.Equal(t, 0, command.Command(testwait.Context(t), h.args("check"), &stdout, &stderr), stderr.String())
	requireOwedOnly(t, stdout.String())

	t.Setenv("ENVOY_SESSION_MAX_AGE", "")
	stdout.Reset()
	require.Equal(t, 1, command.Command(testwait.Context(t), h.args("check"), &stdout, &stderr), stderr.String())
	require.Contains(t, stdout.String(), "stream KV_envoy_sessions: max_age is 4h0m0s, declared 2h0m0s")
	require.Contains(t, stdout.String(), "metadata.envoy.topology.inputs is \""+topology.InputsDigest(inputs)+"\"")

	t.Setenv("ENVOY_SESSION_MAX_AGE", "soon")
	stdout.Reset()
	stderr.Reset()
	require.Equal(t, 2, command.Command(testwait.Context(t), h.args("apply"), &stdout, &stderr))
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), `invalid ENVOY_SESSION_MAX_AGE "soon"`)
}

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

func TestTopologyRefusesTwoCredentialsOrNone(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"apply", "check"} {
		for _, credentials := range [][]string{nil, {"--token-file", "unread-token", "--seed-file", "unread-seed"}} {
			t.Run(fmt.Sprintf("%s/%d_flags", word, len(credentials)/2), func(t *testing.T) {
				url, finish := connectionProbe(t)
				var stdout, stderr bytes.Buffer
				args := append([]string{word, "--servers", url}, credentials...)
				require.Equal(t, 2, command.Command(testwait.Context(t), args, &stdout, &stderr))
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
				require.Equal(t, 2, command.Command(t.Context(), append([]string{word}, args...), &stdout, &stderr))
				require.Contains(t, stderr.String(), "--servers is required")
			})
		}
	}
	t.Run("apply/blank Google audience", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		args := []string{"apply", "--token-file", "token", "--google-audience", " "}
		require.Equal(t, 2, command.Command(t.Context(), args, &stdout, &stderr))
		require.Contains(t, stderr.String(), "--servers is required")
	})
}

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
			require.Equal(t, 2, command.Command(testwait.Context(t), args, &stdout, &stderr))
			require.Empty(t, stdout.String())
			require.Contains(t, stderr.String(), row.problem)
			finish()
		})
	}
}

// apply and deny-check take --fixture-capacity only for a stream whose byte limit is owed: before
// they connect they refuse it for a stream whose byte limit the table states, a stream it does not
// declare, a value that is no positive byte count and a stream named twice, and check and list
// refuse the flag. The break it catches is a fixture value written over a byte limit the table
// states.
func TestTopologyRefusesAFixtureCapacityItCannotTake(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"apply", "deny-check"} {
		for _, row := range []struct {
			values  []string
			problem string
		}{
			{[]string{"ENVOY_NOTIFICATIONS=1048576"}, "--fixture-capacity names ENVOY_NOTIFICATIONS, whose byte limit the table states"},
			{[]string{"KV_envoy_fanout=1048576"}, "--fixture-capacity names KV_envoy_fanout, whose byte limit the table states"},
			{[]string{"ENVOY_UNDECLARED=1048576"}, "--fixture-capacity names ENVOY_UNDECLARED, which the table does not declare"},
			{[]string{"ENVOY_CONTROL=0"}, "a value it cannot parse"},
			{[]string{"ENVOY_CONTROL=1048576", "ENVOY_CONTROL=1048576"}, "a value it cannot parse"},
		} {
			t.Run(word+" "+strings.Join(row.values, " "), func(t *testing.T) {
				url, finish := connectionProbe(t)
				args := []string{word, "--servers", url, "--token-file", "unread-token"}
				for _, value := range row.values {
					args = append(args, "--fixture-capacity", value)
				}
				var stdout, stderr bytes.Buffer
				require.Equal(t, 2, command.Command(testwait.Context(t), args, &stdout, &stderr), stderr.String())
				require.Empty(t, stdout.String())
				require.Contains(t, stderr.String(), row.problem)
				finish()
			})
		}
	}
	for _, word := range []string{"check", "list"} {
		t.Run(word, func(t *testing.T) {
			url, finish := connectionProbe(t)
			args := []string{word, "--servers", url, "--token-file", "unread-token"}
			if word == "list" {
				args = []string{word, "--json"}
			}
			var stdout, stderr bytes.Buffer
			require.Equal(t, 2, command.Command(testwait.Context(t), append(args, "--fixture-capacity", "ENVOY_CONTROL=1048576"), &stdout, &stderr))
			require.Empty(t, stdout.String())
			require.Contains(t, stderr.String(), "a flag it does not take")
			finish()
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTopologyHelpNamesEveryWord(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"apply", "--help"}, {"check", "--help"}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 0, command.Command(context.Background(), args, &stdout, &stderr))
		require.Empty(t, stdout.String())
		for _, text := range []string{"apply", "check", "--servers", "--token-file", "--seed-file", "--admit-wait", "--placement-wait"} {
			require.Contains(t, stderr.String(), text)
		}
	}
	seed, _ := testnats.User(t)
	for _, args := range [][]string{{seed}, {"apply", "--" + seed}, {"check", "--admit-wait", seed}, {"apply", seed}} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, command.Command(context.Background(), args, &stdout, &stderr))
		require.NotContains(t, stdout.String()+stderr.String(), seed)
	}
}

type applyRun struct {
	made []reconcile.Change
	err  error
}

type standIn struct {
	answers []applyRun
	runs    atomic.Int32
}

func (s *standIn) apply(context.Context) ([]reconcile.Change, error) {
	run := s.answers[min(int(s.runs.Add(1)), len(s.answers))-1]
	return run.made, run.err
}

func startWait(ctx context.Context, c *clocktest.Fake, stderr io.Writer, bound time.Duration, apply func(context.Context) ([]reconcile.Change, error)) <-chan applyRun {
	returned := make(chan applyRun, 1)
	go func() {
		made, err := command.ApplyWhileMomentary(ctx, c, stderr, bound, apply)
		returned <- applyRun{made, err}
	}()
	return returned
}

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

func noPlacement(description string) error {
	return fmt.Errorf("make stream %s: %w", topology.CIEventsStream,
		&reconcile.APIError{Code: 400, ErrCode: reconcile.ErrCodeNoSuitablePeers, Description: description})
}

func TestTopologyApplyAppliesAgainWhileAnAnswerIsMomentary(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 19, 5, 0, 0, 0, time.UTC)
	events := reconcile.Change{Stream: topology.CIEventsStream}
	durable := reconcile.Change{Stream: topology.CIEventsStream, Consumer: topology.ClickHouseCIDurable}
	listener := reconcile.Change{Stream: "KV_envoy_listener"}
	peerOffline := noPlacement("no suitable peers for placement, peer offline")
	unavailable := fmt.Errorf("read stream %s: %w", topology.CIEventsStream,
		&reconcile.APIError{Code: 503, ErrCode: reconcile.ErrCodeTemporarilyUnavailable, Description: "JetStream system temporarily unavailable"})
	unansweredRead := fmt.Errorf("read stream %s: %w", topology.CIEventsStream, &reconcile.UnansweredRead{Err: context.DeadlineExceeded})
	refusal := errors.New("stream ENVOY_MEASURE: max_bytes: a lower limit would cut stored messages")

	t.Run("a peer that stays offline past a bound", func(t *testing.T) {
		t.Parallel()
		const runTime = 300 * time.Millisecond
		fake := clocktest.New(start)
		laterPeerOffline := noPlacement("no suitable peers for placement, peer offline")
		apply := &standIn{answers: []applyRun{
			{made: []reconcile.Change{events, durable}, err: errors.Join(peerOffline)},
			{err: errors.Join(laterPeerOffline)},
		}}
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
		require.Equal(t, []reconcile.Change{events, durable}, got.made)
		require.EqualValues(t, pauses+1, apply.runs.Load())
		logged := lines(stderr.String())
		require.Len(t, logged, pauses)
		require.Contains(t, logged[0], peerOffline.Error()+"; applying again until "+bound.Format(time.RFC3339Nano))
	})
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
					return []reconcile.Change{events}, peerOffline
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
				require.Equal(t, []reconcile.Change{events, durable}, got.made)
				require.Contains(t, logged[0], peerOffline.Error()+"; applying again until a run is taken or the command is stopped")
				return
			}
			require.ErrorIs(t, got.err, peerOffline)
			require.Equal(t, []reconcile.Change{events}, got.made)
		})
	}
	unansweredCreate := &reconcile.UnansweredWrite{Changes: []reconcile.Change{events}, Err: fmt.Errorf("make stream %s: %w", topology.CIEventsStream,
		&reconcile.APIError{Code: 503, ErrCode: reconcile.ErrCodeTemporarilyUnavailable, Description: "JetStream system temporarily unavailable"})}
	raised := func(from string) reconcile.Change {
		return reconcile.Change{Stream: topology.CIEventsStream, Field: "max_bytes", From: from, To: "1048576"}
	}
	unansweredUpdate := func(from string) applyRun {
		return applyRun{err: &reconcile.UnansweredWrite{Changes: []reconcile.Change{raised(from)}, Err: fmt.Errorf("update stream %s: %w", topology.CIEventsStream,
			&reconcile.APIError{Code: 400, ErrCode: reconcile.ErrCodeNoSuitablePeers, Description: "no suitable peers for placement, peer offline"})}}
	}
	for _, row := range []struct {
		name string
		runs []applyRun
		want []reconcile.Change
	}{
		{"an unanswered create, then a run taken", []applyRun{{err: unansweredCreate}, {made: []reconcile.Change{durable}}}, []reconcile.Change{events, durable}},
		{"an unanswered create, then a refusal", []applyRun{{err: unansweredCreate}, {made: []reconcile.Change{durable}, err: refusal}}, []reconcile.Change{durable}},
		{"an unanswered create, made by the run that ends on a refusal", []applyRun{{err: unansweredCreate}, {made: []reconcile.Change{events, durable}, err: refusal}}, []reconcile.Change{events, durable}},
		{"an unanswered create, made after another store by the next run", []applyRun{{err: unansweredCreate}, {made: []reconcile.Change{listener, events, durable}}}, []reconcile.Change{events, listener, durable}},
		{"an unanswered create, then a run that sets a key of it", []applyRun{{err: unansweredCreate}, {made: []reconcile.Change{raised("786432")}}}, []reconcile.Change{events, raised("786432")}},
		{"an unanswered update, then a run that sets its key from another value", []applyRun{unansweredUpdate("524288"), {made: []reconcile.Change{raised("786432")}}}, []reconcile.Change{raised("786432")}},
		{"two unanswered updates of one key from different values, then a run taken", []applyRun{unansweredUpdate("524288"), unansweredUpdate("786432"), {}}, []reconcile.Change{raised("786432")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(start)
			apply := &standIn{answers: row.runs}
			returned := startWait(testwait.Context(t), fake, io.Discard, 0, apply.apply)
			for pause := 1; pause < len(row.runs); pause++ {
				at := start.Add(time.Duration(pause) * command.MomentaryPause)
				fake.AwaitArmedAt(t, fmt.Sprintf("pause %d", pause), at)
				fake.Set(at)
			}
			got := testwait.Receive(t, "the wait's return after the last apply", returned)
			last := row.runs[len(row.runs)-1]
			if !errors.Is(got.err, last.err) {
				t.Fatalf("the wait returned %v, want the last run's %v", got.err, last.err)
			}
			require.Equal(t, row.want, got.made)
			require.EqualValues(t, len(row.runs), apply.runs.Load())
		})
	}
	t.Run("a peer offline, a leader election and an unanswered read, that clear", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(start)
		apply := &standIn{answers: []applyRun{
			{made: []reconcile.Change{events, durable}, err: peerOffline},
			{err: unavailable},
			{err: unansweredRead},
			{made: []reconcile.Change{events, listener}},
		}}
		var stderr bytes.Buffer
		returned := startWait(testwait.Context(t), fake, &stderr, 0, apply.apply)
		for pause := 1; pause <= 3; pause++ {
			fake.AwaitArmedAt(t, fmt.Sprintf("pause %d", pause), start.Add(time.Duration(pause)*command.MomentaryPause))
			fake.Set(start.Add(time.Duration(pause) * command.MomentaryPause))
		}
		got := testwait.Receive(t, "the wait's return after the fourth apply", returned)
		require.NoError(t, got.err)
		require.Equal(t, []reconcile.Change{events, durable, listener}, got.made)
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
			cancel()
			return nil, fmt.Errorf("make stream %s: %w", topology.CIEventsStream, ctx.Err())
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
		{"a read the caller's deadline ended", fmt.Errorf("read stream %s: %w", topology.CIEventsStream, context.DeadlineExceeded)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(start)
			fake.MoveAtEachArm(t)
			apply := &standIn{answers: []applyRun{{made: []reconcile.Change{events}, err: row.err}}}
			changes, err := command.ApplyWhileMomentary(testwait.Context(t), fake, io.Discard, time.Minute, apply.apply)
			if !errors.Is(err, row.err) || reconcile.IsMomentary(err) {
				t.Fatalf("the wait after %v returned %v, want that error", row.err, err)
			}
			require.Equal(t, []reconcile.Change{events}, changes)
			require.EqualValues(t, 1, apply.runs.Load())
			require.Zero(t, fake.Arms(), "the wait armed a pause")
		})
	}
}

type requestFunc func(context.Context, string, []byte) (*nats.Msg, error)

func (f requestFunc) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return f(ctx, subject, data)
}

//nolint:paralleltest // each three-member cluster runs alone in the shared issue pod.
func TestTopologyApplyListsAStreamWhoseCreateWasAnsweredPeerOffline(t *testing.T) {
	var listener topology.Store
	for _, store := range topology.Declared() {
		if store.Name() == "KV_"+topology.ListenerStateBucket {
			listener = store
		}
	}
	require.NotNil(t, listener.Bucket, "the table declares the listener's bucket")
	create := "$JS.API.STREAM.CREATE." + listener.Name()
	const peerOffline = `{"error":{"code":400,"err_code":10005,"description":"no suitable peers for placement, peer offline"}}`
	start := time.Date(2026, time.December, 27, 5, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		made    bool
		creates int
	}{
		{"made by the hub", true, 1},
		{"made by the next run", false, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			cluster := testnats.LargeFileStoreLimit.StartCluster(t, 3)
			conn := testnats.Connect(t, cluster.Servers[0].URL())
			t.Cleanup(conn.Close)
			creates := 0
			answered := requestFunc(func(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
				if subject != create {
					return conn.RequestWithContext(ctx, subject, data)
				}
				creates++
				if creates > 1 {
					return conn.RequestWithContext(ctx, subject, data)
				}
				if row.made {
					if _, err := conn.RequestWithContext(ctx, subject, data); err != nil {
						return nil, err
					}
				}
				return &nats.Msg{Subject: subject, Data: []byte(peerOffline)}, nil
			})
			fake := clocktest.New(start)
			returned := startWait(testwait.Context(t), fake, io.Discard, 0, func(ctx context.Context) ([]reconcile.Change, error) {
				return reconcile.Apply(ctx, answered, []topology.Store{listener}, reconcile.Options{})
			})
			fake.AwaitArmedAt(t, "the pause after the create answered peer offline", start.Add(command.MomentaryPause))
			fake.Set(start.Add(command.MomentaryPause))
			got := testwait.Receive(t, "the wait's return after the second run", returned)
			require.NoError(t, got.err)
			var listed []string
			for _, change := range got.made {
				listed = append(listed, change.String())
			}
			require.Equal(t, []string{"made stream " + listener.Name()}, listed, "the lines apply prints after its second run")
			require.Equal(t, row.creates, creates, "the creates apply sent")
		})
	}
}
