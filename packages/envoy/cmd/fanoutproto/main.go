// Command fanoutproto is the fan-out benchmark's program: one replica of the fan-out arm its
// layout names, with its partition count, which contends for what its arm runs, runs each it
// acquires, and drains on SIGINT or SIGTERM: the scan arm (internal/fanout/scan), which contends
// for partitions, or the read-once router arm (internal/fanout/router), which contends for the
// router and for partitions. It reads its settings from one table (settings) and nothing else of
// its environment, and serves no port: the benchmark reads its costs from the NATS servers, and it
// logs its counts, each partition's most decided sources above its committed checkpoint in each
// timed window (windowCounts), the gauge of its clock's skew against the servers'
// (envoy_fanout_clock_skew_seconds), the count of the expect-empty guard's unreadable subjects
// of each stream it guards (envoy_unreadable_subject_total), which it exports at 0 from its start,
// and, while its decision trace is on, each source each of its owners decides (decisionTrace).
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const name = "envoy-fanoutproto"

// layoutArm is the layout the program runs: the scan arm or the read-once router arm, each a
// replica's contention for what its arm runs (scan.Arm, router.Arm).
type layoutArm interface {
	Run(ctx context.Context) error
	Drain(ctx context.Context) error
	TakeWindowMaxAboveCheckpoint() map[uint32]int
}

// countsEvery is how often the program logs its arm's counts, and windowEvery how long each of its
// timed windows lasts.
const (
	countsEvery = 30 * time.Second
	windowEvery = time.Second
)

func main() {
	// Register before the settings or a NATS connection can hold the start.
	ctx, stop := serviceboot.SignalContext(context.Background())
	// The program's one read of its environment: readSettings takes the names of its table from
	// it.
	code := run(ctx, os.Args[1:], os.Environ(), os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run is the program on args and environ, writing its usage to stdout and its log lines to stderr,
// and answers its exit code: 2 when its arguments or settings are refused, before it dials
// anything; 1 when its NATS connection cannot be made, its arm stopped on its own, or its drain did
// not end within the table's drain limit; and 0 after a drain that ended within it. parent's end
// begins the drain. While it runs, SIGUSR1 turns its decision trace on and SIGUSR2 off.
func run(parent context.Context, args, environ []string, stdout, stderr io.Writer) int {
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	slog.SetDefault(logger)
	var flagOutput bytes.Buffer
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(&flagOutput)
	flags.Usage = func() { usage(flags.Output()) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = stdout.Write(flagOutput.Bytes())
			return 0
		}
		_, _ = stderr.Write(flagOutput.Bytes())
		return 2
	}
	if flags.NArg() != 0 {
		logger.Error("fan-out prototype arguments refused", "error", "unexpected argument")
		return 2
	}
	v, err := readSettings(environ)
	if err != nil {
		logger.Error("fan-out prototype settings refused", "error", err)
		return 2
	}
	// Until this registration the runtime ignores SIGUSR1 and SIGUSR2, so it comes before the dial:
	// a switch sent while the replica starts waits here for the loop below.
	switches := make(chan os.Signal, 2)
	signal.Notify(switches, syscall.SIGUSR1, syscall.SIGUSR2)
	defer signal.Stop(switches)
	seed, err := credentials(v)
	if err != nil {
		logger.Error("fan-out prototype connection failed", "setting", credentialsFileSetting, "error", err)
		return 1
	}
	conn, err := store.DialStorage(name, v.natsURLs, seed, logger)
	if err != nil {
		logger.Error("fan-out prototype connection failed", "setting", credentialsFileSetting, "error", err)
		return 1
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		logger.Error("fan-out prototype connection failed", "error", err)
		return 1
	}
	registry, unreadable := unreadableCounter()
	trace := &decisionTrace{logger: logger}
	// The pinned connection stays available until the arm has drained, not only until its run ends.
	pinned := store.KeepPinnedClient(context.WithoutCancel(parent), name, v.natsURLs, seed, logger)
	defer pinned.Close()
	arm, err := newArm(conn, v, js, pinned, logger, unreadable, trace)
	if err != nil {
		logger.Error("fan-out prototype settings refused", "error", err)
		return 2
	}
	logger.Info("fan-out prototype started", "layout", v.layout, "holder", v.holder, "partitions", v.partitions, unreadableSeries(registry))
	trace.set(v.decisionTrace)

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan error, 1)
	windows := &windowCounts{logger: logger, arm: arm, start: time.Now()}
	go func() { done <- arm.Run(ctx) }()
	failed := false
	counts := time.NewTicker(countsEvery)
	defer counts.Stop()
	window := time.NewTicker(windowEvery)
	defer window.Stop()
wait:
	for {
		select {
		case <-ctx.Done():
			break wait
		case err := <-done:
			logger.Error("fan-out prototype arm stopped", "error", err)
			done <- err
			failed = true
			cancel()
			break wait
		case <-counts.C:
			logCounts(logger, arm, registry)
		case <-window.C:
			windows.log()
		case sig := <-switches:
			trace.set(sig == syscall.SIGUSR1)
		}
	}
	// The drain: the arm's loops end, then each owner commits through its last settled source and
	// takes its liveness out, and so does the router, so another replica acquires them at once.
	if err := serviceboot.Run(ctx, v.drainLimit, func(ctx context.Context) error {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
		// The run's last window ends once the arm's loops have ended, and before any owner it runs
		// ends: a window line after the drain would read none of them.
		windows.log()
		return arm.Drain(ctx)
	}); err != nil {
		logger.Error("fan-out prototype stop failed", "setting", drainLimitSetting, "drain_limit", v.drainLimit.String(), "error", err)
		return 1
	}
	logCounts(logger, arm, registry)
	logger.Info("fan-out prototype stopped")
	if failed {
		return 1
	}
	return 0
}

