package tmux

import (
	"sort"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) track(loc runtime.Locator, issue string, ghRepo ghrepo.Repository, ghDefault string, role claim.Role) {
	r.trackWithWorkMode(loc, issue, ghRepo, ghDefault, role, false)
}

func (r *Runtime) trackWithWorkMode(loc runtime.Locator, issue string, ghRepo ghrepo.Repository, ghDefault string, role claim.Role, engineWork bool) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	if existing, ok := r.tracked[loc.Incarnation]; ok && existing.issue != "" {
		issue, ghRepo, ghDefault, role = existing.issue, existing.ghRepo, existing.ghDefault, existing.role
		engineWork = existing.engineWork
	}
	r.tracked[loc.Incarnation] = &trackedProcess{locator: loc, issue: issue, ghRepo: ghRepo, ghDefault: ghDefault, role: role, engineWork: engineWork}
}

func (r *Runtime) untrack(loc runtime.Locator) {
	r.trackedMu.Lock()
	delete(r.tracked, loc.Incarnation)
	r.trackedMu.Unlock()
	r.endPaneSession(loc.Claim, loc.Incarnation)
}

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

func (r *Runtime) displaceExactly(foreigners []runtime.Locator) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	r.displaced = make(map[claim.Token]runtime.Locator, len(foreigners))
	for _, loc := range foreigners {
		r.displaced[loc.Claim] = loc
	}
}

func (r *Runtime) forgetDisplaced(loc runtime.Locator) {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	if held, ok := r.displaced[loc.Claim]; ok && held.Incarnation == loc.Incarnation {
		delete(r.displaced, loc.Claim)
	}
}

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
