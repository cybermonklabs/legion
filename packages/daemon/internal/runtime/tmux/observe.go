package tmux

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const githubLaunchStamp = ": legion-github-launch-key="

func (r *Runtime) FindTaskProcess(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	loc, found, err := r.findTaskPane(ctx, token, generation)
	if found || err != nil {
		return loc, found, err
	}
	loc, runs, err := r.recordedLauncher(token)
	if err != nil || !runs || loc.Tmux.Generation > generation {
		return runtime.Locator{}, false, err
	}
	if loc.Tmux.Generation < generation {
		return runtime.Locator{}, false, fmt.Errorf("find the task process of %s at generation %d: the launcher %s of generation %d still runs",
			token, generation, loc.Incarnation, loc.Tmux.Generation)
	}
	return loc, true, nil
}

func (*Runtime) TaskProcessMissProvesAbsence() bool { return true }

func (r *Runtime) findTaskPane(ctx context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	result, err := r.run(ctx, utf8Argv(r.socket, "list-panes", "-a", "-F",
		"#{pane_id}\t#{window_id}\t#{pane_pid}\t#{pane_dead}\t#{pane_start_command}"))
	if err != nil || targetAbsent(result) {
		return runtime.Locator{}, false, err
	}
	if result.exitCode != 0 {
		return runtime.Locator{}, false, fmt.Errorf("find the task process: list-panes%s", exited(result))
	}
	stamp := "export LEGION_GENERATION=" + strconv.FormatUint(generation, 10) + " && "
	bootFile := filepath.Join(runtime.SecretsDir(r.stateDir), string(token))
	shimFile, launcherFile := " --boot-token-file "+shellprefix.Word(bootFile)+" ", launcherTokenFlag(bootFile)
	var found runtime.Locator
	for _, line := range strings.Split(result.stdout, "\n") {
		fields := strings.SplitN(line, "\t", 5)
		if len(fields) != 5 || fields[3] != "0" {
			continue
		}
		_, command, stamped := strings.Cut(fields[4], stamp)
		if !stamped {
			continue
		}
		pane := &runtime.TmuxLocator{Window: fields[1], Pane: fields[0]}
		switch {
		case strings.Contains(command, launcherFile):
			pane.Generation = generation
		case !strings.Contains(command, shimFile):
			continue
		}
		pid, err := strconv.Atoi(fields[2])
		if err != nil || pid <= 0 {
			return runtime.Locator{}, false, fmt.Errorf("the task pane %s has invalid PID %q", fields[0], fields[2])
		}
		ticks, alive, err := r.startTicks(pid)
		if err != nil {
			return runtime.Locator{}, false, err
		}
		if !alive {
			continue
		}
		if found.Claim != "" {
			return runtime.Locator{}, false, fmt.Errorf("more than one tmux pane serves %s at generation %d", token, generation)
		}
		found = runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token,
			Incarnation: incarnation{pid: pid, ticks: ticks}.String(),
			Tmux:        pane}
		if marker, stamped := strings.CutPrefix(command, githubLaunchStamp); stamped {
			if thumbprint, _, ok := strings.Cut(marker, " && "); ok {
				found.GitHubEnrollmentThumbprint = thumbprint
			}
		}
	}
	return found, found.Claim != "", nil
}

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
		r.keepAdoptedPaneSessions(located, known)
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

var panePrograms = []string{"worker-shim", "pane-host"}

func readUnknownPanes(stdout, owner string, known map[string]bool) []ownedPane {
	var out []ownedPane
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) < 5 || !paneID.MatchString(fields[0]) || fields[1] == "" || known[fields[0]] || fields[2] != owner {
			continue
		}
		command := strings.Join(fields[3:len(fields)-1], "\t")
		if !slices.ContainsFunc(panePrograms, func(program string) bool { return strings.Contains(command, program) }) {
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
