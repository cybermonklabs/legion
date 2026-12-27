package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	refreshWaveStale           = 120
	refreshWaveRoots           = 12
	refreshWaveTurns           = 8
	refreshWaveRounded         = refreshWaveTurns + 1
	refreshWaveSweep           = 500 * time.Millisecond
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
		o.pluginRelaunchable = &relaunchable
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

type bootWaveWorker struct {
	token     claim.Token
	bootToken string
	running   bool
}

type bootWavePeers struct {
	mu    sync.Mutex
	peers map[claim.Token]*waveTurn
}

func (p *bootWavePeers) get(token claim.Token) *waveTurn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peers[token]
}

func (p *bootWavePeers) take(token claim.Token) *waveTurn {
	p.mu.Lock()
	defer p.mu.Unlock()
	peer := p.peers[token]
	delete(p.peers, token)
	return peer
}

type observeHookRuntime struct {
	runtime.Runtime
	onObserve func() error
	onStop    func(context.Context, runtime.Locator)
}

func (r *observeHookRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	if r.onObserve != nil {
		if err := r.onObserve(); err != nil {
			return nil, err
		}
	}
	return r.Runtime.Observe(ctx)
}

func (r *observeHookRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	err := r.Runtime.Stop(ctx, loc)
	if err == nil && r.onStop != nil {
		r.onStop(ctx, loc)
	}
	return err
}

func connectBootWorkers(t *testing.T, o *overrides, workers []bootWaveWorker) *bootWavePeers {
	t.Helper()
	peers := &bootWavePeers{peers: map[claim.Token]*waveTurn{}}
	if len(workers) == 0 {
		return peers
	}
	base := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		rt, err := base(ctx, listener, address, apps, roleApps, repository, st, cached, held)
		if err != nil {
			return nil, err
		}
		return &observeHookRuntime{
			Runtime: rt,
			onObserve: func() error {
				return connectWaveWorkers(t, listener.Addr(), workers, peers)
			},
			onStop: func(stopCtx context.Context, loc runtime.Locator) {
				peer := peers.take(loc.Claim)
				if peer == nil {
					return
				}
				_ = peer.conn.Close()
				testwait.Holds(5*time.Second, time.Millisecond, func() bool {
					if stopCtx.Err() != nil {
						return true
					}
					_, connected := listener.Conn(loc.Claim)
					return !connected
				})
			},
		}, nil
	}
	return peers
}

func connectWaveWorkers(t *testing.T, address string, workers []bootWaveWorker, peers *bootWavePeers) error {
	t.Helper()
	const limit = 16
	sem := make(chan struct{}, limit)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		conns []net.Conn
		first error
	)
	for _, worker := range workers {
		wg.Add(1)
		sem <- struct{}{}
		go func(w bootWaveWorker) {
			defer wg.Done()
			defer func() { <-sem }()
			peer, err := connectWaveTurn(address, w.bootToken, w.token, w.running)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if first == nil {
					first = err
				}
				return
			}
			peers.mu.Lock()
			peers.peers[w.token] = peer
			peers.mu.Unlock()
			conns = append(conns, peer.conn)
		}(worker)
	}
	wg.Wait()
	t.Cleanup(func() {
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	return first
}

func connectWaveTurn(address, bootToken string, token claim.Token, running bool) (*waveTurn, error) {
	network, socket := "tcp", strings.TrimPrefix(address, "tcp://")
	if path, isUnix := strings.CutPrefix(address, "unix://"); isUnix {
		network, socket = "unix", path
	}
	conn, err := net.Dial(network, socket)
	if err != nil {
		return nil, fmt.Errorf("dial the worker stream %s for %s: %w", address, token, err)
	}
	w := &waveTurn{token: token, conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn), running: running}
	w.send(shimwire.Hello2{BootToken: bootToken})
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("set the read deadline of %s: %w", token, err)
	}
	line, err := w.lines.ReadBytes('\n')
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read the daemon's answer to the hello of %s: %w", token, err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("decode the daemon's answer to the hello of %s: %w", token, err)
	}
	if frame.FrameType() != shimwire.TypeHelloAck {
		_ = conn.Close()
		return nil, fmt.Errorf("the daemon answered the hello of %s with %#v, want hello_ack", token, frame)
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("clear the read deadline of %s: %w", token, err)
	}
	go w.serve()
	return w, nil
}