// newArm is the arm of v's layout on conn, configured by armConfig, whose owners confirm each
// registration on pinned.
func newArm(conn *nats.Conn, v values, js jetstream.JetStream, pinned *store.PinnedClient, logger *slog.Logger, unreadable *metrics.Counter, trace *decisionTrace) (layoutArm, error) {
	cfg := armConfig(v, js, logger, unreadable, trace)
	cfg.Pinned = pinned
	if v.layout == layoutRouter {
		a, err := router.New(conn, router.Config{Config: cfg})
		if err != nil {
			return nil, err
		}
		return a, nil
	}
	a, err := scan.New(conn, cfg)
	if err != nil {
		return nil, err
	}
	return a, nil
}

// logCounts logs what a's owners, and a router arm's routers, counted, what it runs, each
// partition's largest readings (maxima), the replica's newest reading of its clock's skew
// (clockSkew) and registry's unreadable subjects (unreadableSeries).
func logCounts(logger *slog.Logger, a layoutArm, registry *metrics.Registry) {
	switch a := a.(type) {
	case *scan.Arm:
		c := a.Counts()
		logger.Info("fan-out prototype counts", "partitions", a.Owned(), "stored", c.Stored, "receipts", c.Receipts,
			"refused_receipts", c.RefusedReceipts, "delivered_again", c.DeliveredAgain,
			"foreign_duplicates", c.ForeignDuplicates, "unconfirmed_duplicates", c.UnconfirmedDuplicates,
			"msg_id_refused", c.MsgIDRefused, "refused_sender_notices", c.RefusedSenderNotices,
			maxima(c.Maxima), clockSkew(a.ClockSkew()), unreadableSeries(registry))
	case *router.Arm:
		c := a.Counts()
		logger.Info("fan-out prototype counts", "partitions", a.Owned(), "routing", a.Routing(), "stored", c.Stored,
			"routes", c.Routes, "router_terms", c.RouterTerms, "receipts", c.Receipts,
			"refused_receipts", c.RefusedReceipts, "delivered_again", c.DeliveredAgain,
			"foreign_duplicates", c.ForeignDuplicates, "unconfirmed_duplicates", c.UnconfirmedDuplicates,
			"msg_id_refused", c.MsgIDRefused, "refused_sender_notices", c.RefusedSenderNotices,
			maxima(c.Maxima), clockSkew(a.ClockSkew()), unreadableSeries(registry))
	}
}

// windowCounts logs the arm's timed windows (log), each beginning where the one before it ended,
// the first at start, so they tile the run with no gap and no overlap.
type windowCounts struct {
	logger *slog.Logger
	arm    layoutArm
	start  time.Time
}

// log ends the current window, and begins the next, as one line, "fan-out prototype window
// counts", whose time is the window's end: window_start, when the window began, and
// window_max_above_checkpoint, a JSON object from each partition the arm runs, and in the read-once
// arm the router's slot (listenerwire.RouterSlot), to the most decided sources above its committed
// checkpoint at once in the window, {} where the replica runs none (TakeWindowMaxAboveCheckpoint).
func (w *windowCounts) log() {
	taken := w.arm.TakeWindowMaxAboveCheckpoint()
	end := time.Now()
	// The line's own time is end, which the next line's window_start repeats: logger.Info would
	// read the clock again.
	line := slog.NewRecord(end, slog.LevelInfo, "fan-out prototype window counts", 0)
	line.AddAttrs(slog.Time("window_start", w.start), byPartition("window_max_above_checkpoint", taken))
	_ = w.logger.Handler().Handle(context.Background(), line)
	w.start = end
}

