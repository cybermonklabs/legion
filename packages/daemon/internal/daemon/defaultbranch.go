package daemon

import (
	"cmp"
	"context"
	"fmt"
	"slices"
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

	mu       sync.Mutex
	read     map[string]defaultBranchRead
	pending  map[string]*pendingDefaultBranch
	inFlight map[*pendingDefaultBranch]bool
	begun    uint64
	events   map[defaultBranchEventKey]repositoryCacheEvent
}

type defaultBranchRead struct {
	repository ghbranch.Repository
	at         time.Time
	recheckAt  time.Time
	holdUntil  time.Time
	order      uint64
}

type defaultBranchEventKey struct {
	name string
	id   uint64
}

type pendingDefaultBranch struct {
	key            string
	order          uint64
	done           chan struct{}
	started        time.Time
	repository     ghbranch.Repository
	err            error
	invalidated    bool
	invalidatedIDs map[uint64]bool
}

func newDefaultBranches(tokens appauth.Tokens, repos *repositories, githubAPI string, ttl time.Duration, now func() time.Time) *defaultBranches {
	return &defaultBranches{
		tokens: tokens, repos: repos, githubAPI: githubAPI, ttl: ttl, now: now,
		read: map[string]defaultBranchRead{}, pending: map[string]*pendingDefaultBranch{}, inFlight: map[*pendingDefaultBranch]bool{},
		events: map[defaultBranchEventKey]repositoryCacheEvent{},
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
	if waiting := d.pending[key]; waiting != nil && waiting.order > d.read[key].order {
		d.mu.Unlock()
		select {
		case <-waiting.done:
			return waiting.repository, waiting.err
		case <-ctx.Done():
			return ghbranch.Repository{}, ctx.Err()
		}
	}
	waiting := d.begin(key, now)
	waiting.done = make(chan struct{})
	d.pending[key] = waiting
	d.mu.Unlock()

	repository, err := d.fetch(ctx, repo)

	d.mu.Lock()
	kept, hasKept := d.read[key]
	if d.pending[key] == waiting {
		delete(d.pending, key)
	}
	d.end(waiting, repository, err)
	if cur := d.read[key]; err == nil && cur.order > waiting.order && !cur.at.IsZero() {
		repository = cur.repository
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
	d.mu.Lock()
	waiting := d.begin(strings.ToLower(repo.String()), d.now())
	d.mu.Unlock()

	repository, err := d.fetch(ctx, repo)

	d.mu.Lock()
	defer d.mu.Unlock()
	d.end(waiting, repository, err)
	return repository, err
}

func (d *defaultBranches) begin(key string, started time.Time) *pendingDefaultBranch {
	d.begun++
	waiting := &pendingDefaultBranch{key: key, order: d.begun, started: started}
	d.inFlight[waiting] = true
	return waiting
}

func (d *defaultBranches) end(waiting *pendingDefaultBranch, repository ghbranch.Repository, err error) {
	delete(d.inFlight, waiting)
	kept := d.read[waiting.key]
	if err == nil && !waiting.invalidated && !waiting.invalidatedIDs[repository.ID] && kept.order < waiting.order {
		d.remember(waiting, repository, kept)
	}
}

// remember runs with d.mu held.
func (d *defaultBranches) remember(waiting *pendingDefaultBranch, repository ghbranch.Repository, kept defaultBranchRead) {
	now := d.now()
	event := d.events[defaultBranchEventKey{name: waiting.key}]
	for _, alias := range []defaultBranchEventKey{{name: strings.ToLower(repository.Name.String())}, {id: repository.ID}} {
		if candidate := d.events[alias]; candidate.until.After(event.until) {
			event = candidate
		}
	}
	next := defaultBranchRead{repository: repository, at: now, holdUntil: kept.holdUntil, order: waiting.order}
	if event.needsRecheck(waiting.started, repository.DefaultBranch) {
		if kept.repository.ID == repository.ID && !kept.at.IsZero() && kept.recheckAt.IsZero() && now.Before(kept.at.Add(d.ttl)) {
			return
		}
		next.recheckAt = now.Add(min(d.ttl, repositoryCacheRecheckWait))
	}
	d.read[waiting.key] = next
}

func (d *defaultBranches) hold(repo ghrepo.Repository, answer ghbranch.Repository, until time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := strings.ToLower(repo.String())
	d.read[key] = defaultBranchRead{repository: answer, holdUntil: until, order: d.read[key].order}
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
	for waiting := range d.inFlight {
		if waiting.invalidated || slices.Contains(names, waiting.key) {
			waiting.invalidated = true
			continue
		}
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