func dialWaveTurn(t *testing.T, address, bootToken string, token claim.Token) *waveTurn {
	t.Helper()
	w, err := connectWaveTurn(address, bootToken, token, true)
	if err != nil {
		t.Fatal(err)
	}
	w.t = t
	t.Cleanup(func() { w.conn.Close() })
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

func (w *waveTurn) startTurn() {
	w.mu.Lock()
	w.running = true
	w.mu.Unlock()
	w.send(shimwire.AgentStart{})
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
		if c.Session == "" || c.PluginContract == api.DaemonAPIVersion() || !holdsCapability(c, storedOf(c.Token)) {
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

func TestTheRefreshLaneHoldsOneMinuteOfThePacingWhileAWholeFleetsWaveDrains(t *testing.T) {
	t.Parallel()
	baseline := baselineRootLaunches(t)

	cfg := refreshWaveConfig(t)
	bootTokenOf := func(i int) string { return fmt.Sprintf("the-turn-of-%s-%d", cfg.Project, i) }
	var idleWorkers []bootWaveWorker
	stale := waveClaimsFrom(t, cfg, claim.RoleImplementer, 1, refreshWaveStale-1, func(i int, token claim.Token) supervise.Claim {
		c := liveClaim(i, token, supervise.PodUpdateContract-1)
		c.State = supervise.StateIdle
		c.BootTokenHash = supervise.HashBootToken(bootTokenOf(i))
		switch {
		case i <= refreshWaveTurns:
			c.State = supervise.StateWorking
		case i == refreshWaveRounded:
			c.UpdateRound = supervise.PodRound(fmt.Sprintf("pod-of-%s-%d", cfg.Project, i))
		default:
			idleWorkers = append(idleWorkers, bootWaveWorker{token: token, bootToken: bootTokenOf(i)})
		}
		return c
	})
	noInstall := waveClaimsFrom(t, cfg, refreshNoInstallRole, refreshWaveStale, 1, func(i int, token claim.Token) supervise.Claim {
		c := liveClaim(i, token, supervise.PodUpdateContract-1)
		c.State = supervise.StateIdle
		return c
	})[0]
	roots := waveClaimsFrom(t, cfg, claim.RoleArchitect, refreshWaveStale+1, refreshWaveRoots,
		func(i int, _ claim.Token) supervise.Claim { return unfinishedLaunch(t, i) })
	rounded := stale[refreshWaveRounded-1]
	reportsActivity(t, cfg, 1, settledAt(time.Now()), stale[refreshWaveTurns:]...)

	clock, logged := newWaveClock(), &syncBuffer{}
	rt := newWaveRuntime(clock)
	origin := clock.Now()

	relaunchable := true
	d := startWaveDaemon(t, cfg, clock, rt, logged, func(o *overrides) {
		o.orphanSweep = refreshWaveSweep
		o.pluginRelaunchable = &relaunchable
		connectBootWorkers(t, o, idleWorkers)
	})

	address := waveStreamAddress(t, logged)
	turns := make([]*waveTurn, 0, refreshWaveTurns)
	for i := 1; i <= refreshWaveTurns; i++ {
		turns = append(turns, dialWaveTurn(t, address, bootTokenOf(i), stale[i-1]))
	}
	for _, turn := range turns {
		testwait.Eventually(t, fmt.Sprintf("%s to stand in its turn with its agent connected", turn.token), func() bool {
			return claimHeldIn(d.claim(turn.token), supervise.StateWorking, nil)
		})
	}

	staleAtBoot := claimsLeftToRefresh(t, d, "the boot")
	if most := refreshWaveStale - 2; staleAtBoot > most || staleAtBoot < most-testWakeRate {
		t.Fatalf("the state says the lane has %d claims to refresh at the boot, want between %d and %d: the %d live claims on the earlier contract less the one in a round (%s), the one no install reaches (%s) and at most the first round's own relaunches",
			staleAtBoot, most-testWakeRate, most, refreshWaveStale, rounded, noInstall)
	}

	var (
		rounds, admitted, turnsEnded, turnEndsRefused int
		killed, drained                               claim.Token
		refreshed                                     = map[claim.Token]bool{}
	)
	for pass := 1; rounds < refreshWaveRounds && pass <= 4*refreshWaveRounds; pass++ {
		left := claimsLeftToRefresh(t, d, fmt.Sprintf("round %d", rounds+1))
		if left == 0 {
			break
		}
		if left > testWakeRate {
			testwait.Holds(3*refreshWaveSweep+time.Second, testwait.Poll, func() bool {
				return len(refreshWakesWaiting(t, d)) >= testWakeRate
			})
		}
		waiting := settledRefreshes(t, d, fmt.Sprintf("round %d", rounds+1))
		if len(waiting) == 0 {
			testwait.Eventually(t, "the sweep after an empty gate to admit the next round", func() bool {
				return len(refreshWakesWaiting(t, d)) > 0 || claimsLeftToRefresh(t, d, "an empty gate") == 0
			})
			continue
		}

		if turnsEnded == 0 && rounds > 0 {
			full := awaitFullGate(t, d)
			waiting = settledRefreshes(t, d, "the gate the turns end against")
			reportsActivity(t, cfg, 1, settledAt(time.Now()), stale[:refreshWaveTurns]...)
			for _, turn := range turns {
				turn.endTurn()
			}
			for _, turn := range turns {
				testwait.Eventually(t, fmt.Sprintf("the turn of %s to end", turn.token), func() bool {
					return claimHeldIn(d.claim(turn.token), supervise.StateIdle, nil)
				})
				turnsEnded++
				if !full {
					continue
				}
				if got := rt.launchesOf(turn.token); got != 0 {
					t.Fatalf("%s was relaunched %d times at its turn's end, want none: the gate is full, so its relaunch waits for a later sweep (dispatch://INFRA-2712 R2)", turn.token, got)
				}
				turnEndsRefused++
			}
			held := settledRefreshes(t, d, "the eight turns ending")
			if full {
				for _, wake := range held {
					if !claimsOfWakes(waiting)[wake.Claim] {
						t.Fatalf("the refresh of %s joined the pacing as eight turns ended, want none of them in it: a turn's end takes a credit of the gate or waits for the next sweep",
							wake.Claim)
					}
				}
			}
			waiting = held
		}

		if killed == "" && turnsEnded > 0 && rounds <= 4 && awaitFullGate(t, d) {
			waiting = settledRefreshes(t, d, "the gate the kill reads")
			killed, drained = waiting[len(waiting)-1].Claim, waiting[0].Claim
			killedClaim := d.claim(killed)
			if killedClaim.Locator == nil {
				t.Fatalf("the claim %s whose refresh wake waits records no process to kill: %+v", killed, killedClaim)
			}
			rt.fake().Emit(runtime.Observation{Locator: *killedClaim.Locator, Kind: runtime.Gone, At: clock.Now()})
			testwait.Eventually(t, fmt.Sprintf("the daemon to read the death of %s under its waiting refresh wake", killed), func() bool {
				for _, line := range loggedLines(t, logged.String(), observationUnderLaunchLine) {
					if line["claim"] == string(killed) {
						return true
					}
				}
				return false
			})
			after := settledRefreshes(t, d, "the death of a claim holding a refresh wake")
			if !claimsOfWakes(after)[killed] || len(after) != len(waiting) {
				t.Fatalf("the lane holds %d refreshes after the death of %s, and its own wake is %v, want the %d it held with that wake among them: an observation of a process a waiting launch replaces decides nothing",
					len(after), killed, claimsOfWakes(after)[killed], len(waiting))
			}

			sweeps := rt.gateSweeps()
			sweeps.awaitSweep(t, "a sweep to read its claims and wait at its reconciliation")
			status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(drained)+"/stop", nil, true)
			if status != http.StatusOK {
				t.Fatalf("the stop of %s, which holds an admitted refresh wake, = %d; body %s", drained, status, body)
			}
			testwait.Eventually(t, fmt.Sprintf("the refresh wake of %s to go with the process its stop ended", drained), func() bool {
				return !claimsOfWakes(refreshWakesWaiting(t, d))[drained]
			})
			sweeps.letOne(t)
			sweeps.awaitSweep(t, "the sweep let through to end its pass and the next sweep to wait at the gate")
			testwait.Eventually(t, fmt.Sprintf("the credit the stop of %s took away to come back at the one sweep after it and admit another claim", drained), func() bool {
				return len(refreshWakesWaiting(t, d)) == testWakeRate
			})
			sweeps.open()
			if left := claimsLeftToRefresh(t, d, "the credit coming back"); left == 0 {
				t.Fatal("the lane had nothing left to refresh when the credit came back, so this says nothing about a wave still draining")
			}
			waiting = settledRefreshes(t, d, "the credit coming back")
		}

		rounds++
		admitted += len(waiting)

		queue := waitingWakes(t, d)
		for _, wake := range queue {
			before := rt.launchesOf(wake.Claim)
			awaitLaunchAtItsTurn(t, clock, rt, wake, queue[0], before)
			if wake.Kind == supervise.WakePluginRefresh {
				refreshed[wake.Claim] = true
			}
		}
	}

	if left := claimsLeftToRefresh(t, d, "the drained wave"); left != 0 {
		t.Fatalf("the lane still has %d claims to refresh after %d rounds of the gate, want none: %d claims at the rate of %d is %d rounds, and this case allows %d",
			left, rounds, staleAtBoot, testWakeRate, (staleAtBoot+testWakeRate-1)/testWakeRate, refreshWaveRounds)
	}

	for _, each := range []struct {
		token claim.Token
		why   string
	}{{rounded, "its pod update round is carrying it"}, {noInstall, "no install of this daemon's reaches its plugin"}} {
		if got := rt.launchesOf(each.token); got != 0 {
			t.Fatalf("%s was relaunched %d times, want none: the lane passes it over while %s", each.token, got, each.why)
		}
		if c := d.claim(each.token); c.PluginContract != supervise.PodUpdateContract-1 || !claimHeldIn(c, supervise.StateIdle, d.stored(each.token)) {
			t.Fatalf("%s is served %s (inTurn %t) on contract %d after the wave, want it left idle on the contract the boot found: %s", each.token, c.State, c.InTurn, c.PluginContract, each.why)
		}
	}

	rootMoments := firstLaunchMoments(t, rt, roots, origin)
	behind := 2*testWakeRate*testWakeInterval + refreshWaveRoots*testWakeInterval
	worst := time.Duration(0)
	for i, moment := range rootMoments {
		if late := moment - baseline[i]; late > worst {
			worst = late
		}
		if moment > baseline[i]+behind {
			t.Fatalf("the %dth root launch of the wave ran %s after the boot and the same launch with no stale claim ran %s after it, %s later, want no more than %s: a newly admitted tree waits one minute of refreshes, not a fleet's worth\nthe wave's own roots: %v\nthe baseline: %v",
				i+1, moment, baseline[i], moment-baseline[i], behind, rootMoments, baseline)
		}
	}

	t.Logf("check c-bound: %d stale claims at the boot, %d roots measured, %d turns ended during the wave, %d claims refreshed in %d rounds of the gate (%d admissions); the credit the stop of %s took away came back at the one sweep let through after it, and the latest root launch ran %s behind the same launch with no stale claim, within the %s this case allows",
		staleAtBoot, len(rootMoments), turnsEnded, len(refreshed), rounds, admitted, drained, worst, behind)
	for _, count := range []struct {
		what string
		got  int
	}{
		{"stale claims at the boot", staleAtBoot},
		{"roots whose first launch was measured", len(rootMoments)},
		{"turns that ended during the wave", turnsEnded},
		{"claims refreshed", len(refreshed)},
	} {
		if count.got == 0 {
			t.Fatalf("%s = 0: a wave that never ran and a wave that ran well look the same to a bound", count.what)
		}
	}
	if turnsEnded != refreshWaveTurns || len(rootMoments) != refreshWaveRoots {
		t.Fatalf("%d turns ended and %d roots were measured, want the %d and the %d the surface of check c-bound names",
			turnsEnded, len(rootMoments), refreshWaveTurns, refreshWaveRoots)
	}
	if turnEndsRefused != refreshWaveTurns {
		t.Fatalf("%d of the %d turns ended against a full gate, want every one: the refusal a full gate makes is what assertion 2 reads, and a run that never filled the gate read none of it",
			turnEndsRefused, refreshWaveTurns)
	}
	if killed == "" {
		t.Fatal("no claim was killed under an admitted refresh wake and no credit was taken away: assertion 5 needs a full gate and this run never filled one")
	}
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

func TestNoMinuteOfAFleetsRefreshWaveHoldsMoreThanTheRateAndTheBurst(t *testing.T) {
	t.Parallel()
	cfg := waveConfig(t)
	paceStale := 3 * testWakeRate
	const paceRoots = 4
	var idleWorkers []bootWaveWorker
	stale := waveClaimsFrom(t, cfg, claim.RoleImplementer, 1, paceStale, func(i int, token claim.Token) supervise.Claim {
		c := liveClaim(i, token, supervise.PodUpdateContract-1)
		c.State = supervise.StateIdle
		boot := fmt.Sprintf("pace-idle-%s-%d", cfg.Project, i)
		c.BootTokenHash = supervise.HashBootToken(boot)
		idleWorkers = append(idleWorkers, bootWaveWorker{token: token, bootToken: boot})
		return c
	})
	reportsActivity(t, cfg, 1, settledAt(time.Now()), stale...)
	roots := waveClaimsFrom(t, cfg, claim.RoleArchitect, paceStale+1, paceRoots,
		func(i int, _ claim.Token) supervise.Claim { return unfinishedLaunch(t, i) })
	clock, logged := newWaveClock(), &syncBuffer{}
	rt := newWaveRuntime(clock)

	relaunchable := true
	d := startWaveDaemon(t, cfg, clock, rt, logged, func(o *overrides) {
		o.orphanSweep = refreshWaveSweep
		o.pluginRelaunchable = &relaunchable
		connectBootWorkers(t, o, idleWorkers)
	})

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

	moments, unpaced := wakeMomentsOfRun(t, logged, rt)
	assertMinutesHoldTheRate(t, "the fleet's refresh wave and the roots beside it", moments)
	t.Logf("check c-pace: %d `supervise: wake ran` lines read over %d stale claims and %d roots, every one of them a wake the pacing held",
		len(moments), paceStale, paceRoots)
	if len(unpaced) > 0 {
		t.Fatalf("%d of the run's wakes say no pacing could have held them, want none: this wave holds no controller's claim and no exempt request, so every wake of it is paced; the claims are %v",
			len(unpaced), unpaced)
	}
	if len(moments) < len(wave) {
		t.Fatalf("%d wakes were read from the daemon's lines, want at least the wave's %d: a window counted over fewer wakes than ran proves nothing",
			len(moments), len(wave))
	}
}
