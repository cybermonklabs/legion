package tmux

import (
	"sort"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// track watches the process a launch opened: the issue it works, the repository its launch
// built the gh bundle for, whose directory (ghconfig.RouteDir) is the bundle's default, and the
// default owner that bundle was written with, and the role the process was launched as.
// A launch record this runtime already made of the same incarnation stands.
func (r *Runtime) track(loc runtime.Locator, issue string, ghRepo ghrepo.Repository, ghDefault string, role claim.Role) {
	r.trackWithDefinition(loc, issue, ghRepo, ghDefault, role, nil)
}

func (r *Runtime) trackWithDefinition(loc runtime.Locator, issue string, ghRepo ghrepo.Repository, ghDefault string, role claim.Role, definition *appauth.Planned) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	if existing, ok := r.tracked[loc.Incarnation]; ok && existing.issue != "" {
		issue, ghRepo, ghDefault, role = existing.issue, existing.ghRepo, existing.ghDefault, existing.role
		definition = existing.definition
	}
	r.tracked[loc.Incarnation] = &trackedProcess{locator: loc, issue: issue, ghRepo: ghRepo, ghDefault: ghDefault, role: role, definition: definition}
}

// untrack stops watching loc's process, which is stopped or gone, and ends the registration at the
// secrets broker the runtime keeps for it, where it keeps one (endPaneSession).
func (r *Runtime) untrack(loc runtime.Locator) {
	r.trackedMu.Lock()
	delete(r.tracked, loc.Incarnation)
	r.trackedMu.Unlock()
	r.endPaneSession(loc.Claim, loc.Incarnation)
}

// adoptExactly makes what the runtime watches because a sweep told it of — an adopted process —
// exactly the located known claims: each is watched, and one adopted before that the sweep no
// longer names is let go. A sweep reads the daemon's claims before it reconciles, so one that read
// them just before a claim's Release adopts the pane that Release let go; the next sweep, which no
// longer names the retired claim, lets it go again and reaps it. The panes this runtime opened stay
// watched until they are stopped or found gone. An adopted pane let go ends the registration at the
// secrets broker the runtime keeps for it, where it keeps one (endPaneSession), as untrack does.
func (r *Runtime) adoptExactly(located []runtime.Locator) {
	r.trackedMu.Lock()
	named := map[string]bool{}
	for _, loc := range located {
		named[loc.Incarnation] = true
	}
	var dropped []runtime.Locator
	for incarnation, entry := range r.tracked {
		if entry.issue == "" && !named[incarnation] {
			dropped = append(dropped, entry.locator)
			delete(r.tracked, incarnation)
		}
	}
	for _, loc := range located {
		entry := trackedProcess{}
		if existing, ok := r.tracked[loc.Incarnation]; ok {
			entry = *existing
		}
		entry.locator = loc
		r.tracked[loc.Incarnation] = &entry
	}
	r.trackedMu.Unlock()
	for _, loc := range dropped {
		r.endPaneSession(loc.Claim, loc.Incarnation)
	}
}

// untrackClaim stops watching every process of the claim, its displaced one included, and ends the
// registration at the secrets broker the runtime keeps for the claim's pane, where it keeps one.
func (r *Runtime) untrackClaim(token claim.Token) {
	r.trackedMu.Lock()
	for incarnation, entry := range r.tracked {
		if entry.locator.Claim == token {
			delete(r.tracked, incarnation)
		}
	}
	delete(r.displaced, token)
	for incarnation, replacement := range r.paneReplaced {
		if replacement.locator.Claim == token {
			delete(r.paneReplaced, incarnation)
		}
	}
	r.trackedMu.Unlock()
	r.endPaneSession(token, "")
}

// displaceExactly makes the displaced set exactly the foreign locators of the known claims a
// sweep read (ReconcileOrphans): one the store no longer records is not reported again.
func (r *Runtime) displaceExactly(foreigners []runtime.Locator) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	r.displaced = make(map[claim.Token]runtime.Locator, len(foreigners))
	for _, loc := range foreigners {
		r.displaced[loc.Claim] = loc
	}
}

// forgetDisplaced lets go of a foreign locator, reported or stopped: the claim's displaced entry
// when it is still that locator, never a newer one a later ReconcileOrphans read.
func (r *Runtime) forgetDisplaced(loc runtime.Locator) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	if held, ok := r.displaced[loc.Claim]; ok && held.Incarnation == loc.Incarnation {
		delete(r.displaced, loc.Claim)
	}
}

// displacedLocators is the displaced set, ordered by claim.
func (r *Runtime) displacedLocators() []runtime.Locator {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	out := make([]runtime.Locator, 0, len(r.displaced))
	for _, loc := range r.displaced {
		out = append(out, loc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Claim < out[j].Claim })
	return out
}

// trackedProcesses is every watched process, ordered by claim then incarnation, so a sweep and a
// window choice visit them the same way every time.
func (r *Runtime) trackedProcesses() []trackedProcess {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	out := make([]trackedProcess, 0, len(r.tracked))
	for _, entry := range r.tracked {
		out = append(out, *entry)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].locator.Claim != out[j].locator.Claim {
			return out[i].locator.Claim < out[j].locator.Claim
		}
		return out[i].locator.Incarnation < out[j].locator.Incarnation
	})
	return out
}
