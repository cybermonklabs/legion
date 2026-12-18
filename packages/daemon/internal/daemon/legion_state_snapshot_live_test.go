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
// that address and records the next move (rollback). The driver is this file, which holds the run
// and its transcript, and the files beside it that the script's driver_files names, one
// legion_state_snapshot_<subject>_live_test.go for each subject: dispatch (Dispatch, its log and its
// rows), lane (the moves and the state lane), checks (k1, k2, k5, rollback and earlierDispatch), k6,
// controls (the negative controls) and daemons (the daemons, the proxy and the listeners).
//
// What runs is real but the agents. The script builds every program before this driver runs, one
// build at a time, and names each one here: envoy-dispatch and the Envoy listener of this checkout
// and of the base commit, and the base commit's own build of this driver (its files laid over a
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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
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
