//go:build e2e

package daemon

// The wake pacing driver's first-start case (first-start-settings-copies): the first daemon start
// of this build on each of four projects' own settings, read from private copies of the legion.yaml
// each project's daemon boots on (wakeFirstStartSettingsEnv). Each project's start is measured on a
// rig of its own, then the four again on four rigs booted back to back. Before each first start the
// rig makes what the pre-change daemon leaves at its stop, on this binary at that daemon's pacing:
// owed implementer launches waiting for their turn, sessions on the old plugin (one working, two
// idle) and a catch-up row held in the pacing. The first start then boots with the current plugin
// source, new launches on the current plugin, and the rate and burst the copy loads through the
// daemon's own loader; the case never sets that rate itself. The reads it judges by — the inventory
// at the stop, its join to the first start's wakes and the busiest minute — are
// wake_pacing_first_start_test.go's, which the package's ordinary build tests.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// wakeFirstStartLaunches is how many implementer launches each project's old start owes at its
	// boot: more than the old start lets out at wakeFirstStartOldRate before it stops, so its stop
	// leaves launches owed.
	wakeFirstStartLaunches = 10
	// wakeFirstStartOldRate and wakeFirstStartOldBurst are the old start's pacing: the value the
	// pre-change daemon gave the absent key, which the old start stands in for on this binary. No
	// first start the case measures runs at them unless the copy itself loads them.
	wakeFirstStartOldRate, wakeFirstStartOldBurst = 8, 1
	// wakeFirstStartWatchBound bounds the watch of the first starts, from the last of their boots.
	wakeFirstStartWatchBound = 4 * time.Minute
	// wakeFirstStartQuiet is how long a first start goes with no wake, once every owed wake ran,
	// before the watch counts it settled: the busiest minute is then behind it.
	wakeFirstStartQuiet = time.Minute
	// wakeFirstStartMatchWithin is how soon after a first start's boot a wake of an owed launch's
	// claim matches that launch.
	wakeFirstStartMatchWithin = 2 * time.Minute
	// wakeFirstStartSweep is the outbox's sweep in every boot of the case, as the held catch-up case
	// boots: the held row is caught before the next turn lets it out, and a restored row runs at
	// once.
	wakeFirstStartSweep = 50 * time.Millisecond
	// wakeFirstStartSeedMark begins each implementer's seed task; the model holds the first seed
	// turn that carries it.
	wakeFirstStartSeedMark = "FIRST-START-SEED "
)

