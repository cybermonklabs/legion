package daemon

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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	refreshWaveStale           = 120
	refreshWaveRoots           = 12
	refreshWaveTurns           = 8
	refreshWaveRounded         = refreshWaveTurns + 1
	refreshWaveSweep           = 100 * time.Millisecond
	refreshWaveRounds          = 25
	refreshNoInstallRole       = claim.RoleReviewer
	refreshWaveCluster         = "https://127.0.0.1:1"
	observationUnderLaunchLine = "supervise: an observation of the process a waiting launch replaces decides nothing"
)

func refreshWaveConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := kubernetesConfig(t, refreshWaveCluster)
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = testWakeRate, testWakeBurst
	cfg.WorkerBootTimeout = time.Hour
	cfg.ProbeInterval = time.Hour
	cfg.WorkerBackends = map[claim.Role]runtime.Backend{refreshNoInstallRole: runtime.BackendClaude}
	return cfg
}

func startRefreshWaveDaemon(t *testing.T, cfg config.Config, clock *waveClock, rt *waveRuntime, logged *syncBuffer) *daemon {
	t.Helper()
	relaunchable := true
	return startWaveDaemon(t, cfg, clock, rt, logged, func(o *overrides) {
		o.orphanSweep = refreshWaveSweep
	})
}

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

type waveTurn struct {
	t       *testing.T
	token   claim.Token
	conn    net.Conn
	lines   *bufio.Reader
	mu      sync.Mutex
	writer  *shimwire.Writer
	running bool
}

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

func (w *waveTurn) send(frame shimwire.Frame) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.writer.WriteFrame(frame)
}

func (w *waveTurn) endTurn() {
	w.mu.Lock()
	w.running = false
	w.mu.Unlock()
	w.send(shimwire.AgentEnd{})
}

func settledRefreshes(t *testing.T, d *daemon, what string) []api.WakeWaiting {
	t.Helper()
	var waiting, settled []api.WakeWaiting
	reads := 0
	testwait.Eventually(t, "a settled reading of the refreshes the pacing holds at "+what, func() bool {
		waiting, settled = refreshWakesWaiting(t, d), waiting
		reads++
		return reads > 1 && slices.Equal(waiting, settled)
	})
	if len(waiting) > testWakeRate {
		t.Fatalf("the lane holds %d refreshes in the pacing at %s, want at most the rate, %d: the gate grants one minute of the pacing at a time; the wakes are %+v",
			len(waiting), what, testWakeRate, waiting)
	}
	return waiting
}

func awaitFullGate(t *testing.T, d *daemon) bool {
	t.Helper()
	return testwait.Holds(testwait.Bounded(t, 30*time.Second, time.Second), testwait.Poll, func() bool {
		return len(refreshWakesWaiting(t, d)) == testWakeRate
	})
}

func staleClaimsListed(t *testing.T, d *daemon) int {
	t.Helper()
	claims := d.claims()
	var stored map[claim.Token]supervise.ClaimState
	storedOf := func(token claim.Token) func() supervise.ClaimState {
		return func() supervise.ClaimState {
			if stored == nil {
				stored = storedClaimStates(t, d, claims)
			}
			return stored[token]
		}
	}
	left := 0
	for _, c := range claims {
		if c.Session == "" || !holdsCapability(c, storedOf(c.Token)) {
			continue
		}
		if supervise.IsPodRound(c.UpdateRound) || c.Role == refreshNoInstallRole {
			continue
		}
		left++
	}
	return left
}

func holdsCapability(c api.OperatorClaim, stored func() supervise.ClaimState) bool {
	return claimHeldIn(c, supervise.StateReady, nil) || claimHeldIn(c, supervise.StateWorking, nil) ||
		claimHeldIn(c, supervise.StateRegistered, stored)
}

func storedClaimStates(t *testing.T, d *daemon, claims []api.OperatorClaim) map[claim.Token]supervise.ClaimState {
	t.Helper()
	tokens := make([]string, 0, len(claims))
	for _, c := range claims {
		tokens = append(tokens, string(c.Token))
	}
	rows, err := d.storePool().Query(t.Context(), "select token, state from claims where token = any($1)", tokens)
	if err != nil {
		t.Fatalf("read the stored states of the listed claims: %v", err)
	}
	defer rows.Close()
	states := make(map[claim.Token]supervise.ClaimState, len(claims))
	for rows.Next() {
		var token claim.Token
		var state supervise.ClaimState
		if err := rows.Scan(&token, &state); err != nil {
			t.Fatalf("read a stored state of the listed claims: %v", err)
		}
		states[token] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored states of the listed claims: %v", err)
	}
	return states
}

func claimsLeftToRefresh(t *testing.T, d *daemon, what string) int {
	t.Helper()
	var served, listed int
	for attempt := 1; attempt <= 5; attempt++ {
		served, listed = d.state().ClaimsToRefresh, staleClaimsListed(t, d)
		if served == listed {
			return served
		}
	}
	t.Fatalf("the state says %d claims are left to refresh at %s and the claim list holds %d of the set requirement R4 names, over five readings; the count is of another set",
		served, what, listed)
	return 0
}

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

func firstLaunchMoments(t *testing.T, rt *waveRuntime, tokens []claim.Token, origin time.Time) []time.Duration {
	t.Helper()
	first := map[claim.Token]time.Time{}
	for _, launch := range rt.launches() {
		if _, seen := first[launch.claim]; !seen {
			first[launch.claim] = launch.at
		}
	}
	moments := make([]time.Duration, 0, len(tokens))
	for _, token := range tokens {
		at, launched := first[token]
		if !launched {
			t.Fatalf("%s never launched, so this run measures no first launch for it", token)
		}
		moments = append(moments, at.Sub(origin))
	}
	slices.Sort(moments)
	return moments
}

func baselineRootLaunches(t *testing.T) []time.Duration {
	t.Helper()
	cfg := refreshWaveConfig(t)
	roots := waveClaimsFrom(t, cfg, claim.RoleArchitect, refreshWaveStale+1, refreshWaveRoots,
		func(i int, _ claim.Token) supervise.Claim { return unfinishedLaunch(t, i) })
	clock, logged := newWaveClock(), &syncBuffer{}
	rt := newWaveRuntime(clock)
	origin := clock.Now()

	d := startRefreshWaveDaemon(t, cfg, clock, rt, logged)
	defer d.stop()

	waiting := awaitWave(t, d, rt, roots)
	runWave(t, clock, rt, waiting, 1)
	return firstLaunchMoments(t, rt, roots, origin)
}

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
