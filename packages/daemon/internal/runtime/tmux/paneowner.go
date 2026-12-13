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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.PaneUserHelloChecker = (*Runtime)(nil)

// Under runtime.tmux.pane_user, a pane an earlier daemon of the same release left can still run
// its agent as the daemon's own Unix user: the deployment ran with no pane user, its claims
// registered the current contract, and the operator then set the key and restarted. Neither the
// plugin refresh (the contract matches) nor the PID, start-tick and harness gate (verifyPane)
// tells such a pane from one the switch started, so the orphan reconciliation reads the Unix user
// each retained pane's worker shim runs as, before it adopts the pane (reconcilePaneUsers). A pane
// whose shim runs as another user is stopped through the one verified stop path, and once its
// recorded process has ended the next sweep reports it Gone and Displaced, which relaunches the
// claim under the pane user on its recorded session and charges it nothing. Until a pane is
// confirmed or replaced, the daemon holds its shim's hello (CheckPaneUserHello) and its probe is
// Uncertain, never Alive (paneUserUnconfirmed).

// paneReplacement is one retained pane reconcilePaneUsers stopped because its shim ran as another
// Unix user than the pane user: the locator the store records, what the observation says, and
// whether the recorded process has been seen ended. Only an ended replacement is reported, so no
// Gone and Displaced is ever sent while the old agent still runs. Guarded by trackedMu.
type paneReplacement struct {
	locator runtime.Locator
	detail  string
	ended   bool
}

// paneUserTrusted is whether p's process is one this runtime launched through the pane user's
// switch (an entry with its issue) or one a reconciliation read to run its worker shim as the pane
// user.
func (p *trackedProcess) paneUserTrusted() bool {
	return p.issue != "" || p.paneUserConfirmed
}

// CheckPaneUserHello is runtime.PaneUserHelloChecker: nil where the deployment names no pane user,
// or where the claim's watched process is one this runtime launched through the pane user's
// switch or one a reconciliation read to run its worker shim as the pane user; otherwise the
// reason the hello waits. That covers a retained pane whose user is not read yet, one read to run
// as another user and waiting for its replacement, and a boot whose reconciliation failed before
// it read any pane. The daemon answers the hello with the error, which the worker stream answers
// by closing the connection unacked, so a shim redials rather than exits, and the worker stream
// accepts no connection from a pane this runtime has not confirmed. The hold covers the worker
// stream alone, not the daemon's HTTP routes: an agent registered before the restart keeps its
// credentials (its registration secret and its boot token), and those routes, which read no
// pane's user, still accept them. A launch's own hello can come before the launch has recorded
// its process (track); it redials, and the next attempt passes.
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

// paneUserUnconfirmed is whether, under a pane user, loc's process is neither one this runtime
// launched through the pane user's switch (a tracked entry with its issue) nor one a
// reconciliation read to run its worker shim as the pane user: a retained pane whose user a
// reconciliation could not read, whose stop failed, or that no reconciliation has read yet. Probe
// reports such a pane Uncertain while it verifies, so a pane whose agent may still run as the
// daemon's own user is never told healthy while the reconciliation every orphan sweep runs reads
// it again. Without a pane user nothing is unconfirmed.
func (r *Runtime) paneUserUnconfirmed(loc runtime.Locator) bool {
	if r.pane == nil {
		return false
	}
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	entry := r.tracked[loc.Incarnation]
	return entry == nil || entry.locator.Claim != loc.Claim || !entry.paneUserTrusted()
}

// retainedPane is a located known claim ReconcileOrphans read: its locator, and the pane and
// incarnation paneOf read from that locator.
type retainedPane struct {
	locator runtime.Locator
	pane    string
	inc     incarnation
}

