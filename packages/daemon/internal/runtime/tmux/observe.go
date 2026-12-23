package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A separate worker retries recorded revocations without making a stop wait for Cipher.
func (r *Runtime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	out := make(chan runtime.Observation)
	go r.refreshGitHubCredentialsEvery(ctx, gitHubRefreshInterval)
	if r.githubSession != nil {
		go r.revokeStoppedGitHubLaunches(ctx)
	}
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

type pendingTmuxStopStore interface {
	PendingTmuxStops(context.Context, string) ([]runtime.Locator, error)
	ClearPendingTmuxStop(context.Context, runtime.Locator) error
}

// ReplayPendingTmuxStops finishes write-first stops whose claim no longer holds
// the active locator. Stop verifies the old pane before journaling revocation.
func (r *Runtime) ReplayPendingTmuxStops(ctx context.Context, project string, store pendingTmuxStopStore) error {
	stops, err := store.PendingTmuxStops(ctx, project)
	if err != nil {
		return fmt.Errorf("read pending tmux stops: %w", err)
	}
	var failures []error
	for _, loc := range stops {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := r.stopRecordedTmuxLaunch(ctx, loc)
		if err == nil {
			err = store.ClearPendingTmuxStop(ctx, loc)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("stop %s at %s: %w", loc.Claim, loc.Incarnation, err))
		}
	}
	return errors.Join(failures...)
}

func (r *Runtime) revokeStoppedGitHubLaunches(ctx context.Context) {
	period := r.clock.NewTimer(r.probeInterval)
	defer period.Stop()
	for ctx.Err() == nil {
		if err := r.retryGitHubRevocations(ctx); err != nil && ctx.Err() == nil {
			r.log.Warn("tmux runtime: could not drain the GitHub enrollment revocation journal", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-period.C():
			period.Reset(r.probeInterval)
		}
	}
}

func (r *Runtime) pendingGitHubRevocations() (*os.File, []os.DirEntry, error) {
	r.revocationMu.Lock()
	defer r.revocationMu.Unlock()
	dir, err := r.openGitHubRevocationDir()
	if err != nil {
		return nil, nil, err
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		dir.Close()
		return nil, nil, err
	}
	return dir, entries, nil
}

func (r *Runtime) retryGitHubRevocations(ctx context.Context) error {
	dir, entries, err := r.pendingGitHubRevocations()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		id := entry.Name()
		if !entry.IsDir() || !paneuser.ValidGitHubEnrollmentID(id) {
			continue
		}
		if err := r.revokeGitHubLaunch(ctx, id); err != nil {
			if ctx.Err() == nil {
				r.log.Warn("tmux runtime: could not revoke a stopped pane's GitHub enrollment; will retry", "enrollment", id, "err", err)
			}
			continue
		}
		if err := r.removeGitHubLaunchKey(id); err != nil {
			r.log.Warn("tmux runtime: could not remove a revoked launch's key", "enrollment", id, "err", err)
			continue
		}
		r.revocationMu.Lock()
		err := removeGitHubLaunchPath(filepath.Join(dir.Name(), id))
		if err == nil {
			err = dir.Sync()
		}
		r.revocationMu.Unlock()
		if err != nil {
			r.log.Warn("tmux runtime: could not remove a completed GitHub revocation record", "enrollment", id, "err", err)
		}
	}
	return nil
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
		obs = r.finishGoneObservation(obs)
		select {
		case <-ctx.Done():
			return false
		case out <- obs:
		}
		if obs.Kind == runtime.Gone {
			r.forgetReplacement(obs.Locator)
		}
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

// reports on them from now on. Under dispatch_token_broker the runtime takes up each such pane's
// registration at the secrets broker from the record its launch left (keepAdoptedPaneSessions).
// Under runtime.tmux.take_over, a located claim whose locator the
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
