package raw

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// ancestorLevels is the maximum Dispatch parent-chain walk depth (spec R10).
const ancestorLevels = 32

type resolvedPriorities struct {
	courses      map[string][]window.PriorityAt
	fromDispatch map[string]bool
	lacking      map[string][]string
}

type priorityLink struct {
	own      Priority
	parent   string
	recorded bool
	resolved Priority
}

type priorityWalker struct {
	project  string
	from     time.Time
	end      time.Time
	issues   map[string]*issueTrace
	links    map[string]*priorityLink
	children map[string]map[string]struct{}
	started  map[string]bool
	p        resolvedPriorities
}

// resolvePriorities rebuilds each issue's resolved priority over time across all projects'
// Dispatch events. Where an issue event carries resolved_priority (ShowsResolved), that value
// stands from then on; before an issue's first such event, the walk follows the Dispatch parent
// chain up to ancestorLevels levels to the nearest ancestor with an own priority. An ancestor on
// that chain whose events are absent from the raw directory is recorded in lacking.
func resolvePriorities(project string, from, end time.Time, issues map[string]*issueTrace) resolvedPriorities {
	type change struct {
		at    time.Time
		id    int64
		key   string
		state *DispatchIssueState
	}
	var changes []change
	w := priorityWalker{
		project:  project,
		from:     from,
		end:      end,
		issues:   issues,
		links:    make(map[string]*priorityLink),
		children: make(map[string]map[string]struct{}),
		started:  make(map[string]bool),
		p: resolvedPriorities{
			courses:      make(map[string][]window.PriorityAt),
			fromDispatch: make(map[string]bool),
			lacking:      make(map[string][]string),
		},
	}
	for key, iss := range issues {
		for _, event := range iss.dispatch {
			if event.Issue == nil {
				continue
			}
			changes = append(changes, change{at: event.At, id: event.ID, key: key, state: event.Issue})
			if _, linked := w.links[key]; !linked {
				w.links[key] = &priorityLink{own: event.Issue.Priority, parent: event.Issue.Parent}
				w.link(key, "", event.Issue.Parent)
			}
		}
	}
	slices.SortFunc(changes, func(a, b change) int {
		return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.id, b.id))
	})
	atStart := false
	for i := 0; i < len(changes); {
		at := changes[i].at
		if !atStart && !at.Before(from) {
			w.settle(from, slices.Sorted(maps.Keys(w.started)))
			atStart = true
		}
		var moved []string
		for ; i < len(changes) && changes[i].at.Equal(at); i++ {
			if c := changes[i]; w.apply(c.key, c.state) {
				moved = append(moved, c.key)
			}
		}
		w.settle(at, w.below(moved))
	}
	if !atStart {
		w.settle(from, slices.Sorted(maps.Keys(w.started)))
	}
	for ancestor, list := range w.p.lacking {
		slices.Sort(list)
		w.p.lacking[ancestor] = slices.Compact(list)
	}
	return w.p
}

func (w *priorityWalker) apply(key string, state *DispatchIssueState) bool {
	link := w.links[key]
	before := *link
	link.own = state.Priority
	if state.Parent != link.parent {
		w.link(key, link.parent, state.Parent)
		link.parent = state.Parent
	}
	if state.ShowsResolved {
		link.recorded = true
		link.resolved = state.Resolved
		w.p.fromDispatch[key] = true
	}
	first := !w.started[key]
	w.started[key] = true
	return first || *link != before
}

func (w *priorityWalker) link(key, from, to string) {
	delete(w.children[from], key)
	if to == "" {
		return
	}
	if w.children[to] == nil {
		w.children[to] = make(map[string]struct{})
	}
	w.children[to][key] = struct{}{}
}

func (w *priorityWalker) below(keys []string) []string {
	seen := make(map[string]bool)
	level := keys
	for depth := 0; depth <= ancestorLevels && len(level) > 0; depth++ {
		var next []string
		for _, key := range level {
			if seen[key] {
				continue
			}
			seen[key] = true
			for child := range w.children[key] {
				next = append(next, child)
			}
		}
		level = next
	}
	return slices.Sorted(maps.Keys(seen))
}

func (w *priorityWalker) settle(at time.Time, keys []string) {
	counts := !at.Before(w.from) && at.Before(w.end)
	for _, key := range keys {
		if !w.started[key] {
			continue
		}
		prio, missing := w.resolve(key)
		w.p.note(key, at, prio.String())
		if iss := w.issues[key]; !counts || iss == nil || iss.project != w.project {
			continue
		}
		if missing != "" {
			w.p.lacking[missing] = append(w.p.lacking[missing], key)
		}
	}
}

func (w *priorityWalker) resolve(key string) (priority Priority, missing string) {
	link := w.links[key]
	if link.recorded {
		return link.resolved, ""
	}
	for depth := 0; ; depth++ {
		if link.own != NoPriority {
			return link.own, ""
		}
		if link.parent == "" || depth == ancestorLevels {
			return NoPriority, ""
		}
		above, held := w.links[link.parent]
		if !held {
			return NoPriority, link.parent
		}
		link = above
	}
}

func (p *resolvedPriorities) note(key string, at time.Time, priority string) {
	course := p.courses[key]
	n := len(course)
	switch {
	case n > 0 && course[n-1].Priority == priority:
	case n > 0 && course[n-1].At.Equal(at):
		course[n-1].Priority = priority
		if n > 1 && course[n-2].Priority == priority {
			course = course[:n-1]
		}
	default:
		course = append(course, window.PriorityAt{At: at, Priority: priority})
	}
	p.courses[key] = course
}

func (p resolvedPriorities) missingAncestors() []string {
	if len(p.lacking) == 0 {
		return nil
	}
	missing := slices.Collect(maps.Keys(p.lacking))
	slices.Sort(missing)
	return missing
}
