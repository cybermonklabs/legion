//go:build e2e

// The driver of scripts/e2e/legion-state-snapshot.sh, which builds it with `-tags e2e`: checks k1,
// k2, k5 and k6 of the Verification document of Dispatch's Legion state snapshot, each as its text
// gives it, run against real builds. Dispatch records a project from its daemon's first state
// message with no typed setting (k1), reads a daemon that moved with no write (k2), keeps every
// move of a project whose address was typed across the release of Dispatch and the release of the
// daemon (k5), and keeps every move of a project whose messages pass the most it keeps waiting on
// the project's runner (k6). Two more stages are the implementer's own evidence: a Dispatch of the
// base commit takes a snapshot part a newer Dispatch asked for and loses no move (earlierDispatch),
// and a Dispatch of the base commit, started again over a database whose address was retired, reads
// that address and records the next move (rollback).
//
// What runs is real but the agents. The script builds every program before this driver runs, one
// build at a time, and names each one here: envoy-dispatch and the Envoy listener of this checkout
// and of the base commit, and the base commit's own build of this driver (this file laid over a
// `git archive` of that commit). The script's nats-server carries everything
// (LEGION_E2E_NATS_URL), and every database is one of the run's own on LEGION_TEST_PG_DSN's server.
// A listener of each build runs on that server; a daemon publishes its state through the listener
// of its own build, as a deployment's daemon publishes through the listener of its pod's release.
// Dispatch runs as its own process (scratchDispatch), its log kept for the reads a check makes of
// it, and the daemon of this checkout runs in this process (startDaemonLoggingFor), on the
// package's fake runtime, with GitHub answered by a stand-in. A daemon of the base commit runs in
// a process of the base driver (hostSnapshotDaemon), which this driver starts and drives over its
// standard input, so that daemon's code is the base commit's whole.
//
// Every daemon's NATS connection goes through a TCP proxy in this process (snapshotProxy), which
// k1 cuts: no snapshot request can reach the daemon then, while its state messages still reach the
// bus through the listener's HTTP route. A message is dropped from the bus as a deployment loses
// one: Dispatch stopped, the message deleted from ENVOY_NOTIFICATIONS on an admin connection, and
// Dispatch started again, so its next message of the project comes after a sequence gap.
//
// A move of an issue is a move of the daemon's own workflow, applied through the daemon's own
// handlers (overrides.supervising) where nothing outside the daemon makes it. An issue the person
// sets todo is admitted, and its architect's registration of its design, with the design gate
// off, starts its planning. The planner's failure (intake.ClaimFailed, the fact the daemon applies
// when a claim's machine fails it) holds the issue, and the operator's retry of the planner
// (intake.RestartPhase, the fact `legion claims retry` applies) gives it its phase back. So an
// issue moves admitted, planning, held, planning, held, and so on, and every move is a state event
// whose value Dispatch records as a row of legion_observations.
//
// The daemon's boot waits for Dispatch to answer its listing (readinessAttempt), so a daemon
// cannot boot while Dispatch is stopped. k5 and k6 replace a daemon while Dispatch runs and hold
// that daemon's state rows in its outbox (overrides.holdOutbox) until Dispatch has stopped: its
// boot event and the moves the check makes while Dispatch is stopped reach the bus while Dispatch is
// stopped, as the check's order has them. k6 holds the body parts of that daemon's snapshot answers
// after part 0 by holding, in a transaction of this driver's on the daemon's store, the advisory
// lock the daemon takes before it counts and publishes them (snapshotPartsHold).
//
// Each check runs as a subtest of its own (snapshotRun.stage), printing what it drove and what it
// read between its own `== <name>` and `ok <name>` lines, and writing each answer it read, the
// legion_observations rows of each project in order and the lines of Dispatch's log it judged into
// <stage>.txt in the evidence directory. LEGION_E2E_SNAPSHOT_MODE=negative-controls runs each
// check's negative control in place of the checks; each control's subtest passes only when the
// check's assertion fails as the control predicts, and prints a `CONTROL <check>` line naming what
// it saw.
package daemon

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The settings the script hands the driver. Each program's path is one the script built before
// the run; the base root is the `git archive` of the base commit the base programs were built in,
// whose packages/envoy a base Dispatch runs in. The head root is testbuild.RootEnv, the checkout.
const (
	snapshotModeEnv         = "LEGION_E2E_SNAPSHOT_MODE"
	snapshotDispatchHeadEnv = "LEGION_E2E_SNAPSHOT_DISPATCH_HEAD"
	snapshotDispatchBaseEnv = "LEGION_E2E_SNAPSHOT_DISPATCH_BASE"
	snapshotListenerHeadEnv = "LEGION_E2E_SNAPSHOT_LISTENER_HEAD"
	snapshotListenerBaseEnv = "LEGION_E2E_SNAPSHOT_LISTENER_BASE"
	snapshotBaseDriverEnv   = "LEGION_E2E_SNAPSHOT_BASE_DRIVER"
	snapshotBaseRootEnv     = "LEGION_E2E_SNAPSHOT_BASE_ROOT"
	// snapshotHostEnv, set to a snapshotDaemonSpec as JSON, makes this driver the host of one
	// daemon (hostSnapshotDaemon) rather than the run: the base driver runs so for the run.
	snapshotHostEnv = "LEGION_E2E_SNAPSHOT_HOST"
	// snapshotControls is snapshotModeEnv's value that runs the negative controls.
	snapshotControls = "negative-controls"
)

// The two builds a program of the run is of.
const (
	snapshotBuildHead = "head"
	snapshotBuildBase = "base"
)

// The checks' projects: TESTP and TESTQ of k1 and k2, on one Dispatch, TESTR of k5, on another, and
// TESTS and TESTU of k6, on a third.
const (
	snapshotP    = "TESTP"
	snapshotQ    = "TESTQ"
	snapshotR    = "TESTR"
	snapshotS    = "TESTS"
	snapshotU    = "TESTU"
	snapshotRepo = "acme/widgets"
)

// The lines of Dispatch's log the checks read, as Dispatch writes them: the read rule's own lines
// (packages/envoy/internal/dispatch/legion, wholeReadLine, heldLine, retiredLine, fillLine,
// crowdedLine and cutReadLine), the line of a Dispatch of the base commit for a state message of a
// project with no setting, which k1's negative control names, that build's line for a message it
// cannot decode, which a snapshot part is to it, and the log-only probe added to that build for
// k6's negative control. notAccepted is the failure of a whole read no daemon accepted for a
// project with no address (ErrSnapshotNotAccepted), which k1's unreachable snapshot and k5's
// negative control meet.
const (
	snapshotWholeReadLine  = "legion intake: whole read"
	snapshotHeldLine       = "legion intake: a state message goes back to the stream until its project's owed whole read is due"
	snapshotRetiredLine    = "legion intake: the project's daemon answered the snapshot request, so its typed address is retired"
	snapshotNoSettingLine  = "legion intake: a state message for a project with no Legion setting is dropped"
	snapshotDecodeLine     = "legion intake: decode a state message; acknowledging it"
	snapshotNotAccepted    = "no daemon accepted the snapshot request and the project names no address"
	snapshotFillLine       = "legion intake: the cursor took the state messages the stream holds past it"
	snapshotCrowdedLine    = "legion intake: a state message past its project's waiting cap is acknowledged beside the runner, and the fill takes it from the stream"
	snapshotCutLine        = "legion intake: a whole read that keeps the cursor was cut short so the messages behind it run in their order"
	snapshotControlProbe   = "legion live rig: a state message was acknowledged past its project's waiting cap"
	snapshotNotConfigured  = "LEGION_NOT_CONFIGURED"
	snapshotIntakeDurable  = "legion-state-events"
	snapshotStream         = "ENVOY_NOTIFICATIONS"
	snapshotHostReplyMark  = "@@host "
	snapshotHostCallBound  = 5 * time.Minute
	snapshotPhaseAdmitted  = string(phase.Admitted)
	snapshotPhasePlanning  = string(phase.Planning)
	snapshotPhaseHeld      = string(phase.Held)
	snapshotWaitPoll       = 250 * time.Millisecond
	snapshotTeardownBudget = 30 * time.Second
)

// snapshotWait bounds each wait for Dispatch to record what a step did. A message that calls for a
// whole read inside ReadRetryAfter (a minute) of the project's last read waits that long for it,
// and a read waits the accept bound (10 s) and the transfer bound (60 s) at the most.
const snapshotWait = 4 * time.Minute

// snapshotQuiet is how long a step that must see something stay as it is watches it.
const snapshotQuiet = 15 * time.Second

// snapshotReadDue is how long k6 lets pass after a typed project's newest whole read began before
// Dispatch starts again: Dispatch's ReadRetryAfter, a minute, inside which a take-over defers the
// project's address read rather than making it, and five seconds more.
const snapshotReadDue = time.Minute + 5*time.Second

// k6's numbers: the moves of each issue made while Dispatch is stopped and while the body parts of
// TESTS's answer are held, as k6 states them; the moves each later run of TESTU adds where a run's
// messages did not pass the cap, and how many runs of TESTU are made at the most; and the messages
// of a project k6 requires a run to pass the waiting cap with more than, the cap itself, Dispatch's
// stateMaxWaiting.
const (
	snapshotStoppedMoves = 40
	snapshotHeldMoves    = 20
	snapshotMoreMoves    = 20
	snapshotRunsAtMost   = 3
	snapshotCapMessages  = 16
)

// TestLegionStateSnapshotLive runs the checks, or their negative controls, or, as the base
// driver's process, hosts one daemon of the base commit.
func TestLegionStateSnapshotLive(t *testing.T) {
	// Not parallel: a live proof whose Dispatch, listeners and daemons run on the one NATS server
	// LEGION_E2E_NATS_URL names, and which writes its evidence beside LEGION_E2E_DAEMON_LOG.
	if spec := os.Getenv(snapshotHostEnv); spec != "" {
		hostSnapshotDaemon(t, spec)
		return
	}
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker for Dispatch, the listeners and the daemons; scripts/e2e/legion-state-snapshot.sh starts a nats-server and sets it", liveNATSURLEnv)
	}
	r := newSnapshotRun(t, natsURL)
	switch mode := os.Getenv(snapshotModeEnv); mode {
	case "", "checks":
		r.checks()
	case snapshotControls:
		r.negativeControls()
	default:
		t.Fatalf("%s=%q names no mode: checks or %s", snapshotModeEnv, mode, snapshotControls)
	}
}

// ---- the run ------------------------------------------------------------------------------------

// snapshotRun is one run of the checks: what every stage shares, held by the top-level test, and
// the stage that runs now (t), on whose testing.T every read fails.
type snapshotRun struct {
	top, t   *testing.T
	parent   *testing.T
	natsURL  string
	evidence string
	headRoot string
	baseRoot string
	programs map[string]string
	proxy    *snapshotProxy
	// listeners is the URL of the listener of each build.
	listeners map[string]string
	admin     jetstream.JetStream
	disp      *snapshotDispatch
	// The daemons: TESTP's and TESTQ's of this checkout; TESTR's of the base commit (hosted) and
	// then of this checkout (testr); and TESTS's of the base commit (hosted) and then of this
	// checkout (tests) and TESTU's of this checkout (testu), or of the base commit (hosted) in k6's
	// negative control.
	testp, testq, testr, tests, testu *snapshotDaemon
	hosted                            *snapshotHosted
	// spec is TESTR's daemon's, which the daemon of this checkout takes over from the hosted one.
	spec   snapshotDaemonSpec
	issues map[string]scratchIssue
	// moves is every phase each issue was moved to, in order, as its daemon's state route showed
	// it after the move.
	moves map[string][]string
	// broken names the stage that failed, which every later stage stands on.
	broken string
}

// newSnapshotRun reads what the script handed over and starts what every stage shares: the proxy
// of the daemons' NATS connections, a listener of each build and an admin connection to the bus.
func newSnapshotRun(t *testing.T, natsURL string) *snapshotRun {
	t.Helper()
	r := &snapshotRun{top: t, t: t, parent: t, natsURL: natsURL, programs: map[string]string{},
		issues: map[string]scratchIssue{}, moves: map[string][]string{}}
	log := os.Getenv(liveDaemonLogEnv)
	if log == "" {
		t.Fatalf("%s is unset: the evidence directory is the one that file is in", liveDaemonLogEnv)
	}
	r.evidence = filepath.Dir(log)
	for _, env := range []string{testbuild.RootEnv, snapshotBaseRootEnv} {
		if os.Getenv(env) == "" {
			t.Fatalf("%s is unset: scripts/e2e/legion-state-snapshot.sh names the checkout and the base tree", env)
		}
	}
	r.headRoot, r.baseRoot = os.Getenv(testbuild.RootEnv), os.Getenv(snapshotBaseRootEnv)
	for _, env := range []string{snapshotDispatchHeadEnv, snapshotDispatchBaseEnv, snapshotListenerHeadEnv, snapshotListenerBaseEnv, snapshotBaseDriverEnv} {
		path := os.Getenv(env)
		if info, err := os.Stat(path); path == "" || err != nil || info.IsDir() {
			t.Fatalf("%s=%q names no program: scripts/e2e/legion-state-snapshot.sh builds each one before the run", env, path)
		}
		r.programs[env] = path
	}
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	r.proxy = startSnapshotProxy(t, natsURL)
	r.listeners = map[string]string{
		snapshotBuildHead: startSnapshotListener(t, r.programs[snapshotListenerHeadEnv], natsURL, "legion-state-snapshot-head", filepath.Join(r.evidence, "listener-head.log")),
		snapshotBuildBase: startSnapshotListener(t, r.programs[snapshotListenerBaseEnv], natsURL, "legion-state-snapshot-base", filepath.Join(r.evidence, "listener-base.log")),
	}
	conn, err := nats.Connect(natsURL, nats.Name("legion-state-snapshot-admin"), nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect the admin client to %s: %v", natsURL, err)
	}
	t.Cleanup(conn.Close)
	if r.admin, err = jetstream.New(conn); err != nil {
		t.Fatalf("open JetStream on the admin client: %v", err)
	}
	fmt.Printf("   the run: nats %s, the daemons' NATS through the proxy %s, listeners %s (this checkout) and %s (the base commit); evidence %s\n",
		natsURL, r.proxy.url(), r.listeners[snapshotBuildHead], r.listeners[snapshotBuildBase], r.evidence)
	return r
}

// checks runs k1, k2 and k5, then the base commit's two stages over k5's Dispatch, then k6.
func (r *snapshotRun) checks() {
	r.group("k1", func() {
		r.stage("RecordsAProjectWithNoSetting", r.k1Records)
		r.stage("LogsAndCatchesUpAfterAnUnreachableSnapshot", r.k1CatchesUp)
		r.stage("ASilentProjectIsNotConfigured", r.k1Silent)
	})
	r.group("k2", func() { r.stage("ReadsAMovedDaemonWithNoWrite", r.k2Moved) })
	r.endDispatch()
	r.group("k5", func() { r.stage("KeepsEveryMoveAcrossBothUpgrades", r.k5Upgrades) })
	r.group("rollback", func() { r.stage("AnEarlierDispatchReadsARetiredAddress", r.rollbackReads) })
	r.group("earlierDispatch", func() { r.stage("TakesASnapshotWithoutLosingAMove", r.earlierTakesSnapshot) })
	r.endDispatch()
	r.group("k6", func() { r.stage("KeepsEveryMoveBeyondTheWaitingCap", r.k6Beyond) })
}

// negativeControls runs each check's negative control as its text gives it.
func (r *snapshotRun) negativeControls() {
	r.group("k1", func() { r.stage("BaseDispatchDropsAProjectWithNoSetting", r.k1Control) })
	r.group("k2", func() { r.stage("BaseDispatchReadsTheOldPort", r.k2Control) })
	r.endDispatch()
	r.group("k5", func() { r.stage("BaseBuildLosesAMoveOnceTheSettingIsDeleted", r.k5Control) })
	r.endDispatch()
	r.group("k6", func() { r.stage("BaseBuildLosesMovesPastTheCap", r.k6Control) })
}

// group runs body as the subtest name, under which each stage is a subtest of its own.
func (r *snapshotRun) group(name string, body func()) {
	r.top.Run(name, func(t *testing.T) {
		r.parent = t
		defer func() { r.parent = r.top }()
		body()
	})
}

