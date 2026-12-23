package daemon

// The stale-plugin lane's own wave, over a fleet larger than the gate: the before-merge proof of
// checks c-bound and c-pace of dispatch://INFRA-2712/artifact/verification-md, driven through the
// daemon itself on the wave rig beside this file (wake_wave_test.go) and read from what an
// operator of a running wave reads — the schedule the state serves (api.State.WakesWaiting), the
// count the state serves beside it (api.State.ClaimsToRefresh), the moments the launches reach
// the runtime, and the one line each wake writes where it runs (supervise's wakeRan).
//
// What the rig next door drives is one admitted wave end to end; what these two drive is a fleet:
// a hundred and twenty live claims on an earlier plugin contract, which at the shipped rate of
// eight wakes a minute is fifteen minutes of refresh, with the launches of twelve roots the same
// boot raises queued in the same pacing. The gate (supervise.RefreshGate) is what holds the lane
// to one minute of that pacing at a time, and these cases are what say the operator can see it.
//
// Three things of the rig are this file's own, because only a fleet needs them: the worker shim
// that puts a seeded claim in a turn and takes it out of one during the wave (waveTurn), the
// settled readings the gate's bound is asserted on (settledRefreshes, decision P8 of
// dispatch://INFRA-2712/artifact/plan-md), and the pairing of each wake's line to the moment its
// launch ran (pacedWakeMoments), which is how the 60-second windows of check c-pace are counted
// from the lines the daemon writes rather than from the runtime's record alone.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	refreshWaveSweep = 500 * time.Millisecond
	// refreshWaveRounds is the most rounds of the gate the drain of the fleet may take, a round
	// being one sweep's worth of admissions run to their turns. The lane's own number is the
	// claims it has to refresh divided by the rate — 118 at 8 is 15 — and this allows two thirds
	// again on top of it, for the three things a round can spend on no relaunch: an admission
	// granted for a claim the pass read idle that has started a turn since, which that claim
	// gives back after the pass has walked on (refreshPlugin's hold, the one window in which a
	// claim in a turn holds a credit at all); the killed claim's own re-post; and a correction
	// that keeps a credit one sweep longer because the claim views it reads lag a decision in
	// flight (reading 6 and decision P2 of dispatch://INFRA-2712/artifact/plan-md). It is the
	// drain assertion of check c-bound: a lane that admitted one claim a sweep would need 118
	// of these rounds.
	refreshWaveRounds = 25
)

// waveStreamAddress is the worker stream this daemon serves, read from the line it writes when it
// starts: under Kubernetes the stream is a TCP address whose port the kernel chose at bind time
// (prepareSandbox, worker_stream_port 0 in testConfig), so the daemon's own line is where a test
// learns it. The daemon answers /healthz only after it has written that line, so a started daemon
// always has one.
func waveStreamAddress(t *testing.T, logged *syncBuffer) string {
	t.Helper()
	for line := range strings.Lines(logged.String()) {
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] != "legion daemon started" {
			continue
		}
		address, named := entry["workerStream"].(string)
		if !named || address == "" {
			t.Fatalf("the daemon's start line names the worker stream %v, want an address a shim can dial: %v", entry["workerStream"], entry)
		}
		return address
	}
	t.Fatal("the daemon wrote no start line, so this test cannot find the worker stream to drive a turn over")
	return ""
}

// waveTurn is one seeded claim's own agent, on the daemon's worker stream: the turn driver a
// fleet's wave needs, since the claims of this rig are driven through a whole daemon and a
// machine of it is not a test's to post to (internal/daemon's podupdate_test.go rig posts
// straight to the machine, which only a rig that builds its own supervisor can do).
//
// It is the shape of the live rigs' own claimants (daemon_test.go's dialShim,
// handoff_records_live_test.go's handoffClaimant): it dials the stream, says hello with the boot
// token the claim records, answers the protocol negotiation and the daemon's question about
// whether the turn an earlier daemon saw begin is still running (askTurnOver), and ends that turn
// when the test says so. Two frames are the whole of the turn: the daemon asks, this answers
// "streaming", and the agent_end that follows is the end of the turn (turnEnded).
type waveTurn struct {
	t     *testing.T
	token claim.Token
	conn  net.Conn
	lines *bufio.Reader
	// mu orders the writes of the serving goroutine against the test's own endTurn.
	mu     sync.Mutex
	writer *shimwire.Writer
	// running is whether the agent says it is in a turn, which the daemon's question is answered
	// from and which the turn's end clears.
	running bool
}

