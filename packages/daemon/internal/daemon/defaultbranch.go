package daemon

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
)

const defaultBranchTTL = 24 * time.Hour

type defaultBranches struct {
	tokens    appauth.Tokens
	repos     *repositories
	githubAPI string
	ttl       time.Duration
	now       func() time.Time
	onHold    func(read limitedRead, held ghbranch.Repository)

	mu      sync.Mutex
	read    map[string]defaultBranchRead
	pending map[string]*pendingDefaultBranch
	events  map[defaultBranchEventKey]repositoryCacheEvent
	changed map[uint64]defaultBranchChange
}

type defaultBranchRead struct {
	repository ghbranch.Repository
	at         time.Time
	recheckAt  time.Time
	holdUntil  time.Time
	span       repositoryCacheSpan
}

// defaultBranchChange is a repository event GitHub's webhook reported: after it the repository is
// named and has the default branch that repository says. previous is the default branch an edit
// moved from, and empty for a rename or a transfer.
type defaultBranchChange struct {
	repositoryCacheChange
	repository ghbranch.Repository
	previous   string
}

func (c defaultBranchChange) is(repository ghbranch.Repository) bool {
	return strings.EqualFold(repository.Name.String(), c.repository.Name.String()) && repository.DefaultBranch == c.repository.DefaultBranch
}

func (c defaultBranchChange) supersedes(repository ghbranch.Repository, span repositoryCacheSpan) bool {
	return span.supersededBy(c.at, c.is(repository), c.previous != "" && repository.DefaultBranch == c.previous)
}

type defaultBranchEventKey struct {
	name string
	id   uint64
}

type pendingDefaultBranch struct {
	done           chan struct{}
	started        time.Time
	repository     ghbranch.Repository
	err            error
	invalidatedIDs map[uint64]bool
}

func newDefaultBranches(tokens appauth.Tokens, repos *repositories, githubAPI string, ttl time.Duration, now func() time.Time) *defaultBranches {
	return &defaultBranches{
		tokens: tokens, repos: repos, githubAPI: githubAPI, ttl: ttl, now: now,
		read: map[string]defaultBranchRead{}, pending: map[string]*pendingDefaultBranch{},
		events: map[defaultBranchEventKey]repositoryCacheEvent{}, changed: map[uint64]defaultBranchChange{},
	}
}

func (d *defaultBranches) Named(ctx context.Context, repo ghrepo.Repository) (ghbranch.Repository, error) {
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	now := d.now()
	if kept, ok := d.read[key]; ok && (now.Before(cmp.Or(kept.recheckAt, kept.at.Add(d.ttl))) || now.Before(kept.holdUntil)) {
		d.mu.Unlock()
		return kept.repository, nil
	}
	if waiting := d.pending[key]; waiting != nil && waiting.done != nil {
		d.mu.Unlock()
		select {
		case <-waiting.done:
			return waiting.repository, waiting.err
		case <-ctx.Done():
			return ghbranch.Repository{}, ctx.Err()
		}
	}
	waiting := &pendingDefaultBranch{done: make(chan struct{}), started: now}
	d.pending[key] = waiting
	d.mu.Unlock()

	repository, err := d.fetch(ctx, repo)

	d.mu.Lock()
	kept, hasKept := d.read[key]
	if d.pending[key] == waiting {
		delete(d.pending, key)
		if err == nil && !waiting.invalidatedIDs[repository.ID] {
			repository = d.remember(key, repository, waiting.started, kept.holdUntil)
		}
	}
	var held *limitedRead
	if answer, wait, limited := defaultBranchLimit(err); limited && hasKept {
		until := d.now().Add(wait)
		if until.After(kept.holdUntil) {
			kept.holdUntil = until
			d.read[key] = kept
			held = &limitedRead{repo: repo, answer: answer, err: err, wait: wait, until: until}
		}
		repository, err = kept.repository, nil
	}
	waiting.repository, waiting.err = repository, err
	close(waiting.done)
	d.mu.Unlock()
	if held != nil && d.onHold != nil {
		d.onHold(*held, repository)
	}
	return repository, err
}

func (d *defaultBranches) Kept(repo string) (ghbranch.Repository, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	kept, ok := d.read[strings.ToLower(repo)]
	return kept.repository, ok
}

func (d *defaultBranches) Fresh(ctx context.Context, repo ghrepo.Repository) (ghbranch.Repository, error) {
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	waiting := &pendingDefaultBranch{started: d.now()}
	d.pending[key] = waiting
	d.mu.Unlock()

	repository, err := d.fetch(ctx, repo)

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending[key] == waiting {
		delete(d.pending, key)
		if err == nil && !waiting.invalidatedIDs[repository.ID] {
			repository = d.remember(key, repository, waiting.started, d.read[key].holdUntil)
		}
	}
	return repository, err
}