// stage runs one stage as a subtest of the group, between its `== name` and `ok name (<s>s)` lines,
// with every read failing that subtest, and its transcript in <group>-<name>.txt. A stage after
// one that failed fails at once, naming it: every stage stands on what the ones before it left.
func (r *snapshotRun) stage(name string, body func(*snapshotTranscript)) {
	full := strings.TrimPrefix(r.parent.Name(), r.top.Name()+"/") + "/" + name
	r.parent.Run(name, func(t *testing.T) {
		restore := r.on(t)
		defer restore()
		started := time.Now()
		fmt.Printf("== %s\n", full)
		defer func() {
			if t.Failed() {
				if r.broken == "" {
					r.broken = full
				}
				fmt.Printf("FAIL %s (%ds)\n", full, int(time.Since(started).Seconds()))
			}
		}()
		if r.broken != "" {
			t.Fatalf("%s failed, and this stage stands on what it left", r.broken)
		}
		tr := r.transcript(full)
		body(tr)
		fmt.Printf("ok %s (%ds)\n", full, int(time.Since(started).Seconds()))
	})
}

// on makes t the testing.T every part of the run fails on, and answers the call that gives the
// last one back: a component the top-level test owns fails the stage that drives it.
func (r *snapshotRun) on(t *testing.T) func() {
	previous := r.t
	r.use(t)
	return func() { r.use(previous) }
}

func (r *snapshotRun) use(t *testing.T) {
	r.t = t
	if r.disp != nil {
		r.disp.scratchDispatch.t = t
	}
	for _, d := range []*snapshotDaemon{r.testp, r.testq, r.testr, r.tests, r.testu} {
		if d != nil {
			d.on(t)
		}
	}
	if r.hosted != nil {
		r.hosted.on(t)
	}
}

// endDispatch stops every daemon of the stages before it, and their Dispatch, before the next
// stage's Dispatch starts: two Dispatch processes on one bus would share its Legion durable, and
// each would apply what it is handed to a database of its own.
func (r *snapshotRun) endDispatch() {
	restore := r.on(r.top)
	defer restore()
	for _, d := range []*snapshotDaemon{r.testp, r.testq, r.testr, r.tests, r.testu} {
		if d != nil && d.d != nil {
			d.stop()
		}
	}
	r.testp, r.testq, r.testr, r.tests, r.testu = nil, nil, nil, nil, nil
	if r.hosted != nil {
		r.hosted.stop()
		r.hosted = nil
	}
	if r.disp != nil {
		r.disp.halt()
		r.disp = nil
	}
}

// need fails the stage unless what it stands on is there.
func (r *snapshotRun) need(what string, there bool) {
	r.t.Helper()
	if !there {
		r.t.Fatalf("this stage stands on %s, which no stage before it left", what)
	}
}

// within waits up to bound for read to hold, asking every snapshotWaitPoll, and fails the stage
// naming what it waited for and what the last read saw. It answers that last read.
func (r *snapshotRun) within(bound time.Duration, what string, read func() (string, bool)) string {
	r.t.Helper()
	bound = testwait.Bounded(r.t, bound, snapshotTeardownBudget)
	var last string
	if testwait.Holds(bound, snapshotWaitPoll, func() bool {
		var held bool
		last, held = read()
		return held
	}) {
		return last
	}
	r.t.Fatalf("waited %s for %s; the last read saw %s", bound, what, last)
	return last
}

// ---- the transcript -----------------------------------------------------------------------------

// snapshotTranscript is one stage's record: each line it says goes to the driver's output and to
// the stage's file in the evidence directory, and each answer, row list and log excerpt goes to
// the file whole and to the output as a line naming it.
type snapshotTranscript struct {
	file *os.File
}

func (r *snapshotRun) transcript(name string) *snapshotTranscript {
	path := filepath.Join(r.evidence, strings.ReplaceAll(name, "/", "-")+".txt")
	file := evidenceFile(r.t, path)
	fmt.Fprintf(file, "# %s\n\n", name)
	return &snapshotTranscript{file: file}
}

func (tr *snapshotTranscript) say(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	fmt.Printf("   %s\n", line)
	fmt.Fprintf(tr.file, "%s\n", line)
}

// block writes body under title in the file, and title with body's lines indented to the output.
func (tr *snapshotTranscript) block(title, body string) {
	fmt.Fprintf(tr.file, "\n## %s\n\n%s\n\n", title, strings.TrimRight(body, "\n"))
	fmt.Printf("   %s\n", title)
	for line := range strings.Lines(strings.TrimRight(body, "\n")) {
		fmt.Printf("      %s", line)
		if !strings.HasSuffix(line, "\n") {
			fmt.Println()
		}
	}
}

// answer records one HTTP answer of Dispatch's.
func (tr *snapshotTranscript) answer(label, method, path string, status int, body []byte) {
	tr.block(fmt.Sprintf("%s: %s %s answered %d", label, method, path, status), string(body))
}

// ---- Dispatch -----------------------------------------------------------------------------------

// snapshotDispatch is one Dispatch database and the server over it: the server of one build at a
// time, every start of either build writing into one log (seen), which the checks read back.
type snapshotDispatch struct {
	*scratchDispatch
	run   *snapshotRun
	label string
	build string
	seen  *syncBuffer
	pool  *pgxpool.Pool
}

// startDispatch makes a Dispatch database of the run's own and starts the server of build over it,
// its events on the run's bus; the server's output goes to dispatch-<label>.log too. The database
// starts empty, so the first start migrates it, as a deployment's first release does. Everything
// the server keeps across its restarts is the top-level test's, the socket of its port among them
// (ownPort), since the stage that starts it first is not the last that restarts it.
func (r *snapshotRun) startDispatch(label, build string) *snapshotDispatch {
	r.t.Helper()
	database := testdb.PlainDatabase(r.top, "dispatch_snapshot")
	seen := &syncBuffer{}
	file := evidenceFile(r.top, filepath.Join(r.evidence, "dispatch-"+label+".log"))
	d := &snapshotDispatch{
		scratchDispatch: newScratchDispatch(r.t, r.headRoot, r.programs[snapshotDispatchHeadEnv], database, filepath.Join(r.top.TempDir(), "home")),
		run:             r, label: label, seen: seen,
	}
	if err := os.MkdirAll(d.home, 0o700); err != nil {
		r.t.Fatalf("make Dispatch's home: %v", err)
	}
	d.natsURL = r.natsURL
	d.scratchDispatch.log = io.MultiWriter(file, seen)
	d.socket, d.port = ownPort(r.top)
	d.base = fmt.Sprintf("http://127.0.0.1:%d", d.port)
	r.top.Cleanup(func() {
		d.scratchDispatch.t = r.top
		d.scratchDispatch.stop()
	})
	pool, err := pgxpool.New(context.Background(), database)
	if err != nil {
		r.t.Fatalf("open Dispatch's database: %v", err)
	}
	r.top.Cleanup(pool.Close)
	d.pool = pool
	d.as(build)
	d.begin()
	r.disp = d
	return d
}

// as makes build's server the one the next start runs: its binary, in its own tree's
// packages/envoy.
func (d *snapshotDispatch) as(build string) {
	root, binary := d.run.headRoot, d.run.programs[snapshotDispatchHeadEnv]
	if build == snapshotBuildBase {
		root, binary = d.run.baseRoot, d.run.programs[snapshotDispatchBaseEnv]
	}
	d.build, d.binary = build, binary
	d.dir = filepath.Join(root, "packages", "envoy")
	d.webDist = filepath.Join(root, "packages", "dispatch", "web", "dist")
}

// begin starts the server, marking its start in the log.
func (d *snapshotDispatch) begin() {
	d.t.Helper()
	fmt.Fprintf(d.scratchDispatch.log, "=== legion-state-snapshot: Dispatch of the %s build starts at %s ===\n", d.build, time.Now().UTC().Format(time.RFC3339Nano))
	d.scratchDispatch.start()
	fmt.Printf("   Dispatch of the %s build serves %s (log dispatch-%s.log)\n", d.build, d.base, d.label)
}

// halt stops the server and marks its stop in the log.
func (d *snapshotDispatch) halt() {
	d.t.Helper()
	d.scratchDispatch.stop()
	fmt.Fprintf(d.scratchDispatch.log, "=== legion-state-snapshot: Dispatch of the %s build stopped at %s ===\n", d.build, time.Now().UTC().Format(time.RFC3339Nano))
	fmt.Printf("   Dispatch of the %s build stopped\n", d.build)
}

// restartAs stops the server and starts build's over the same database and port.
func (d *snapshotDispatch) restartAs(build string) {
	d.t.Helper()
	d.halt()
	d.as(build)
	d.begin()
}

// mark is how far the log runs now, for reading only what comes after it.
func (d *snapshotDispatch) mark() int { return len(d.seen.String()) }

// snapshotLogRecord is one line of Dispatch's log, whole and as its attributes.
type snapshotLogRecord struct {
	line  string
	attrs map[string]string
}

// records is each line of the log after mark whose message is msg and whose project is project,
// each "" for any, in order.
func (d *snapshotDispatch) records(mark int, msg, project string) []snapshotLogRecord {
	text := d.seen.String()
	if mark > len(text) {
		mark = len(text)
	}
	var found []snapshotLogRecord
	for line := range strings.Lines(text[mark:]) {
		attrs := snapshotLogAttrs(line)
		if (msg != "" && attrs["msg"] != msg) || (project != "" && attrs["project"] != project) {
			continue
		}
		found = append(found, snapshotLogRecord{line: strings.TrimRight(line, "\n"), attrs: attrs})
	}
	return found
}

// snapshotLogAttrs reads one line of Dispatch's log: slog's text form, key=value with a quoted value
// where it needs quoting, or a JSON object, which some of its loops write.
func snapshotLogAttrs(line string) map[string]string {
	line = strings.TrimSpace(line)
	attrs := map[string]string{}
	if strings.HasPrefix(line, "{") {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil {
			return attrs
		}
		for key, value := range fields {
			if text, ok := value.(string); ok {
				attrs[key] = text
				continue
			}
			encoded, _ := json.Marshal(value)
			attrs[key] = string(encoded)
		}
		return attrs
	}
	for line != "" {
		equals := strings.IndexByte(line, '=')
		space := strings.IndexByte(line, ' ')
		if equals <= 0 || (space >= 0 && space < equals) {
			if space < 0 {
				break
			}
			line = strings.TrimLeft(line[space:], " ")
			continue
		}
		key, rest := line[:equals], line[equals+1:]
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				break
			}
			value, _ = strconv.Unquote(quoted)
			rest = rest[len(quoted):]
		} else if end := strings.IndexByte(rest, ' '); end >= 0 {
			value, rest = rest[:end], rest[end:]
		} else {
			value, rest = rest, ""
		}
		attrs[key] = value
		line = strings.TrimLeft(rest, " ")
	}
	return attrs
}

// awaitRecord waits for a line of msg about project after mark that holds (nil for any), records
// every such line it read, and answers the first that holds.
func (r *snapshotRun) awaitRecord(tr *snapshotTranscript, mark int, msg, project, what string, holds func(map[string]string) bool) snapshotLogRecord {
	r.t.Helper()
	var found snapshotLogRecord
	r.within(snapshotWait, what, func() (string, bool) {
		lines := r.disp.records(mark, msg, project)
		for _, line := range lines {
			if holds == nil || holds(line.attrs) {
				found = line
				return line.line, true
			}
		}
		return fmt.Sprintf("%d lines %q of %s, none of them it", len(lines), msg, project), false
	})
	tr.block(fmt.Sprintf("Dispatch's log: %s", what), found.line)
	return found
}

// logExcerpt records every line of msg about project after mark.
func (r *snapshotRun) logExcerpt(tr *snapshotTranscript, mark int, msg, project string) []snapshotLogRecord {
	r.t.Helper()
	lines := r.disp.records(mark, msg, project)
	text := make([]string, len(lines))
	for i, line := range lines {
		text[i] = line.line
	}
	if len(text) == 0 {
		text = []string{"(none)"}
	}
	tr.block(fmt.Sprintf("Dispatch's log: every line %q of %s", msg, cmp.Or(project, "any project")), strings.Join(text, "\n"))
	return lines
}

// get reads path of Dispatch as the person, recording the answer under label.
func (r *snapshotRun) get(tr *snapshotTranscript, label, path string) (int, []byte) {
	r.t.Helper()
	status, body := dispatchAnswerWith(r.t, r.disp.base, http.MethodGet, path, nil, signedInAsThePerson)
	tr.answer(label, http.MethodGet, path, status, body)
	return status, body
}

// send makes one write of Dispatch's as the person, recording the answer under label.
func (r *snapshotRun) send(tr *snapshotTranscript, label, method, path string, body any) (int, []byte) {
	r.t.Helper()
	status, answer := dispatchAnswerWith(r.t, r.disp.base, method, path, body, signedInAsThePerson)
	tr.answer(label, method, path, status, answer)
	return status, answer
}

// daemonSetting reads GET /api/v1/projects/<project>/legion/daemon, which must answer 200, and
// answers its body trimmed.
func (r *snapshotRun) daemonSetting(tr *snapshotTranscript, label, project string) string {
	r.t.Helper()
	status, body := r.get(tr, label, "/api/v1/projects/"+project+"/legion/daemon")
	if status != http.StatusOK {
		r.t.Fatalf("%s: GET /api/v1/projects/%s/legion/daemon answered %d: %s", label, project, status, body)
	}
	return strings.TrimSpace(string(body))
}

// settingRow is project's legion_settings row as Dispatch's database holds it, every column of it
// whatever the build's schema, "" where it holds none.
func (r *snapshotRun) settingRow(tr *snapshotTranscript, project string) string {
	r.t.Helper()
	var row string
	err := r.disp.pool.QueryRow(r.t.Context(), `select to_jsonb(s)::text from legion_settings s where project = $1`, project).Scan(&row)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read %s's legion_settings row: %v", project, err)
	}
	tr.block(fmt.Sprintf("legion_settings row of %s", project), cmp.Or(row, "(no row)"))
	return row
}

// cursorRun is the daemon run Dispatch's cursor of project follows (legion_event_cursors.run), ""
// for none.
func (r *snapshotRun) cursorRun(project string) string {
	r.t.Helper()
	var run *string
	err := r.disp.pool.QueryRow(r.t.Context(), `select run from legion_event_cursors where project = $1`, project).Scan(&run)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read %s's legion_event_cursors row: %v", project, err)
	}
	if run == nil {
		return ""
	}
	return *run
}

// cursorRow records project's legion_event_cursors row, every column of it.
func (r *snapshotRun) cursorRow(tr *snapshotTranscript, label, project string) {
	r.t.Helper()
	var row string
	err := r.disp.pool.QueryRow(r.t.Context(), `select to_jsonb(c)::text from legion_event_cursors c where project = $1`, project).Scan(&row)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		r.t.Fatalf("read %s's legion_event_cursors row: %v", project, err)
	}
	tr.block(label, cmp.Or(row, "(no row)"))
}

// snapshotBoard is the part of GET /api/v1/projects/{key}/legion/board a check reads: each card's
// key, phase and slot, by column.
type snapshotBoard struct {
	Columns []struct {
		ID    string `json:"id"`
		Cards []struct {
			Key   string `json:"key"`
			Phase string `json:"phase"`
			Slot  *int   `json:"slot"`
		} `json:"cards"`
	} `json:"columns"`
}

// snapshotCard is key's card on the board body: its phase and slot, and whether the board holds it.
func snapshotCard(body []byte, key string) (string, *int, bool) {
	var board snapshotBoard
	if json.Unmarshal(body, &board) != nil {
		return "", nil, false
	}
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.Key == key {
				return card.Phase, card.Slot, true
			}
		}
	}
	return "", nil, false
}

// snapshotErrorCode is the code of one of Dispatch's refusals, {code, error}.
func snapshotErrorCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	return refusal.Code
}

