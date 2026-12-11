//go:build e2e

// The live proof that a phase task held behind another claim's turn for more than ten minutes is
// told to its issue's architect once, and a shorter hold to nobody, driven against real Oh My Pi
// panes under the real daemon, each working a real jj workspace. scripts/e2e/long-hold-told.sh
// builds this driver with `-tags e2e` and owns the nats-server and the PostgreSQL it runs against.
//
// The daemon, the panes, their workspaces and the adoption are those adoption_delivery_live_test.go
// describes, through the harness the proofs share (adoptionProof, live_agent_proof_test.go): the
// whole daemon, run through startDaemonLogging over the live-proof fixture; each worker a real
// `omp --mode rpc` under the real `legion worker-shim`, started by localruntime_live_test.go with
// this checkout's two plugins in an Oh My Pi profile of the run's own; the roles of each issue
// sharing a jj workspace of a clone the driver makes; and each phase task's adoption made by the
// pane's own shim over its worker stream (localRuntime.adoptWithin). Each pane's operator overlay
// sets `retry.enabled: false`, so the host walks no fallback chain.
//
// A phase task waits for another claim of its issue while a turn of that claim runs (supervise's
// sendPending, adoptionHeldByTurn), and the daemon times that hold from the first decision that
// holds the task. Once the hold has lasted more than ten minutes, the next decision that holds the
// task writes one Warn line naming the held claim, its task, the claim in the turn and what holds
// it, and has the issue's architect told one `worker-stalled` notice whose reason names the held
// claim, its task and the claim in the turn (supervise's heldBehindIssue, the daemon's
// issueHoldReached and issueHoldReason), once for the hold however long it then lasts. The
// daemon's clock is the real one, and worker_background_hours is the configuration's default, four
// hours, so the notice of a turn that holds a task past that bound (supervise's
// adoptionHeldByTurn) cannot come. The two checks each drive an issue of their own in testing and
// are each a subtest of their own, so a check that fails ends that check alone and the next one
// runs (step). In each, the issue's implementer answers a warm-up task and then runs the
// operator's task, whose request its stand-in keeps open; the tester's launch is held at its start
// until that turn runs (localRuntime.gate), so the tester reports ready while the turn runs, and
// the phase task its seed left pending is held: the daemon writes the hold record, naming the
// tester (`claim`) and the implementer (`inTurn`), at each decision that holds the task, which
// each of the local runtime's observations of the tester makes (localObserveInterval).
//
//   - short-hold-quiet: the stand-in keeps the request open for three minutes by the clock from
//     the first hold record, while the check reads every 15 s that the request is still open and
//     the implementer working, that the tester's task is still pending, unprompted and unadopted,
//     and that the daemon has written no Warn line of the hold and told the architect nothing of
//     it. The stand-in then completes the request, the tester's task is adopted and prompted at
//     the next sweep, and nothing of the hold has been told.
//   - long-hold-told: the same watch runs until ten minutes have passed since the first hold
//     record. The daemon then writes one Warn line, with `claim` the tester's, `holder` the
//     implementer's and `heldBy` `turn`, and the architect is told one notice naming the tester,
//     its task and the implementer, while the implementer's turn still runs: its request open at
//     the stand-in, the claim working and no end of the turn in the store. Two more decisions that
//     hold the task later, the same one line and one notice stand and the task is still held; the
//     stand-in then completes the request, the tester's task is sent at the next sweep, and the
//     counts stay at one.
//
// A request the stand-in keeps open is a valid Anthropic stream (keepAnthropicStream):
// message_start, then a ping every 15 s, until the check ends the turn with the rest of a message.
// The pinned Oh My Pi gives up a stream that writes nothing for about 300 s, and with the pings it
// keeps the one request open with no retry (scripts/e2e/docs/long-hold-told.md records that
// measurement and its command); no PI_STREAM_FIRST_EVENT_TIMEOUT_MS is set. Each read a check makes
// while it relies on that stream reads that the request is still open at the stand-in and the
// claim still working (streamOpen).
//
// What the daemon holds when it boots is what adoptionProof's seed says: two issues, each holding
// its tree's admission slot, which the fixture's admission cap of four covers, and each claim
// mid-launch with a task pending: each tester its phase's task, each implementer a warm-up task of
// no phase.
package daemon

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The model stand-ins, by the provider name each is given in the run's models.yml: one per claim,
// so the endpoint a request reached says which pane sent it.
const (
	// longHoldShortProvider and longHoldLongProvider are the two checks' implementers', whose
	// requests their stand-ins keep open.
	longHoldShortProvider = "shorthold"
	longHoldLongProvider  = "longhold"
	// longHoldShortTesterProvider and longHoldLongTesterProvider are the two checks' testers',
	// whose phase tasks wait.
	longHoldShortTesterProvider = "shorttester"
	longHoldLongTesterProvider  = "longtester"
)

