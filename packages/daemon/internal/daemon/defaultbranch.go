package daemon

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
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
	replay    atomic.Pointer[repositoryCacheCatchup]

	mu      sync.Mutex
	read    map[string]defaultBranchRead
	pending map[string]*pendingDefaultBranch
	events  map[defaultBranchEventKey]repositoryCacheEvent
}

type defaultBranchRead struct {
	repository      ghbranch.Repository
	at              time.Time
	recheckAt       time.Time
	holdUntil       time.Time
	recoveryRead    bool
	recoveryRecheck repositoryCacheRecoveryRecheck
	recoveryPending *pendingDefaultBranch
}

type defaultBranchEventKey struct {
	name string
	id   uint64
}

type pendingDefaultBranch struct {
	done           chan struct{}
	started        time.Time
	recoveryUntil  time.Time
	previous       ghbranch.Repository
	finished       bool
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
	d.replay.Load().lockLookup(ctx, &d.mu)
	now := d.now()
	kept, hasKept := d.read[key]
	recheck := kept.recoveryRecheck
	recheckDue := recheck.due(now)
	recovery := kept.recoveryPending
	if recovery != nil && recovery.finished && (recovery.err == nil || !now.Before(recovery.recoveryUntil)) {
		recovery = nil
	}
	if hasKept && (now.Before(kept.holdUntil) ||
		recovery == nil && !recheckDue && now.Before(cmp.Or(kept.recheckAt, kept.at.Add(d.ttl)))) {
		d.mu.Unlock()
		return kept.repository, nil
	}
	if waiting := cmp.Or(recovery, d.pending[key]); waiting != nil && waiting.done != nil {
		d.mu.Unlock()
		select {
		case <-waiting.done:
			return waiting.repository, waiting.err
		case <-ctx.Done():
			return ghbranch.Repository{}, ctx.Err()
		}
	}
	if err := ctx.Err(); recheckDue && err != nil {
		d.mu.Unlock()
		return ghbranch.Repository{}, err
	}
	waiting := &pendingDefaultBranch{done: make(chan struct{}), started: now}
	if recheckDue {
		waiting.recoveryUntil = recheck.until
		waiting.previous = kept.repository
		kept.recoveryRecheck = repositoryCacheRecoveryRecheck{}
		kept.recoveryPending = waiting
		d.read[key] = kept
	}
	d.pending[key] = waiting
	d.mu.Unlock()

	repository, attempted, err := d.fetch(ctx, repo, recheckDue)

	d.mu.Lock()
	kept, hasKept = d.read[key]
	ownsRecovery := kept.recoveryPending == waiting
	ownsPending := d.pending[key] == waiting
	if ownsPending {
		delete(d.pending, key)
	}
	invalidated := waiting.invalidatedIDs[repository.ID]
	if ownsRecovery && !attempted && ctx.Err() != nil {
		kept.recoveryPending = nil
		kept.recoveryRecheck = recheck
		d.read[key] = kept
	} else if (ownsPending || ownsRecovery) && err == nil && !invalidated {
		d.remember(key, repository, waiting.started, kept.holdUntil)
		if ownsRecovery {
			kept = d.read[key]
			// Keep the previous answer for any overlapping Fresh read.
			kept.recoveryPending = waiting
			d.read[key] = kept
		}
	} else if ownsRecovery {
		kept.at = time.Time{}
		if invalidated {
			kept.recoveryPending = nil
		}
		d.read[key] = kept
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
	waiting.invalidatedIDs = nil
	waiting.finished = true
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
	d.replay.Load().lockLookup(ctx, &d.mu)
	waiting := &pendingDefaultBranch{started: d.now()}
	recovery := d.read[key].recoveryPending
	if recovery != nil && recovery.finished && !waiting.started.Before(recovery.recoveryUntil) {
		recovery = nil
	}
	d.pending[key] = waiting
	d.mu.Unlock()

	repository, _, err := d.fetch(ctx, repo, false)

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending[key] == waiting {
		delete(d.pending, key)
		kept := d.read[key]
		// Cancellation can restore the recheck while Fresh is still outstanding.
		superseded := recovery != nil && recovery.previous == repository
		if err == nil && !waiting.invalidatedIDs[repository.ID] && !superseded {
			d.remember(key, repository, waiting.started, kept.holdUntil)
		}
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
	previous := d.read[key]
	if event.recovery && event.previous == "" {
		event.previous = previous.repository.DefaultBranch
	}
	kept := defaultBranchRead{repository: repository, at: now, holdUntil: holdUntil, recoveryRead: event.recovery}
	retryAt := now.Add(repositoryCacheRecheckWait)
	if event.recovery {
		if previous.recoveryRead && started.Before(previous.recoveryRecheck.at) && event.needsRecheck(started, repository.DefaultBranch) {
			kept.recoveryRecheck = previous.recoveryRecheck
		} else if event.schedulesRecheck(started, retryAt, repository.DefaultBranch, previous.recoveryRead) {
			kept.recoveryRecheck = repositoryCacheRecoveryRecheck{at: retryAt, until: event.until}
		}
	} else if event.needsRecheck(started, repository.DefaultBranch) {
		kept.recheckAt = now.Add(min(d.ttl, repositoryCacheRecheckWait))
	}
	d.read[key] = kept
}

func (d *defaultBranches) hold(repo ghrepo.Repository, answer ghbranch.Repository, until time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := strings.ToLower(repo.String())
	d.read[key] = defaultBranchRead{repository: answer, holdUntil: until, recoveryRead: d.read[key].recoveryRead}
}

func (d *defaultBranches) invalidate(repo ghrepo.Repository, id uint64) {
	d.mark(repo, id, false)
}

func (d *defaultBranches) mark(repo ghrepo.Repository, id uint64, recovery bool) {
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	cutoff := now
	names := []string{key}
	var previous string
	uncertain := false
	delete(d.pending, key)
	for name, kept := range d.read {
		if name == key || strings.EqualFold(kept.repository.Name.String(), key) || id != 0 && kept.repository.ID == id {
			if !recovery && (kept.at.IsZero() || !kept.recheckAt.IsZero() || !kept.recoveryRecheck.at.IsZero() ||
				kept.recoveryPending != nil && !kept.recoveryPending.finished) {
				uncertain = true
			} else {
				branch := kept.repository.DefaultBranch
				uncertain = uncertain || previous != "" && previous != branch
				previous = branch
			}
			names = append(names, name)
			kept.at = time.Time{}
			kept.recheckAt = time.Time{}
			kept.recoveryRead = false
			kept.recoveryRecheck = repositoryCacheRecoveryRecheck{}
			kept.recoveryPending = nil
			d.read[name] = kept
			delete(d.pending, name)
		}
		if waiting := kept.recoveryPending; waiting != nil && !waiting.finished {
			if waiting.started.Before(cutoff) {
				cutoff = waiting.started
			}
			if id != 0 {
				waiting.invalidateID(id)
			}
		}
	}
	event := repositoryCacheEvent{until: now.Add(repositoryCacheEventWindow), recovery: recovery}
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
	for _, waiting := range d.pending {
		if waiting.started.Before(cutoff) {
			cutoff = waiting.started
		}
		if id != 0 {
			waiting.invalidateID(id)
		}
	}
	pruneRepositoryCacheEvents(d.events, cutoff)
}

func (waiting *pendingDefaultBranch) invalidateID(id uint64) {
	if waiting.invalidatedIDs == nil {
		waiting.invalidatedIDs = map[uint64]bool{}
	}
	waiting.invalidatedIDs[id] = true
}

// fetch reports whether it entered the REST client for the metadata read.
func (d *defaultBranches) fetch(ctx context.Context, repo ghrepo.Repository, recheck bool) (ghbranch.Repository, bool, error) {
	ctx = githubrate.WithCaller(ctx, callerDefaultBranch)
	served := d.repos.serving(repo)
	lease, err := d.tokens.Token(ctx, appauth.Implement, served.Owner())
	if err != nil {
		return ghbranch.Repository{}, false, fmt.Errorf("mint the implement App token to read the default branch of %s: %w", served, err)
	}
	if err := ctx.Err(); recheck && err != nil {
		return ghbranch.Repository{}, false, err
	}
	repository, err := ghbranch.Read(ctx, githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(d.githubAPI, served)}, served)
	return repository, true, err
}