// awaitBoardCard waits for project's board to answer 200 with key's card at want, with a slot where
// slotted, records that answer and answers it.
func (r *snapshotRun) awaitBoardCard(tr *snapshotTranscript, project, key, want string, slotted bool) []byte {
	r.t.Helper()
	path := "/api/v1/projects/" + project + "/legion/board"
	var body []byte
	var status int
	r.within(snapshotWait, fmt.Sprintf("%s's board to show %s at %s", project, key, want), func() (string, bool) {
		status, body = dispatchAnswerWith(r.t, r.disp.base, http.MethodGet, path, nil, signedInAsThePerson)
		got, slot, found := snapshotCard(body, key)
		return fmt.Sprintf("%d, %s at %q, slot %v", status, key, got, snapshotSlot(slot)),
			status == http.StatusOK && found && got == want && (!slotted || slot != nil)
	})
	got, slot, _ := snapshotCard(body, key)
	tr.answer(fmt.Sprintf("%s's board shows %s at %s, slot %s", project, key, got, snapshotSlot(slot)), http.MethodGet, path, status, body)
	return body
}

func snapshotSlot(slot *int) string {
	if slot == nil {
		return "none"
	}
	return strconv.Itoa(*slot)
}

// snapshotObservation is one row of legion_observations.
type snapshotObservation struct {
	ID    int64
	Issue string
	Field string
	Value string
	At    time.Time
}

// observations is project's legion_observations rows, in the order Dispatch observed them.
func (r *snapshotRun) observations(project string) []snapshotObservation {
	r.t.Helper()
	rows, err := r.disp.pool.Query(r.t.Context(), `select id, issue_key, field, value::text, observed_at
		from legion_observations where project = $1 order by observed_at, id`, project)
	if err != nil {
		r.t.Fatalf("read %s's legion_observations: %v", project, err)
	}
	defer rows.Close()
	var found []snapshotObservation
	for rows.Next() {
		var row snapshotObservation
		if err := rows.Scan(&row.ID, &row.Issue, &row.Field, &row.Value, &row.At); err != nil {
			r.t.Fatalf("read %s's legion_observations: %v", project, err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read %s's legion_observations: %v", project, err)
	}
	return found
}

// recordRows records project's rows, every column of each, in order, and answers them.
func (r *snapshotRun) recordRows(tr *snapshotTranscript, label, project string) []snapshotObservation {
	r.t.Helper()
	rows := r.observations(project)
	lines := []string{"id | issue_key | field | value | observed_at"}
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("%d | %s | %s | %s | %s", row.ID, row.Issue, row.Field, row.Value, row.At.UTC().Format(time.RFC3339Nano)))
	}
	if len(rows) == 0 {
		lines = append(lines, "(no rows)")
	}
	tr.block(fmt.Sprintf("%s: legion_observations of %s, ordered by observed_at, id", label, project), strings.Join(lines, "\n"))
	return rows
}

// snapshotPhases is each phase the rows record of issue, in order, from its first row at admitted
// on: an issue's history of moves.
func snapshotPhases(rows []snapshotObservation, issue string) []string {
	var phases []string
	for _, row := range rows {
		if row.Issue != issue || row.Field != "phase" {
			continue
		}
		var value string
		if json.Unmarshal([]byte(row.Value), &value) != nil {
			value = row.Value
		}
		if phases == nil && value != snapshotPhaseAdmitted {
			continue
		}
		phases = append(phases, value)
	}
	return phases
}

// snapshotLatest is the newest value the rows record of issue's field, "" for none.
func snapshotLatest(rows []snapshotObservation, issue, field string) string {
	value := ""
	for _, row := range rows {
		if row.Issue == issue && row.Field == field {
			value = row.Value
		}
	}
	return value
}

// awaitPhases waits for project's rows to record exactly want as issue's moves, and records them.
func (r *snapshotRun) awaitPhases(tr *snapshotTranscript, label, project, issue string, want []string) []snapshotObservation {
	r.t.Helper()
	r.within(snapshotWait, fmt.Sprintf("%s's rows to record %s's moves %v", project, issue, want), func() (string, bool) {
		got := snapshotPhases(r.observations(project), issue)
		return fmt.Sprintf("%v", got), slices.Equal(got, want)
	})
	rows := r.recordRows(tr, label, project)
	tr.say("%s: the rows record %s's moves %v, every move the daemon made, in order", label, issue, snapshotPhases(rows, issue))
	return rows
}

// ---- the issues and their moves -----------------------------------------------------------------

// createIssue creates a root of project as a session, carrying the legion label, which the person
// then hands to Legion (admitToPlanning), and keeps it under name.
func (r *snapshotRun) createIssue(tr *snapshotTranscript, name, project, title string) scratchIssue {
	r.t.Helper()
	var created scratchIssue
	dispatchCallAs(r.t, r.disp.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": personHandoverSpec, "labels": []string{"legion"}, "force": true,
	}, &created, asSession)
	if created.Key == "" || created.PrimaryArtifactID == "" {
		r.t.Fatalf("Dispatch created %q as %+v; want a key and a primary document", title, created)
	}
	r.issues[name] = created
	tr.say("created %s (%q) in triage, labelled legion, as a session", created.Key, title)
	return created
}

// snapshotMover is a daemon a check moves issues on: one of this checkout in this process, or one
// of the base commit in the base driver's.
type snapshotMover interface {
	admitToPlanning(key, artifact string)
	hold(key string)
	release(key string)
	api() *daemon
	name() string
}

// move makes one move of key on m, records the phase m's state route shows after it among key's
// moves, and says so. kind is admit (the admission and the planning its architect's registration
// starts, two moves), hold or release.
func (r *snapshotRun) move(tr *snapshotTranscript, m snapshotMover, kind, key string) {
	r.t.Helper()
	switch kind {
	case "admit":
		issue := r.issueByKey(key)
		m.admitToPlanning(key, issue.PrimaryArtifactID)
		r.moves[key] = append(r.moves[key], snapshotPhaseAdmitted, snapshotPhasePlanning)
		tr.say("the person set %s todo; %s admitted it and launched its architect, whose registration of its design (the design gate off) started its planning: %s moved admitted, then planning", key, m.name(), key)
		return
	case "hold", "release":
	default:
		r.t.Fatalf("no move %q", kind)
	}
	shown := r.step(m, kind, key)
	how := "the planner's failure (intake.ClaimFailed) held it"
	if kind == "release" {
		how = "the operator's retry of the planner (intake.RestartPhase) gave it its phase back"
	}
	tr.say("%s on %s: %s moved to %s; its moves so far %v", how, m.name(), key, shown, r.moves[key])
}

// step makes one hold or one release of key on m and records the phase m's state route shows after
// it among key's moves, which it answers.
func (r *snapshotRun) step(m snapshotMover, kind, key string) string {
	r.t.Helper()
	if kind == "release" {
		m.release(key)
	} else {
		m.hold(key)
	}
	shown := string(m.api().state().Issues[key].Phase)
	r.moves[key] = append(r.moves[key], shown)
	return shown
}

// toggle makes n moves of key on m, holding it where its last move left it at planning and giving
// it its planning back where it is held, records each among key's moves, and says so once.
func (r *snapshotRun) toggle(tr *snapshotTranscript, m snapshotMover, key string, n int) {
	r.t.Helper()
	from := len(r.moves[key])
	for range n {
		kind := "hold"
		if moves := r.moves[key]; len(moves) > 0 && moves[len(moves)-1] == snapshotPhaseHeld {
			kind = "release"
		}
		r.step(m, kind, key)
	}
	tr.say("%d moves of %s on %s, the planner's failure (intake.ClaimFailed) holding it and the operator's retry of the planner (intake.RestartPhase) giving it its planning back in turn: %s moved %v",
		n, key, m.name(), key, r.moves[key][from:])
}

func (r *snapshotRun) issueByKey(key string) scratchIssue {
	for _, issue := range r.issues {
		if issue.Key == key {
			return issue
		}
	}
	r.t.Fatalf("no issue %s was created by the run", key)
	return scratchIssue{}
}

// ---- the state lane on the admin connection -----------------------------------------------------

// snapshotLaneMessage is one message of a project's state lane, as the stream holds it: its stream
// sequence and the daemon's message the envelope carries, events or a snapshot part.
type snapshotLaneMessage struct {
	StreamSeq uint64          `json:"-"`
	Project   string          `json:"project"`
	Run       string          `json:"run"`
	StateID   string          `json:"stateId"`
	FirstSeq  int64           `json:"firstSeq"`
	Seq       int64           `json:"seq"`
	Events    []snapshotEvent `json:"events"`
	Snapshot  *struct {
		RequestID string `json:"requestId"`
		Part      int    `json:"part"`
		Parts     int    `json:"parts"`
		Error     string `json:"error"`
	} `json:"snapshot"`
}

type snapshotEvent struct {
	Seq     int64  `json:"seq"`
	Kind    string `json:"kind"`
	Issue   string `json:"issue"`
	Changes []struct {
		Field string          `json:"field"`
		Role  string          `json:"role"`
		Old   json.RawMessage `json:"old"`
		New   json.RawMessage `json:"new"`
	} `json:"changes"`
}

// movesPhase says whether the message moves issue's phase to to.
func (m snapshotLaneMessage) movesPhase(issue, to string) bool {
	for _, event := range m.Events {
		for _, change := range event.Changes {
			if event.Issue == issue && change.Field == "phase" && string(change.New) == strconv.Quote(to) {
				return true
			}
		}
	}
	return false
}

// boots says whether the message carries a boot event.
func (m snapshotLaneMessage) boots() bool {
	return slices.ContainsFunc(m.Events, func(event snapshotEvent) bool { return event.Kind == "boot" })
}

// describe is the message as a line: its sequences and each change it carries.
func (m snapshotLaneMessage) describe() string {
	if m.Snapshot != nil {
		if m.Snapshot.Error != "" {
			return fmt.Sprintf("stream %d: the error %q answering request %s", m.StreamSeq, m.Snapshot.Error, m.Snapshot.RequestID)
		}
		if m.Snapshot.Part == 0 {
			return fmt.Sprintf("stream %d: snapshot part 0, the acceptance of request %s", m.StreamSeq, m.Snapshot.RequestID)
		}
		return fmt.Sprintf("stream %d: snapshot part %d of %d of request %s", m.StreamSeq, m.Snapshot.Part, m.Snapshot.Parts, m.Snapshot.RequestID)
	}
	var changes []string
	for _, event := range m.Events {
		if event.Kind != "change" {
			changes = append(changes, event.Kind)
			continue
		}
		for _, change := range event.Changes {
			field := change.Field
			if change.Role != "" {
				field += "(" + change.Role + ")"
			}
			changes = append(changes, fmt.Sprintf("%s %s %s→%s", event.Issue, field, change.Old, change.New))
		}
	}
	return fmt.Sprintf("stream %d: run %s, seq %d-%d: %s", m.StreamSeq, m.Run, m.FirstSeq, m.Seq, strings.Join(changes, "; "))
}

// snapshotLane is project's state lane, as its daemon publishes it (notify.StateTopic of the
// project's token).
func snapshotLane(t *testing.T, project string) string {
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", project, err)
	}
	return notify.StateTopic(token)
}

func (r *snapshotRun) stream() jetstream.Stream {
	r.t.Helper()
	stream, err := r.admin.Stream(r.t.Context(), snapshotStream)
	if err != nil {
		r.t.Fatalf("read the stream %s: %v", snapshotStream, err)
	}
	return stream
}

// laneEnd is the stream sequence of project's newest state-lane message, 0 for none.
func (r *snapshotRun) laneEnd(project string) uint64 {
	r.t.Helper()
	message, err := r.stream().GetLastMsgForSubject(r.t.Context(), snapshotLane(r.t, project))
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return 0
	}
	if err != nil {
		r.t.Fatalf("read the newest message of %s's state lane: %v", project, err)
	}
	return message.Sequence
}

// laneMessages is every message of project's state lane after the stream sequence after, in order.
func (r *snapshotRun) laneMessages(project string, after uint64) []snapshotLaneMessage {
	r.t.Helper()
	stream, subject := r.stream(), snapshotLane(r.t, project)
	var found []snapshotLaneMessage
	for next := after + 1; ; {
		raw, err := stream.GetMsg(r.t.Context(), next, jetstream.WithGetMsgSubject(subject))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return found
		}
		if err != nil {
			r.t.Fatalf("read %s's state lane from stream sequence %d: %v", project, next, err)
		}
		found = append(found, snapshotDecode(r.t, raw.Sequence, raw.Data))
		next = raw.Sequence + 1
	}
}

// laneMessage is the message at stream sequence seq.
func (r *snapshotRun) laneMessage(seq uint64) snapshotLaneMessage {
	r.t.Helper()
	raw, err := r.stream().GetMsg(r.t.Context(), seq)
	if err != nil {
		r.t.Fatalf("read stream message %d: %v", seq, err)
	}
	return snapshotDecode(r.t, raw.Sequence, raw.Data)
}

func snapshotDecode(t *testing.T, seq uint64, data []byte) snapshotLaneMessage {
	var envelope struct {
		Payload string `json:"payload"`
	}
	var message snapshotLaneMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode the envelope of stream message %d: %v", seq, err)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &message); err != nil {
		t.Fatalf("decode the state message of stream message %d: %v", seq, err)
	}
	message.StreamSeq = seq
	return message
}

// drop waits for the message after the stream sequence after that moves issue's phase to to, and
// deletes it from the stream on the admin connection, as a bus that lost it would leave Dispatch
// to meet the next message of the project. Dispatch is stopped while it runs.
func (r *snapshotRun) drop(tr *snapshotTranscript, project, issue, to string, after uint64) snapshotLaneMessage {
	r.t.Helper()
	var found snapshotLaneMessage
	r.within(time.Minute, fmt.Sprintf("%s's state lane to hold the message of %s's move to %s", project, issue, to), func() (string, bool) {
		messages := r.laneMessages(project, after)
		for _, message := range messages {
			if message.movesPhase(issue, to) {
				found = message
				return message.describe(), true
			}
		}
		return fmt.Sprintf("%d messages after stream sequence %d, none of them it", len(messages), after), false
	})
	if err := r.stream().DeleteMsg(r.t.Context(), found.StreamSeq); err != nil {
		r.t.Fatalf("delete stream message %d: %v", found.StreamSeq, err)
	}
	tr.say("dropped one state message: deleted %s from %s on the admin connection while Dispatch was stopped", found.describe(), snapshotStream)
	return found
}

// ---- k1 -----------------------------------------------------------------------------------------

// k1Records: Dispatch of this checkout, and TESTP's daemon of this checkout with no setting; one
// issue admitted and moved one phase; the board, the issue's Legion read, the rows and the log.
func (r *snapshotRun) k1Records(tr *snapshotTranscript) {
	t := r.t
	d := r.startDispatch("k1-k2", snapshotBuildHead)
	scratchProject(t, d.base, snapshotP, snapshotRepo)
	scratchProject(t, d.base, snapshotQ, snapshotRepo)
	tr.say("Dispatch of this checkout on a database of its own, events on the run's bus; projects %s and %s, neither naming a daemon", snapshotP, snapshotQ)
	if setting := r.daemonSetting(tr, "TESTP's setting before its daemon boots", snapshotP); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTP/legion/daemon answered %s before anything wrote it; want null", setting)
	}
	mark := d.mark()
	r.testp = r.localDaemon(snapshotP, 2, r.listeners[snapshotBuildHead], r.proxy.url())
	r.testp.boot()
	tr.say("TESTP's daemon of this checkout serves %s, its NATS through the proxy, its state through the listener %s", r.testp.d.base, r.listeners[snapshotBuildHead])
	r.within(snapshotWait, "TESTP's board to answer 200 from its daemon's first state message", func() (string, bool) {
		status, body := dispatchAnswerWith(t, d.base, http.MethodGet, "/api/v1/projects/TESTP/legion/board", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	issue := r.createIssue(tr, "p1", snapshotP, "Ledger export cadence")
	r.move(tr, r.testp, "admit", issue.Key)
	board := r.awaitBoardCard(tr, snapshotP, issue.Key, snapshotPhasePlanning, true)
	phaseOnBoard, slot, _ := snapshotCard(board, issue.Key)
	status, body := r.get(tr, "the issue's Legion read", "/api/v1/issues/"+issue.Key+"/legion")
	var read struct {
		Configured bool `json:"configured"`
		State      *struct {
			Phase string `json:"phase"`
			Slot  *int   `json:"slot"`
		} `json:"state"`
	}
	if err := json.Unmarshal(body, &read); err != nil || status != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/legion = %d %s (%v)", issue.Key, status, body, err)
	}
	if !read.Configured || read.State == nil || read.State.Phase != snapshotPhasePlanning || read.State.Slot == nil {
		t.Fatalf("the issue's Legion read = %s; want configured, at planning with a slot", body)
	}
	rows := r.awaitPhases(tr, "the rows after the move", snapshotP, issue.Key, r.moves[issue.Key])
	if row := r.settingRow(tr, snapshotP); row != "" {
		t.Fatalf("Dispatch holds a legion_settings row of TESTP, which nothing wrote: %s", row)
	}
	if setting := r.daemonSetting(tr, "TESTP's setting after the move", snapshotP); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTP/legion/daemon answered %s; want null", setting)
	}
	reads := r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotP)
	if !slices.ContainsFunc(reads, func(line snapshotLogRecord) bool {
		return line.attrs["ok"] == "true" && line.attrs["transport"] == "snapshot"
	}) {
		t.Fatalf("Dispatch logged no good whole read of TESTP by snapshot")
	}
	if dropped := d.records(mark, "legion intake: a state message for a key that is no Dispatch project is dropped", snapshotP); len(dropped) > 0 {
		t.Fatalf("Dispatch dropped a state message of TESTP: %s", dropped[0].line)
	}
	tr.say("k1 (first part) holds: with no setting written, TESTP's board answers %s at %s, slot %s; its Legion read is configured at %s, slot %s; the rows hold its moves %v; GET daemon answers null and no legion_settings row exists",
		issue.Key, phaseOnBoard, snapshotSlot(slot), read.State.Phase, snapshotSlot(read.State.Slot), snapshotPhases(rows, issue.Key))
}