// longHoldBootTimeout is the proof's worker_boot_timeout_seconds. The long-hold-told tester's
// launch is held at its start until short-hold-quiet has ended and the long check has the
// implementer in a turn, and a launch whose shim has not said hello within the boot timeout is
// retired as one that failed; that wait fits inside this bound with room.
const longHoldBootTimeout = 20 * time.Minute

// longHoldBackground is the proof's worker_background_hours: the configuration's default
// (internal/config), where the fixture leaves it zero. A turn that holds a phase task past it is
// told to the architect in a notice of its own (supervise's adoptionHeldByTurn), which no hold of
// this proof comes near.
const longHoldBackground = 4 * time.Hour

// longHoldTold is how long a hold lasts before the daemon tells the issue's architect of it
// (supervise's issueHoldTold), and longHoldShort how long short-hold-quiet keeps its hold, well
// inside it.
const (
	longHoldTold  = 10 * time.Minute
	longHoldShort = 3 * time.Minute
)

// longHoldWatch is how often a check's watch over a hold reads it (holdUntil): the stand-in's ping
// interval.
const longHoldWatch = standinPingInterval

// longHoldNoticeWithin bounds the wait for the architect's notice from the Warn line: the decision
// that writes the line has the notice's row written, the commit of that row wakes its outbox lane,
// and the outbox's sweep every outboxLease wakes the lane where that wake is lost, so the notice is
// published within outboxLease of the line, with room for a loaded runner.
const longHoldNoticeWithin = outboxLease + adoptionNextSweep

// The daemon's own line and the words of its notice the checks read, beside adoptionHeldMessage.
const (
	// longHoldToldMessage is the Warn line of a hold past longHoldTold (supervise's
	// heldBehindIssue), with `claim` the held claim's, `delivery` its task's, `holder` the claim in
	// the turn and `heldBy` what holds it.
	longHoldToldMessage = "supervise: a phase task has waited more than 10 minutes behind another claim of its issue in a turn; the issue's architect is told"
	// longHoldReason is the clause of a hold's notice (the daemon's issueHoldReason) that tells it
	// from every other `worker-stalled` notice an architect is told.
	longHoldReason = "behind another claim of its issue in a turn"
)

// longHoldToldLive is one run of the proof: the run every adoption proof is (adoptionProof), the
// two checks' issues, and the file each tester's launch waits for.
type longHoldToldLive struct {
	adoptionProof
	// short and long are the two checks' issues.
	short, long string
	// gates is the file each tester's launch waits for (localRuntime.gate), by the tester's claim.
	gates map[claim.Token]string
}

// TestALongHoldTellsTheArchitectOnceLive drives the two checks in turn: a phase task held three
// minutes behind another claim's running turn tells nobody, and one held more than ten minutes
// tells the issue's architect once, in one Warn line and one notice, however many decisions hold
// it after.
func TestALongHoldTellsTheArchitectOnceLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
	fixtureenv.Live(t)
	r := newLongHoldToldLive(t)
	r.step("short-hold-quiet", r.shortHoldQuiet)
	r.step("long-hold-told", r.longHoldTold)
}

