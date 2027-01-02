package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/procchildren"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.PaneUserHelloChecker = (*Runtime)(nil)

type paneReplacement struct {
	locator runtime.Locator
	scope   *runtime.ExecutionScope
	detail  string
	ended   bool
}

func (p *trackedProcess) paneUserTrusted() bool {
	return p.issue != "" || p.paneUserConfirmed
}

func (r *Runtime) CheckPaneUserHello(token claim.Token) error {
	if r.pane == nil {
		return nil
	}
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	for _, entry := range r.tracked {
		if entry.locator.Claim == token && entry.paneUserTrusted() {
			return nil
		}
	}
	return fmt.Errorf("the claim %s runs no process this daemon has confirmed runs as runtime.tmux.pane_user %s: its retained pane waits for a reconciliation to read its user, or to replace it", token, r.pane.Account().Name)
}

func (r *Runtime) paneUserUnconfirmed(loc runtime.Locator) bool {
	if r.pane == nil {
		return false
	}
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	entry := r.tracked[loc.Incarnation]
	return entry == nil || entry.locator.Claim != loc.Claim || !entry.paneUserTrusted()
}

type retainedPane struct {
	locator    runtime.Locator
	pane       string
	inc        incarnation
	generation uint64
}

func (r *Runtime) reconcilePaneUsers(ctx context.Context, located []retainedPane) ([]runtime.Locator, error) {
	kept := make([]runtime.Locator, 0, len(located))
	account := r.pane.Account()
	var failures []error
	for _, p := range located {
		loc := p.locator
		r.trackedMu.Lock()
		entry := r.tracked[loc.Incarnation]
		confirmed := entry != nil && entry.locator.Claim == loc.Claim && entry.paneUserTrusted()
		replacement, replaced := r.paneReplaced[loc.Incarnation]
		r.trackedMu.Unlock()
		switch {
		case replaced && replacement.locator.Claim == loc.Claim:
			r.awaitReplacementEnded(ctx, loc)
			continue
		case confirmed:
			kept = append(kept, loc)
			continue
		}
		uid, verified, err := r.readPaneUser(ctx, p)
		if err != nil {
			failures = append(failures, fmt.Errorf("read the pane user of %s: %w", loc.Claim, err))
			kept = append(kept, loc)
			continue
		}
		if !verified {
			kept = append(kept, loc)
			continue
		}
		if uid == account.UID {
			r.trackedMu.Lock()
			adopted := trackedProcess{locator: loc}
			if existing, ok := r.tracked[loc.Incarnation]; ok {
				adopted = *existing
			}
			adopted.locator, adopted.paneUserConfirmed = loc, true
			r.tracked[loc.Incarnation] = &adopted
			r.trackedMu.Unlock()
			kept = append(kept, loc)
			continue
		}
		scope, err := r.recordPaneUserStop(ctx, p, uid, account)
		if err != nil {
			failures = append(failures, err)
			kept = append(kept, loc)
			continue
		}
		detail := fmt.Sprintf("its pane's worker shim ran as uid %d, and runtime.tmux.pane_user is %s (uid %d): the daemon stopped that pane", uid, account.Name, account.UID)
		r.log.Warn("tmux runtime: stopping a pane whose agent runs as another Unix user than the pane user",
			"claim", loc.Claim, "pane", p.pane, "uid", uid, "pane_user", account.Name)
		if err := r.stop(ctx, loc); err != nil {
			failures = append(failures, fmt.Errorf("replace the pane of %s, whose shim runs as uid %d and not as the pane user %s: %w", loc.Claim, uid, account.Name, err))
			kept = append(kept, loc)
			continue
		}
		r.trackedMu.Lock()
		if r.paneReplaced == nil {
			r.paneReplaced = map[string]paneReplacement{}
		}
		r.paneReplaced[loc.Incarnation] = paneReplacement{locator: loc, scope: scope, detail: detail}
		r.trackedMu.Unlock()
		r.awaitReplacementEnded(ctx, loc)
	}
	r.trackedMu.Lock()
	for incarnation, replacement := range r.paneReplaced {
		if !slices.ContainsFunc(located, func(p retainedPane) bool {
			return p.locator.Incarnation == incarnation && p.locator.Claim == replacement.locator.Claim
		}) {
			delete(r.paneReplaced, incarnation)
		}
	}
	r.trackedMu.Unlock()
	return kept, errors.Join(failures...)
}

