package launcher

import (
	"slices"
	"sync"
)

type roster struct {
	mu      sync.Mutex
	list    []*manager
	joiners []func(m *manager, all []*manager)
	closed  bool
	running sync.WaitGroup
}

func newRoster(managers []*manager) *roster {
	return &roster{list: slices.Clone(managers)}
}

func (r *roster) all() []*manager {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.list)
}

func (r *roster) role(name string) *manager {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.list {
		if m.role == name {
			return m
		}
	}
	return nil
}

func (r *roster) join(fn func(m *manager, all []*manager)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.joiners = append(r.joiners, fn)
}

func (r *roster) spawn(fn func()) {
	r.running.Add(1)
	go func() {
		defer r.running.Done()
		fn()
	}()
}

func (r *roster) add(m *manager) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || slices.ContainsFunc(r.list, func(have *manager) bool { return have.role == m.role }) {
		return false
	}
	r.list = append(r.list, m)
	all := slices.Clone(r.list)
	for _, join := range r.joiners {
		join(m, all)
	}
	return true
}

func (r *roster) close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.running.Wait()
}

func addRoles(cfg Config, link *poolLink, roles *roster, first *manager, serve func(m *manager, all []*manager)) {
	roles.join(serve)
	add := func(names []string) {
		for _, role := range names {
			if roles.role(role) != nil {
				continue
			}
			m, err := newRoleManager(cfg, role, first.log, first.check, first.guard)
			if err != nil {
				first.log.linef("launcher: role %s, which an adoption added, does not start: %v", role, err)
				continue
			}
			m.gitLocks, m.metadataAddress, m.watchmanSock = first.gitLocks, first.metadataAddress, first.watchmanSock
			if roles.add(m) {
				first.log.linef("launcher: role %s, which an adoption added, is served", role)
			}
		}
	}
	add(link.watchRoles(add))
}