// k1CatchesUp: the daemon's whole read made unreachable, one state message dropped, one more
// change published: the read is logged with TESTP and its reason, and the next whole read once the
// daemon is reachable again records the change.
func (r *snapshotRun) k1CatchesUp(tr *snapshotTranscript) {
	t := r.t
	r.need("TESTP's daemon and its first issue", r.testp != nil && r.issues["p1"].Key != "")
	first := r.issues["p1"].Key
	second := r.createIssue(tr, "p2", snapshotP, "Billing reconciliation sweep")
	r.move(tr, r.testp, "admit", second.Key)
	r.awaitBoardCard(tr, snapshotP, second.Key, snapshotPhasePlanning, true)
	tr.say("%s is the rig's second issue: its moves are the messages the run drops, so the change after each gap is one of %s's", second.Key, first)
	r.proxy.cut(true)
	tr.say("cut the daemon's NATS connection at the proxy: no snapshot request reaches it, and its state still reaches the bus through the listener")
	r.disp.halt()
	after := r.laneEnd(snapshotP)
	r.move(tr, r.testp, "hold", second.Key)
	r.drop(tr, snapshotP, second.Key, snapshotPhaseHeld, after)
	mark := r.disp.mark()
	r.disp.begin()
	r.move(tr, r.testp, "hold", first)
	failed := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotP, "the whole read the gap called for, which no daemon could answer",
		func(attrs map[string]string) bool {
			return attrs["ok"] == "false" && strings.Contains(attrs["error"], snapshotNotAccepted)
		})
	held := r.awaitRecord(tr, mark, snapshotHeldLine, snapshotP, "the message that holds the owed read, with its project and reason", nil)
	streamSeq, err := strconv.ParseUint(held.attrs["streamSeq"], 10, 64)
	if err != nil {
		t.Fatalf("the hand-back line names no stream sequence: %s", held.line)
	}
	holder := r.laneMessage(streamSeq)
	tr.say("the message that needed the whole read: %s", holder.describe())
	r.get(tr, "TESTP's board while no whole read can be made", "/api/v1/projects/TESTP/legion/board")
	r.recordRows(tr, "the rows while no whole read can be made", snapshotP)
	r.proxy.cut(false)
	tr.say("restored the daemon's NATS connection at the proxy")
	good := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotP, "the next whole read once the daemon is reachable",
		func(attrs map[string]string) bool { return attrs["ok"] == "true" })
	r.awaitBoardCard(tr, snapshotP, first, snapshotPhaseHeld, true)
	r.within(snapshotWait, "the rows to record every phase the held message moved", func() (string, bool) {
		rows := r.observations(snapshotP)
		for _, event := range holder.Events {
			for _, change := range event.Changes {
				if change.Field == "phase" && snapshotLatest(rows, event.Issue, "phase") != string(change.New) {
					return fmt.Sprintf("%s phase %s, the message moved it to %s", event.Issue, snapshotLatest(rows, event.Issue, "phase"), change.New), false
				}
			}
		}
		return "every phase the message moved is the newest row", true
	})
	rows := r.recordRows(tr, "the rows after the next whole read", snapshotP)
	if got := snapshotLatest(rows, first, "phase"); got != strconv.Quote(snapshotPhaseHeld) {
		t.Fatalf("after the next whole read the rows hold %s at %s; want held", first, got)
	}
	tr.say("k1 (second part) holds: the read the gap called for is logged with project=%s reason=%s reasons=%s error=%q; the message that held it (%s) moved %s to held, and after the next whole read (reason=%s ok=%s transport=%s) the rows hold that move",
		failed.attrs["project"], failed.attrs["reason"], failed.attrs["reasons"], failed.attrs["error"], holder.describe(), first,
		good.attrs["reason"], good.attrs["ok"], good.attrs["transport"])
}

// k1Silent: a second daemon, for TESTQ, that publishes nothing: TESTQ's board answers not
// configured.
func (r *snapshotRun) k1Silent(tr *snapshotTranscript) {
	t := r.t
	r.need("k1's Dispatch", r.disp != nil)
	mark := r.disp.mark()
	r.testq = r.localDaemon(snapshotQ, 1, "http://"+testport.Refused(t), r.proxy.url())
	r.testq.boot()
	tr.say("TESTQ's daemon of this checkout serves %s; its listener is a port nothing answers, so it publishes nothing", r.testq.d.base)
	path := "/api/v1/projects/TESTQ/legion/board"
	var status int
	var body []byte
	if testwait.Holds(snapshotQuiet, snapshotWaitPoll, func() bool {
		status, body = dispatchAnswerWith(t, r.disp.base, http.MethodGet, path, nil, signedInAsThePerson)
		return status != http.StatusNotFound || snapshotErrorCode(body) != snapshotNotConfigured
	}) {
		t.Fatalf("TESTQ's board answered %d %s while its daemon published nothing; want 404 %s", status, body, snapshotNotConfigured)
	}
	status, body = r.get(tr, "TESTQ's board after watching it for "+snapshotQuiet.String(), path)
	if status != http.StatusNotFound || snapshotErrorCode(body) != snapshotNotConfigured {
		t.Fatalf("TESTQ's board answered %d %s; want 404 %s", status, body, snapshotNotConfigured)
	}
	if setting := r.daemonSetting(tr, "TESTQ's setting", snapshotQ); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTQ/legion/daemon answered %s; want null", setting)
	}
	if rows := r.recordRows(tr, "TESTQ's rows", snapshotQ); len(rows) > 0 {
		t.Fatalf("Dispatch holds %d rows of TESTQ, whose daemon published nothing", len(rows))
	}
	r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotQ)
	if messages := r.laneMessages(snapshotQ, 0); len(messages) > 0 {
		t.Fatalf("TESTQ's state lane holds %d messages: %s", len(messages), messages[0].describe())
	}
	tr.say("k1 (third part) holds: TESTQ's daemon published nothing, and TESTQ's board answers 404 %s", snapshotNotConfigured)
	r.testq.stop()
	r.testq = nil
}

// ---- k2 -----------------------------------------------------------------------------------------

// k2Moved: TESTP's daemon restarted at another port, nothing written to Dispatch; a whole read
// forced by a sequence gap; one more move. The board shows it, GET daemon answers null, and the
// forced read's line names the transport snapshot, TESTP, and the restarted daemon's store and run.
func (r *snapshotRun) k2Moved(tr *snapshotTranscript) {
	t := r.t
	r.need("TESTP's daemon and its two issues", r.testp != nil && r.issues["p1"].Key != "" && r.issues["p2"].Key != "")
	first, second := r.issues["p1"].Key, r.issues["p2"].Key
	before := r.testp.d.state().Daemon
	oldBase := r.testp.d.base
	r.testp.stop()
	rebindHeldPorts(r.top, &r.testp.cfg)
	r.testp.boot()
	after := r.testp.d.state().Daemon
	tr.say("restarted TESTP's daemon at %s (it served %s): run %s became %s, store %s; nothing was written to Dispatch", r.testp.d.base, oldBase, before.StateRun, after.StateRun, after.StateID)
	// The restarted daemon's boot event follows its store's last event, so it calls for no whole
	// read: Dispatch applies it as an event, and its cursor follows the new run from then on.
	r.within(snapshotWait, "Dispatch's cursor of TESTP to follow the restarted daemon's run", func() (string, bool) {
		run := r.cursorRun(snapshotP)
		return run, run == after.StateRun
	})
	r.cursorRow(tr, "Dispatch's cursor of TESTP after the restart", snapshotP)
	r.disp.halt()
	end := r.laneEnd(snapshotP)
	r.move(tr, r.testp, "release", second)
	r.drop(tr, snapshotP, second, snapshotPhasePlanning, end)
	mark := r.disp.mark()
	r.disp.begin()
	r.move(tr, r.testp, "release", first)
	forced := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotP, "the whole read the sequence gap forced", func(attrs map[string]string) bool {
		return attrs["ok"] == "true" && strings.Contains(attrs["reason"]+" "+attrs["reasons"], "gap")
	})
	r.awaitBoardCard(tr, snapshotP, first, snapshotPhasePlanning, true)
	if setting := r.daemonSetting(tr, "TESTP's setting after the restart", snapshotP); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTP/legion/daemon answered %s; want null", setting)
	}
	if row := r.settingRow(tr, snapshotP); row != "" {
		t.Fatalf("Dispatch holds a legion_settings row of TESTP: %s", row)
	}
	r.recordRows(tr, "the rows after the move", snapshotP)
	if forced.attrs["transport"] != "snapshot" || forced.attrs["project"] != snapshotP ||
		forced.attrs["stateId"] != after.StateID || forced.attrs["stateRun"] != after.StateRun {
		t.Fatalf("the forced read's line = %s; want transport snapshot, project TESTP, stateId %s and stateRun %s", forced.line, after.StateID, after.StateRun)
	}
	tr.say("k2 holds: the board shows %s at planning, moved after the restart; GET daemon answers null; the forced read's line names transport=%s project=%s stateId=%s stateRun=%s, the restarted daemon's store and run",
		first, forced.attrs["transport"], forced.attrs["project"], forced.attrs["stateId"], forced.attrs["stateRun"])
}

// ---- k5 -----------------------------------------------------------------------------------------

// k5Upgrades: TESTR's issue moved across both releases, from Dispatch and daemon of the base commit
// with a hand-written setting to both of this checkout, every move kept in order; then PUT and
// DELETE, and the route's documentation.
func (r *snapshotRun) k5Upgrades(tr *snapshotTranscript) {
	t := r.t
	address := r.k5Base(tr)
	key := r.issues["r1"].Key

	mark := r.disp.mark()
	r.disp.restartAs(snapshotBuildHead)
	tr.say("replaced Dispatch with this checkout's build over the same database and port; TESTR's daemon stays on the base build")
	addressRead := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotR, "the whole read of TESTR's daemon of the base build", func(attrs map[string]string) bool {
		return attrs["ok"] == "true" && attrs["transport"] == "address"
	})
	r.move(tr, r.hosted, "release", key)
	r.awaitPhases(tr, "the rows after the move under Dispatch of this checkout", snapshotR, key, r.moves[key])
	r.awaitBoardCard(tr, snapshotR, key, snapshotPhasePlanning, true)
	if addressRead.attrs["transport"] != "address" {
		t.Fatalf("the whole read of the base daemon = %s; want transport address", addressRead.line)
	}

	r.hosted.stop()
	r.hosted = nil
	tr.say("stopped TESTR's daemon of the base build")
	spec := r.spec
	spec.Envoy = r.listeners[snapshotBuildHead]
	spec.Log = filepath.Join(r.evidence, "daemon-TESTR-head.log")
	r.testr = newSnapshotDaemon(r.top, r.t, "TESTR's daemon of this checkout", spec)
	holdPortAt(r.top, "127.0.0.1", spec.Port)
	r.testr.holdState.Store(true)
	r.testr.boot()
	tr.say("TESTR's daemon of this checkout booted at %s over the same store, its state rows held in its outbox: a daemon's boot reads Dispatch, so it booted while Dispatch ran", r.testr.d.base)
	r.disp.halt()
	end := r.laneEnd(snapshotR)
	r.testr.holdState.Store(false)
	r.move(tr, r.testr, "hold", key)
	r.move(tr, r.testr, "release", key)
	var lane []snapshotLaneMessage
	r.within(time.Minute, "TESTR's state lane to hold the daemon's boot and both moves made while Dispatch is stopped", func() (string, bool) {
		lane = r.laneMessages(snapshotR, end)
		booted, held := -1, -1
		for i, message := range lane {
			switch {
			case message.boots() && booted < 0:
				booted = i
			case message.movesPhase(key, snapshotPhaseHeld) && booted >= 0 && held < 0:
				held = i
			case message.movesPhase(key, snapshotPhasePlanning) && held >= 0:
				return fmt.Sprintf("%d messages", len(lane)), true
			}
		}
		return fmt.Sprintf("%d messages after stream sequence %d", len(lane), end), false
	})
	described := make([]string, len(lane))
	for i, message := range lane {
		described[i] = message.describe()
	}
	tr.block("TESTR's state lane while Dispatch was stopped", strings.Join(described, "\n"))
	mark = r.disp.mark()
	r.disp.begin()
	r.move(tr, r.testr, "hold", key)
	r.awaitPhases(tr, "the rows after both upgrades", snapshotR, key, r.moves[key])
	r.awaitBoardCard(tr, snapshotR, key, snapshotPhaseHeld, true)
	setting := r.within(snapshotWait, "GET /api/v1/projects/TESTR/legion/daemon to answer null once TESTR's daemon runs this checkout's build", func() (string, bool) {
		status, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, "/api/v1/projects/TESTR/legion/daemon", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, strings.TrimSpace(string(body))), status == http.StatusOK && strings.TrimSpace(string(body)) == "null"
	})
	r.daemonSetting(tr, "TESTR's setting once its daemon runs this checkout's build", snapshotR)
	r.settingRow(tr, snapshotR)
	reads := r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotR)
	r.logExcerpt(tr, mark, snapshotRetiredLine, snapshotR)
	if !slices.ContainsFunc(reads, func(line snapshotLogRecord) bool {
		return line.attrs["ok"] == "true" && line.attrs["transport"] == "snapshot"
	}) {
		t.Fatalf("Dispatch logged no good whole read of TESTR by snapshot once its daemon ran this checkout's build")
	}
	tr.say("k5 (upgrades) holds: the rows record %s's moves %v in order, the two made while Dispatch was stopped among them; the base daemon's read named transport=address; GET daemon answers %s and the read of this checkout's daemon names transport=snapshot",
		key, r.moves[key], setting)

	status, body := r.send(tr, "PUT of TESTR's daemon on Dispatch of this checkout", http.MethodPut, "/api/v1/projects/TESTR/legion/daemon", map[string]string{"state_url": address})
	if status != http.StatusOK && status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Fatalf("PUT /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	status, body = r.send(tr, "DELETE of TESTR's daemon", http.MethodDelete, "/api/v1/projects/TESTR/legion/daemon", nil)
	if status != http.StatusNoContent && status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	r.get(tr, "TESTR's board after the DELETE", "/api/v1/projects/TESTR/legion/board")
	r.move(tr, r.testr, "release", key)
	r.awaitBoardCard(tr, snapshotR, key, snapshotPhasePlanning, true)
	if row := r.settingRow(tr, snapshotR); row != "" {
		t.Fatalf("after the DELETE Dispatch holds a legion_settings row of TESTR, which nothing wrote since: %s", row)
	}
	r.awaitPhases(tr, "the rows after the move that follows the DELETE", snapshotR, key, r.moves[key])
	r.routeDocumentation(tr)
	tr.say("k5 (override) holds: after the DELETE the next move made TESTR's board answer again with no write; the route's documentation is printed above for the person who records k5 to read")
}