func wakePluginFirstStarts(t *testing.T) {
	copies, err := wakeFirstStartReadSettings(os.Getenv(wakeFirstStartSettingsEnv), t.TempDir())
	if err != nil {
		t.Fatalf("settings-copy-input: %v", err)
	}
	evidence := t.TempDir()
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		evidence = filepath.Join(filepath.Dir(log), "first-start-settings-copies")
		if err := os.MkdirAll(evidence, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range copies {
		wakeFirstStartEvidence(t, evidence, "settings-"+s.Token+".json", s)
		fmt.Printf("   %s: %s (sha256 %s) loads worker_wakes_per_minute %d and worker_wake_burst %d; absent keys %v\n",
			s.Project, s.File, s.SHA256, s.Effective.Rate, s.Effective.Burst, s.Absent)
	}
	for _, s := range copies {
		t.Run("separate-"+s.Token, func(t *testing.T) {
			f := newWakeFirstStart(t, evidence, s, "separate")
			f.bootstrap()
			f.oldStart()
			f.firstStart()
			wakeFirstStartWatch([]*wakeFirstStart{f})
			f.judge()
		})
	}
	t.Run("overlapping", func(t *testing.T) {
		starts := make([]*wakeFirstStart, 0, len(copies))
		for _, s := range copies {
			f := newWakeFirstStart(t, evidence, s, "overlapping")
			f.bootstrap()
			starts = append(starts, f)
		}
		// The old starts run after every rig is up, one after another, so the first one's working
		// turn has been held for minutes, not for the four rigs' setup, when its first start boots.
		for _, f := range starts {
			f.oldStart()
		}
		// Back to back in this goroutine: each boot returns once its daemon serves.
		for _, f := range starts {
			f.firstStart()
		}
		wakeFirstStartWatch(starts)
		for _, f := range starts {
			f.judge()
		}
		wakeFirstStartOverlap(evidence, starts)
	})
}

// wakeFirstStart is one project's first start on its rig: the copy, the rig's model, the old plugin
// profile, the claims, what the old start left and when each boot began.
type wakeFirstStart struct {
	r                   *rig
	settings            wakeFirstStartSettings
	name                string
	model               *wakePluginModel
	oldContract         int
	oldHome, oldProfile string
	keys                []string
	implementers        []claim.Token
	architectKey        string
	architect           claim.Token

	// mu guards old, which the runtime reads at each launch (environment).
	mu  sync.Mutex
	old bool

	held        *heldRequest
	launched    []claim.Token
	working     claim.Token
	idles       []claim.Token
	panes       map[claim.Token]*localPane
	generations map[claim.Token]uint64
	setupBooted time.Time
	oldBooted   time.Time
	oldStopped  time.Time
	oldMark     int
	heldRow     wakeFirstStartHeld
	inventory   wakeFirstStartInventory

	mark    int
	booted  time.Time
	watched time.Time
	settled bool
}

// newWakeFirstStart starts the rig of one project's first start in run (separate or overlapping),
// with its log under evidence/<token>-<run>, on a database of its own, with the copy's first-start
// settings applied, the old plugin installed in a profile of its own and one model every role of
// the rig takes its turns from.
func newWakeFirstStart(t *testing.T, evidence string, s wakeFirstStartSettings, run string) *wakeFirstStart {
	t.Helper()
	if os.Getenv(liveDaemonLogEnv) != "" {
		t.Setenv(liveDaemonLogEnv, filepath.Join(evidence, "daemon.log"))
	}
	f := &wakeFirstStart{settings: s, name: s.Token + "-" + run, old: true,
		panes: map[claim.Token]*localPane{}, generations: map[claim.Token]uint64{}}
	r := wakePluginRig(t, f.name)
	f.r = r
	// testDSN gives a test one database, and the overlapping run boots four daemons in one test: each
	// takes a clone of its own, as each project's daemon runs on a database of its own.
	dsn := testpg.Clone(t, "legion_daemon_run")
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		r.fails("own-database", "open %s's database: %v", f.name, err)
	}
	t.Cleanup(st.Close)
	if _, err := st.Migrate(context.Background()); err != nil {
		r.fails("own-database", "migrate %s's database: %v", f.name, err)
	}
	r.cfg.PostgresDSN, r.st = dsn, st
	s.Effective.apply(&r.cfg)
	oldRoot, _, contract := wakePluginOldTree(r)
	f.oldContract = contract
	work := t.TempDir()
	f.oldHome, f.oldProfile = filepath.Join(work, "old-home"), "older-plugin"
	installProofPlugins(t, oldRoot, work, f.oldHome, f.oldProfile, r.omp)
	f.model = newWakePluginModel(t, "first-start-"+f.name)
	wakePluginProfiles(r, r.home, r.profile, f.model)
	wakePluginProfiles(r, f.oldHome, f.oldProfile, f.model)
	overlay := wakePluginOverlay(r, f.model)
	r.rt.overlays = func(claim.Token) []string { return []string{overlay} }
	r.rt.claimEnvironment = f.environment
	for i := 1; i <= wakeFirstStartLaunches; i++ {
		key := fmt.Sprintf("%s-%d", r.cfg.Project, i)
		f.keys = append(f.keys, key)
		f.implementers = append(f.implementers, r.token(key, claim.RoleImplementer))
	}
	f.architectKey = fmt.Sprintf("%s-%d", r.cfg.Project, wakeFirstStartLaunches+1)
	f.architect = r.token(f.architectKey, claim.RoleArchitect)
	r.note("%s: %s's copy %s, applied %v, rig-bound %v; the first start runs at rate %d, burst %d",
		f.name, s.Project, s.File, s.Applied, s.RigBound, s.Effective.Rate, s.Effective.Burst)
	return f
}

