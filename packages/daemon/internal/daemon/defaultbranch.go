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
}

type defaultBranchRead struct {
	repository ghbranch.Repository
	at         time.Time
	recheckAt  time.Time
	holdUntil  time.Time
}

type branchValidation struct {
	repository   ghbranch.Repository
	url          string
	installation string
	minted       time.Time
	until        time.Time
	etag         string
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

	repository, err := d.fetch(ctx, repo, nil)

	d.mu.Lock()
	kept, hasKept := d.read[key]
	if d.pending[key] == waiting {
		delete(d.pending, key)
		if err == nil && !waiting.invalidatedIDs[repository.ID] {
			d.remember(key, repository, waiting.started, kept.holdUntil)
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
	return d.fresh(ctx, repo, nil)
}

func (d *defaultBranches) fresh(ctx context.Context, repo ghrepo.Repository, validation *branchValidation) (ghbranch.Repository, error) {
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	if validation != nil {
		kept := d.read[key]
		if kept.repository != validation.repository || kept.at.IsZero() || !kept.recheckAt.IsZero() || d.pending[key] != nil {
			validation.etag = ""
		}
	}
	waiting := &pendingDefaultBranch{started: d.now()}
	d.pending[key] = waiting
	d.mu.Unlock()

	repository, err := d.fetch(ctx, repo, validation)

	d.mu.Lock()
	defer d.mu.Unlock()
	keepValidation := false
	if d.pending[key] == waiting {
		delete(d.pending, key)
		if err == nil && !waiting.invalidatedIDs[repository.ID] {
			d.remember(key, repository, waiting.started, d.read[key].holdUntil)
			keepValidation = d.read[key].recheckAt.IsZero()
		}
	}
	if validation != nil && !keepValidation {
		*validation = branchValidation{}
	}
	return repository, err
}

// remember runs with d.mu held.
func (d *defaultBranches) remember(key string, repository ghbranch.Repository, started, holdUntil time.Time) {
	now := d.now()
	event := d.events[defaultBranchEventKey{name: key}]
	for _, alias := range []defaultBranchEventKey{{name: strings.ToLower(repository.Name.String())}, {id: repository.ID}} {
		if candidate := d.events[alias]; candidate.until.After(event.until) {
			event = candidate
		}
	}
	kept := defaultBranchRead{repository: repository, at: now, holdUntil: holdUntil}
	if event.needsRecheck(started, repository.DefaultBranch) {
		kept.recheckAt = now.Add(min(d.ttl, repositoryCacheRecheckWait))
	}
	d.read[key] = kept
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

func (d *defaultBranches) fetch(ctx context.Context, repo ghrepo.Repository, validation *branchValidation) (ghbranch.Repository, error) {
	ctx = githubrate.WithCaller(ctx, callerDefaultBranch)
	served := d.repos.serving(repo)
	lease, err := d.tokens.Token(ctx, appauth.Implement, served.Owner())
	if err != nil {
		return ghbranch.Repository{}, fmt.Errorf("mint the implement App token to read the default branch of %s: %w", served, err)
	}
	github := githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(d.githubAPI, served)}
	if validation == nil {
		return ghbranch.Read(ctx, github, served)
	}
	if lease.Installation == "" || lease.Minted.IsZero() {
		validation.etag = ""
		return ghbranch.Read(ctx, github, served)
	}
	var etag string
	if d.now().Before(validation.until) && validation.url == github.API &&
		validation.installation == lease.Installation && validation.minted.Equal(lease.Minted) {
		etag = validation.etag
	}
	read, next, err := ghbranch.ReadConditional(ctx, github, served, etag, validation.repository)
	until := validation.until
	*validation = branchValidation{}
	if err == nil && next != "" && d.now().Before(until) {
		*validation = branchValidation{repository: read, url: github.API, installation: lease.Installation, minted: lease.Minted, until: until, etag: next}
	}
	return read, err
}