// k5Base is k5's first part, which its negative control makes too: Dispatch and TESTR's daemon of
// the base commit, TESTR's setting written by hand, one issue admitted and moved two phases. It
// answers the address the setting names.
func (r *snapshotRun) k5Base(tr *snapshotTranscript) string {
	t := r.t
	r.startDispatch("k5", snapshotBuildBase)
	scratchProject(t, r.disp.base, snapshotR, snapshotRepo)
	tr.say("Dispatch of the base commit on a database of its own; project %s", snapshotR)
	r.spec = r.daemonSpec(snapshotR, 2, r.listeners[snapshotBuildBase], r.proxy.url(), r.freePort(), filepath.Join(r.evidence, "daemon-TESTR-base.log"))
	r.hosted = startSnapshotHost(r, "TESTR's daemon of the base commit", r.spec)
	address := r.hosted.d.base
	tr.say("TESTR's daemon of the base commit serves %s in the base driver's process, its state through the base listener %s", address, r.spec.Envoy)
	status, body := r.send(tr, "TESTR's setting written by hand", http.MethodPut, "/api/v1/projects/TESTR/legion/daemon", map[string]string{"state_url": address})
	if status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	r.daemonSetting(tr, "TESTR's setting", snapshotR)
	r.within(snapshotWait, "TESTR's board to answer 200 from the read of its address", func() (string, bool) {
		status, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, "/api/v1/projects/TESTR/legion/board", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	issue := r.createIssue(tr, "r1", snapshotR, "Archive rotation window")
	r.move(tr, r.hosted, "admit", issue.Key)
	r.move(tr, r.hosted, "hold", issue.Key)
	r.awaitPhases(tr, "the rows under Dispatch and daemon of the base commit", snapshotR, issue.Key, r.moves[issue.Key])
	r.awaitBoardCard(tr, snapshotR, issue.Key, snapshotPhaseHeld, true)
	return address
}

// routeDocumentation prints the PUT and DELETE descriptions of the route in this checkout's OpenAPI
// documents, and the sentence of the source they share, into the transcript for the person who
// records k5 to read; it judges nothing of their wording.
func (r *snapshotRun) routeDocumentation(tr *snapshotTranscript) {
	t := r.t
	documents := []string{
		"packages/contracts/schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fprojects%2F%7Bkey%7D%2Flegion%2Fdaemon.json",
		"packages/contracts/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fprojects%2F%7Bkey%7D%2Flegion%2Fdaemon.json",
	}
	for _, document := range documents {
		raw, err := os.ReadFile(filepath.Join(r.headRoot, document))
		if err != nil {
			t.Fatalf("read %s: %v", document, err)
		}
		var operations map[string]struct {
			Description string `json:"description"`
		}
		if err := json.Unmarshal(raw, &operations); err != nil {
			t.Fatalf("decode %s: %v", document, err)
		}
		for _, method := range []string{"put", "delete"} {
			description := operations[method].Description
			tr.block(fmt.Sprintf("%s: %s's description", document, strings.ToUpper(method)), description)
		}
	}
	source := "packages/envoy/internal/dispatch/api/settings_legion.go"
	raw, err := os.ReadFile(filepath.Join(r.headRoot, source))
	if err != nil {
		t.Fatalf("read %s: %v", source, err)
	}
	text := string(raw)
	start := strings.Index(text, "const legionDaemonOverride")
	if start < 0 {
		tr.block(source+": the override the route's descriptions share", "(this checkout's file holds no legionDaemonOverride)")
		return
	}
	end := strings.Index(text[start:], "\n\n")
	if end < 0 {
		end = len(text) - start
	}
	tr.block(source+": the override the route's descriptions share", text[start:start+end])
}

// ---- rollback and the earlier Dispatch ----------------------------------------------------------

// rollbackReads: TESTR's address written again and retired by its daemon's snapshot answer; then
// Dispatch of the base commit, started again over that database, reads TESTR over HTTP at the
// retired address and records the next move.
func (r *snapshotRun) rollbackReads(tr *snapshotTranscript) {
	t := r.t
	r.need("k5's Dispatch and TESTR's daemon of this checkout", r.disp != nil && r.testr != nil && r.issues["r1"].Key != "")
	first := r.issues["r1"].Key
	second := r.createIssue(tr, "r2", snapshotR, "Quota report digest")
	r.move(tr, r.testr, "admit", second.Key)
	r.awaitBoardCard(tr, snapshotR, second.Key, snapshotPhasePlanning, true)
	tr.say("%s is the rig's second issue of TESTR: its move is the message this stage drops", second.Key)
	mark := r.disp.mark()
	status, body := r.send(tr, "TESTR's address written again", http.MethodPut, "/api/v1/projects/TESTR/legion/daemon", map[string]string{"state_url": r.testr.d.base})
	if status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	r.awaitRecord(tr, mark, snapshotRetiredLine, snapshotR, "the retirement of TESTR's address", nil)
	if setting := r.daemonSetting(tr, "TESTR's setting once retired", snapshotR); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTR/legion/daemon answered %s once the address retired; want null", setting)
	}
	r.settingRow(tr, snapshotR)
	r.disp.halt()
	end := r.laneEnd(snapshotR)
	r.move(tr, r.testr, "hold", second.Key)
	r.drop(tr, snapshotR, second.Key, snapshotPhaseHeld, end)
	mark = r.disp.mark()
	r.disp.as(snapshotBuildBase)
	r.disp.begin()
	tr.say("started Dispatch of the base commit over the database this checkout's Dispatch migrated, in which TESTR's address is retired")
	r.move(tr, r.testr, "hold", first)
	read := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotR, "the base build's whole read of TESTR", func(attrs map[string]string) bool {
		return attrs["ok"] == "true"
	})
	r.awaitBoardCard(tr, snapshotR, first, snapshotPhaseHeld, true)
	rows := r.recordRows(tr, "the rows after the base build's read", snapshotR)
	if got := snapshotLatest(rows, first, "phase"); got != strconv.Quote(snapshotPhaseHeld) {
		t.Fatalf("the base build recorded %s at %s; want held", first, got)
	}
	tr.say("rollback holds: Dispatch of the base commit read TESTR at its retired address over HTTP (%s) and recorded %s's move to held", read.line, first)
}

// earlierTakesSnapshot: a snapshot request published as a newer Dispatch publishes it, which
// TESTR's daemon of this checkout answers; Dispatch of the base commit takes each part, logs its
// decode line, acknowledges it, and applies the next move.
func (r *snapshotRun) earlierTakesSnapshot(tr *snapshotTranscript) {
	t := r.t
	r.need("Dispatch of the base commit and TESTR's daemon of this checkout", r.disp != nil && r.disp.build == snapshotBuildBase && r.testr != nil)
	key := r.issues["r1"].Key
	end := r.laneEnd(snapshotR)
	mark := r.disp.mark()
	request := uuid.NewString()
	r.publishSnapshotRequest(tr, snapshotR, request)
	var parts []snapshotLaneMessage
	r.within(time.Minute, "TESTR's daemon to answer the snapshot request on its state lane", func() (string, bool) {
		parts = parts[:0]
		for _, message := range r.laneMessages(snapshotR, end) {
			if message.Snapshot != nil && message.Snapshot.RequestID == request {
				parts = append(parts, message)
			}
		}
		if len(parts) == 0 {
			return "no part", false
		}
		last := parts[len(parts)-1].Snapshot
		return fmt.Sprintf("%d parts", len(parts)), last.Error != "" || (last.Part > 0 && last.Part == last.Parts)
	})
	described := make([]string, len(parts))
	for i, part := range parts {
		described[i] = part.describe()
	}
	tr.block("the daemon's answer on TESTR's state lane", strings.Join(described, "\n"))
	subject := snapshotLane(t, snapshotR)
	var decoded []snapshotLogRecord
	r.within(time.Minute, "Dispatch of the base commit to log a decode line for each part", func() (string, bool) {
		decoded = decoded[:0]
		for _, line := range r.disp.records(mark, snapshotDecodeLine, "") {
			if line.attrs["subject"] == subject {
				decoded = append(decoded, line)
			}
		}
		return fmt.Sprintf("%d decode lines for %d parts", len(decoded), len(parts)), len(decoded) >= len(parts)
	})
	lines := make([]string, len(decoded))
	for i, line := range decoded {
		lines[i] = line.line
	}
	tr.block("Dispatch of the base commit's decode lines", strings.Join(lines, "\n"))
	last := parts[len(parts)-1].StreamSeq
	floor := r.within(time.Minute, "Dispatch's Legion durable to acknowledge every part", func() (string, bool) {
		consumer, err := r.admin.PushConsumer(t.Context(), snapshotStream, snapshotIntakeDurable)
		if err != nil {
			return err.Error(), false
		}
		info, err := consumer.Info(t.Context())
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("ack floor at stream sequence %d, %d pending acknowledgement", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= last
	})
	tr.say("the durable %s: %s; the last part is stream sequence %d", snapshotIntakeDurable, floor, last)
	r.move(tr, r.testr, "release", key)
	r.awaitBoardCard(tr, snapshotR, key, snapshotPhasePlanning, true)
	rows := r.recordRows(tr, "the rows after the next move", snapshotR)
	if got := snapshotLatest(rows, key, "phase"); got != strconv.Quote(snapshotPhasePlanning) {
		t.Fatalf("Dispatch of the base commit recorded %s at %s; want planning", key, got)
	}
	tr.say("earlierDispatch holds: Dispatch of the base commit logged %d decode lines for the %d parts, acknowledged them, and applied %s's next move", len(decoded), len(parts), key)
}

// publishSnapshotRequest publishes a snapshot request for project on Dispatch's lane, as a newer
// Dispatch publishes one: an Envoy envelope of source dispatch whose ids are the request id, under
// that id as the stream's message id.
func (r *snapshotRun) publishSnapshotRequest(tr *snapshotTranscript, project, request string) {
	t := r.t
	now := time.Now().UTC()
	subject := "notifications.dispatch.project." + project + ".legion_state.requested"
	payload, err := json.Marshal(map[string]string{"project": project, "requestId": request, "requestedAt": now.Format(time.RFC3339Nano)})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]any{
		"event_id": request, "source": "dispatch", "source_event_id": request, "topic": subject,
		"dedupe_key": request, "issued_at": now.UnixMilli(), "payload_summary": project + " legion_state.requested",
		"payload": string(payload), "trace_id": request,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.admin.Publish(t.Context(), subject, envelope, jetstream.WithMsgID(request)); err != nil {
		t.Fatalf("publish the snapshot request on %s: %v", subject, err)
	}
	tr.say("published a snapshot request %s for %s on %s, as a newer Dispatch publishes one", request, project, subject)
}

// ---- k6 -----------------------------------------------------------------------------------------

// k6Beyond: Dispatch of this checkout with TESTS, whose address is typed and whose daemon runs the
// base build, and TESTU, which names no address and whose daemon runs this checkout's. Dispatch
// stopped; TESTS's daemon replaced by this checkout's, the body parts of its snapshot answers held
// after part 0; each issue moved 40 times; Dispatch started. While the parts of the read TESTS's
// daemon accepted are held, TESTS's issue moved 20 more times and GET daemon read; the parts
// released. Each project's messages that reached the waiting cap counted, a run of TESTU that
// counted 16 or fewer made again with more moves, and each issue's stored moves compared, move by
// move, with every move its daemon made.
func (r *snapshotRun) k6Beyond(tr *snapshotTranscript) {
	t := r.t
	d := r.startDispatch("k6", snapshotBuildHead)
	scratchProject(t, d.base, snapshotS, snapshotRepo)
	scratchProject(t, d.base, snapshotU, snapshotRepo)
	tr.say("Dispatch of this checkout on a database of its own; projects %s and %s", snapshotS, snapshotU)

	spec := r.daemonSpec(snapshotS, 2, r.listeners[snapshotBuildBase], r.proxy.url(), r.freePort(), filepath.Join(r.evidence, "daemon-TESTS-base.log"))
	r.hosted = startSnapshotHost(r, "TESTS's daemon of the base commit", spec)
	address := r.hosted.d.base
	tr.say("TESTS's daemon of the base commit serves %s in the base driver's process, its state through the base listener %s", address, spec.Envoy)
	mark := d.mark()
	if status, body := r.send(tr, "TESTS's address typed by hand", http.MethodPut, "/api/v1/projects/TESTS/legion/daemon", map[string]string{"state_url": address}); status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTS/legion/daemon answered %d %s", status, body)
	}
	r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotS, "the read of TESTS through its typed address", func(attrs map[string]string) bool {
		return attrs["ok"] == "true" && attrs["transport"] == "address"
	})
	if got := r.typedAddress(tr, "TESTS's setting while its daemon runs the base build", snapshotS); got != address {
		t.Fatalf("GET /api/v1/projects/TESTS/legion/daemon names %q; want the typed address %s", got, address)
	}
	s := r.createIssue(tr, "s1", snapshotS, "Invoice archive retention").Key
	r.move(tr, r.hosted, "admit", s)
	r.awaitPhases(tr, "TESTS's rows, recorded through its address", snapshotS, s, r.moves[s])

	r.testu = r.localDaemon(snapshotU, 2, r.listeners[snapshotBuildHead], r.proxy.url())
	r.testu.boot()
	tr.say("TESTU's daemon of this checkout serves %s, its state through the listener %s; TESTU names no address", r.testu.d.base, r.listeners[snapshotBuildHead])
	u := r.createIssue(tr, "u1", snapshotU, "Payout schedule digest").Key
	r.move(tr, r.testu, "admit", u)
	r.awaitPhases(tr, "TESTU's rows, recorded over the bus", snapshotU, u, r.moves[u])
	if setting := r.daemonSetting(tr, "TESTU's setting", snapshotU); setting != "null" {
		t.Fatalf("GET /api/v1/projects/TESTU/legion/daemon answered %s; want null", setting)
	}

	r.hosted.stop()
	r.hosted = nil
	head := spec
	head.Envoy = r.listeners[snapshotBuildHead]
	head.Log = filepath.Join(r.evidence, "daemon-TESTS-head.log")
	r.tests = newSnapshotDaemon(r.top, r.t, "TESTS's daemon of this checkout", head)
	holdPortAt(r.top, "127.0.0.1", head.Port)
	r.tests.holdState.Store(true)
	r.tests.boot()
	tr.say("TESTS's daemon of this checkout booted at %s over the same store, its state rows held in its outbox: a daemon's boot reads Dispatch, so it booted while Dispatch ran", r.tests.d.base)
	r.disp.halt()
	hold := r.holdParts(tr, head.Database, snapshotS)
	endS, endU := r.laneEnd(snapshotS), r.laneEnd(snapshotU)
	r.tests.holdState.Store(false)
	fromS, fromU := len(r.moves[s]), len(r.moves[u])
	r.toggle(tr, r.tests, s, snapshotStoppedMoves)
	r.toggle(tr, r.testu, u, snapshotStoppedMoves)
	if lane := r.awaitLaneThrough(tr, snapshotS, endS, r.tests); !slices.ContainsFunc(lane, snapshotLaneMessage.boots) {
		t.Fatalf("TESTS's state lane holds no boot of its daemon of this checkout after stream sequence %d", endS)
	}
	r.awaitLaneThrough(tr, snapshotU, endU, r.testu)
	r.awaitReadDue(tr, snapshotS)

	end := r.laneEnd(snapshotS)
	mark = r.disp.mark()
	r.disp.begin()
	accepted := r.awaitAccepted(tr, snapshotS, end)
	request := accepted.Snapshot.RequestID
	hold.awaitQueued(r, tr)
	r.toggle(tr, r.tests, s, snapshotHeldMoves)
	if got := r.typedAddress(tr, "TESTS's setting while the parts are held", snapshotS); got != address {
		t.Fatalf("while the parts of request %s are held, GET /api/v1/projects/TESTS/legion/daemon names %q; want the typed address %s", request, got, address)
	}
	tr.say("while the parts are held, Dispatch's fill lines of TESTS count %d of its messages past the waiting cap so far; a fill queued behind a read that holds the runner runs once the read lets it go",
		r.pastCap(tr, mark, snapshotS))
	tr.say("released the body parts of request %s: they were held %s from when the driver saw part 0, inside Dispatch's 60 s transfer bound", request, hold.release(r).Round(time.Millisecond))
	read := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotS, "the whole read the released parts complete", func(attrs map[string]string) bool {
		return attrs["request"] == request
	})
	if read.attrs["ok"] != "true" || read.attrs["transport"] != "snapshot" {
		t.Fatalf("the whole read of request %s = %s; want a good read by snapshot", request, read.line)
	}
	r.awaitRecord(tr, mark, snapshotRetiredLine, snapshotS, "the retirement of TESTS's typed address by that read", func(attrs map[string]string) bool {
		return attrs["request"] == request
	})
	r.within(snapshotWait, "GET /api/v1/projects/TESTS/legion/daemon to answer null after the read the parts complete", func() (string, bool) {
		status, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, "/api/v1/projects/TESTS/legion/daemon", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, strings.TrimSpace(string(body))), status == http.StatusOK && strings.TrimSpace(string(body)) == "null"
	})
	if got := r.typedAddress(tr, "TESTS's setting after the read the parts complete", snapshotS); got != "" {
		t.Fatalf("GET /api/v1/projects/TESTS/legion/daemon names %q after the read; want null", got)
	}

	r.awaitCaughtUp(tr, snapshotS, s, r.tests)
	r.awaitCaughtUp(tr, snapshotU, u, r.testu)
	pastS := r.pastCap(tr, mark, snapshotS)
	tr.say("TESTS's run: %d of its messages reached the waiting cap, as Dispatch's fill lines count them", pastS)
	if pastS <= snapshotCapMessages {
		t.Fatalf("in TESTS's run %d of its messages reached the waiting cap; k6 counts only a run where more than %d did", pastS, snapshotCapMessages)
	}
	r.compareMoves(tr, "TESTS's run", r.recordRows(tr, "TESTS's rows after its run", snapshotS), s, fromS)
	r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotS)
	r.logExcerpt(tr, mark, snapshotCutLine, snapshotS)
	r.logExcerpt(tr, mark, snapshotHeldLine, snapshotS)

	counts := []int{}
	runMark, moves := mark, snapshotStoppedMoves
	for run := 1; ; run++ {
		past := r.pastCap(tr, runMark, snapshotU)
		counts = append(counts, past)
		tr.say("TESTU's run %d: %d moves while Dispatch was stopped; %d of its messages reached the waiting cap, as Dispatch's fill lines count them", run, moves, past)
		if past > snapshotCapMessages {
			break
		}
		if run == snapshotRunsAtMost {
			t.Fatalf("in none of TESTU's %d runs did more than %d of its messages reach the waiting cap: the runs counted %v", run, snapshotCapMessages, counts)
		}
		moves += snapshotMoreMoves
		r.disp.halt()
		endU = r.laneEnd(snapshotU)
		fromU = len(r.moves[u])
		r.toggle(tr, r.testu, u, moves)
		r.awaitLaneThrough(tr, snapshotU, endU, r.testu)
		runMark = r.disp.mark()
		r.disp.begin()
		r.awaitCaughtUp(tr, snapshotU, u, r.testu)
	}
	r.compareMoves(tr, "TESTU's qualifying run", r.recordRows(tr, "TESTU's rows after its qualifying run", snapshotU), u, fromU)
	r.logExcerpt(tr, runMark, snapshotHeldLine, snapshotU)

	lastS, lastU := r.moves[s][len(r.moves[s])-1], r.moves[u][len(r.moves[u])-1]
	r.awaitBoardCard(tr, snapshotS, s, lastS, true)
	r.awaitBoardCard(tr, snapshotU, u, lastU, true)
	tr.say("k6 holds: in TESTS's run %d of its messages reached the waiting cap and the rows record every one of the %d moves its daemon made, in order; GET daemon named the typed address while the parts of request %s were held and answers null after the read they complete (transport=%s); in TESTU's runs %v of its messages reached the cap, and the rows record every one of the %d moves of the run that counts, in order; TESTS's board shows %s at %s and TESTU's %s at %s",
		pastS, len(r.moves[s])-fromS, request, read.attrs["transport"], counts, len(r.moves[u])-fromU, s, lastS, u, lastU)
}

