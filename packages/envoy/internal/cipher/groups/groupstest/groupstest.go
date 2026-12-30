package groupstest

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/fold"
)

// Directory is a stand-in of groups.Directory: Set, Drop and MarkStale change what it answers at
// once, each moving its Version as a write to the store moves the real one's revision.
type Directory struct {
	mu       sync.Mutex
	groups   map[string]map[string]struct{}
	stale    map[string]bool
	revision int
}

func New() *Directory {
	return &Directory{groups: map[string]map[string]struct{}{}, stale: map[string]bool{}}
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
	d.revision++
}

func (d *Directory) Drop(group, login string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.groups[group], canonical(login))
	d.revision++
}

func (d *Directory) MarkStale(group string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stale[group] = true
	d.revision++
}

// Version names what the stand-in answers now, as groups.Directory.Version does.
func (d *Directory) Version() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return "groups." + strconv.Itoa(d.revision)
}

// Held says the stand-in keeps no time a sync read its set.
func (d *Directory) Held() string { return "the stand-in keeps no time its set was read" }

// CatchUp has nothing to read: the stand-in is never behind.
func (d *Directory) CatchUp(context.Context) error { return nil }

// Revision is the stand-in's revision, which each change moves.
func (d *Directory) Revision() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return int64(d.revision)
}

// ShareHead answers the stand-in's revision, as the store's head would.
func (d *Directory) ShareHead(context.Context, pgx.Tx) (int64, error) { return d.Revision(), nil }

func (d *Directory) fresh(group string) bool {
	_, known := d.groups[group]
	return known && !d.stale[group]
}

func (d *Directory) Membership(group, login string) (listed, fresh bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	_, listed = d.groups[group][canonical(login)]
	return listed, d.fresh(group)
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