// newLongHoldToldLive readies everything a pane needs before the daemon boots: the `legion` binary
// and the two plugins built from this checkout, an Oh My Pi profile of the run's own routed to a
// stand-in per claim, a clone and a workspace per issue, the two issues seeded with their claims
// mid-launch, the API port held for the run, and the daemon booted over the local runtime with
// the proof's own boot timeout and the configuration's worker_background_hours.
func newLongHoldToldLive(t *testing.T) *longHoldToldLive {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/long-hold-told.sh requires it", liveOmpPathEnv)
	}
	proof := newLiveProof(t, "scripts/e2e/long-hold-told.sh")
	proof.cfg.WorkerBootTimeout = longHoldBootTimeout
	proof.cfg.WorkerBackground = longHoldBackground
	r := &longHoldToldLive{
		adoptionProof: newAdoptionProof(t, proof, omp),
		short:         proof.cfg.Project + "-1", long: proof.cfg.Project + "-2",
		gates: map[claim.Token]string{},
	}
	r.claims = []adoptionClaim{
		{issue: r.short, role: claim.RoleImplementer, provider: longHoldShortProvider, marker: "WARM-SHORT-" + randomSuffix(t)},
		{issue: r.short, role: claim.RoleTester, phase: phase.Testing, provider: longHoldShortTesterProvider, marker: "TESTED-SHORT-" + randomSuffix(t)},
		{issue: r.long, role: claim.RoleImplementer, provider: longHoldLongProvider, marker: "WARM-LONG-" + randomSuffix(t)},
		{issue: r.long, role: claim.RoleTester, phase: phase.Testing, provider: longHoldLongTesterProvider, marker: "TESTED-LONG-" + randomSuffix(t)},
	}
	for i, seeded := range r.claims {
		r.claims[i].task = "Say the word " + seeded.marker + " and nothing else."
	}
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.note("Oh My Pi %s at %s, the build %s names", strings.TrimSpace(string(version)), omp, liveOmpPathEnv)
	r.note("admission_cap %d, the fixture's, which covers the two issues the proof seeds; worker_boot_timeout_seconds %s; "+
		"worker_background_hours %s, the configuration's default; the daemon's clock is the real one",
		r.cfg.AdmissionCap, r.cfg.WorkerBootTimeout, r.cfg.WorkerBackground)

	root := proofCheckoutRoot(t)
	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	r.home = filepath.Join(work, "omp-home")
	r.profile = "legion-long-hold-told-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, r.home, r.profile, omp)
	for _, seeded := range r.claims {
		r.stands[r.token(seeded.issue, seeded.role)] = newAdoptionStandin(t, seeded.provider)
	}
	r.writeOmpProfile()
	overlays := r.writeOverlays(work)

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, r.home, r.profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	r.rt.overlays = func(token claim.Token) []string { return overlays[token] }
	// The adoption's bound is the one the tmux runtime takes (slow_command_timeout_seconds).
	r.rt.adoptWithin = r.cfg.SlowCommandTimeout
	for _, held := range []string{r.short, r.long} {
		r.gates[r.token(held, claim.RoleTester)] = filepath.Join(work, strings.ToLower(held)+"-tester-launch-gate")
	}
	r.rt.gate = func(token claim.Token) string { return r.gates[token] }

	r.makeWorkspaces(work, r.short, r.long)
	r.seed()
	r.apiSocket = takeHeldSocket(t, net.JoinHostPort(r.cfg.Bind, strconv.Itoa(r.cfg.Port)))
	r.daemon = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	return r
}

// seed records the two issues through adoptionProof's seed, each in testing, with its tester
// mid-launch holding that phase's task, its launch held at its start, and its implementer
// mid-launch holding a warm-up task of no phase.
func (r *longHoldToldLive) seed() {
	r.t.Helper()
	r.seedIssues([]record.Issue{
		{Key: r.short, Title: "the issue whose tester's phase task waits three minutes behind the implementer's turn, which nobody is told of", Phase: phase.Testing},
		{Key: r.long, Title: "the issue whose tester's phase task waits more than ten minutes behind the implementer's turn, which its architect is told of once", Phase: phase.Testing},
	})
	r.note("seeded %s and %s in %s, each with its tester mid-launch holding that phase's task, its launch held at its start, and its implementer "+
		"mid-launch holding a warm-up task of no phase", r.short, r.long, phase.Testing)
}

// ---- the checks --------------------------------------------------------------------------------