// reconcilePaneUsers reads, for each located claim ReconcileOrphans was told of, which Unix user
// its pane's worker shim runs as, and answers the locators to adopt. It runs under launchMu, after
// every known entry has passed Validate and paneOf, whose pane and incarnation each retainedPane
// carries, and only under a pane user.
//
//   - A process this runtime launched (a tracked entry with its issue), or one an earlier pass
//     confirmed, is adopted as it is: it ran through the pane user's switch, and a pane's shell
//     runs as the daemon's own user until it execs sudo, so reading it again could only misjudge
//     it.
//   - A pane that no longer verifies as its recorded process, gone or another occupant, is
//     adopted unread: the sweep reports it as it reports any such pane, and nothing here kills an
//     occupant that is not the recorded process or reports a displacement for it.
//   - A verified pane whose shim runs as the pane user is adopted and confirmed.
//   - A verified pane whose shim runs as another user is stopped (stop, the path every stop takes,
//     so only the recorded process is ever killed) and not adopted. Once its recorded process has
//     ended, the claim's next sweep reports it Gone and Displaced.
//   - A pane whose user cannot be read, a listing that failed, or a stop that failed, is adopted
//     unconfirmed and is an error of the pass: the pane is protected from the orphan reaping
//     below, its hello is held, its probe is Uncertain (paneUserUnconfirmed), and the next
//     reconciliation reads it again.
//
// A replacement stays recorded across reconciliations while the known set still names that
// claim's incarnation, and is dropped once it does not.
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
		detail := fmt.Sprintf("its pane's worker shim ran as uid %d, and runtime.tmux.pane_user is %s (uid %d): this daemon stopped that pane and relaunches the claim as the pane user on its recorded session", uid, account.Name, account.UID)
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
		r.paneReplaced[loc.Incarnation] = paneReplacement{locator: loc, detail: detail}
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

// readPaneUser is the Unix user p's worker shim runs as (paneShimUID), read once p's pane verifies
// as its recorded process (verifyPane). verified is false, and no user is read, where the pane
// does not verify. An error is a verification that could not be made, a listing that failed, or a
// user that cannot be read; uid and verified then say nothing.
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

// awaitReplacementEnded marks loc's replacement ended once its recorded process has ended, reading
// that process's start ticks until the stop grace passes on the runtime's clock. A read that
// cannot be made, or a process still running at the bound, leaves the replacement unended: the
// sweep reads it again before it reports anything (endedReplacements), so the observation waits
// for the end however long that takes, and the claim's hello stays held meanwhile.
func (r *Runtime) awaitReplacementEnded(ctx context.Context, loc runtime.Locator) {
	if r.replacementEnded(loc) {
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
			r.replacementEnded(loc)
			return
		case <-tick.C:
			if r.replacementEnded(loc) {
				return
			}
		}
	}
}

