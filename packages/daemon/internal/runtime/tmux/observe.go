package tmux

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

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
	shimFile, launcherFile := r.paneTokenFlags(token)
	var found runtime.Locator
	for _, line := range strings.Split(result.stdout, "\n") {
		fields := strings.SplitN(line, "\t", 5)
		if len(fields) != 5 || fields[3] != "0" || !strings.Contains(fields[4], stamp) {
			continue
		}
		pane := &runtime.TmuxLocator{Window: fields[1], Pane: fields[0]}
		switch {
		case strings.Contains(fields[4], launcherFile):
			pane.Generation = generation
		case !strings.Contains(fields[4], shimFile):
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
	}
	return found, found.Claim != "", nil
}

func (r *Runtime) paneTokenFlags(token claim.Token) (shim, launcher string) {
	bootFile := runtime.SecretFilePath(r.stateDir, string(token))
	return " --boot-token-file " + shellprefix.Word(bootFile) + " ", launcherTokenFlag(bootFile)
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
	for _, obs := range r.endedReplacements(ctx) {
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
	unlocatedScopes := map[claim.Token]bool{}
	for _, entry := range known {
		if err := entry.Validate(); err != nil {
			return fmt.Errorf("reconcile orphans: %w", err)
		}
		if entry.Locator == nil {
			if entry.UnresolvedScope {
				unlocatedScopes[entry.Claim] = true
			}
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
			retained = append(retained, retainedPane{locator: *entry.Locator, pane: pane, inc: inc, generation: entry.Generation})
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
	scopeFlags := make([]string, 0, 2*len(unlocatedScopes))
	for token := range unlocatedScopes {
		shim, launcher := r.paneTokenFlags(token)
		scopeFlags = append(scopeFlags, shim, launcher)
	}
	if len(scopeFlags) > 0 {
		if err := r.protectUnlocatedScopeWindows(ctx, scopeFlags, knownWindows); err != nil {
			return errors.Join(identity, err)
		}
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
			if pane.holdsUnlocatedScope(scopeFlags) || now.Sub(pane.activity) < grace {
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

func (r *Runtime) protectUnlocatedScopeWindows(ctx context.Context, flags []string, windows map[string]bool) error {
	listed, err := r.run(ctx, listAllPanesArgv(r.socket))
	if err != nil || targetAbsent(listed) {
		return err
	}
	if listed.exitCode != 0 {
		return fmt.Errorf("reconcile orphans: list-panes%s", exited(listed))
	}
	for _, pane := range readUnknownPanes(listed.stdout, r.socket, nil) {
		if pane.holdsUnlocatedScope(flags) {
			windows[pane.window] = true
		}
	}
	return nil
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
	id, window, command string
	activity            time.Time
}

func (pane ownedPane) holdsUnlocatedScope(flags []string) bool {
	if len(flags) == 0 {
		return false
	}
	command := unescapePaneCommand(pane.command)
	return slices.ContainsFunc(flags, func(flag string) bool { return strings.Contains(command, flag) })
}

func unescapePaneCommand(command string) string {
	if !strings.Contains(command, `\`) {
		return command
	}
	var text strings.Builder
	text.Grow(len(command))
	for i := 0; i < len(command); i++ {
		if command[i] == '\\' && i+1 < len(command) {
			switch command[i+1] {
			case 'n':
				text.WriteByte('\n')
				i++
				continue
			case 't':
				text.WriteByte('\t')
				i++
				continue
			}
			if c, width, ok := valueEscape(command, i); ok {
				text.WriteByte(c)
				i += width - 1
				continue
			}
		}
		text.WriteByte(command[i])
	}
	return text.String()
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
		out = append(out, ownedPane{id: fields[0], window: fields[1], command: command, activity: activity})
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
