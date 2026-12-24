package tmux

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	out := make(chan runtime.Observation)
	go r.refreshGitHubCredentialsEvery(ctx, gitHubRefreshInterval)
	go func() {
		defer close(out)
		period := r.clock.NewTimer(r.probeInterval)
		defer period.Stop()
		for r.sweep(ctx, out) {
			select {
			case <-ctx.Done():
				return
			case <-period.C():
				period.Reset(r.probeInterval)
			}
		}
	}()
	return out, nil
}

func (r *Runtime) sweep(ctx context.Context, out chan<- runtime.Observation) bool {
	for _, loc := range r.displacedLocators() {
		select {
		case <-ctx.Done():
			return false
		case out <- r.displacedObservation(loc):
		}
		r.forgetDisplaced(loc)
	}
	for _, obs := range r.endedReplacements() {
		select {
		case <-ctx.Done():
			return false
		case out <- obs:
		}
		r.forgetReplacement(obs.Locator)
	}
	for _, entry := range r.trackedProcesses() {
		obs, err := r.Probe(ctx, entry.locator)
		if err != nil {
			if ctx.Err() != nil {
				return false
			}
			r.log.Error("tmux runtime: probe failed", "claim", entry.locator.Claim, "err", err)
			obs = runtime.Observation{
				Locator: entry.locator, Kind: runtime.Uncertain, At: r.now(), Detail: "probe failed: " + err.Error(),
			}
		}
		select {
		case <-ctx.Done():
			return false
		case out <- obs:
		}
		if obs.Kind == runtime.Gone || obs.Kind == runtime.NotRecordedProcess {
			r.untrack(entry.locator)
		}
	}
	return ctx.Err() == nil
}

func (r *Runtime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	var located, foreigners []runtime.Locator
	var retained []retainedPane
	for _, entry := range known {
		if err := entry.Validate(); err != nil {
			return fmt.Errorf("reconcile orphans: %w", err)
		}
		if entry.Locator == nil {
			continue
		}
		if r.foreign(*entry.Locator) {
			foreigners = append(foreigners, *entry.Locator)
			continue
		}
		pane, inc, err := r.paneOf(*entry.Locator)
		if err != nil {
			return fmt.Errorf("reconcile orphans: %w", err)
		}
		if r.pane == nil {
			located = append(located, *entry.Locator)
		} else {
			retained = append(retained, retainedPane{locator: *entry.Locator, pane: pane, inc: inc})
		}
	}
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	var identity error
	if r.pane != nil {
		located, identity = r.reconcilePaneUsers(ctx, retained)
	}
	r.adoptExactly(located)
	if r.paneBroker != nil {
		r.keepAdoptedPaneSessions(located)
	}
	r.displaceExactly(foreigners)
	knownWindows, knownPanes := map[string]bool{}, map[string]bool{}
	for _, entry := range r.trackedProcesses() {
		knownWindows[entry.locator.Tmux.Window] = true
		knownPanes[entry.locator.Tmux.Pane] = true
	}
	var failures []error
	if identity != nil {
		failures = append(failures, identity)
	}

	windows, err := r.run(ctx, listOwnedWindowsArgv(r.socket, r.socket))
	if err != nil {
		return err
	}
	if windows.exitCode != 0 && !targetAbsent(windows) {
		return fmt.Errorf("reconcile orphans: list-windows%s", exited(windows))
	}
	if windows.exitCode == 0 {
		now := r.now()
		for _, window := range readUnknownWindows(windows.stdout, r.socket, knownWindows) {
			if now.Sub(window.activity) < grace {
				continue
			}
			r.log.Warn("tmux runtime: killing an orphaned window", "window", window.id)
			if err := r.kill(ctx, killWindowArgv(r.socket, window.id), window.id); err != nil {
				failures = append(failures, err)
			}
		}
	}

	panes, err := r.run(ctx, listAllPanesArgv(r.socket))
	if err != nil {
		return err
	}
	if panes.exitCode != 0 && !targetAbsent(panes) {
		return errors.Join(append(failures, fmt.Errorf("reconcile orphans: list-panes%s", exited(panes)))...)
	}
	if panes.exitCode == 0 {
		now := r.now()
		for _, pane := range readUnknownPanes(panes.stdout, r.socket, knownPanes) {
			if now.Sub(pane.activity) < grace {
				continue
			}
			r.log.Warn("tmux runtime: killing an orphaned pane", "pane", pane.id, "window", pane.window)
			if err := r.kill(ctx, killPaneArgv(r.socket, pane.id), pane.id); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}

func (r *Runtime) kill(ctx context.Context, argv []string, target string) error {
	res, err := r.run(ctx, argv)
	if err != nil {
		return err
	}
	if res.exitCode != 0 && !paneGoneStderr.MatchString(res.stderr) && !windowGoneStderr.MatchString(res.stderr) {
		return fmt.Errorf("reconcile orphans: %s %s%s", verb(argv), target, exited(res))
	}
	return nil
}

type ownedWindow struct {
	id       string
	activity time.Time
}

func readUnknownWindows(stdout, owner string, known map[string]bool) []ownedWindow {
	var out []ownedWindow
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || !windowID.MatchString(fields[0]) || known[fields[0]] || fields[1] != owner {
			continue
		}
		activity, ok := unixSeconds(fields[2])
		if !ok {
			continue
		}
		out = append(out, ownedWindow{id: fields[0], activity: activity})
	}
	return out
}

type ownedPane struct {
	id, window string
	activity   time.Time
}

func readUnknownPanes(stdout, owner string, known map[string]bool) []ownedPane {
	var out []ownedPane
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) < 5 || !paneID.MatchString(fields[0]) || fields[1] == "" || known[fields[0]] || fields[2] != owner {
			continue
		}
		if !strings.Contains(strings.Join(fields[3:len(fields)-1], "\t"), "worker-shim") {
			continue
		}
		activity, ok := unixSeconds(fields[len(fields)-1])
		if !ok {
			continue
		}
		out = append(out, ownedPane{id: fields[0], window: fields[1], activity: activity})
	}
	return out
}