// environment is a launch's environment: an implementer launches on the old plugin profile until
// the first start, as the pods the old daemon started ran the plugin of their day.
func (f *wakeFirstStart) environment(token claim.Token) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.old && slices.Contains(f.implementers, token) {
		return []string{"HOME=" + f.oldHome, "OMP_PROFILE=" + f.oldProfile}
	}
	return nil
}

func (f *wakeFirstStart) seedTask(key string) string {
	return wakeFirstStartSeedMark + key + " END"
}

// sessions are the old plugin's sessions the old start left running: the working one, then the
// two idle ones.
func (f *wakeFirstStart) sessions() []claim.Token {
	return append([]claim.Token{f.working}, f.idles...)
}

func (f *wakeFirstStart) boot() {
	f.r.t.Helper()
	f.r.bootWith(func(o *overrides) { o.outboxSweep = wakeFirstStartSweep })
}

// bootstrap brings the architect up, and the controller where the copy has the daemon launch it,
// on the current plugin, and stops the daemon: fixture bootstrap on this binary at the old
// daemon's pacing, with no plugin source, as the cutover cases boot.
func (f *wakeFirstStart) bootstrap() {
	r := f.r
	r.t.Helper()
	// With no plugin source, production's degraded mode accepts the old plugin's registration
	// unchanged in the old start too.
	r.cfg.Runtime.Kubernetes.Plugins = nil
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = wakeFirstStartOldRate, wakeFirstStartOldBurst
	r.seed(rigSeed{issue: f.architectKey, phase: phase.Accepting, role: claim.RoleArchitect, task: "FIRST-START-ARCHITECT " + f.architectKey + " END"})
	f.setupBooted = time.Now()
	f.boot()
	wakePluginQuiet(r, f.architect)
	if r.cfg.ControllerLaunch == config.ControllerLaunchDaemon {
		controller := claim.ControllerToken(r.project)
		r.awaitReady(controller)
		wakePluginQuiet(r, controller)
	}
	r.d.stop()
}

