package main

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	roleListServes   = 10 * time.Second
	roleListReadWait = 5 * time.Second
	roleListReads    = 3
)

var errRoleListMoved = errors.New("the groups of roles changed their side during each read of who holds a role")

type roleLists struct {
	registry *store.Registry
	sides    *roleSides
	dispatch string

	mu      sync.Mutex
	kept    *roleListRead
	reading *roleListRead
	last    map[string][]string
	passes  int
	began   time.Time
}

type roleListRead struct {
	asked  time.Time
	passes int
	done   chan struct{}
	held   map[string][]string
	err    error
}

func newRoleLists(registry *store.Registry, sides *roleSides) *roleLists {
	return &roleLists{registry: registry, sides: sides}
}

func (d *listenerDeps) heldRoles() *roleLists {
	return cmp.Or(d.lists, newRoleLists(d.registry, nil))
}

// at is the list that the caller of r gets. Dispatch's holds the listener's own claims alone, on every side:
// Dispatch joins them with the service's holders itself, and an error would empty its page of the agents.
func (l *roleLists) at(r *http.Request) *roleLists {
	if fromDispatch(r, l.dispatch) {
		return newRoleLists(l.registry, nil)
	}
	return l
}

func fromDispatch(r *http.Request, principal string) bool {
	return principal != "" && verifiedPrincipal(r) == principal
}

func (l *roleLists) heldBy(ctx context.Context, sessionID string) ([]string, error) {
	if l.sides.listenerServesAll() {
		return l.registry.RolesHeldBy(sessionID)
	}
	held, err := l.joined(ctx)
	if err != nil {
		return nil, err
	}
	return append([]string{}, held[sessionID]...), nil
}

func (l *roleLists) of(ctx context.Context, ids []string) (map[string][]string, error) {
	if l.sides.listenerServesAll() {
		return l.registry.RolesOf(ids)
	}
	held, err := l.joined(ctx)
	if err != nil {
		return nil, err
	}
	only := make(map[string][]string, len(ids))
	for _, id := range ids {
		if of := held[id]; len(of) > 0 {
			only[id] = slices.Clone(of)
		}
	}
	return only, nil
}

func (l *roleLists) bySession(ctx context.Context) (map[string][]string, error) {
	if l.sides.listenerServesAll() {
		return l.registry.RolesBySession()
	}
	held, err := l.joined(ctx)
	if err != nil {
		return nil, err
	}
	all := make(map[string][]string, len(held))
	for id, of := range held {
		all[id] = slices.Clone(of)
	}
	return all, nil
}

// holderOf names whoever the list has for role, or nobody where there is no list. It can be ten seconds old, so it
// is for the traces that a former holder leaves at the listeners alone.
func (l *roleLists) holderOf(ctx context.Context, role string) string {
	ctx, cancel := clock.WithShownTimeout(l.sides.clk, ctx, roleHolderAskWait)
	defer cancel()
	held, err := l.joined(ctx)
	if err != nil {
		return ""
	}
	for sessionID, named := range held {
		if slices.Contains(named, role) {
			return sessionID
		}
	}
	return ""
}

func (l *roleLists) forget() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kept, l.reading = nil, nil
}

// passed is called after each claim and each release that went to the role service, with the session that holds role
// now, or none where that is not known.
func (l *roleLists) passed(role contracts.RoleClaimName, holder string) {
	l.forget()
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.passes++
	key, last := contracts.RoleClaimKey(role.Project, role.Role), map[string][]string{}
	for sessionID, named := range l.last {
		last[sessionID] = slices.DeleteFunc(slices.Clone(named), func(other string) bool { return other == key })
	}
	if holder != "" {
		last[holder] = append(last[holder], key)
	}
	l.last = last
}

func (l *roleLists) joined(ctx context.Context) (map[string][]string, error) {
	l.mu.Lock()
	if kept := l.kept; kept != nil && l.sides.clk.Now().Sub(kept.asked) < roleListServes {
		l.mu.Unlock()
		return kept.held, nil
	}
	read := l.reading
	if read == nil {
		read = l.begin()
	}
	l.mu.Unlock()
	select {
	case <-read.done:
		return read.held, read.err
	case <-ctx.Done():
		return nil, l.sides.later("", 0, "it did not list the held roles in time")
	}
}