func (r *Runtime) recordPaneUserStop(ctx context.Context, p retainedPane, uid int, account paneuser.Account) (*runtime.ExecutionScope, error) {
	generation := p.locator.Tmux.Generation
	if generation == 0 {
		generation = p.generation
	}
	if generation == 0 || r.executionScopes == nil {
		return nil, nil
	}
	scope, found, err := r.storedScope(ctx, p.locator, generation)
	if err != nil || !found || !scope.EndedAt.IsZero() {
		return nil, err
	}
	scope.StopReason = fmt.Sprintf("the pane user is no longer allowed: its process ran as uid %d and runtime.tmux.pane_user is %s (uid %d)", uid, account.Name, account.UID)
	if err := r.executionScopes.RequestExecutionScopeStop(ctx, scope); err != nil {
		return nil, err
	}
	return &scope, nil
}

func (r *Runtime) readPaneUser(ctx context.Context, p retainedPane) (uid int, verified bool, err error) {
	v, err := r.verifyPane(ctx, p.pane, p.inc)
	if err == nil && v.reason == reasonListingFailed {
		err = errors.New(describeVerdict(p.pane, p.inc, v))
	}
	if err != nil {
		return 0, false, err
	}
	if !v.verified() {
		return 0, false, nil
	}
	uid, err = r.paneShimUID(p.inc)
	if err != nil {
		return 0, false, err
	}
	return uid, true, nil
}

func (r *Runtime) awaitReplacementEnded(ctx context.Context, loc runtime.Locator) {
	if r.replacementEnded(ctx, loc) {
		return
	}
	deadline := r.clock.NewTimer(r.stopGrace)
	defer deadline.Stop()
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C():
			r.replacementEnded(ctx, loc)
			return
		case <-tick.C:
			if r.replacementEnded(ctx, loc) {
				return
			}
		}
	}
}

func (r *Runtime) replacementEnded(ctx context.Context, loc runtime.Locator) bool {
	r.trackedMu.Lock()
	replacement, ok := r.paneReplaced[loc.Incarnation]
	r.trackedMu.Unlock()
	if !ok || replacement.locator.Claim != loc.Claim {
		return false
	}
	if replacement.ended {
		return true
	}
	if !r.provePaneReplacement(ctx, replacement) {
		return false
	}
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	if held, ok := r.paneReplaced[loc.Incarnation]; ok && held.locator.Claim == loc.Claim {
		held.ended = true
		r.paneReplaced[loc.Incarnation] = held
	}
	return true
}

func (r *Runtime) provePaneReplacement(ctx context.Context, p paneReplacement) bool {
	if p.scope != nil {
		kind, err := r.scopeEndFromPane(ctx, p.locator)
		if err == nil && kind != "" {
			err = r.executionScopes.ResolveExecutionScope(ctx, p.scope.End(kind, r.now()))
		}
		if err != nil {
			r.log.Warn("tmux runtime: could not record the end of the replaced pane", "claim", p.locator.Claim, "err", err)
		}
		return err == nil && kind != ""
	}
	_, inc, err := r.paneOf(p.locator)
	if err != nil {
		return false
	}
	ticks, alive, err := r.startTicks(inc.pid)
	return err == nil && (!alive || ticks != inc.ticks)
}

func (r *Runtime) endedReplacements(ctx context.Context) []runtime.Observation {
	r.trackedMu.Lock()
	pending := make([]runtime.Locator, 0, len(r.paneReplaced))
	for _, replacement := range r.paneReplaced {
		pending = append(pending, replacement.locator)
	}
	r.trackedMu.Unlock()
	var out []runtime.Observation
	for _, loc := range pending {
		if obs, ok := r.replacementObservation(ctx, loc); ok {
			out = append(out, obs)
		}
	}
	slices.SortFunc(out, func(a, b runtime.Observation) int {
		return strings.Compare(string(a.Locator.Claim), string(b.Locator.Claim))
	})
	return out
}

func (r *Runtime) replacementObservation(ctx context.Context, loc runtime.Locator) (runtime.Observation, bool) {
	if !r.replacementEnded(ctx, loc) {
		return runtime.Observation{}, false
	}
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	replacement := r.paneReplaced[loc.Incarnation]
	return runtime.Observation{Locator: loc, Kind: runtime.Gone, At: r.now(), Displaced: true, Detail: replacement.detail}, true
}

func (r *Runtime) isReplacement(loc runtime.Locator) bool {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	replacement, ok := r.paneReplaced[loc.Incarnation]
	return ok && replacement.locator.Claim == loc.Claim
}