// oldStart makes what the pre-change daemon leaves at its stop. It boots with every implementer's
// launch due on the old plugin at the old daemon's pacing and lets out three launches: the model
// holds the first seed turn, so that session is working at the stop, and the next two settle idle,
// while the rest wait for their turn. Right after a let-out an ordinary architect start makes the
// workflow write a catch-up that the pacing holds, and the daemon stops. The inventory is read from
// that boot's lines and from the held rows its stop left in the outbox.
func (f *wakeFirstStart) oldStart() {
	r := f.r
	r.t.Helper()
	seeds := make([]rigSeed, 0, len(f.keys))
	for _, key := range f.keys {
		seeds = append(seeds, rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer, task: f.seedTask(key)})
	}
	r.seed(seeds...)
	f.held = f.model.holdPrompt(wakeFirstStartSeedMark)
	r.t.Cleanup(f.held.let)
	f.oldMark, f.oldBooted = r.daemon.count(), time.Now()
	f.boot()
	wakePluginHeld(r, f.held)
	request, ok := f.model.requestCarryingAfter(time.Time{}, wakeFirstStartSeedMark)
	if !ok {
		r.fails("old-start-working-session", "the held seed turn left no request at the model")
	}
	for i, key := range f.keys {
		if strings.Contains(request.body, f.seedTask(key)) {
			f.working = f.implementers[i]
		}
	}
	if f.working == "" {
		r.fails("old-start-working-session", "the held model request carries no implementer's seed task")
	}
	wakePluginAwait(r, "old-start-lets-out-three-launches", 2*time.Minute, func() bool {
		f.launched = f.launchedSince(f.oldMark)
		return len(f.launched) >= 3 && slices.Contains(f.launched, f.working)
	})
	wakePluginAwait(r, "old-start-working-session", time.Minute, func() bool { return wakePluginInTurn(r.claim(f.working)) })
	for _, token := range f.launched {
		if token != f.working && len(f.idles) < 2 {
			f.idles = append(f.idles, token)
		}
	}
	for _, token := range f.idles {
		wakePluginQuiet(r, token)
	}
	for _, token := range f.sessions() {
		c, pane := r.claim(token), r.rt.current(token)
		if pane == nil || !pane.running() || c.PluginContract != f.oldContract {
			r.fails("old-start-old-plugin-sessions", "%s runs no process registered at the old plugin's contract %d: pane %+v, claim %+v", token, f.oldContract, pane, c)
		}
		f.panes[token], f.generations[token] = pane, c.Generation
	}
	if parked := wakeFirstStartJoins(r, f.oldMark); len(parked) == 0 {
		r.fails("old-start-parks-launches", "no launch of the old start waited for its turn at rate %d", wakeFirstStartOldRate)
	}
	ran := len(wakePluginLines(r, f.oldMark, wakePluginRan))
	wakePluginAwait(r, "old-start-next-let-out", time.Minute, func() bool { return len(wakePluginLines(r, f.oldMark, wakePluginRan)) > ran })
	start := wakePluginArchitectStart(r, f.architectKey)
	wakePluginAwait(r, "old-start-holds-a-catch-up", 30*time.Second, func() bool {
		held := f.heldRows(start)
		if len(held) > 0 {
			f.heldRow = held[0]
		}
		return len(held) > 0
	})
	r.d.stop()
	f.oldStopped = time.Now()
	f.inventory.Launches, f.inventory.Refreshes = wakeFirstStartOwedAtStop(wakeFirstStartLines(r, f.oldMark))
	f.inventory.Held = f.heldRows(0)
	if len(f.inventory.Launches) == 0 {
		r.fails("old-start-leaves-owed-launches", "the old start's stop left no launch waiting for its turn: %+v", f.inventory)
	}
	if !slices.ContainsFunc(f.inventory.Held, func(h wakeFirstStartHeld) bool { return h.Row == f.heldRow.Row }) {
		r.fails("old-start-holds-a-catch-up", "the held catch-up row %d was let out before the stop: held rows %+v", f.heldRow.Row, f.inventory.Held)
	}
	r.note("%s: the old start (rate %d, burst %d) let out %v, holds %s working and %v idle on the old plugin, and its stop left %d launches, %d refreshes and %d held rows owed",
		f.name, wakeFirstStartOldRate, wakeFirstStartOldBurst, f.launched, f.working, f.idles, len(f.inventory.Launches), len(f.inventory.Refreshes), len(f.inventory.Held))
}

// launchedSince is each implementer whose launch ran since mark, in the order of its first wake.
func (f *wakeFirstStart) launchedSince(mark int) []claim.Token {
	var launched []claim.Token
	for _, line := range wakePluginLines(f.r, mark, wakePluginRan) {
		token := claim.Token(fmt.Sprint(line.Attrs["claim"]))
		if line.Attrs["kind"] == "launch" && slices.Contains(f.implementers, token) && !slices.Contains(launched, token) {
			launched = append(launched, token)
		}
	}
	return launched
}

