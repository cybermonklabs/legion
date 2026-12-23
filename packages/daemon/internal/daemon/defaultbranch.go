package daemon

import (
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

// Named is repo as GitHub names it, with its default branch: the read made within ttl, or GitHub's
// answer now (fetch, which reads the repository GitHub holds repo under). The answer is kept, and
// asked for, under repo itself, whatever name the read was addressed at.
//
// A read GitHub refuses for its rate limit (defaultBranchLimit) is answered from the last read of
// repo, however old, when there is one: that answer then stands until the limit ends, so nothing
// reads repo inside it, and onHold is told. The limit says nothing about the repository, so every
// caller — an admission's preparation, a launch's, the refresher's — is served on the branch the
// daemon last read or held rather than failed by it. With no read of repo held, the refusal is
// returned.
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

// Kept is the last read of repo, in any spelling, however old, and asks GitHub nothing: what the
// workflow records an issue's repository and default branch from inside its transaction, which
// performs no I/O, once the read was made before it.
func (d *defaultBranches) Kept(repo string) (ghbranch.Repository, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	kept, ok := d.read[strings.ToLower(repo)]
	return kept.repository, ok
}

// Fresh is repo as GitHub names it at this call, with its default branch: GitHub's own answer
// (fetch), never a read kept within ttl, one held through GitHub's rate limit, or one another
// caller has in flight, each of which Named may answer from. It is the read a recorded issue's
// correction makes at its preparation (correctionReads, through prepareName), once per
// repository in a follow pass (readCorrection), which writes the record from what GitHub answers
// then and from nothing the daemon kept. A read GitHub refuses, its rate limit included,
// is returned and keeps nothing; one it answers replaces what is kept under repo, so the reads
// after it start from it.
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
