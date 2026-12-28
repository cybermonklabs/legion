package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
)

const defaultBranchTTL = 10 * time.Minute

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
}

type defaultBranchRead struct {
	repository ghbranch.Repository
	at         time.Time
}

type pendingDefaultBranch struct {
	done       chan struct{}
	repository ghbranch.Repository
	err        error
}

func newDefaultBranches(tokens appauth.Tokens, repos *repositories, githubAPI string, ttl time.Duration, now func() time.Time) *defaultBranches {
	return &defaultBranches{
		tokens: tokens, repos: repos, githubAPI: githubAPI, ttl: ttl, now: now,
		read: map[string]defaultBranchRead{}, pending: map[string]*pendingDefaultBranch{},
	}
}

func (d *defaultBranches) Named(ctx context.Context, repo ghrepo.Repository) (ghbranch.Repository, error) {
	key := strings.ToLower(repo.String())
	d.mu.Lock()
	if kept, ok := d.read[key]; ok && d.now().Before(kept.at.Add(d.ttl)) {
		d.mu.Unlock()
		return kept.repository, nil
	}
	if waiting, ok := d.pending[key]; ok {
		d.mu.Unlock()
		select {
		case <-waiting.done:
			return waiting.repository, waiting.err
		case <-ctx.Done():
			return ghbranch.Repository{}, ctx.Err()
		}
	}
	waiting := &pendingDefaultBranch{done: make(chan struct{})}
	d.pending[key] = waiting
	d.mu.Unlock()

	repository, err := d.fetch(ctx, repo)

	d.mu.Lock()
	var held *limitedRead
	if err == nil {
		d.read[key] = defaultBranchRead{repository: repository, at: d.now()}
	} else if kept, ok := d.read[key]; ok {
		if answer, wait, limited := defaultBranchLimit(err); limited {
			until := d.now().Add(wait)
			d.read[key] = defaultBranchRead{repository: kept.repository, at: until.Add(-d.ttl)}
			held = &limitedRead{repo: repo, answer: answer, err: err, wait: wait, until: until}
			repository, err = kept.repository, nil
		}
	}
	waiting.repository, waiting.err = repository, err
	delete(d.pending, key)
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
	repository, err := d.fetch(ctx, repo)
	if err != nil {
		return ghbranch.Repository{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.read[strings.ToLower(repo.String())] = defaultBranchRead{repository: repository, at: d.now()}
	return repository, nil
}

func (d *defaultBranches) hold(repo ghrepo.Repository, answer ghbranch.Repository, until time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.read[strings.ToLower(repo.String())] = defaultBranchRead{repository: answer, at: until.Add(-d.ttl)}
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
