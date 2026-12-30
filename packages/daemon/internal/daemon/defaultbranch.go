package daemon

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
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
	log       *slog.Logger

	mu      sync.Mutex
	read    map[string]defaultBranchRead
	pending map[string]*pendingDefaultBranch
	events  map[defaultBranchEventKey]repositoryCacheEvent
}

type defaultBranchRead struct {
	repository    ghbranch.Repository
	at            time.Time
	recheckAt     time.Time
	holdUntil     time.Time
	event         repositoryCacheEvent
	err           error
	due           bool
	shortIdentity bool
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
	d.replay.Load().wait(ctx)
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	now := d.now()
	if kept, ok := d.read[key]; ok && (now.Before(kept.holdUntil) || !kept.due && now.Before(cmp.Or(kept.recheckAt, kept.at.Add(d.ttl)))) {
		d.mu.Unlock()
		return kept.repository, kept.err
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
	answer, hold, limited := defaultBranchLimit(err)

	d.mu.Lock()
	kept, hasKept := d.read[key]
	if d.pending[key] == waiting {
		delete(d.pending, key)
		if err == nil && !waiting.invalidatedIDs[repository.ID] {
			d.remember(key, repository, waiting.started, kept.holdUntil)
		} else if event := d.eventFor(key, kept.repository); ctx.Err() == nil && event.expected != "" && (limited || repositoryCacheTransient(err)) {
			retried := kept.event == event && !kept.recheckAt.IsZero()
			now := d.now()
			kept.event, kept.err, kept.due = event, err, false
			kept.recheckAt = event.recheckAt(waiting.started, now, "", retried, true)
			if kept.recheckAt.IsZero() {
				kept.event = event.settled()
				event.reportUnresolved(d.log, key, kept.repository.DefaultBranch, "", kept.at.Add(d.ttl))
			}
			if limited && kept.repository.Name.IsZero() && now.Add(hold).After(kept.holdUntil) {
				kept.holdUntil = now.Add(hold)
			}
			if !kept.repository.Name.IsZero() && !limited {
				kept.err = nil
				repository, err = kept.repository, nil
			}
			d.read[key] = kept
		}
	}
	var held *limitedRead
	if limited && hasKept && !kept.repository.Name.IsZero() {
		until := d.now().Add(hold)
		if until.After(kept.holdUntil) {
			kept.holdUntil = until
			held = &limitedRead{repo: repo, answer: answer, err: err, wait: hold, until: until}
		}
		kept.err = nil
		d.read[key] = kept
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
	return kept.repository, ok && !kept.repository.Name.IsZero()
}

func (d *defaultBranches) Fresh(ctx context.Context, repo ghrepo.Repository) (ghbranch.Repository, error) {
	d.replay.Load().wait(ctx)
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	kept := d.read[key]
	event := d.eventFor(key, kept.repository)
	if kept.shortIdentity && d.now().Before(kept.recheckAt) ||
		event.expected != "" && (kept.event != event || kept.due || kept.at.IsZero() || !kept.recheckAt.IsZero()) {
		d.mu.Unlock()
		return d.Named(ctx, repo)
	}
	waiting := &pendingDefaultBranch{started: d.now()}
	d.pending[key] = waiting
	d.mu.Unlock()

	repository, err := d.fetch(ctx, repo)

	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending[key] == waiting {
		delete(d.pending, key)
		if err == nil && !waiting.invalidatedIDs[repository.ID] {
			d.remember(key, repository, waiting.started, d.read[key].holdUntil)
		}
	}
	return repository, err
}

// remember runs with d.mu held.
func (d *defaultBranches) remember(key string, repository ghbranch.Repository, started, holdUntil time.Time) {
	now := d.now()
	before := d.read[key]
	event := d.eventFor(key, repository)
	answer := repository.DefaultBranch
	identityMismatch := event.expected != "" && (repository.ID != event.repositoryID || !strings.EqualFold(repository.Name.String(), event.repository))
	waitsForNotice := identityMismatch || answer != event.expected && event.previous != "" && answer == event.previous
	retried := before.event == event && !before.recheckAt.IsZero()
	kept := defaultBranchRead{repository: repository, at: now, holdUntil: holdUntil, event: event}
	kept.recheckAt = event.recheckAt(started, now, answer, retried, waitsForNotice)
	if kept.recheckAt.IsZero() {
		kept.event = event.settled()
		if identityMismatch {
			kept.shortIdentity = true
			kept.recheckAt = event.until
			if !now.Before(kept.recheckAt) {
				kept.recheckAt = now.Add(repositoryCacheRecheckWait)
			}
			if ordinary := now.Add(d.ttl); ordinary.Before(kept.recheckAt) {
				kept.recheckAt = ordinary
			}
		}
		if retried && event.expected != "" && waitsForNotice {
			event.reportUnresolved(d.log, key, repository.DefaultBranch, answer, cmp.Or(kept.recheckAt, now.Add(d.ttl)))
		}
	}
	d.read[key] = kept
}

func (d *defaultBranches) eventFor(key string, repository ghbranch.Repository) repositoryCacheEvent {
	event := d.read[key].event
	for _, alias := range []defaultBranchEventKey{{name: key}, {name: strings.ToLower(repository.Name.String())}, {id: repository.ID}} {
		if candidate := d.events[alias]; candidate.sequence > event.sequence {
			event = candidate
		}
	}
	return event
}

func (d *defaultBranches) hold(repo ghrepo.Repository, answer ghbranch.Repository, until time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := strings.ToLower(repo.String())
	kept := d.read[key]
	d.read[key] = defaultBranchRead{repository: answer, holdUntil: until, event: kept.event, recheckAt: kept.recheckAt}
}

func (d *defaultBranches) invalidate(repo ghrepo.Repository, id uint64, event repositoryCacheEvent) {
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	defer d.mu.Unlock()
	prior := d.events[defaultBranchEventKey{id: id}]
	if event.sequence <= prior.sequence {
		return
	}
	now := d.now()
	names := []string{key}
	var previous string
	uncertain := false
	delete(d.pending, key)
	for name, kept := range d.read {
		if name == key || strings.EqualFold(kept.repository.Name.String(), key) || id != 0 && kept.repository.ID == id {
			if kept.due || kept.at.IsZero() || !kept.recheckAt.IsZero() {
				uncertain = true
			} else {
				branch := kept.repository.DefaultBranch
				uncertain = uncertain || previous != "" && previous != branch
				previous = branch
			}
			names = append(names, name)
			if kept.event.sequence < event.sequence {
				delete(d.pending, name)
			}
		}
	}
	event.until = now.Add(repositoryCacheEventWindow)
	event = event.withPending(prior, now)
	if !uncertain && event.previous == "" {
		event.previous = previous
	}
	for _, name := range names {
		eventKey := defaultBranchEventKey{name: name}
		if event.sequence >= d.events[eventKey].sequence {
			d.events[eventKey] = event
		}
		if kept, ok := d.read[name]; ok && event.sequence > kept.event.sequence {
			kept.due, kept.recheckAt, kept.err = true, time.Time{}, nil
			kept.shortIdentity = false
			kept.event = event
			d.read[name] = kept
		}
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
	for key, hint := range d.events {
		if !cutoff.Before(hint.until) {
			delete(d.events, key)
		}
	}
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