func unixSeconds(field string) (time.Time, bool) {
	seconds, err := strconv.ParseInt(field, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0), true
}

func engineLaunchMarker(launch runtime.EngineLaunch) (string, error) {
	attempt, err := uuid.Parse(launch.AttemptID)
	if err != nil {
		return "", fmt.Errorf("invalid tmux launch attempt ID: %w", err)
	}
	session, err := uuid.Parse(launch.SessionID)
	if err != nil {
		return "", fmt.Errorf("invalid tmux launch session ID: %w", err)
	}
	return fmt.Sprintf(": legion-engine-%x-%s-%s-%d ", string(launch.Claim), attempt, session, launch.Generation), nil
}

// FindEngineLaunch reads the command tmux recorded when it created the pane. Unlike a stamp
// written after new-window returns, the command survives loss of the launch reply.
func (r *Runtime) FindEngineLaunch(ctx context.Context, launch runtime.EngineLaunch) (runtime.LocatedEngineLaunch, bool, error) {
	marker, err := engineLaunchMarker(launch)
	if err != nil {
		return runtime.LocatedEngineLaunch{}, false, err
	}
	prefix := shell + ` -c "` + marker
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	panes, err := r.run(ctx, utf8Argv(r.socket, "list-panes", "-a", "-F",
		"#{pane_id}\t#{window_id}\t#{pane_pid}\t#{pane_dead}\t#{pane_start_command}"))
	if err != nil {
		return runtime.LocatedEngineLaunch{}, false, err
	}
	if panes.exitCode != 0 {
		if targetAbsent(panes) {
			return runtime.LocatedEngineLaunch{}, false, nil
		}
		return runtime.LocatedEngineLaunch{}, false, fmt.Errorf("read the panes for engine attempt %s%s", launch.AttemptID, exited(panes))
	}
	var found runtime.LocatedEngineLaunch
	for _, line := range strings.Split(panes.stdout, "\n") {
		fields := strings.SplitN(line, "\t", 5)
		if len(fields) != 5 || fields[3] == "1" {
			continue
		}
		recorded, matches := strings.CutPrefix(fields[4], prefix)
		if !matches {
			continue
		}
		pid, err := strconv.Atoi(fields[2])
		if err != nil || pid <= 0 || !paneID.MatchString(fields[0]) || !windowID.MatchString(fields[1]) {
			return runtime.LocatedEngineLaunch{}, false, fmt.Errorf("tmux did not identify the live pane for engine attempt %s", launch.AttemptID)
		}
		ticks, alive, err := r.startTicks(pid)
		if err != nil {
			return runtime.LocatedEngineLaunch{}, false, err
		}
		if !alive {
			continue
		}
		inc := incarnation{pid: pid, ticks: ticks}
		verdict, err := r.verifyPane(ctx, fields[0], inc)
		if err != nil {
			return runtime.LocatedEngineLaunch{}, false, err
		}
		switch verdict.reason {
		case reasonPaneGone, reasonPidMismatch, reasonStatUnreadable, reasonStartMismatch:
			continue
		case reasonVerified:
		default:
			return runtime.LocatedEngineLaunch{}, false, fmt.Errorf("tmux pane %s for engine attempt %s is not yet verifiable: %s",
				fields[0], launch.AttemptID, describeVerdict(fields[0], inc, verdict))
		}
		if found.Locator.Tmux != nil {
			return runtime.LocatedEngineLaunch{}, false, fmt.Errorf("multiple live panes claim engine attempt %s", launch.AttemptID)
		}
		field, _, ended := strings.Cut(recorded, " && ")
		name, hasRepository := strings.CutPrefix(field, "repository=")
		if !ended || !hasRepository || name == "" {
			return runtime.LocatedEngineLaunch{}, false, fmt.Errorf("the tmux start record for engine attempt %s has no repository identity", launch.AttemptID)
		}
		var repository ghrepo.Repository
		if name != "-" {
			repository, err = ghrepo.Parse("the tmux start record's repository", name)
			if err != nil {
				return runtime.LocatedEngineLaunch{}, false, err
			}
		}
		found = runtime.LocatedEngineLaunch{
			Locator: runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: launch.Claim, Incarnation: inc.String(),
				Tmux: &runtime.TmuxLocator{Pane: fields[0], Window: fields[1]}},
			Repository: repository,
		}
	}
	return found, found.Locator.Tmux != nil, nil
}