func (l *roleLists) begin() *roleListRead {
	read := &roleListRead{asked: l.sides.clk.Now(), passes: l.passes, done: make(chan struct{})}
	l.reading, l.began = read, read.asked
	go l.run(read)
	return read
}

// elsewhere names the roles of a session that the listener does not serve, by the newest list that was read,
// however old. It waits for none, and has one read beside it at most every ten seconds.
func (l *roleLists) elsewhere(sessionID string) []string {
	if l == nil || l.sides.listenerServesAll() {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reading == nil && l.sides.clk.Now().Sub(l.began) >= roleListServes {
		l.begin()
	}
	var named []string
	for _, role := range l.last[sessionID] {
		if l.sides.serves(role) != nil {
			named = append(named, role)
		}
	}
	return named
}

func (l *roleLists) run(read *roleListRead) {
	ctx, cancel := clock.WithShownTimeout(l.sides.clk, context.Background(), roleListReadWait)
	defer cancel()
	read.held, read.err = l.read(ctx)
	l.mu.Lock()
	if read.err == nil && read.passes == l.passes {
		l.last = read.held
	}
	if l.reading == read {
		l.reading = nil
		if read.err == nil {
			l.kept = read
		}
	}
	l.mu.Unlock()
	close(read.done)
}

func (l *roleLists) read(ctx context.Context) (map[string][]string, error) {
	for range roleListReads {
		holders, whole, err := l.atService(ctx)
		if err != nil {
			return nil, err
		}
		here, err := l.registry.RolesBySession()
		if err != nil {
			return nil, err
		}
		if err := l.sides.lookAtAll(ctx); err != nil {
			return nil, l.sides.later("", 0, "who serves the roles could not be read again: "+err.Error())
		}
		keys := l.sides.now()
		if !whole || !keys.stated(holders.Small, holders.Rest) {
			continue
		}
		held := map[string][]string{}
		for sessionID, named := range here {
			for _, role := range named {
				if side := keys.side(role); side.listener() || side.from == roles.GroupListener {
					held[sessionID] = append(held[sessionID], role)
				}
			}
		}
		for _, holder := range holders.Holders {
			held[holder.Session] = append(held[holder.Session], contracts.RoleClaimKey(holder.Project, holder.Role))
		}
		l.keepUnreadable(held, holders)
		for _, named := range held {
			slices.Sort(named)
		}
		return held, nil
	}
	return nil, l.sides.later("", 0, errRoleListMoved.Error())
}

func (l *roleLists) keepUnreadable(held map[string][]string, holders native.RoleHoldersAnswer) {
	unread := map[string]bool{}
	for _, role := range holders.Unreadable {
		unread[contracts.RoleClaimKey(role.Project, role.Role)] = true
	}
	for _, holder := range holders.Holders {
		delete(unread, contracts.RoleClaimKey(holder.Project, holder.Role))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for sessionID, named := range l.last {
		for _, role := range named {
			if unread[role] {
				held[sessionID] = append(held[sessionID], role)
			}
		}
	}
}

func (l *roleLists) atService(ctx context.Context) (native.RoleHoldersAnswer, bool, error) {
	all, err := l.sides.service.holders(ctx, "")
	for page := all; ; {
		switch {
		case err != nil:
			return all, false, l.sides.silent("", err)
		case page.Result != native.RoleHoldersResultPage:
			return all, false, l.sides.later("", page.RetryAfterMs, "it cannot list the held roles now")
		case page.Small != all.Small || page.Rest != all.Rest || page.ListenerServesAll != all.ListenerServesAll:
			return all, false, nil
		case page.Next == "":
			return all, true, nil
		}
		if page, err = l.sides.service.holders(ctx, page.Next); err == nil {
			all.Holders, all.Unreadable = append(all.Holders, page.Holders...), append(all.Unreadable, page.Unreadable...)
		}
	}
}