// typedAddress reads GET /api/v1/projects/<project>/legion/daemon, which must answer 200, and
// answers the address its setting names, "" where it answers null.
func (r *snapshotRun) typedAddress(tr *snapshotTranscript, label, project string) string {
	r.t.Helper()
	body := r.daemonSetting(tr, label, project)
	if body == "null" {
		return ""
	}
	var setting struct {
		StateURL string `json:"state_url"`
	}
	if err := json.Unmarshal([]byte(body), &setting); err != nil {
		r.t.Fatalf("%s: decode GET /api/v1/projects/%s/legion/daemon %s: %v", label, project, body, err)
	}
	return setting.StateURL
}

// stateSeq is the sequence of the newest state event m's daemon committed, as its state route
// serves it.
func (r *snapshotRun) stateSeq(m snapshotMover) int64 {
	r.t.Helper()
	seq := m.api().state().Daemon.StateSeq
	if seq == nil {
		r.t.Fatalf("%s serves no daemon.stateSeq", m.name())
	}
	return *seq
}

// awaitLaneThrough waits for project's state lane to hold, after the stream sequence after, the
// message of the newest state event m's daemon committed, and records every message it holds there.
func (r *snapshotRun) awaitLaneThrough(tr *snapshotTranscript, project string, after uint64, m snapshotMover) []snapshotLaneMessage {
	r.t.Helper()
	seq := r.stateSeq(m)
	var lane []snapshotLaneMessage
	r.within(time.Minute, fmt.Sprintf("%s's state lane to hold the message of its daemon's state sequence %d", project, seq), func() (string, bool) {
		lane = r.laneMessages(project, after)
		for _, message := range lane {
			if message.Snapshot == nil && message.Seq >= seq {
				return fmt.Sprintf("%d messages", len(lane)), true
			}
		}
		return fmt.Sprintf("%d messages after stream sequence %d", len(lane), after), false
	})
	described := make([]string, len(lane))
	for i, message := range lane {
		described[i] = message.describe()
	}
	tr.block(fmt.Sprintf("%s's state lane while Dispatch was stopped, through its daemon's state sequence %d", project, seq), strings.Join(described, "\n"))
	return lane
}

// snapshotCursor is the part of a project's legion_event_cursors row k6 reads: the sequence the
// cursor stands at, whether it owes a whole read, and when the project's newest whole read began.
type snapshotCursor struct {
	LastSeq     *int64     `json:"last_seq"`
	ReadOwed    bool       `json:"read_owed"`
	ReadStarted *time.Time `json:"last_read_started_at"`
}

// cursor is project's cursor, the zero cursor where Dispatch holds none.
func (r *snapshotRun) cursor(project string) snapshotCursor {
	r.t.Helper()
	var row string
	err := r.disp.pool.QueryRow(r.t.Context(), `select to_jsonb(c)::text from legion_event_cursors c where project = $1`, project).Scan(&row)
	if errors.Is(err, pgx.ErrNoRows) {
		return snapshotCursor{}
	}
	if err != nil {
		r.t.Fatalf("read %s's legion_event_cursors row: %v", project, err)
	}
	var cursor snapshotCursor
	if err := json.Unmarshal([]byte(row), &cursor); err != nil {
		r.t.Fatalf("decode %s's legion_event_cursors row %s: %v", project, row, err)
	}
	return cursor
}

// awaitReadDue waits until snapshotReadDue has passed since project's newest whole read began, as
// its cursor records it, so that the take-over of the Dispatch started next makes the project's
// address read rather than deferring it.
func (r *snapshotRun) awaitReadDue(tr *snapshotTranscript, project string) {
	r.t.Helper()
	began := r.cursor(project).ReadStarted
	if began == nil {
		r.t.Fatalf("Dispatch's cursor of %s names no whole read", project)
	}
	due := began.Add(snapshotReadDue)
	tr.say("%s's newest whole read began at %s; Dispatch starts again at %s or later, more than a minute after it", project,
		began.UTC().Format(time.RFC3339Nano), due.UTC().Format(time.RFC3339Nano))
	time.Sleep(time.Until(due))
}

// awaitAccepted waits for project's state lane to hold, after the stream sequence after, part 0 of
// an answer to a snapshot request, its daemon's acceptance of the request, and answers that part.
func (r *snapshotRun) awaitAccepted(tr *snapshotTranscript, project string, after uint64) snapshotLaneMessage {
	r.t.Helper()
	var accepted snapshotLaneMessage
	var others []string
	next := after
	r.within(snapshotWait, fmt.Sprintf("%s's daemon to accept a snapshot request (part 0) after stream sequence %d", project, after), func() (string, bool) {
		for _, message := range r.laneMessages(project, next) {
			next = message.StreamSeq
			if message.Snapshot == nil {
				continue
			}
			if message.Snapshot.Part == 0 && message.Snapshot.Error == "" {
				accepted = message
				return message.describe(), true
			}
			others = append(others, message.describe())
		}
		return fmt.Sprintf("no part 0; the answers' other messages %v", others), false
	})
	tr.say("%s's daemon accepted the snapshot request of a whole read: %s", project, accepted.describe())
	return accepted
}

// awaitCaughtUp waits for Dispatch's cursor of project to stand at the newest state event m's
// daemon committed with no whole read owed, and for the rows to record key at its last move, and
// records the cursor.
func (r *snapshotRun) awaitCaughtUp(tr *snapshotTranscript, project, key string, m snapshotMover) {
	r.t.Helper()
	seq, last := r.stateSeq(m), strconv.Quote(r.moves[key][len(r.moves[key])-1])
	settled := r.within(snapshotWait, fmt.Sprintf("Dispatch's cursor of %s at its daemon's state sequence %d with no whole read owed, and the rows at %s's last move", project, seq, key), func() (string, bool) {
		cursor, latest := r.cursor(project), snapshotLatest(r.observations(project), key, "phase")
		at := "none"
		if cursor.LastSeq != nil {
			at = strconv.FormatInt(*cursor.LastSeq, 10)
		}
		return fmt.Sprintf("the cursor at %s of %d, a read owed %v; %s's newest phase %s of %s", at, seq, cursor.ReadOwed, key, cmp.Or(latest, "none"), last),
			cursor.LastSeq != nil && *cursor.LastSeq >= seq && !cursor.ReadOwed && latest == last
	})
	tr.say("%s caught up: %s", project, settled)
	r.cursorRow(tr, fmt.Sprintf("Dispatch's cursor of %s once caught up", project), project)
}

// pastCap is how many of project's messages reached Dispatch's waiting cap after mark, as Dispatch
// counts them: the sum of pastCap over the fill lines of project it logged since (snapshotFillLine),
// each naming the messages past the cap that were acknowledged beside the project's runner and
// queued that fill. It records those lines and the lines of the messages past the cap
// (snapshotCrowdedLine), which Dispatch logs once per project and hour.
func (r *snapshotRun) pastCap(tr *snapshotTranscript, mark int, project string) int {
	r.t.Helper()
	count := 0
	for _, line := range r.logExcerpt(tr, mark, snapshotFillLine, project) {
		value, named := line.attrs["pastCap"]
		if !named {
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			r.t.Fatalf("a fill line names pastCap %q: %s", value, line.line)
		}
		count += n
	}
	r.logExcerpt(tr, mark, snapshotCrowdedLine, project)
	return count
}

// compareMoves records key's moves (movesTable) and fails unless the rows record every move its
// daemon made, in order, none missing or repeated.
func (r *snapshotRun) compareMoves(tr *snapshotTranscript, label string, rows []snapshotObservation, key string, from int) {
	r.t.Helper()
	made, stored := r.moves[key], snapshotPhases(rows, key)
	if first := movesTable(tr, label, key, made, stored, from); first >= 0 {
		r.t.Fatalf("%s: from move %d on, the rows record %s's moves %v; its daemon made %v", label, first+1, key, stored[min(first, len(stored)):], made[min(first, len(made)):])
	}
	tr.say("%s: the rows record every one of %s's %d moves in order, none missing or repeated, the run's %d among them (moves %d to %d)",
		label, key, len(made), len(made)-from, from+1, len(made))
}

// movesTable records, move by move, every move of key its daemon made beside the moves the rows
// record, marking those from from on as the run's, and answers the index of the first move where
// the two differ, -1 where they are the same.
func movesTable(tr *snapshotTranscript, label, key string, made, stored []string, from int) int {
	at := func(moves []string, i int) string {
		if i < len(moves) {
			return moves[i]
		}
		return "(none)"
	}
	first := -1
	lines := []string{"move | the daemon made | the rows record"}
	for i := range max(len(made), len(stored)) {
		note := ""
		if i >= from {
			note = " (the run's)"
		}
		if at(made, i) != at(stored, i) {
			note += " DIFFERS"
			if first < 0 {
				first = i
			}
		}
		lines = append(lines, fmt.Sprintf("%d | %s | %s%s", i+1, at(made, i), at(stored, i), note))
	}
	tr.block(fmt.Sprintf("%s: %s's moves as its daemon made them and as the rows record them", label, key), strings.Join(lines, "\n"))
	return first
}

// snapshotPartsHold is a transaction of the driver's on a daemon's store that holds the advisory
// lock the daemon takes on its parts ledger before it counts and publishes the body parts of a
// snapshot answer (store.Store.ReserveStateSnapshotParts): while it is open, the daemon publishes
// part 0 of an answer and the answer's body waits. pool reads, outside that transaction, which
// backends queue behind it, and since is when the wait for one began (awaitQueued).
type snapshotPartsHold struct {
	conn  *pgx.Conn
	tx    pgx.Tx
	pid   int32
	pool  *pgxpool.Pool
	since time.Time
	ended bool
}

