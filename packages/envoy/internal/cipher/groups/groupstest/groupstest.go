package groupstest

import (
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/fold"
)

type Directory struct {
	mu     sync.Mutex
	groups map[string]map[string]struct{}
	stale  map[string]bool
	wants  [][]string
	// readAfterLook is the groups whose read lands just after the next look at them
	// (ReadAfterNextLook).
	readAfterLook map[string]bool
}

func New() *Directory {
	return &Directory{groups: map[string]map[string]struct{}{}, stale: map[string]bool{}, readAfterLook: map[string]bool{}}
}

func canonical(login string) string { return fold.ASCII(strings.TrimSpace(login)) }

func (d *Directory) Set(group string, members ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	set := make(map[string]struct{}, len(members))
	for _, m := range members {
		set[canonical(m)] = struct{}{}
	}
	d.groups[group] = set
	delete(d.stale, group)
}

func (d *Directory) Drop(group, login string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.groups[group], canonical(login))
}

func (d *Directory) MarkStale(group string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stale[group] = true
}

// ReadAfterNextLook makes a read of group land just after the next look at it: that Membership
// answers group as it stands now, and every later one finds group read afresh with the members it
// holds. A check that looks at group twice sees two different answers.
func (d *Directory) ReadAfterNextLook(group string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.readAfterLook[group] = true
}

func (d *Directory) Wants() [][]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([][]string, len(d.wants))
	for i, w := range d.wants {
		out[i] = slices.Clone(w)
	}
	return out
}

func (d *Directory) fresh(group string) bool {
	_, known := d.groups[group]
	return known && !d.stale[group]
}

func (d *Directory) Membership(group, login string) (listed, fresh bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, listed = d.groups[group][canonical(login)]
	fresh = d.fresh(group)
	if d.readAfterLook[group] {
		delete(d.readAfterLook, group)
		delete(d.stale, group)
	}
	return listed, fresh
}

func (d *Directory) GroupsOf(login string) []string { return d.groupsListing(login, true) }

func (d *Directory) GroupsListing(login string) []string { return d.groupsListing(login, false) }

func (d *Directory) groupsListing(login string, freshOnly bool) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	login = canonical(login)
	var names []string
	for name, members := range d.groups {
		if _, ok := members[login]; ok && login != "" && (!freshOnly || d.fresh(name)) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (d *Directory) Want(names []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.wants = append(d.wants, slices.Clone(names))
}