// shortHoldQuiet is a hold well inside the bound: the tester's task is held behind the
// implementer's running turn for three minutes by the clock from the first hold record, and the
// daemon tells nobody of it, before the turn ends or after, while the task goes at the next sweep
// once the turn ends.
func (r *longHoldToldLive) shortHoldQuiet() {
	implementer, tester := r.token(r.short, claim.RoleImplementer), r.token(r.short, claim.RoleTester)
	began, first, pending, from := r.heldInTurn(r.short, "SHORT-")
	r.holdUntil(r.short, pending, from, first, longHoldShort)
	r.streamOpen(r.short, 0, fmt.Sprintf("the end of the hold, %s after the first hold record", longHoldShort))
	r.turnRuns(implementer, began)
	r.note("%s after the first hold record %s's turn still runs, with no end of it in the store, and the daemon has written no %q for %s and told its architect nothing of the hold",
		longHoldShort, implementer, longHoldToldMessage, r.short)

	ended := r.daemon.count()
	completed := time.Now()
	r.stands[implementer].endStream()
	adopted, prompted := r.sentAfter("sent-after-end", r.short, ended, completed, "its turn's end did not let it go")
	time.Sleep(liveSettle)
	r.untold(r.short, "the tester's task sent")
	r.note("the stand-in completed the request; %s's task %s was adopted %s and prompted %s after that, at the next sweep, and %s later still nothing of the hold has been told",
		tester, pending.ID, adopted.Round(time.Millisecond), prompted.Round(time.Millisecond), liveSettle)
}

// longHoldTold is a hold past the bound: the tester's task is held behind the implementer's running
// turn until more than ten minutes have passed since the first hold record, and the daemon then
// writes one Warn line and tells the architect one notice, each naming both claims, while the turn
// still runs; two more decisions that hold the task add neither, the turn's end lets the task go
// at the next sweep, and the counts stay at one.
func (r *longHoldToldLive) longHoldTold() {
	implementer, tester := r.token(r.long, claim.RoleImplementer), r.token(r.long, claim.RoleTester)
	began, first, pending, from := r.heldInTurn(r.long, "LONG-")
	r.holdUntil(r.long, pending, from, first, longHoldTold)

	// The first decision that holds the task once the hold has lasted longer than the bound writes
	// the line, and the local runtime observes the tester every two seconds.
	var told *loggedRecord
	if !within(time.Until(first.at.Add(longHoldTold+adoptionNextSweep)), func() bool {
		if lines := r.toldLines(r.long); len(lines) > 0 {
			told = &lines[0]
		}
		return told != nil
	}) {
		r.fails("warn", "the daemon wrote no %q for %s within %s of the hold passing %s, which it times from the first hold record at %s",
			longHoldToldMessage, r.long, adoptionNextSweep, longHoldTold, first.at.Format(time.RFC3339Nano))
	}
	if told.Attrs["claim"] != string(tester) || told.Attrs["holder"] != string(implementer) || told.Attrs["heldBy"] != "turn" ||
		told.Attrs["delivery"] != pending.ID {
		r.fails("warn", "the daemon's %q names %v, want claim %s, holder %s, heldBy turn and delivery %s",
			longHoldToldMessage, told.Attrs, tester, implementer, pending.ID)
	}
	if waited := told.at.Sub(first.at); waited <= longHoldTold {
		r.fails("early-told", "the daemon wrote %q %s after the first hold record, want it once the hold has lasted more than %s",
			longHoldToldMessage, waited.Round(time.Millisecond), longHoldTold)
	}
	r.note("%s after the first hold record the daemon wrote %q, %v", told.at.Sub(first.at).Round(time.Millisecond), told.Message, told.Attrs)

	var notices []listenerPublish
	if !within(longHoldNoticeWithin, func() bool {
		notices = r.holdNotices(r.long)
		return len(notices) > 0
	}) {
		r.fails("notice", "%s's architect was told no worker-stalled notice of the hold within %s of the daemon's %q", r.long, longHoldNoticeWithin, longHoldToldMessage)
	}
	task := fmt.Sprintf("its %s task %s", phase.Testing, pending.ID)
	if reason := notices[0].Payload; !strings.Contains(reason, string(tester)) || !strings.Contains(reason, task) ||
		!strings.Contains(reason, string(implementer)+" is in a turn") {
		r.fails("notice", "%s's architect was told %q, want a notice naming the held claim %s, %s and the claim in the turn %s", r.long, reason, tester, task, implementer)
	}
	r.toldOnce(r.long, "the read past the bound")
	r.streamOpen(r.long, 0, "the read of the Warn line and the notice")
	r.turnRuns(implementer, began)
	r.stillPending("sent-in-turn", r.long, pending, from)
	r.note("%s's architect was told once: %q; at that read %s's turn still runs, with no end of it in the store since its start at %s, and %s's task %s is still pending, unprompted and unadopted",
		r.long, notices[0].Payload, implementer, began.Format(time.RFC3339Nano), tester, pending.ID)

	swept := time.Now()
	var holds []loggedRecord
	if !within(2*adoptionNextSweep, func() bool {
		holds = r.logs(func(record loggedRecord) bool { return holdOf(tester, implementer)(record) && record.at.After(swept) })
		return len(holds) >= 2
	}) {
		r.fails("hold-stands", "the daemon wrote %d hold records of %s behind %s in the %s after the read, want at least two more decisions that hold the task",
			len(holds), tester, implementer, 2*adoptionNextSweep)
	}
	r.toldOnce(r.long, "two more decisions that held the task")
	r.stillPending("sent-in-turn", r.long, pending, from)
	r.streamOpen(r.long, 0, "two more decisions that held the task")
	r.note("the daemon held %s's task at %d more decisions after the read, and still one %q and one notice of the hold stand", tester, len(holds), longHoldToldMessage)

	ended := r.daemon.count()
	completed := time.Now()
	r.stands[implementer].endStream()
	adopted, prompted := r.sentAfter("sent-after-end", r.long, ended, completed, "its turn's end did not let it go")
	time.Sleep(liveSettle)
	r.toldOnce(r.long, "the tester's task sent")
	r.note("the stand-in completed the request; %s's task %s was adopted %s and prompted %s after that, at the next sweep, and %s later one %q and one notice of the hold still stand",
		tester, pending.ID, adopted.Round(time.Millisecond), prompted.Round(time.Millisecond), liveSettle, longHoldToldMessage)
}