// dialWaveTurn connects an agent to the claim's own process over the daemon's worker stream and
// returns once the daemon has acknowledged its hello, with the turn running.
func dialWaveTurn(t *testing.T, address, bootToken string, token claim.Token) *waveTurn {
	t.Helper()
	network, socket := "tcp", strings.TrimPrefix(address, "tcp://")
	if path, isUnix := strings.CutPrefix(address, "unix://"); isUnix {
		network, socket = "unix", path
	}
	conn, err := net.Dial(network, socket)
	if err != nil {
		t.Fatalf("dial the worker stream %s for %s: %v", address, token, err)
	}
	t.Cleanup(func() { conn.Close() })
	w := &waveTurn{t: t, token: token, conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn), running: true}
	w.send(shimwire.Hello2{BootToken: bootToken})
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set the read deadline of %s: %v", token, err)
	}
	line, err := w.lines.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read the daemon's answer to the hello of %s: %v", token, err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		t.Fatalf("decode the daemon's answer to the hello of %s: %v", token, err)
	}
	if frame.FrameType() != shimwire.TypeHelloAck {
		t.Fatalf("the daemon answered the hello of %s with %#v, want hello_ack", token, frame)
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("clear the read deadline of %s: %v", token, err)
	}
	go w.serve()
	return w
}

// serve answers the frames the daemon sends until the connection closes. A write that fails is
// left to the assertions that follow it — a turn that never ended, or a claim that never came
// back — since this runs on a goroutine of its own and the test may already be over.
func (w *waveTurn) serve() {
	for {
		line, err := w.lines.ReadBytes('\n')
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			continue
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			w.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			w.mu.Lock()
			streaming := w.running
			w.mu.Unlock()
			data, err := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
			if err != nil {
				return
			}
			w.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
		}
	}
}

// send writes one frame, from the test's goroutine or the serving one.
func (w *waveTurn) send(frame shimwire.Frame) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.writer.WriteFrame(frame)
}

// endTurn is the agent's turn over: the frame Oh My Pi writes at the end of one, which is what
// the daemon decides the held relaunch at (turnEnded, afterTurn).
func (w *waveTurn) endTurn() {
	w.mu.Lock()
	w.running = false
	w.mu.Unlock()
	w.send(shimwire.AgentEnd{})
}

// awaitLaunchAtItsTurn moves the clock on from timer to timer until the claim's next launch runs
// (advanceUntil), and requires the launch no earlier than the pace allows from the turn of head,
// the wake at the head of the same read of the queue (turnSpread). before is how many launches of
// that claim the runtime had already been asked for, since a claim of a fleet's wave can be
// launched more than once.
func awaitLaunchAtItsTurn(t *testing.T, clock *waveClock, rt *waveRuntime, wake, head api.WakeWaiting, before int) {
	t.Helper()
	clock.advanceUntil(func() bool { return rt.launchesOf(wake.Claim) > before })
	testwait.Eventually(t, fmt.Sprintf("the launch of %s at its turn, estimated at %s", wake.Claim, wake.DueAt), func() bool {
		return rt.launchesOf(wake.Claim) > before
	})
	earliest := wake.DueAt.Add(-turnSpread(wake.DueAt, head.DueAt))
	launches := rt.launches()
	for i := len(launches) - 1; i >= 0; i-- {
		if launches[i].claim != wake.Claim {
			continue
		}
		if launches[i].at.Before(earliest) {
			t.Fatalf("the launch of %s ran at %s, want it no earlier than %s, turnSpread before the turn the state named, %s",
				wake.Claim, launches[i].at, earliest, wake.DueAt)
		}
		return
	}
}