// replacementEnded reports whether loc's replacement is ended, reading its recorded process's
// start ticks where it is not yet and marking it ended once that process is gone or another
// process holds its pid. A read of /proc that fails for another reason proves nothing, and leaves
// it as it was.
func (r *Runtime) replacementEnded(loc runtime.Locator) bool {
	r.trackedMu.Lock()
	replacement, ok := r.paneReplaced[loc.Incarnation]
	r.trackedMu.Unlock()
	if !ok || replacement.locator.Claim != loc.Claim {
		return false
	}
	if replacement.ended {
		return true
	}
	_, inc, err := r.paneOf(loc)
	if err != nil {
		return false
	}
	ticks, alive, err := r.startTicks(inc.pid)
	if err != nil || (alive && ticks == inc.ticks) {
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

// endedReplacements is the Gone and Displaced observation of every replacement whose recorded
// process has ended, ordered by claim, for the sweep to report and let go (forgetReplacement).
func (r *Runtime) endedReplacements() []runtime.Observation {
	r.trackedMu.Lock()
	pending := make([]runtime.Locator, 0, len(r.paneReplaced))
	for _, replacement := range r.paneReplaced {
		pending = append(pending, replacement.locator)
	}
	r.trackedMu.Unlock()
	var out []runtime.Observation
	for _, loc := range pending {
		if obs, ok := r.replacementObservation(loc); ok {
			out = append(out, obs)
		}
	}
	slices.SortFunc(out, func(a, b runtime.Observation) int {
		return strings.Compare(string(a.Locator.Claim), string(b.Locator.Claim))
	})
	return out
}

// replacementObservation is loc's Gone and Displaced observation where loc is a replacement whose
// recorded process has ended, and false otherwise: one still running is no observation yet.
func (r *Runtime) replacementObservation(loc runtime.Locator) (runtime.Observation, bool) {
	if !r.replacementEnded(loc) {
		return runtime.Observation{}, false
	}
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	replacement := r.paneReplaced[loc.Incarnation]
	return runtime.Observation{Locator: loc, Kind: runtime.Gone, At: r.now(), Displaced: true, Detail: replacement.detail}, true
}

// isReplacement is whether loc is a replacement reconcilePaneUsers recorded, ended or not.
func (r *Runtime) isReplacement(loc runtime.Locator) bool {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	replacement, ok := r.paneReplaced[loc.Incarnation]
	return ok && replacement.locator.Claim == loc.Claim
}

// forgetReplacement lets go of loc's replacement once the sweep has reported it.
func (r *Runtime) forgetReplacement(loc runtime.Locator) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	if replacement, ok := r.paneReplaced[loc.Incarnation]; ok && replacement.locator.Claim == loc.Claim {
		delete(r.paneReplaced, loc.Incarnation)
	}
}

// paneShimUID is the Unix user the worker shim of the pane whose recorded process is root runs as,
// read from the kernel: /proc/<pid>/status for each process's real, effective, saved and
// filesystem uids, /proc/<pid>/cmdline for which program it is, and
// /proc/<pid>/task/<pid>/children for what it started. No word of an argv says whom a process
// runs as; the argv says only which process is the shim, whose argv's second word is
// `worker-shim`.
//
// The pane's root is the shim itself where the pane's shell exec'd it with no switch, or where
// sudo exec'd its command; otherwise it is sudo, set-user-ID, which keeps the daemon's real uid
// beside root's effective one and runs the shim as its child, or as the child of a monitor of its
// own under `use_pty`. So the read follows the children of every process that is not the shim,
// to a depth and a count it bounds, and answers the effective uid of the one shim it finds, whose
// four uids must agree. It refuses a shell that has not exec'd yet (no shim at all), more than
// one shim, a shim with mixed uids, a child list it cannot read, and a child that changed its
// parent, or a process that changed its start ticks, between two reads: each proves nothing
// either way, and the caller keeps such a pane unconfirmed rather than read it as one user or the
// other.
func (r *Runtime) paneShimUID(root incarnation) (int, error) {
	const maxDepth, maxProcesses = 4, 32
	var shims []int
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
		if isWorkerShim(cmdline) {
			if uids[0] != uids[1] || uids[1] != uids[2] || uids[2] != uids[3] {
				return fmt.Errorf("the worker shim %d runs with real, effective, saved and filesystem uids %v, which do not agree", current.pid, uids)
			}
			shims = append(shims, uids[1])
		} else {
			children, err := r.readProc(fmt.Sprintf("/proc/%d/task/%d/children", current.pid, current.pid))
			if err != nil {
				return err
			}
			for _, word := range strings.Fields(string(children)) {
				pid, err := strconv.Atoi(word)
				if err != nil || pid <= 0 {
					return fmt.Errorf("the children of process %d hold %q, which is no pid", current.pid, word)
				}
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
		return 0, err
	}
	if len(shims) != 1 {
		return 0, fmt.Errorf("found %d worker shims at or below the pane's process %d, and its user is read from one", len(shims), root.pid)
	}
	return shims[0], nil
}

// isWorkerShim is whether a /proc/<pid>/cmdline text is the worker shim's: its argv's second word
// is `worker-shim`. It reads the first two words alone, without splitting the rest.
func isWorkerShim(cmdline []byte) bool {
	_, rest, ok := bytes.Cut(bytes.TrimRight(cmdline, "\x00"), []byte{0})
	if !ok {
		return false
	}
	second, _, _ := bytes.Cut(rest, []byte{0})
	return string(second) == "worker-shim"
}

// childOf is pid as a child of parent, with its start ticks, or an error where its /proc entry
// cannot be read or names another parent.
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

// procUIDs is the real, effective, saved and filesystem uids of a /proc/<pid>/status text's `Uid:`
// line, in that order. A missing or malformed line is an error, never a user.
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