// ---- the reads the checks share ----------------------------------------------------------------

// heldInTurn has the implementer of issue answer its warm-up task and then run the operator's task
// asking for a word that opens with word, whose request its stand-in keeps open (streamTurn); it
// then lets the tester's launch go and waits for the tester's phase task to be held behind that
// turn (heldBehind). It answers the turn's start as the store dates it, the first hold record, the
// tester's pending task, and the mark of the daemon's log taken before the tester's launch went.
// The daemon times the hold from the decision that wrote that record (supervise's
// heldBehindIssue), so each check's clock runs from the record's moment.
func (r *longHoldToldLive) heldInTurn(issue, word string) (time.Time, loggedRecord, api.DeliveryView, int) {
	t := r.t
	t.Helper()
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	stand := r.stands[implementer]
	r.warmUp(issue)
	marker := word + randomSuffix(t)
	stand.streamTurn(marker)
	r.deliver(implementer, marker)
	var began time.Time
	r.await(string(implementer)+"'s turn to run with its request kept open at its stand-in", 2*time.Minute, func() bool {
		var open bool
		began, open = r.storedTurn(implementer)
		return open && stand.openStreams() > 0 && r.claim(implementer).State == string(supervise.StateWorking)
	})
	from := r.daemon.count()
	pending := r.heldBehind("sent-in-turn", issue)
	first := r.daemon.firstAfter(from, holdOf(tester, implementer))
	r.note("%s is in a turn the store dates %s, whose request its stand-in keeps open; the first hold record of %s's task behind it was written at %s",
		implementer, began.Format(time.RFC3339Nano), tester, first.at.Format(time.RFC3339Nano))
	return began, *first, pending, from
}