// wakeMomentsOfRun is the moment each wake of a run ran, read from the lines the daemon writes
// where a wake runs (supervise's wakeRan, wakeLines) and paired with the launch the runtime
// recorded for it, which is where the moment on the test's own clock is: the line itself carries
// the kind, the pace and how long the wake was held, and its timestamp is the wall clock's,
// which a rig that holds the machines' time has moved nowhere. It answers the moments and the
// claims of the lines that said no pacing could have held them.
//
// Every line counts towards the moments, whatever it says of itself, and that is the point:
// requirement R3 exempts two kinds of wake by name — the project controller's claim, and a wake
// a request marks exempt — and a wave that holds neither must therefore hold none. A lane that
// declared itself exempt would otherwise walk out of the 60-second windows it is meant to be
// counted in, which is exactly the negative control of check c-pace.
//
// The pairing is by claim and in order: the nth line of a claim is the nth launch of that claim,
// because the line is written immediately before the launch it belongs to runs (runWake) and
// both records are kept in the order they were made. A line with no launch left to pair with is
// a failure rather than a skip: it would mean a wake wrote its line and launched nothing, and
// the windows would then be counted over fewer wakes than the daemon says it ran.
func wakeMomentsOfRun(t *testing.T, logged *syncBuffer, rt *waveRuntime) ([]time.Time, []claim.Token) {
	t.Helper()
	launches := rt.launches()
	next := map[claim.Token]int{}
	lines := wakeLines(t, logged.String())
	moments := make([]time.Time, 0, len(lines))
	var unpaced []claim.Token
	for _, line := range lines {
		token := claim.Token(fmt.Sprint(line["claim"]))
		at, paired := time.Time{}, false
		for i := next[token]; i < len(launches); i++ {
			if launches[i].claim != token {
				continue
			}
			at, paired, next[token] = launches[i].at, true, i+1
			break
		}
		if !paired {
			t.Fatalf("the wake line %v names a wake of %s that launched nothing; the windows would then count fewer wakes than the daemon ran", line, token)
		}
		moments = append(moments, at)
		if line["paced"] != true {
			unpaced = append(unpaced, token)
			continue
		}
		if line["rate"] != float64(testWakeRate) || line["burst"] != float64(testWakeBurst) {
			t.Fatalf("a paced wake line says rate %v burst %v, want the operator's %d and %d: %v", line["rate"], line["burst"], testWakeRate, testWakeBurst, line)
		}
	}
	return moments, unpaced
}

// assertMinutesHoldTheRate is requirement R3 over every wake a run ran, counting each lane
// together with the rest: no 60-second window of the test clock holds more of them than the
// rate plus the burst. Every window that begins at a wake is counted, which is every window
// that can hold the most: one that begins between two wakes holds no more than the window
// beginning at the wake after it.
func assertMinutesHoldTheRate(t *testing.T, what string, moments []time.Time) {
	t.Helper()
	slices.SortFunc(moments, func(a, b time.Time) int { return a.Compare(b) })
	for i, moment := range moments {
		inMinute := 0
		for _, other := range moments[i:] {
			if other.Sub(moment) < time.Minute {
				inMinute++
			}
		}
		if inMinute > testWakeRate+testWakeBurst {
			t.Fatalf("%s: the minute from %s holds %d paced wakes, want at most %d, the rate plus the burst: %v",
				what, moment, inMinute, testWakeRate+testWakeBurst, moments)
		}
	}
}