func (r *Runtime) forgetReplacement(loc runtime.Locator) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	if replacement, ok := r.paneReplaced[loc.Incarnation]; ok && replacement.locator.Claim == loc.Claim {
		delete(r.paneReplaced, loc.Incarnation)
	}
}

func (r *Runtime) paneShimUID(root incarnation) (int, error) {
	_, uid, err := r.paneShim(root)
	return uid, err
}

func (r *Runtime) paneShim(root incarnation) (pid, uid int, err error) {
	process, uid, err := r.paneProgram(root, "worker shim", isPaneProgram)
	return process.pid, uid, err
}

func (r *Runtime) paneProgram(root incarnation, program string, matches func([]byte) bool) (incarnation, int, error) {
	const maxDepth, maxProcesses = 4, 32
	var found []struct {
		process incarnation
		uid     int
	}
	visited := 0
	var walk func(current incarnation, depth int) error
	walk = func(current incarnation, depth int) error {
		visited++
		if depth > maxDepth || visited > maxProcesses {
			return fmt.Errorf("the processes below the pane's process %d pass the bound of %d processes %d deep this read follows", root.pid, maxProcesses, maxDepth)
		}
		status, err := r.readProc(fmt.Sprintf("/proc/%d/status", current.pid))
		if err != nil {
			return err
		}
		uids, err := procUIDs(string(status))
		if err != nil {
			return err
		}
		cmdline, err := r.readProc(fmt.Sprintf("/proc/%d/cmdline", current.pid))
		if err != nil {
			return err
		}
		if matches(cmdline) {
			if uids[0] != uids[1] || uids[1] != uids[2] || uids[2] != uids[3] {
				return fmt.Errorf("the worker shim %d runs with real, effective, saved and filesystem uids %v, which do not agree", current.pid, uids)
			}
			found = append(found, struct {
				process incarnation
				uid     int
			}{current, uids[1]})
		} else {
			children, err := procchildren.Read(current.pid, r.readProc, r.listProc)
			if err != nil {
				return err
			}
			for _, pid := range children {
				child, err := r.childOf(current.pid, pid)
				if err != nil {
					return err
				}
				if err := walk(child, depth+1); err != nil {
					return err
				}
				if _, err := r.childOf(current.pid, pid); err != nil {
					return err
				}
			}
		}
		ticks, alive, err := r.startTicks(current.pid)
		switch {
		case err != nil:
			return err
		case !alive || ticks != current.ticks:
			return fmt.Errorf("process %d ended or was replaced while its user was read", current.pid)
		}
		return nil
	}
	if err := walk(root, 0); err != nil {
		return incarnation{}, 0, err
	}
	if len(found) != 1 {
		return incarnation{}, 0, fmt.Errorf("found %d %ss at or below the pane's process %d, want one", len(found), program, root.pid)
	}
	return found[0].process, found[0].uid, nil
}

func isPaneProgram(cmdline []byte) bool {
	_, rest, ok := bytes.Cut(bytes.TrimRight(cmdline, "\x00"), []byte{0})
	if !ok {
		return false
	}
	second, _, _ := bytes.Cut(rest, []byte{0})
	return slices.Contains(panePrograms, string(second))
}

func (r *Runtime) childOf(parent, pid int) (incarnation, error) {
	stat, err := r.readProc(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return incarnation{}, err
	}
	_, ppid, err := parseProcStatCommAndParent(string(stat))
	if err != nil {
		return incarnation{}, err
	}
	if ppid != parent {
		return incarnation{}, fmt.Errorf("process %d left its parent %d while its user was read", pid, parent)
	}
	ticks, err := parseProcStatStartTicks(string(stat))
	if err != nil {
		return incarnation{}, err
	}
	return incarnation{pid: pid, ticks: ticks}, nil
}

func procUIDs(status string) ([4]int, error) {
	for line := range strings.SplitSeq(status, "\n") {
		rest, ok := strings.CutPrefix(line, "Uid:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		var uids [4]int
		if len(fields) != len(uids) {
			return [4]int{}, fmt.Errorf("the Uid line of /proc/<pid>/status holds %d fields, want 4", len(fields))
		}
		for i, word := range fields {
			uid, err := strconv.Atoi(word)
			if err != nil || uid < 0 {
				return [4]int{}, fmt.Errorf("the Uid line of /proc/<pid>/status holds %q, which is no uid", word)
			}
			uids[i] = uid
		}
		return uids, nil
	}
	return [4]int{}, errors.New("/proc/<pid>/status holds no Uid line")
}