// holdParts opens the hold of project's parts ledger on the daemon's store database, which the
// top-level test ends at the latest.
func (r *snapshotRun) holdParts(tr *snapshotTranscript, database, project string) *snapshotPartsHold {
	r.t.Helper()
	// The daemon's DSN can carry pgxpool's keys (pool_max_conns), which pgx.Connect would send to
	// the server as settings it refuses; pgxpool.ParseConfig takes them out.
	config, err := pgxpool.ParseConfig(database)
	if err != nil {
		r.t.Fatalf("parse the store DSN of %s's daemon: %v", project, err)
	}
	conn, err := pgx.ConnectConfig(context.Background(), config.ConnConfig)
	if err != nil {
		r.t.Fatalf("connect to the store of %s's daemon: %v", project, err)
	}
	h := &snapshotPartsHold{conn: conn}
	r.top.Cleanup(func() { _ = h.end() })
	if err := conn.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&h.pid); err != nil {
		r.t.Fatalf("read the hold's backend: %v", err)
	}
	if h.tx, err = conn.Begin(context.Background()); err != nil {
		r.t.Fatalf("open the hold's transaction: %v", err)
	}
	if _, err := h.tx.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('legion.state_snapshot_parts'), hashtext($1::text))`, project); err != nil {
		r.t.Fatalf("take the advisory lock of %s's parts ledger: %v", project, err)
	}
	if h.pool, err = pgxpool.New(context.Background(), database); err != nil {
		r.t.Fatalf("open the store of %s's daemon: %v", project, err)
	}
	r.top.Cleanup(h.pool.Close)
	tr.say("holding the advisory lock of %s's parts ledger (pg_advisory_xact_lock(hashtext('legion.state_snapshot_parts'), hashtext('%s'))) in a transaction of the driver's on its daemon's store, backend %d: the daemon publishes part 0 of an answer and its body waits",
		project, project, h.pid)
	return h
}

// awaitQueued waits for a backend of the daemon's store to queue behind the hold (pg_blocking_pids):
// the daemon counting the body parts of the answer it accepted.
func (h *snapshotPartsHold) awaitQueued(r *snapshotRun, tr *snapshotTranscript) {
	r.t.Helper()
	h.since = time.Now()
	queued := r.within(30*time.Second, "a backend of the daemon's store to queue behind the hold of its parts ledger", func() (string, bool) {
		var queued int
		if err := h.pool.QueryRow(r.t.Context(), `select count(*) from pg_stat_activity where $1::integer = any(pg_blocking_pids(pid))`, h.pid).Scan(&queued); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d backends queued behind backend %d", queued, h.pid), queued > 0
	})
	tr.say("the answer's body waits: %s", queued)
}

// release ends the hold and answers how long it held the parts since awaitQueued began, which k6
// calls once it saw part 0.
func (h *snapshotPartsHold) release(r *snapshotRun) time.Duration {
	r.t.Helper()
	if err := h.end(); err != nil {
		r.t.Fatalf("end the hold of the parts ledger: %v", err)
	}
	return time.Since(h.since)
}

// end rolls the hold's transaction back, which lets the lock go, and closes its connection, once.
func (h *snapshotPartsHold) end() error {
	if h.ended {
		return nil
	}
	h.ended = true
	var err error
	if h.tx != nil {
		err = h.tx.Rollback(context.Background())
	}
	return errors.Join(err, h.conn.Close(context.Background()))
}

// ---- the negative controls ----------------------------------------------------------------------

// snapshotControl prints the line the script reads for check's negative control.
func snapshotControl(check, format string, args ...any) {
	fmt.Printf("CONTROL %s fails as predicted: %s\n", check, fmt.Sprintf(format, args...))
}

// k1Control: k1's first part with Dispatch of the base commit: TESTP's board answers 404
// LEGION_NOT_CONFIGURED and the log holds the line of a message for a project with no setting.
func (r *snapshotRun) k1Control(tr *snapshotTranscript) {
	t := r.t
	d := r.startDispatch("k1-k2", snapshotBuildBase)
	scratchProject(t, d.base, snapshotP, snapshotRepo)
	scratchProject(t, d.base, snapshotQ, snapshotRepo)
	tr.say("Dispatch of the base commit; projects %s and %s, neither naming a daemon", snapshotP, snapshotQ)
	mark := d.mark()
	r.testp = r.localDaemon(snapshotP, 2, r.listeners[snapshotBuildHead], r.proxy.url())
	r.testp.boot()
	issue := r.createIssue(tr, "p1", snapshotP, "Ledger export cadence")
	r.move(tr, r.testp, "admit", issue.Key)
	dropped := r.awaitRecord(tr, mark, snapshotNoSettingLine, snapshotP, "the base build's drop of a state message of TESTP", nil)
	status, body := r.get(tr, "TESTP's board", "/api/v1/projects/TESTP/legion/board")
	if status == http.StatusOK {
		t.Fatalf("the control did not bite: TESTP's board answered 200 on Dispatch of the base commit: %s", body)
	}
	if status != http.StatusNotFound || snapshotErrorCode(body) != snapshotNotConfigured {
		t.Fatalf("TESTP's board answered %d %s; the control predicts 404 %s", status, body, snapshotNotConfigured)
	}
	r.recordRows(tr, "TESTP's rows", snapshotP)
	snapshotControl("k1", "GET /api/v1/projects/TESTP/legion/board answered %d %s, and Dispatch's log holds %q", status, snapshotErrorCode(body), dropped.line)
}

// k2Control: a setting naming the daemon's old port on Dispatch of the base commit, the daemon
// restarted at another port and the same sequence gap forced: the whole read fails at the old port
// and the board does not show the move.
func (r *snapshotRun) k2Control(tr *snapshotTranscript) {
	t := r.t
	r.need("TESTP's daemon and its issue", r.testp != nil && r.issues["p1"].Key != "")
	first := r.issues["p1"].Key
	oldBase := r.testp.d.base
	status, body := r.send(tr, "a setting naming the daemon's port", http.MethodPut, "/api/v1/projects/TESTP/legion/daemon", map[string]string{"state_url": oldBase})
	if status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTP/legion/daemon answered %d %s", status, body)
	}
	r.awaitBoardCard(tr, snapshotP, first, snapshotPhasePlanning, true)
	second := r.createIssue(tr, "p2", snapshotP, "Billing reconciliation sweep")
	r.move(tr, r.testp, "admit", second.Key)
	r.awaitBoardCard(tr, snapshotP, second.Key, snapshotPhasePlanning, true)
	r.testp.stop()
	rebindHeldPorts(r.top, &r.testp.cfg)
	r.testp.boot()
	tr.say("restarted TESTP's daemon at %s; the setting still names %s", r.testp.d.base, oldBase)
	r.disp.halt()
	end := r.laneEnd(snapshotP)
	r.move(tr, r.testp, "hold", second.Key)
	r.drop(tr, snapshotP, second.Key, snapshotPhaseHeld, end)
	mark := r.disp.mark()
	r.disp.begin()
	r.move(tr, r.testp, "hold", first)
	failed := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotP, "the base build's whole read the gap forced", func(attrs map[string]string) bool {
		return attrs["ok"] == "false"
	})
	path := "/api/v1/projects/TESTP/legion/board"
	if testwait.Holds(snapshotQuiet, snapshotWaitPoll, func() bool {
		_, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, path, nil, signedInAsThePerson)
		got, _, _ := snapshotCard(body, first)
		return got == snapshotPhaseHeld
	}) {
		t.Fatalf("the control did not bite: TESTP's board shows %s held after the read at the old port", first)
	}
	_, body = r.get(tr, "TESTP's board after watching it for "+snapshotQuiet.String(), path)
	got, _, _ := snapshotCard(body, first)
	r.recordRows(tr, "TESTP's rows", snapshotP)
	snapshotControl("k2", "the whole read the gap forced failed at the old address %s, which the setting names, while the daemon serves %s (%s); TESTP's board shows %s at %q, not the move to held",
		oldBase, r.testp.d.base, failed.attrs["error"], first, got)
}

// k5Control: k5's first part, TESTR's setting deleted before the Dispatch upgrade, which the base
// daemon has no other source than: the move made while TESTR's daemon is on the base build is
// missing from the rows. What Dispatch of this checkout does with that move's message is recorded
// as its log says it: a whole read no daemon accepts, or the drop of the message.
func (r *snapshotRun) k5Control(tr *snapshotTranscript) {
	t := r.t
	r.k5Base(tr)
	key := r.issues["r1"].Key
	status, body := r.send(tr, "the DELETE of TESTR's setting on Dispatch of the base commit", http.MethodDelete, "/api/v1/projects/TESTR/legion/daemon", nil)
	if status != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/projects/TESTR/legion/daemon answered %d %s", status, body)
	}
	mark := r.disp.mark()
	r.disp.restartAs(snapshotBuildHead)
	r.move(tr, r.hosted, "release", key)
	taken := r.awaitRecord(tr, mark, "", snapshotR, "what Dispatch of this checkout did with the base daemon's message", func(attrs map[string]string) bool {
		return attrs["msg"] == snapshotWholeReadLine || strings.HasSuffix(attrs["msg"], " is dropped")
	})
	if testwait.Holds(snapshotQuiet, snapshotWaitPoll, func() bool {
		return slices.Equal(snapshotPhases(r.observations(snapshotR), key), r.moves[key])
	}) {
		t.Fatalf("the control did not bite: the rows hold every move %v", r.moves[key])
	}
	rows := r.recordRows(tr, "TESTR's rows", snapshotR)
	r.settingRow(tr, snapshotR)
	r.cursorRow(tr, "Dispatch's cursor of TESTR", snapshotR)
	snapshotControl("k5", "the rows hold %s's moves %v, not %v: the move to %s made while TESTR's daemon is on the base build is missing; Dispatch's log: %s",
		key, snapshotPhases(rows, key), r.moves[key], r.moves[key][len(r.moves[key])-1], taken.line)
	r.hosted.stop()
	r.hosted = nil
}

// k6Control: TESTU's steps with Dispatch of the base commit plus a log-only probe and TESTU's
// daemon of the base commit, its address typed because the base reads no project over the bus.
// Each attempt settles the durable and cursor before counting distinct probe messages. More
// than 16 must pass the cap, and that attempt's stored history must be a strict ordered subset
// of its own inputs, with no extra or repeated moves.
func (r *snapshotRun) k6Control(tr *snapshotTranscript) {
	t := r.t
	r.startDispatch("k6", snapshotBuildBase)
	scratchProject(t, r.disp.base, snapshotU, snapshotRepo)
	tr.say("Dispatch of the base commit plus a log-only probe on a database of its own; project %s", snapshotU)
	spec := r.daemonSpec(snapshotU, 2, r.listeners[snapshotBuildBase], r.proxy.url(), r.freePort(), filepath.Join(r.evidence, "daemon-TESTU-base.log"))
	r.hosted = startSnapshotHost(r, "TESTU's daemon of the base commit", spec)
	address := r.hosted.d.base
	tr.say("TESTU's daemon of the base commit serves %s in the base driver's process, its state through the base listener %s", address, spec.Envoy)
	if status, body := r.send(tr, "TESTU's address typed by hand", http.MethodPut, "/api/v1/projects/TESTU/legion/daemon", map[string]string{"state_url": address}); status != http.StatusOK {
		t.Fatalf("PUT /api/v1/projects/TESTU/legion/daemon answered %d %s", status, body)
	}
	r.within(snapshotWait, "TESTU's board to answer 200 from the read of its address", func() (string, bool) {
		status, body := dispatchAnswerWith(t, r.disp.base, http.MethodGet, "/api/v1/projects/TESTU/legion/board", nil, signedInAsThePerson)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
	})
	u := r.createIssue(tr, "u1", snapshotU, "Payout schedule digest").Key
	r.move(tr, r.hosted, "admit", u)
	r.awaitPhases(tr, "TESTU's rows, recorded through its address", snapshotU, u, r.moves[u])

	settle := func(through uint64) {
		t.Helper()
		drained := r.within(snapshotWait, fmt.Sprintf("Dispatch's Legion durable to drain through TESTU's stream sequence %d", through), func() (string, bool) {
			consumer, err := r.admin.PushConsumer(t.Context(), snapshotStream, snapshotIntakeDurable)
			if err != nil {
				return err.Error(), false
			}
			info, err := consumer.Info(t.Context())
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("ack floor at stream sequence %d, %d pending, %d pending acknowledgement", info.AckFloor.Stream, info.NumPending, info.NumAckPending),
				info.AckFloor.Stream >= through && info.NumPending == 0 && info.NumAckPending == 0
		})
		tr.say("the durable %s drained through TESTU's final state-lane stream sequence %d: %s", snapshotIntakeDurable, through, drained)
		r.awaitCaughtUp(tr, snapshotU, u, r.hosted)
	}
	settle(r.laneEnd(snapshotU))
	type probeMessage struct {
		project   string
		streamSeq uint64
	}
	counts := make([]int, 0, snapshotRunsAtMost)
	moves := snapshotStoppedMoves
	for run := 1; ; run++ {
		before := snapshotPhases(r.recordRows(tr, fmt.Sprintf("TESTU's settled rows before run %d", run), snapshotU), u)
		from := len(r.moves[u])
		r.disp.halt()
		end := r.laneEnd(snapshotU)
		r.toggle(tr, r.hosted, u, moves)
		lane := r.awaitLaneThrough(tr, snapshotU, end, r.hosted)
		mark := r.disp.mark()
		r.disp.begin()
		settle(lane[len(lane)-1].StreamSeq)
		distinct := map[probeMessage]struct{}{}
		for _, line := range r.logExcerpt(tr, mark, snapshotControlProbe, snapshotU) {
			seq, err := strconv.ParseUint(line.attrs["streamSeq"], 10, 64)
			if err != nil || seq == 0 {
				t.Fatalf("a control probe names no valid stream sequence: %s", line.line)
			}
			distinct[probeMessage{project: line.attrs["project"], streamSeq: seq}] = struct{}{}
		}
		past := len(distinct)
		counts = append(counts, past)
		tr.say("TESTU's run %d: %d moves while Dispatch was stopped; %d distinct project/streamSeq pairs from the log-only probe after this attempt's log mark", run, moves, past)
		stored := snapshotPhases(r.recordRows(tr, fmt.Sprintf("TESTU's settled rows after run %d", run), snapshotU), u)
		movesTable(tr, fmt.Sprintf("TESTU's complete history after run %d", run), u, r.moves[u], stored, from)
		if past <= snapshotCapMessages {
			if run == snapshotRunsAtMost {
				t.Fatalf("in none of TESTU's %d runs did more than %d distinct messages pass the waiting cap: the runs counted %v", run, snapshotCapMessages, counts)
			}
			moves += snapshotMoreMoves
			continue
		}
		if len(stored) < len(before) || !slices.Equal(stored[:len(before)], before) {
			t.Fatalf("TESTU's run %d changed its settled pre-attempt history: before %v, after %v", run, before, stored)
		}
		made, newlyStored := r.moves[u][from:], stored[len(before):]
		first := movesTable(tr, fmt.Sprintf("TESTU's qualifying run %d alone", run), u, made, newlyStored, 0)
		if first < 0 {
			t.Fatalf("the control did not bite: qualifying run %d stored every one of its own %d moves in order", run, len(made))
		}
		next := 0
		for _, move := range made {
			if next < len(newlyStored) && move == newlyStored[next] {
				next++
			}
		}
		if next != len(newlyStored) || len(newlyStored) >= len(made) {
			t.Fatalf("qualifying run %d did not show only missing moves: made %v, newly stored %v; require an ordered subset with no extra or repeated moves", run, made, newlyStored)
		}
		snapshotControl("k6", "base commit plus a log-only probe; qualifying run %d counted %d distinct TESTU project/streamSeq pairs past the waiting cap (more than %d); after the durable and cursor settled, its new rows hold %d of that attempt's %d ordered moves, missing %d with no extras or repeats, and first differ at attempt move %d",
			run, past, snapshotCapMessages, len(newlyStored), len(made), len(made)-len(newlyStored), first+1)
		break
	}
	r.hosted.stop()
	r.hosted = nil
}

// ---- the daemons --------------------------------------------------------------------------------

// snapshotDaemonSpec is everything a daemon of the run boots on, which the run hands the base
// driver's process as JSON for a daemon it hosts: the project, the address it serves, its state
// directory and store, Dispatch and the bearer it presents there, the listener it publishes
// through, the bus, its admission cap and the file its log goes to.
type snapshotDaemonSpec struct {
	Project       string `json:"project"`
	Port          int    `json:"port"`
	StateDir      string `json:"stateDir"`
	Database      string `json:"database"`
	Dispatch      string `json:"dispatch"`
	DispatchToken string `json:"dispatchToken"`
	Envoy         string `json:"envoy"`
	NATS          string `json:"nats"`
	Cap           int    `json:"cap"`
	Log           string `json:"log"`
}

// daemonSpec is a spec of project's daemon on the run's Dispatch, with a state directory and a
// store of the run's own, serving port.
func (r *snapshotRun) daemonSpec(project string, cap int, envoy, natsURL string, port int, log string) snapshotDaemonSpec {
	return snapshotDaemonSpec{
		Project: project, Port: port, StateDir: shortTempDir(r.top), Database: blockersDatabase(r.top),
		Dispatch: r.disp.base, DispatchToken: scratchAgentToken, Envoy: envoy, NATS: natsURL, Cap: cap, Log: log,
	}
}

// localDaemon is project's daemon of this checkout in this process, on a port held for it.
func (r *snapshotRun) localDaemon(project string, cap int, envoy, natsURL string) *snapshotDaemon {
	spec := r.daemonSpec(project, cap, envoy, natsURL, holdPortOn(r.top, "127.0.0.1"), filepath.Join(r.evidence, "daemon-"+project+".log"))
	return newSnapshotDaemon(r.top, r.t, project+"'s daemon of this checkout", spec)
}

// freePort is a loopback port the run held and let go, for a daemon of another process to bind.
func (r *snapshotRun) freePort() int {
	port := holdPortOn(r.top, "127.0.0.1")
	listener, err := heldListen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		r.t.Fatalf("take the held port %d: %v", port, err)
	}
	_ = listener.Close()
	return port
}

// snapshotDaemon is one daemon in this process: booted through run, on the package's fake runtime,
// with GitHub answered by a stand-in, the workflow's handlers handed over at its boot (apply), and
// its state rows held in its outbox while holdState is set.
type snapshotDaemon struct {
	t, top    *testing.T
	label     string
	cfg       config.Config
	github    string
	log       io.Writer
	rt        *fake.Runtime
	d         *daemon
	mu        sync.Mutex
	apply     func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)
	holdState atomic.Bool
}

// newSnapshotDaemon readies spec's daemon, whose lifetime is top's and whose failures are t's.
func newSnapshotDaemon(top, t *testing.T, label string, spec snapshotDaemonSpec) *snapshotDaemon {
	return &snapshotDaemon{t: t, top: top, label: label, cfg: snapshotDaemonConfig(top, spec), github: blockersGitHub(top),
		log: evidenceFile(top, spec.Log)}
}

// snapshotDaemonConfig is spec's configuration: testConfig's, but on spec's port, state directory
// and store, a Dispatch, a listener and a bus of the run's, and the design gate off, so an
// architect's registration of its design starts the planning. No controller tick runs: the first
// is an hour after the start.
func snapshotDaemonConfig(t *testing.T, spec snapshotDaemonSpec) config.Config {
	t.Helper()
	operatorToken := filepath.Join(t.TempDir(), "operator-token")
	dispatchToken := filepath.Join(t.TempDir(), "dispatch-token")
	for path, value := range map[string]string{operatorToken: testOperatorToken, dispatchToken: spec.DispatchToken} {
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	cfg := config.Config{
		Project:                                 spec.Project,
		Projects:                                map[string]config.Project{spec.Project: {}},
		Port:                                    spec.Port,
		Bind:                                    "127.0.0.1",
		PostgresDSN:                             spec.Database,
		StateDir:                                spec.StateDir,
		Runtime:                                 config.Runtime{Name: "tmux"},
		AdmissionCap:                            spec.Cap,
		ReviewRoundCap:                          config.DefaultReviewRoundCap,
		DaemonURL:                               "http://127.0.0.1:" + strconv.Itoa(spec.Port),
		WorkerStreamPort:                        0,
		WorkerBootTimeout:                       120 * time.Second,
		WorkerBootRegistrationDeadlineIntervals: 3,
		WorkerRPCTimeout:                        5 * time.Second,
		WorkerStopTimeout:                       10 * time.Second,
		TreeStopTimeout:                         60 * time.Second,
		SlowCommandTimeout:                      300 * time.Second,
		ProbeInterval:                           30 * time.Second,
		LaunchFailureLimit:                      3,
		PromptFailureLimit:                      3,
		PromptRetireLimit:                       2,
		OperatorTokenFile:                       operatorToken,
		EnvoyURL:                                spec.Envoy,
		ControllerLaunch:                        config.ControllerLaunchOperator,
		ControllerWakeInterval:                  time.Hour,
		DispatchURL:                             spec.Dispatch,
		DispatchTokenFile:                       dispatchToken,
		NatsURLs:                                []string{spec.NATS},
	}
	cfg.Gates.Design = config.DesignGateOff.Steps()
	return cfg
}

func (s *snapshotDaemon) on(t *testing.T) {
	s.t = t
	if s.d != nil {
		s.d.t = t
	}
}

func (s *snapshotDaemon) name() string { return s.label }
func (s *snapshotDaemon) api() *daemon { return s.d }

// boot starts the daemon on a fresh fake runtime, its address held already (holdPortOn, holdPortAt
// or rebindHeldPorts), as personHandoverRig.boot does, with its JSON log at debug in its file.
func (s *snapshotDaemon) boot() {
	s.t.Helper()
	s.rt = fake.NewRuntime()
	// A pods runtime provisions each claim's workspace itself, so the daemon clones nothing.
	s.rt.InPod = true
	o := fakeRuntime(s.rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = s.github
	o.controllerFirstWake = time.Hour
	o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		s.mu.Lock()
		s.apply = apply
		s.mu.Unlock()
	}
	o.holdOutbox = func(row record.OutboxRow) bool {
		return s.holdState.Load() && record.LaneOf(row.Kind) == record.LaneState
	}
	s.d = startDaemonLoggingFor(s.top, s.t, s.cfg, o, slog.New(slog.NewJSONHandler(s.log, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

func (s *snapshotDaemon) stop() {
	s.t.Helper()
	s.d.stop()
}

// admitToPlanning hands key, a root a session labelled, to Legion as the person's todo, waits for
// its admission and its architect's launch, registers that launch's session, and has the architect
// register key's primary document as its design, which with the gate off starts its planning.
func (s *snapshotDaemon) admitToPlanning(key, artifact string) {
	t := s.t
	t.Helper()
	setDispatchStatus(t, s.cfg.DispatchURL, key, "todo")
	settled(t, s.d, "admit "+key+" into a slot", func(state api.State) bool { return slices.Contains(state.Admission.Active, key) })
	architect := snapshotToken(t, s.cfg.Project, key, claim.RoleArchitect)
	testwait.Eventually(t, "the daemon to launch the architect of "+key, func() bool {
		return slices.ContainsFunc(s.rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect
		})
	})
	session, secret := registerLaunch(t, s.d, lastLaunch(t, s.rt, architect))
	awaitDispatchStatus(t, s.cfg.DispatchURL, key, "in_progress")
	grant := sessionGrants(t, s.d, session, secret, key)
	if status, answer := s.d.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: key, ArtifactID: artifact, Version: 1,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect's design-gate registration on %s = %d; body %s", key, status, answer)
	}
	settled(t, s.d, "start the planning of "+key, func(state api.State) bool { return state.Issues[key].Phase == phase.Planning })
}

// hold fails key's planner, as its machine fails a claim whose budgets ran out: the daemon applies
// the claim's failure (intake.ClaimFailed, under the supervisor's source), which holds key.
func (s *snapshotDaemon) hold(key string) {
	t := s.t
	t.Helper()
	planner := snapshotToken(t, s.cfg.Project, key, claim.RolePlanner)
	s.applyFact(terminalSource, fmt.Sprintf("supervise:%s:rig-%s:failed", planner, rand.Text()), intake.ClaimFailed{
		Issue: key, Role: claim.RolePlanner, Reason: "the planner's process died, and its budget of launches is spent", Cause: supervise.CauseDied,
	})
	settled(t, s.d, "hold "+key, func(state api.State) bool { return state.Issues[key].Phase == phase.Held })
}

// release is the operator's retry of key's planner (`legion claims retry`, intake.RestartPhase),
// which gives the held issue its phase back.
func (s *snapshotDaemon) release(key string) {
	t := s.t
	t.Helper()
	planner := snapshotToken(t, s.cfg.Project, key, claim.RolePlanner)
	s.applyFact("api", "api:claims/retry:"+rand.Text(), intake.RestartPhase{Issue: key, Role: claim.RolePlanner, Claim: planner})
	settled(t, s.d, "give "+key+" its planning back", func(state api.State) bool { return state.Issues[key].Phase == phase.Planning })
}

// applyFact applies fact with the daemon's own handlers under eventID, as its machines and its API
// apply one, and fails on a refusal.
func (s *snapshotDaemon) applyFact(source, eventID string, fact intake.Fact) {
	t := s.t
	t.Helper()
	s.mu.Lock()
	apply := s.apply
	s.mu.Unlock()
	if apply == nil {
		t.Fatalf("the daemon handed over no handlers at its boot")
	}
	result, err := apply(t.Context(), source, eventID, fact)
	if err != nil {
		t.Fatalf("apply %T %s: %v", fact, eventID, err)
	}
	if result.Refusal != nil {
		t.Fatalf("apply %T %s: refused %+v", fact, eventID, *result.Refusal)
	}
}

// snapshotToken is role's claim token on key in project.
func snapshotToken(t *testing.T, project, key string, role claim.Role) claim.Token {
	t.Helper()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", project, err)
	}
	claimed, err := claim.NewToken(token, key, role)
	if err != nil {
		t.Fatalf("the %s claim token of %s: %v", role, key, err)
	}
	return claimed
}

// ---- the daemon of the base commit, in the base driver's process --------------------------------

// snapshotHosted is a daemon the base driver's process hosts (hostSnapshotDaemon): this driver writes
// one command a line to its standard input and reads its replies, each a line of its standard
// output marked snapshotHostReplyMark; everything else it prints goes to its log. d reads its
// daemon's API.
type snapshotHosted struct {
	t       *testing.T
	label   string
	d       *daemon
	stdin   io.WriteCloser
	replies chan string
	exited  chan struct{}
	output  *syncBuffer
}

// startSnapshotHost starts the base driver as the host of spec's daemon and waits for its boot.
func startSnapshotHost(r *snapshotRun, label string, spec snapshotDaemonSpec) *snapshotHosted {
	t := r.t
	t.Helper()
	encoded, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(r.programs[snapshotBaseDriverEnv], "-test.run", "^TestLegionStateSnapshotLive$", "-test.count=1", "-test.timeout=90m")
	command.Dir = r.top.TempDir()
	command.Env = append(os.Environ(), snapshotHostEnv+"="+string(encoded))
	h := &snapshotHosted{t: t, label: label, replies: make(chan string, 4), exited: make(chan struct{}), output: &syncBuffer{}}
	file := evidenceFile(r.top, filepath.Join(r.evidence, "host-"+spec.Project+"-base.log"))
	logged := io.MultiWriter(file, h.output)
	command.Stderr = logged
	if h.stdin, err = command.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatalf("start the base driver as the host of %s: %v", label, err)
	}
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		lines := bufio.NewScanner(stdout)
		lines.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for lines.Scan() {
			line := lines.Text()
			fmt.Fprintln(logged, line)
			if reply, ok := strings.CutPrefix(line, snapshotHostReplyMark); ok {
				h.replies <- reply
			}
		}
	}()
	go func() {
		<-scanned
		_ = command.Wait()
		close(h.exited)
	}()
	r.top.Cleanup(func() {
		_ = h.stdin.Close()
		select {
		case <-h.exited:
		case <-time.After(snapshotTeardownBudget):
			_ = command.Process.Kill()
			<-h.exited
		}
	})
	ready := h.await("its daemon's boot")
	base, ok := strings.CutPrefix(ready, "ready ")
	if !ok {
		t.Fatalf("the host of %s answered %q to its boot", label, ready)
	}
	h.d = &daemon{t: t, cfg: snapshotDaemonConfig(r.top, spec), base: base, client: &http.Client{Timeout: 10 * time.Second}}
	return h
}

func (h *snapshotHosted) on(t *testing.T) {
	h.t = t
	if h.d != nil {
		h.d.t = t
	}
}

func (h *snapshotHosted) name() string { return h.label }
func (h *snapshotHosted) api() *daemon { return h.d }

// await reads the host's next reply, failing with the host's output where it ended or gave none.
func (h *snapshotHosted) await(what string) string {
	h.t.Helper()
	select {
	case reply := <-h.replies:
		if strings.HasPrefix(reply, "fail") {
			h.t.Fatalf("the host of %s failed %s: %s\n%s", h.label, what, reply, h.output.String())
		}
		return reply
	case <-h.exited:
		h.t.Fatalf("the host of %s ended before %s:\n%s", h.label, what, h.output.String())
	case <-time.After(snapshotHostCallBound):
		h.t.Fatalf("the host of %s answered nothing for %s to %s:\n%s", h.label, snapshotHostCallBound, what, h.output.String())
	}
	return ""
}

// call sends one command and reads its reply.
func (h *snapshotHosted) call(words ...string) string {
	h.t.Helper()
	if _, err := fmt.Fprintln(h.stdin, strings.Join(words, " ")); err != nil {
		h.t.Fatalf("send %v to the host of %s: %v\n%s", words, h.label, err, h.output.String())
	}
	return h.await(strings.Join(words, " "))
}

func (h *snapshotHosted) admitToPlanning(key, artifact string) { h.call("admit", key, artifact) }
func (h *snapshotHosted) hold(key string)                      { h.call("hold", key) }
func (h *snapshotHosted) release(key string)                   { h.call("release", key) }

// stop stops the hosted daemon and waits for the host to end.
func (h *snapshotHosted) stop() {
	h.t.Helper()
	h.call("stop")
	select {
	case <-h.exited:
	case <-time.After(snapshotTeardownBudget):
		h.t.Fatalf("the host of %s did not end after its daemon stopped:\n%s", h.label, h.output.String())
	}
}

// hostSnapshotDaemon is the base driver's process as the host of the daemon encoded names: it
// boots that daemon, the base commit's own, says `ready <address>`, and then makes each command of
// its standard input, a line each, replying to each: `admit <key> <artifact>`, `hold <key>`,
// `release <key>` and `stop`, the last of which stops the daemon and ends the host.
func hostSnapshotDaemon(t *testing.T, encoded string) {
	var spec snapshotDaemonSpec
	if err := json.Unmarshal([]byte(encoded), &spec); err != nil {
		t.Fatalf("decode %s: %v", snapshotHostEnv, err)
	}
	reply := func(format string, args ...any) { fmt.Printf(snapshotHostReplyMark+format+"\n", args...) }
	s := newSnapshotDaemon(t, t, spec.Project+"'s daemon", spec)
	holdPortAt(t, "127.0.0.1", spec.Port)
	s.boot()
	reply("ready %s", s.d.base)
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		words := strings.Fields(lines.Text())
		switch {
		case len(words) == 3 && words[0] == "admit":
			s.admitToPlanning(words[1], words[2])
		case len(words) == 2 && words[0] == "hold":
			s.hold(words[1])
		case len(words) == 2 && words[0] == "release":
			s.release(words[1])
		case len(words) == 1 && words[0] == "stop":
			s.stop()
			reply("ok stopped")
			return
		default:
			reply("fail no command %q", lines.Text())
			t.Fatalf("no command %q", lines.Text())
		}
		reply("ok %s %s", words[1], s.d.state().Issues[words[1]].Phase)
	}
}

// ---- the proxy and the listeners ----------------------------------------------------------------

// snapshotProxy is a TCP proxy to the run's nats-server, which every daemon's NATS connection goes
// through. Cut, it closes each connection it carries and every one it accepts, as a network that
// no longer reaches the server does; the daemon's client reconnects once it carries them again.
type snapshotProxy struct {
	listener net.Listener
	target   string
	mu       sync.Mutex
	cutOff   bool
	links    map[net.Conn]struct{}
}

func startSnapshotProxy(t *testing.T, natsURL string) *snapshotProxy {
	t.Helper()
	target := strings.TrimPrefix(natsURL, "nats://")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the NATS proxy: %v", err)
	}
	p := &snapshotProxy{listener: listener, target: target, links: map[net.Conn]struct{}{}}
	go p.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		p.cut(true)
	})
	return p
}

func (p *snapshotProxy) url() string { return "nats://" + p.listener.Addr().String() }

func (p *snapshotProxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		cut := p.cutOff
		p.mu.Unlock()
		if cut {
			_ = client.Close()
			continue
		}
		server, err := net.DialTimeout("tcp", p.target, 5*time.Second)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.mu.Lock()
		p.links[client], p.links[server] = struct{}{}, struct{}{}
		p.mu.Unlock()
		pipe := func(to, from net.Conn) {
			_, _ = io.Copy(to, from)
			_ = to.Close()
			_ = from.Close()
			p.mu.Lock()
			delete(p.links, to)
			delete(p.links, from)
			p.mu.Unlock()
		}
		go pipe(server, client)
		go pipe(client, server)
	}
}

// cut makes the proxy refuse (true) or carry (false) connections, closing every one it carries
// when it refuses.
func (p *snapshotProxy) cut(refuse bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cutOff = refuse
	if !refuse {
		return
	}
	for link := range p.links {
		_ = link.Close()
	}
	clear(p.links)
}

// startSnapshotListener runs the listener binary on natsURL as machine, serving on a loopback port
// held for it (ENVOY_LISTEN_FD), its output in log, and answers its URL once /healthz answers
// healthy. Its environment is its own: nothing of this pod's Envoy or Dispatch settings reaches it.
func startSnapshotListener(t *testing.T, binary, natsURL, machine, log string) string {
	t.Helper()
	held, port := heldSocket(t)
	command := exec.Command(binary)
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machine, "NATS_URLS=" + natsURL,
	}
	command.ExtraFiles = []*os.File{held}
	file := evidenceFile(t, log)
	command.Stdout, command.Stderr = file, file
	startSessionsProcess(t, "the Envoy listener "+machine, command)
	_ = held.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	sessionsAwait(t, "the Envoy listener "+machine+" to answer /healthz healthy", 90*time.Second, func() bool {
		response, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	})
	return base
}