// maxima are the attributes of m, inline, each a JSON object from partition to the largest
// reading of its owners, {} where the replica ran none: max_unsettled, the most decided sources
// not settled at once; max_above_checkpoint, the most above the committed checkpoint at once,
// which ENVOY_FANOUT_BATCH bounds; max_commit_lag_ms, the longest an owner held a full window
// after the window's first source settled, until a commit passed it; max_commits_per_second, the
// most checkpoint commits within one second; max_live_nonces, the most nonce keys holding a value
// at once; and max_nonce_markers, the most purge markers of nonce keys an owner had stored within
// their one-second TTL, one for each key it purged, which the bucket holds until that TTL removes
// them (store.Peaks).
func maxima(m scan.Maxima) slog.Attr {
	return slog.Group("",
		byPartition("max_unsettled", m.MaxUnsettled),
		byPartition("max_above_checkpoint", m.MaxAboveCheckpoint),
		byPartition("max_commit_lag_ms", m.MaxCommitLagMillis),
		byPartition("max_commits_per_second", m.MaxCommitsPerSecond),
		byPartition("max_live_nonces", m.MaxLiveNonces),
		byPartition("max_nonce_markers", m.MaxNonceMarkers))
}

// byPartition is the attribute key of readings by partition, {} for none.
func byPartition(key string, readings map[uint32]int) slog.Attr {
	if readings == nil {
		readings = map[uint32]int{}
	}
	return slog.Any(key, readings)
}

// clockSkew is the gauge envoy_fanout_clock_skew_seconds: skew's newest reading, server minus
// fan-out, in seconds, and no attribute before its first reading.
func clockSkew(skew *store.ClockSkew) slog.Attr {
	reading, ok := skew.Reading()
	if !ok {
		return slog.Attr{}
	}
	return slog.Float64("envoy_fanout_clock_skew_seconds", reading.Skew.Seconds())
}

// unreadableTotal is the counter of the expect-empty guard's unreadable subjects
// (bus.RegisterUnreadableSubjects).
const unreadableTotal = "envoy_unreadable_subject_total"

// unreadableCounter is the program's registry, holding unreadableTotal alone, and that counter,
// with the series of each stream fan-out guards exported at 0 (store.RegisterUnreadableSeries)
// before the arm contends for anything.
func unreadableCounter() (*metrics.Registry, *metrics.Counter) {
	registry := metrics.New()
	unreadable := bus.RegisterUnreadableSubjects(registry)
	store.RegisterUnreadableSeries(unreadable)
	return registry, unreadable
}

// unreadableSeries is registry's unreadableTotal as one attribute: a JSON object from each stream
// it exports a series of to that series' count.
func unreadableSeries(registry *metrics.Registry) slog.Attr {
	counts := map[string]int64{}
	for line := range strings.SplitSeq(string(registry.Text(unreadableTotal)), "\n") {
		labels, value, ok := strings.Cut(strings.TrimPrefix(line, unreadableTotal+"{"), "} ")
		_, stream, labeled := strings.Cut(labels, `stream="`)
		stream, _, _ = strings.Cut(stream, `"`)
		count, err := strconv.ParseInt(value, 10, 64)
		if ok && labeled && err == nil {
			counts[stream] = count
		}
	}
	return slog.Any(unreadableTotal, counts)
}

// credentials is the user nkey seed v's credentials file holds, which signs for each of the
// program's NATS connections.
func credentials(v values) (string, error) {
	contents, err := os.ReadFile(v.credentialsFile)
	if err != nil {
		return "", fmt.Errorf("%s names a file that cannot be read", credentialsFileSetting)
	}
	seed := strings.TrimSpace(string(contents))
	clear(contents)
	return seed, nil
}

// armConfig is the owners' configuration of v, which the router arm's router runs with too: its
// partition count and holder, its Batch, the context cap, the agent-input cut, partition 0's
// authority writer reading v's projects from Cipher, and each project's visibility from Dispatch's
// project records, as the projected token each token file holds, and the contracts' scope predicate
// with the private projects bucket's visibility; the publisher-source check as v sets it, judging
// by the contracts' lane table; its fence refresh interval; every other interval
// the store's and the arm's own constant. Each owner reads envoy_context_records through the
// store's head-record adapter, from the first epoch of the bucket's source, counts the guard's
// unreadable subjects on unreadable, logs on logger, and hands each source it decides to trace.
func armConfig(v values, js jetstream.JetStream, logger *slog.Logger, unreadable *metrics.Counter, trace *decisionTrace) scan.Config {
	return scan.Config{
		Partitions:             v.partitions,
		Holder:                 v.holder,
		ContextCap:             v.contextCap,
		Batch:                  v.batch,
		ScopePermits:           native.ScopePermits,
		Visibility:             &privateProjects{js: js},
		SourceCheck:            v.sourceCheck,
		PublisherSourceAllowed: native.PublisherSourceAllowed,
		AgentInputAfter:        v.agentInputAfter,
		FenceRefreshEvery:      v.fenceRefreshEvery,
		Authority: store.AuthorityConfig{
			Projects:      v.projects,
			CipherURL:     v.cipherURL,
			CipherAccount: ciphertoken.NewAccountToken(cipherTokenFileSetting, v.cipherTokenFile),
			Visibility:    store.NewDispatchVisibility(v.dispatchURL, ciphertoken.NewAccountToken(dispatchTokenFileSetting, v.dispatchTokenFile), nil),
		},
		Logger:     logger,
		Unreadable: unreadable,
		OnDecided:  trace.decided,
	}
}