// heldRows is every catch-up row the outbox holds in the wake pacing (record.CatchUpHeldAt) after
// row after, with the moment its hold began.
func (f *wakeFirstStart) heldRows(after int64) []wakeFirstStartHeld {
	r := f.r
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select id, issue, payload from outbox
		where id > $1 and kind = 'notice' and payload->>'kind' = 'catch-up' and next_at = $2 order by id`, after, record.CatchUpHeldAt)
	if err != nil {
		r.fails("read-held-catch-ups", "%v", err)
	}
	defer rows.Close()
	var held []wakeFirstStartHeld
	for rows.Next() {
		var row wakeFirstStartHeld
		var payload []byte
		if err := rows.Scan(&row.Row, &row.Issue, &payload); err != nil {
			r.fails("read-held-catch-ups", "%v", err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			r.fails("read-held-catch-ups", "row %d: %v", row.Row, err)
		}
		row.HeldFrom = notice.PacedFrom
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		r.fails("read-held-catch-ups", "%v", err)
	}
	return held
}

// firstStart boots the daemon of this build's first start on the project: the current plugin
// source enabled, new launches on the current plugin, and the rate and burst the copy loads.
func (f *wakeFirstStart) firstStart() {
	r := f.r
	r.t.Helper()
	r.cfg.Runtime.Kubernetes.Plugins = wakePluginCurrentSources(r)
	f.mu.Lock()
	f.old = false
	f.mu.Unlock()
	r.cfg.WorkerWakesPerMinute, r.cfg.WorkerWakeBurst = f.settings.Effective.Rate, f.settings.Effective.Burst
	f.mark, f.booted = r.daemon.count(), time.Now()
	f.boot()
}

func (f *wakeFirstStart) join() wakeFirstStartJoin {
	return wakeFirstStartJoinBoot(f.inventory, wakeFirstStartLines(f.r, f.mark), f.booted, wakeFirstStartMatchWithin)
}

// settledAt is whether the first start has settled by now: every owed launch matched, every held
// row woken, and wakeFirstStartQuiet since its last wake, or since its boot where it woke nothing.
func (f *wakeFirstStart) settledAt(now time.Time) bool {
	join := f.join()
	if len(join.Unmatched) > 0 || slices.ContainsFunc(join.Restored, func(restore wakeFirstStartRestore) bool { return restore.Wake == nil }) {
		return false
	}
	last := f.booted
	for _, w := range join.Wakes {
		if w.At.After(last) {
			last = w.At
		}
	}
	return now.Sub(last) >= wakeFirstStartQuiet
}

// wakeFirstStartWatch watches first starts until each has settled (settledAt), or until
// wakeFirstStartWatchBound after the last of their boots, and records when the watch ended. The
// measured window of each is its boot to that end.
func wakeFirstStartWatch(starts []*wakeFirstStart) {
	end := starts[len(starts)-1].booted.Add(wakeFirstStartWatchBound)
	testwait.Holds(time.Until(end), time.Second, func() bool {
		now := time.Now()
		for _, f := range starts {
			if !f.settledAt(now) {
				return false
			}
		}
		return true
	})
	watched := time.Now()
	for _, f := range starts {
		f.watched, f.settled = watched, f.settledAt(watched)
	}
}

// judge writes the first start's evidence and then checks it, one step for each named assertion,
// so that every one of them is read even where an earlier one failed.
func (f *wakeFirstStart) judge() {
	r, s := f.r, f.settings
	r.t.Helper()
	lines := wakeFirstStartLines(r, f.mark)
	join := wakeFirstStartJoinBoot(f.inventory, lines, f.booted, wakeFirstStartMatchWithin)
	wakes := make([]time.Time, 0, len(join.Wakes))
	for _, w := range join.Wakes {
		wakes = append(wakes, w.At)
	}
	wakeWindow := wakeFirstStartWindowOf(wakes, f.booted, f.watched)
	requestWindow := wakeFirstStartWindowOf(f.model.requestTimes(), f.booted, f.watched)
	var oldLines []wakeFirstStartLine
	for _, line := range wakeFirstStartLines(r, f.oldMark)[:f.mark-f.oldMark] {
		if line.Message == wakePluginRan || strings.HasPrefix(line.Message, wakeFirstStartParked) || strings.HasPrefix(line.Message, wakeFirstStartDropped) ||
			line.Message == "legion daemon stopping" {
			oldLines = append(oldLines, line)
		}
	}
	wakePluginEvidence(r, "first-start-"+f.name+".json", map[string]any{
		"project": s.Project, "settingsFile": s.File, "settingsSHA256": s.SHA256, "rigProject": r.cfg.Project,
		"oldEffective": map[string]int{"rate": wakeFirstStartOldRate, "burst": wakeFirstStartOldBurst},
		"effective":    map[string]int{"rate": s.Effective.Rate, "burst": s.Effective.Burst},
		"setupBoot":    f.setupBooted,
		"oldStart": map[string]any{"booted": f.oldBooted, "stopped": f.oldStopped, "launched": f.launched, "working": f.working,
			"idle": f.idles, "heldRow": f.heldRow, "lines": oldLines},
		"inventory":  f.inventory,
		"firstStart": map[string]any{"booted": f.booted, "started": wakeFirstStartStartedAt(lines), "watchedUntil": f.watched, "settled": f.settled},
		"join":       join,
		"windows":    map[string]any{"wakes": wakeWindow, "modelRequests": requestWindow},
	})
	r.note("%s: first start at rate %d, burst %d: %d wakes, %d of %d owed launches matched, %d held rows; busiest minute %d wakes from %s and %d model requests from %s; settled %t",
		f.name, s.Effective.Rate, s.Effective.Burst, len(join.Wakes), len(join.Matched), len(f.inventory.Launches), len(join.Restored),
		wakeWindow.Count, clockAt(wakeWindow.Start), requestWindow.Count, clockAt(requestWindow.Start), f.settled)

	r.step(f.name+"-no-wakes-read", func() {
		if wakeWindow.Count == 0 || requestWindow.Count == 0 {
			r.fails("no-wakes-read", "the first start's read found %d wakes and %d model requests from %s to %s: a window that saw nothing measured nothing",
				wakeWindow.Count, requestWindow.Count, clockAt(f.booted), clockAt(f.watched))
		}
	})
	r.step(f.name+"-copy-rate-off", func() {
		if s.Effective.Rate != 0 || s.Effective.Burst != 1 {
			r.fails("copy-rate-off", "%s loads worker_wakes_per_minute %d and worker_wake_burst %d through this build's loader, want 0 and 1: the copy leaves out %v, and an absent rate paces nothing",
				s.File, s.Effective.Rate, s.Effective.Burst, s.Absent)
		}
		for _, w := range join.Wakes {
			if w.Fields["rate"] != float64(s.Effective.Rate) || w.Fields["burst"] != float64(s.Effective.Burst) {
				r.fails("copy-rate-off", "%s's %s wake at %s names rate %v and burst %v, want the copy's %d and %d",
					w.Claim, w.Kind, clockAt(w.At), w.Fields["rate"], w.Fields["burst"], s.Effective.Rate, s.Effective.Burst)
			}
		}
	})
	r.step(f.name+"-unpaced-first-start", func() {
		for _, w := range join.Wakes {
			if w.Fields["paced"] != false || w.Fields["waited"] != false {
				r.fails("unpaced-first-start", "%s's %s wake at %s was paced=%v waited=%v at rate %v, want neither: %v",
					w.Claim, w.Kind, clockAt(w.At), w.Fields["paced"], w.Fields["waited"], w.Fields["rate"], w.Fields)
			}
		}
		if len(join.Waits) > 0 {
			r.fails("unpaced-first-start", "%d launches waited for their turn in the wake pacing at the first start, the first %v: %v",
				len(join.Waits), join.Waits[0].Fields["claim"], join.Waits[0].Fields)
		}
	})
	r.step(f.name+"-no-boot-refresh", func() {
		sessions := f.sessions()
		var reads []map[string]any
		kept := true
		for _, token := range sessions {
			c, pane := r.claim(token), r.rt.current(token)
			same := pane == f.panes[token] && pane.running() && c.Generation == f.generations[token] && c.PluginContract == f.oldContract
			kept = kept && same
			reads = append(reads, map[string]any{"claim": token, "working": token == f.working, "pid": f.panes[token].pid,
				"generationAtStop": f.generations[token], "kept": same, "now": c})
		}
		wakePluginEvidence(r, "first-start-"+f.name+"-sessions.json", reads)
		if !kept {
			r.fails("no-boot-refresh", "an old-plugin session the old daemon left was relaunched by the first start: %v", reads)
		}
		for _, w := range join.Wakes {
			if slices.Contains(sessions, claim.Token(w.Claim)) {
				r.fails("no-boot-refresh", "the first start woke %s, an old-plugin session the old daemon left, with a %s wake at %s: %v", w.Claim, w.Kind, clockAt(w.At), w.Fields)
			}
		}
	})
	r.step(f.name+"-every-owed-launch-matched", func() {
		if len(join.Unmatched) > 0 {
			r.fails("every-owed-launch-matched", "%d of the %d launches the old start left owed have no wake within %s of the first start's boot: %+v",
				len(join.Unmatched), len(f.inventory.Launches), wakeFirstStartMatchWithin, join.Unmatched)
		}
	})
	r.step(f.name+"-restored-rows-woken", func() {
		for _, restore := range join.Restored {
			if restore.Restore == nil || restore.Wake == nil {
				r.fails("restored-rows-woken", "held row %d (issue %s, held from %s): restore line %v, wake %v, want both",
					restore.Held.Row, restore.Held.Issue, restore.Held.HeldFrom, restore.Restore, restore.Wake)
			}
		}
	})
}

// wakeFirstStartOverlap writes the overlapping run's sum — each daemon's boot and start, how far
// apart the starts were, and the busiest minute of the four projects' wakes and model requests
// taken together, with each project's share — and checks that the four started inside one minute.
func wakeFirstStartOverlap(evidence string, starts []*wakeFirstStart) {
	r := starts[0].r
	r.t.Helper()
	booted, started := map[string]time.Time{}, map[string]time.Time{}
	wakes, requests := map[string][]time.Time{}, map[string][]time.Time{}
	var moments []time.Time
	from, to := starts[0].booted, starts[0].watched
	for _, f := range starts {
		lines := wakeFirstStartLines(f.r, f.mark)
		token := f.settings.Token
		booted[token], started[token] = f.booted, wakeFirstStartStartedAt(lines)
		moments = append(moments, started[token])
		for _, line := range lines {
			if line.Message == wakePluginRan {
				wakes[token] = append(wakes[token], line.At)
			}
		}
		requests[token] = f.model.requestTimes()
		if f.booted.Before(from) {
			from = f.booted
		}
	}
	span, named := wakeFirstStartSpan(moments)
	wakeUnion, requestUnion := wakeFirstStartUnionOf(wakes, from, to), wakeFirstStartUnionOf(requests, from, to)
	wakeFirstStartEvidence(r.t, evidence, "first-start-overlap-sum.json", map[string]any{
		"booted": booted, "started": started, "span": span.String(), "everyStartNamed": named,
		"wakes": wakeUnion, "modelRequests": requestUnion,
	})
	r.note("overlapping: the four daemons started %s apart; busiest minute of the four together %d wakes %v and %d model requests %v",
		span, wakeUnion.Count, wakeUnion.Shares, requestUnion.Count, requestUnion.Shares)
	r.step("overlapping-starts", func() {
		if !named || span >= time.Minute {
			r.fails("overlapping-starts", "the four daemons said they started %s apart (every start named: %t): %v, want inside one minute", span, named, started)
		}
	})
}

// wakeFirstStartLines is the rig daemon's lines from mark on, as the first-start reads take them.
func wakeFirstStartLines(r *rig, mark int) []wakeFirstStartLine {
	var lines []wakeFirstStartLine
	for _, line := range wakePluginLines(r, mark, "") {
		lines = append(lines, wakeFirstStartLine{At: line.at, Message: line.Message, Fields: line.Attrs})
	}
	return lines
}

// wakeFirstStartJoins is every line since mark of a launch that joined the wake pacing to wait.
func wakeFirstStartJoins(r *rig, mark int) []loggedRecord {
	var joins []loggedRecord
	for _, line := range wakePluginLines(r, mark, "") {
		if strings.HasPrefix(line.Message, wakeFirstStartParked) {
			joins = append(joins, line)
		}
	}
	return joins
}

// wakeFirstStartStartedAt is when the daemon of lines said it started, the zero time where it did
// not.
func wakeFirstStartStartedAt(lines []wakeFirstStartLine) time.Time {
	for _, line := range lines {
		if line.Message == "legion daemon started" {
			return line.At
		}
	}
	return time.Time{}
}

func wakeFirstStartEvidence(t *testing.T, dir, name string, value any) {
	t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
	writeProofFile(t, filepath.Join(dir, name), string(body)+"\n")
}

// requestTimes is when each request reached the model.
func (m *wakePluginModel) requestTimes() []time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	times := make([]time.Time, 0, len(m.seen))
	for _, seen := range m.seen {
		times = append(times, seen.at)
	}
	return times
}
