package raw

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// AncestorLevels is how far up the Dispatch parent chain of an issue a reading of it goes: the
// levels Dispatch's own walk reads (spec R10), which the collector reads the ancestors of an
// issue to, the reader rebuilds a resolved priority over, and a run reads a chain of parents
// to. All three must agree, so all three read this.
const AncestorLevels = 32

type resolvedPriorities struct {
	courses map[string][]window.ResolvedAt
	lacking map[string][]string
}

type priorityLink struct {
	own      Priority
	parent   string
	recorded bool
	resolved Priority
}

type priorityWalker struct {
	project  string
	linked   map[string]bool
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
// stands from then on and its stretch of the course reads as recorded; before an issue's first
// such event, the walk follows the Dispatch parent chain up to AncestorLevels levels to the
// nearest ancestor with an own priority, and those stretches read as rebuilt. An ancestor on that
// chain whose events are absent is recorded in lacking for the window's project
// and for linked pull requests' issues in any other read project.
func resolvePriorities(project string, from, end time.Time, issues map[string]*issueTrace, linked map[PullKey]string) resolvedPriorities {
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
			courses: make(map[string][]window.ResolvedAt),
			lacking: make(map[string][]string),
		},
	}
	for _, key := range linked {
		if iss := issues[key]; iss != nil && iss.project != project {
			if w.linked == nil {
				w.linked = make(map[string]bool)
			}
			w.linked[key] = true
		}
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
	for depth := 0; depth <= AncestorLevels && len(level) > 0; depth++ {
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
		prio, missing, recorded := w.resolve(key)
		w.p.note(key, at, prio.String(), recorded)
		if iss := w.issues[key]; !counts || iss == nil || (iss.project != w.project && !w.linked[key]) {
			continue
		}
		if missing != "" {
			w.p.lacking[missing] = append(w.p.lacking[missing], key)
		}
	}
}

// resolve is key's resolved priority as its link stands: the value Dispatch recorded for it,
// where it recorded one, and recorded says so; else its own priority, else the own priority of
// the nearest issue above it that has one, up to AncestorLevels levels, which the reader rebuilt;
// else none. missing is the ancestor the walk reached with no link, whose history the window
// lacks, which gives none.
func (w *priorityWalker) resolve(key string) (priority Priority, missing string, recorded bool) {
	link := w.links[key]
	if link.recorded {
		return link.resolved, "", true
	}
	for depth := 0; ; depth++ {
		if link.own != NoPriority {
			return link.own, "", false
		}
		if link.parent == "" || depth == AncestorLevels {
			return NoPriority, "", false
		}
		above, held := w.links[link.parent]
		if !held {
			return NoPriority, link.parent, false
		}
		link = above
	}
}

// note writes priority into key's course from at on, where it changes what the course already
// holds: a stretch runs while both the priority and where it came from stand.
func (p *resolvedPriorities) note(key string, at time.Time, priority string, recorded bool) {
	course := p.courses[key]
	stretch := window.ResolvedAt{At: at, Priority: priority, Recorded: recorded}
	same := func(c window.ResolvedAt) bool { return c.Priority == priority && c.Recorded == recorded }
	n := len(course)
	switch {
	case n > 0 && same(course[n-1]):
	case n > 0 && course[n-1].At.Equal(at):
		course[n-1] = stretch
		if n > 1 && same(course[n-2]) {
			course = course[:n-1]
		}
	default:
		course = append(course, stretch)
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