// The lane's relaunches and the roots' own launches draw on one limiter, and no 60-second window
// of the run holds more paced wakes than the rate plus the burst, counted from the
// `supervise: wake ran` lines the daemon writes and recorded as the number of lines read. The
// wave is three rates' worth of claims with marked work queued behind turns beside four roots.
// The boot's pass holds each refresh for the turn's end, and the test ends every turn at once.
// The rate-0 half of a relaunch wave, every process replaced in one tick, is
// TestWithNoPacingTheRepointWaveReplacesEveryProcessInOneTick.
//
// The drive takes whatever the pacing holds, of whatever lane, and advances to its turns until
// every claim of the wave has been relaunched: a lane taken out of the pacing would run its
// wakes where they were raised, which is exactly what the windows then count.
//
// The negative control is the lane's relaunch marked exempt from the pacing (supervise's
// reserveWake): the refreshes then all run in the instant the turns end and the first window
// holds the whole wave.
func TestNoMinuteOfAFleetsRefreshWaveHoldsMoreThanTheRateAndTheBurst(t *testing.T) {
	t.Parallel()
	cfg := waveConfig(t)
	paceStale := 3 * testWakeRate
	const paceRoots = 4
	bootToken := func(token claim.Token) string { return "the-turn-of-" + string(token) }
	stale := waveClaimsFrom(t, cfg, claim.RoleImplementer, 1, paceStale, func(i int, token claim.Token) supervise.Claim {
		c := liveClaim(i, token, supervise.PodUpdateContract-1)
		c.LastTurnStart = time.Now().Add(-time.Hour)
		c.BootTokenHash = supervise.HashBootToken(bootToken(token))
		c.Pending = &supervise.Delivery{
			ID: fmt.Sprintf("outbox:%d", i), Task: "implement the plan", Generation: c.Generation,
			QueuedAt: c.LastTurnStart, MinPluginContract: api.DaemonAPIVersion(),
		}
		return c
	})
	roots := waveClaimsFrom(t, cfg, claim.RoleArchitect, paceStale+1, paceRoots,
		func(i int, _ claim.Token) supervise.Claim { return unfinishedLaunch(t, i) })
	clock, logged := newWaveClock(), &syncBuffer{}
	rt := newWaveRuntime(clock)

	relaunchable := true
	d := startWaveDaemon(t, cfg, clock, rt, logged, func(o *overrides) {
		o.orphanSweep = refreshWaveSweep
		o.pluginRelaunchable = &relaunchable
	})

	address := waveStreamAddress(t, logged)
	turns := make([]*waveTurn, 0, len(stale))
	for _, token := range stale {
		awaitHeldForTurn(t, logged, token)
		turns = append(turns, dialWaveTurn(t, address, bootToken(token), token))
	}
	wave := append(append([]claim.Token{}, stale...), roots...)
	launched := func() int {
		done := 0
		for _, token := range wave {
			if rt.launchesOf(token) > 0 {
				done++
			}
		}
		return done
	}
	// The boot places the roots before their launches reach the gate (launchUnfinished,
	// supervise.RequestSpawn.Place), so a root can park after the drive has read the queue while
	// holding a place ahead of every wake that read held. Advancing the clock past that place's
	// turn would fire it in the instant of a later wake, a pile-up the daemon never makes on a
	// clock that moves on its own; every root is therefore parked or launched before the first
	// advance. The stale claims join their places at their gates, in the order they park, so none
	// of them can hold a place ahead of a wake the drive has read.
	testwait.Eventually(t, "every root's relaunch to park at its turn or launch", func() bool {
		parked := map[claim.Token]bool{}
		for _, wake := range waitingWakes(t, d) {
			parked[wake.Claim] = true
		}
		for _, root := range roots {
			if !parked[root] && rt.launchesOf(root) == 0 {
				return false
			}
		}
		return true
	})
	for _, turn := range turns {
		turn.endTurn()
	}
	for round := 1; round <= refreshWaveRounds && launched() < len(wave); round++ {
		waiting := waitingWakes(t, d)
		if len(waiting) == 0 {
			testwait.Eventually(t, "the sweep after an empty queue to raise the next wakes", func() bool {
				return len(waitingWakes(t, d)) > 0 || launched() == len(wave)
			})
			continue
		}
		for _, wake := range waiting {
			before := rt.launchesOf(wake.Claim)
			awaitLaunchAtItsTurn(t, clock, rt, wake, waiting[0], before)
		}
	}
	if done := launched(); done != len(wave) {
		t.Fatalf("%d of the wave's %d claims were launched, want every one: the windows below read the whole wave or nothing", done, len(wave))
	}

	refreshes := map[claim.Token]int{}
	for _, line := range wakeLines(t, logged.String()) {
		if line["kind"] == string(supervise.WakePluginRefresh) {
			refreshes[claim.Token(fmt.Sprint(line["claim"]))]++
		}
	}
	for _, token := range stale {
		if refreshes[token] != 1 {
			t.Fatalf("%s ran %d plugin-refresh wakes, want exactly one", token, refreshes[token])
		}
	}

	moments, unpaced := wakeMomentsOfRun(t, logged, rt)
	assertMinutesHoldTheRate(t, "the fleet's refresh wave and the roots beside it", moments)
	t.Logf("check c-pace: %d `supervise: wake ran` lines read over %d stale claims and %d roots, every one of them a wake the pacing held",
		len(moments), paceStale, paceRoots)
	// No claim of this wave is the project controller's and no request of it is exempt, so every
	// wake of it is one the pacing held and one the windows above counted. A lane taken out of
	// the pacing would say so on its own lines, which is what this reads.
	if len(unpaced) > 0 {
		t.Fatalf("%d of the run's wakes say no pacing could have held them, want none: this wave holds no controller's claim and no exempt request, so every wake of it is paced; the claims are %v",
			len(unpaced), unpaced)
	}
	if len(moments) < len(wave) {
		t.Fatalf("%d wakes were read from the daemon's lines, want at least the wave's %d: a window counted over fewer wakes than ran proves nothing",
			len(moments), len(wave))
	}
}