// holdUntil watches the hold of issue's tester behind the implementer's turn from first, the first
// hold record, until span has passed since it, reading every longHoldWatch what a hold must be
// before it has lasted longHoldTold: the implementer still working on the one request its
// stand-in keeps open (stream-open), the tester's task still pending, unprompted and unadopted
// since the mark from (sent-in-turn), and nothing of the hold told (early-told). A Warn line is
// early by its own moment, within longHoldTold of the first hold record; a notice carries no
// moment, so it counts only at a read that ended within that bound, where any notice is early.
func (r *longHoldToldLive) holdUntil(issue string, pending api.DeliveryView, from int, first loggedRecord, span time.Duration) {
	r.t.Helper()
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	stand := r.stands[implementer]
	reads := 0
	for {
		held := time.Since(first.at)
		if stand.openStreams() != 1 || stand.streamedTurns() != 1 || r.claim(implementer).State != string(supervise.StateWorking) {
			r.streamOpen(issue, 0, fmt.Sprintf("the watch of the hold, %s after the first hold record", held.Round(time.Second)))
		}
		r.stillPending("sent-in-turn", issue, pending, from)
		var early []loggedRecord
		for _, line := range r.toldLines(issue) {
			if line.at.Sub(first.at) <= longHoldTold {
				early = append(early, line)
			}
		}
		// A notice published before a read that ended within the bound is early.
		notices := r.holdNotices(issue)
		if time.Since(first.at) > longHoldTold {
			notices = nil
		}
		if len(early) > 0 || len(notices) > 0 {
			r.fails("early-told", "%s after the first hold record the daemon had written %d %q lines for %s within %s of it and told its architect %d notices of the hold, "+
				"want none before the hold has lasted more than %s: %v %v", held.Round(time.Second), len(early), longHoldToldMessage, issue, longHoldTold, len(notices),
				longHoldTold, early, notices)
		}
		reads++
		left := time.Until(first.at.Add(span))
		if left <= 0 {
			break
		}
		time.Sleep(min(left, longHoldWatch))
	}
	r.note("for %s from the first hold record, read %d times, %s's request stayed open at its stand-in with the claim working, %s's task %s stayed pending, unprompted and unadopted, "+
		"and nothing of the hold was told", span, reads, implementer, tester, pending.ID)
}

// turnRuns fails the check at no-turn-end unless the store's last turn of token is still the one
// that started at began, with no end recorded after its start.
func (r *longHoldToldLive) turnRuns(token claim.Token, began time.Time) {
	r.t.Helper()
	if start, open := r.storedTurn(token); !open || !start.Equal(began) {
		r.fails("no-turn-end", "the store's last turn of %s started %s and is open %t, want the turn it started %s, with no end after its start",
			token, start.Format(time.RFC3339Nano), open, began.Format(time.RFC3339Nano))
	}
}

// toldLines is every Warn line of a hold past the bound the daemon has written for issue, oldest
// first.
func (r *longHoldToldLive) toldLines(issue string) []loggedRecord {
	return r.logs(func(record loggedRecord) bool {
		return record.Message == longHoldToldMessage && record.Attrs["issue"] == issue
	})
}

// holdNotices is every `worker-stalled` notice issue's architect has been told whose reason is a
// hold's (longHoldReason), each payload replaced by its reason (architectNotices).
func (r *longHoldToldLive) holdNotices(issue string) []listenerPublish {
	var held []listenerPublish
	for _, told := range r.architectNotices(issue, "worker-stalled") {
		if strings.Contains(told.Payload, longHoldReason) {
			held = append(held, told)
		}
	}
	return held
}

// untold fails the check at early-told unless the daemon has written no Warn line of a hold for
// issue and told its architect no notice of one, at the read named at.
func (r *longHoldToldLive) untold(issue, at string) {
	r.t.Helper()
	if lines, notices := r.toldLines(issue), r.holdNotices(issue); len(lines) > 0 || len(notices) > 0 {
		r.fails("early-told", "at %s the daemon had written %d %q lines for %s and told its architect %d notices of a hold, want none for a hold that never lasted %s: %v %v",
			at, len(lines), longHoldToldMessage, issue, len(notices), longHoldTold, lines, notices)
	}
}

// toldOnce fails the check at told-once unless the daemon has written exactly one Warn line of a
// hold for issue and told its architect exactly one notice of one, at the read named at.
func (r *longHoldToldLive) toldOnce(issue, at string) {
	r.t.Helper()
	if lines, notices := r.toldLines(issue), r.holdNotices(issue); len(lines) != 1 || len(notices) != 1 {
		r.fails("told-once", "at %s the daemon had written %d %q lines for %s and told its architect %d notices of the hold, want one of each: %v %v",
			at, len(lines), longHoldToldMessage, issue, len(notices), lines, notices)
	}
}