// remember runs with d.mu held and returns the answer it keeps: a repository event that supersedes
// the read takes its place.
func (d *defaultBranches) remember(key string, repository ghbranch.Repository, started, holdUntil time.Time) ghbranch.Repository {
	now := d.now()
	span := repositoryCacheReadSpan(started, now)
	change, changed := d.changed[repository.ID]
	if changed && change.supersedes(repository, span) {
		d.read[key] = defaultBranchRead{repository: change.repository, at: now, holdUntil: holdUntil, span: repositoryCacheEventSpan(change.at)}
		return change.repository
	}
	event := d.events[defaultBranchEventKey{name: key}]
	for _, alias := range []defaultBranchEventKey{{name: strings.ToLower(repository.Name.String())}, {id: repository.ID}} {
		if candidate := d.events[alias]; candidate.until.After(event.until) {
			event = candidate
		}
	}
	kept := defaultBranchRead{repository: repository, at: now, holdUntil: holdUntil, span: span}
	if !(changed && change.is(repository)) && event.needsRecheck(started, repository.DefaultBranch) {
		kept.recheckAt = now.Add(min(d.ttl, repositoryCacheRecheckWait))
	}
	d.read[key] = kept
	return repository
}

// holds reports whether the daemon keeps or is reading the repository named repo or with GitHub ID
// id, so that a change of it is worth asking Dispatch about. A read in flight can be of any name.
func (d *defaultBranches) holds(repo ghrepo.Repository, id uint64) bool {
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.pending) != 0 {
		return true
	}
	for name, kept := range d.read {
		if name == key || strings.EqualFold(kept.repository.Name.String(), key) || id != 0 && kept.repository.ID == id {
			return true
		}
	}
	return false
}

// changedTo records a repository event, which GitHub's webhook reported, so that no GitHub read is
// needed to learn the repository's name and default branch. The event replaces each kept answer for
// the repository that it supersedes or that a notice of it left due, and is kept a while for a read
// in flight.
func (d *defaultBranches) changedTo(change defaultBranchChange) {
	key := strings.ToLower(change.repository.Name.String())
	id := change.repository.ID
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	cutoff := now
	for _, waiting := range d.pending {
		if waiting.started.Before(cutoff) {
			cutoff = waiting.started
		}
	}
	pruneRepositoryCacheChanges(d.changed, cutoff)
	if last, ok := d.changed[id]; ok && !change.after(last.repositoryCacheChange) {
		return
	}
	change.until = now.Add(repositoryCacheEventWindow)
	d.changed[id] = change
	for name, kept := range d.read {
		if name != key && !strings.EqualFold(kept.repository.Name.String(), key) && kept.repository.ID != id ||
			kept.repository.ID != 0 && kept.repository.ID != id {
			continue
		}
		if kept.at.IsZero() || !kept.recheckAt.IsZero() && change.is(kept.repository) || change.supersedes(kept.repository, kept.span) {
			kept.repository, kept.at, kept.recheckAt, kept.span = change.repository, now, time.Time{}, repositoryCacheEventSpan(change.at)
			d.read[name] = kept
		}
	}
}

func (d *defaultBranches) hold(repo ghrepo.Repository, answer ghbranch.Repository, until time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.read[strings.ToLower(repo.String())] = defaultBranchRead{repository: answer, holdUntil: until}
}

func (d *defaultBranches) invalidate(repo ghrepo.Repository, id uint64) {
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	names := []string{key}
	var previous string
	uncertain := false
	delete(d.pending, key)
	for name, kept := range d.read {
		if name == key || strings.EqualFold(kept.repository.Name.String(), key) || id != 0 && kept.repository.ID == id {
			if kept.at.IsZero() || !kept.recheckAt.IsZero() {
				uncertain = true
			} else {
				branch := kept.repository.DefaultBranch
				uncertain = uncertain || previous != "" && previous != branch
				previous = branch
			}
			names = append(names, name)
			kept.at = time.Time{}
			kept.recheckAt = time.Time{}
			d.read[name] = kept
			delete(d.pending, name)
		}
	}
	event := repositoryCacheEvent{until: now.Add(repositoryCacheEventWindow)}
	if !uncertain {
		event.previous = previous
	}
	for _, name := range names {
		d.events[defaultBranchEventKey{name: name}] = event
	}
	if id != 0 {
		d.events[defaultBranchEventKey{id: id}] = event
	}
	// An in-flight read can still need an event that expired after it started.
	cutoff := now
	for _, waiting := range d.pending {
		if waiting.started.Before(cutoff) {
			cutoff = waiting.started
		}
		if id != 0 {
			if waiting.invalidatedIDs == nil {
				waiting.invalidatedIDs = map[uint64]bool{}
			}
			waiting.invalidatedIDs[id] = true
		}
	}
	pruneRepositoryCacheEvents(d.events, cutoff)
}

func (d *defaultBranches) fetch(ctx context.Context, repo ghrepo.Repository) (ghbranch.Repository, error) {
	ctx = githubrate.WithCaller(ctx, callerDefaultBranch)
	served := d.repos.serving(repo)
	lease, err := d.tokens.Token(ctx, appauth.Implement, served.Owner())
	if err != nil {
		return ghbranch.Repository{}, fmt.Errorf("mint the implement App token to read the default branch of %s: %w", served, err)
	}
	return ghbranch.Read(ctx, githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(d.githubAPI, served)}, served)
}