// decisionTrace is whether the replica logs each source its owners decide (logDecision): its
// setting from the start, then on at each SIGUSR1 and off at each SIGUSR2 (run). The arm's hook
// stays set and reads it at each decision, so the arm runs the same code with the trace on or off.
type decisionTrace struct {
	logger *slog.Logger
	on     atomic.Bool
}

// set turns t on or off and logs which, the line a reader of the log takes t's state from.
func (t *decisionTrace) set(on bool) {
	t.on.Store(on)
	t.logger.Info("fan-out decision trace", "on", on)
}

// decided logs d while t is on.
func (t *decisionTrace) decided(d scan.Decision) {
	if t.on.Load() {
		logDecision(t.logger, d)
	}
}

// logDecision logs d, a source as an owner's core decided it, as one line: its arm, partition,
// sequence, subject and class (family), the decision and its reason, each context the core copies
// it to, as session/context (recipients), and each it withholds it from, as
// session/context:reason (withheld).
func logDecision(logger *slog.Logger, d scan.Decision) {
	recipients := make([]string, len(d.Recipients))
	for i, key := range d.Recipients {
		recipients[i] = key.Session + "/" + key.Context
	}
	withheld := make([]string, len(d.Withheld))
	for i, w := range d.Withheld {
		withheld[i] = w.Session + "/" + w.Context + ":" + string(w.Reason)
	}
	logger.Info("fan-out decided a source", "arm", d.Arm, "partition", d.Partition, "seq", d.Seq, "subject", d.Subject,
		"family", d.Family, "decision", d.Decision, "reason", d.Reason, "recipients", recipients, "withheld", withheld)
}

// visibilityFor is how long privateProjects keeps a project's visibility before it reads it again.
const visibilityFor = 30 * time.Second

// privateProjects reads each project's visibility from the private projects bucket
// (bus.PrivateProjectsBucket), which holds a key of each private project: a project with a key is
// private, one with none public, and a read that fails is its error, which the core takes as
// unknown, which the scope predicate permits only to a scope that names it. The bucket holds no
// revision of Dispatch's project record, so each answer names none. It keeps each answer, a failure
// among them, visibilityFor.
type privateProjects struct {
	js jetstream.JetStream

	mu     sync.Mutex
	bucket jetstream.KeyValue
	read   map[string]visibility
}

// visibility is one project's visibility, or the failure of its read, and when it was read.
type visibility struct {
	value native.ProjectVisibility
	err   error
	at    time.Time
}

func (p *privateProjects) Visibility(ctx context.Context, project string) (protocol.ProjectVisibility, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if v, ok := p.read[project]; ok && time.Since(v.at) < visibilityFor {
		return protocol.ProjectVisibility{Visibility: v.value}, v.err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	v := visibility{at: time.Now()}
	if p.bucket == nil {
		p.bucket, v.err = p.js.KeyValue(ctx, bus.PrivateProjectsBucket)
	}
	if p.bucket != nil {
		_, err := p.bucket.Get(ctx, project)
		switch {
		case err == nil:
			v.value = native.ProjectVisibilityPrivate
		case errors.Is(err, jetstream.ErrKeyNotFound):
			v.value = native.ProjectVisibilityPublic
		default:
			v.err = err
		}
	}
	if p.read == nil {
		p.read = map[string]visibility{}
	}
	p.read[project] = v
	return protocol.ProjectVisibility{Visibility: v.value}, v.err
}

func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nRun one replica of the fan-out benchmark's arm.\nThe program reads only these settings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, row := range settings() {
		required := ""
		if row.Required != "" {
			required = "; required " + row.Required
		}
		fmt.Fprintf(table, "  %s\t%s (%s; default: %s; %s%s)\n", row.Name, row.Description, row.Type, row.Default, row.RuleText, required)
	}
	_ = table.Flush()
}
