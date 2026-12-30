package daemon

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// repositoryFactsReader is the Dispatch read of the values GitHub's webhooks reported for one
// repository of the project (dispatch.HTTPClient.RepositoryFacts).
type repositoryFactsReader interface {
	RepositoryFacts(ctx context.Context, project string, query dispatch.RepositoryFactsQuery) (dispatch.RepositoryFacts, error)
}

// Dispatch stores a webhook's values a moment after the listener publishes its notice, so an ask
// can find older values; the asks wait twice as long each time, about 8 s in all.
var repositoryFactsWaits = []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

const (
	repositoryFactsAskLimit    = 5 * time.Second
	repositoryFactsNoRouteWait = 10 * time.Minute
)

// repositoryCacheFacts learns the value a cache notice is about from Dispatch, which reads no
// GitHub API for it: the notice names only the branch or the repository, because every project's
// daemon reads the cache subject, while Dispatch answers a daemon for its own project's repositories
// alone. Where Dispatch has no such route, refuses, or does not hold the notice's delivery or a
// later one after the last wait, the notice keeps the effect it has without the value.
type repositoryCacheFacts struct {
	reader   repositoryFactsReader
	project  string
	roles    *repositoryRoles
	branches *defaultBranches
	life     context.Context
	log      *slog.Logger
	waits    []time.Duration
	now      func() time.Time

	mu           sync.Mutex
	asking       map[repositoryFactsKey]repositoryCacheNotice
	noRouteUntil time.Time
}

type repositoryFactsKey struct {
	repo   string
	branch string
	id     uint64
}

func (w *workflowRuntime) repositoryCacheFacts() *repositoryCacheFacts {
	w.cacheFactsOnce.Do(func() {
		reader, ok := w.dispatch.(repositoryFactsReader)
		if !ok || w.dispatchProject == "" || w.roleFiles == nil && w.defaultBranches == nil {
			return
		}
		life := w.life
		if life == nil {
			life = context.Background()
		}
		logger := w.log
		if logger == nil {
			logger = slog.Default()
		}
		w.cacheFacts = &repositoryCacheFacts{reader: reader, project: w.dispatchProject, roles: w.roleFiles, branches: w.defaultBranches,
			life: life, log: logger, waits: repositoryFactsWaits, now: time.Now, asking: map[repositoryFactsKey]repositoryCacheNotice{}}
	})
	return w.cacheFacts
}

// learn asks Dispatch for the value notice is about, unless an ask for the same branch or
// repository is already running, which then waits for this notice's delivery too.
func (f *repositoryCacheFacts) learn(notice repositoryCacheNotice) {
	key := repositoryFactsKey{repo: strings.ToLower(notice.repo.String()), branch: notice.branch, id: notice.id}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.now().Before(f.noRouteUntil) {
		return
	}
	if asked, ok := f.asking[key]; ok {
		if notice.issued.After(asked.issued) {
			f.asking[key] = notice
		}
		return
	}
	f.asking[key] = notice
	go f.ask(key)
}

func (f *repositoryCacheFacts) ask(key repositoryFactsKey) {
	for _, wait := range f.waits {
		if wait > 0 {
			select {
			case <-f.life.Done():
				f.end(key)
				return
			case <-time.After(wait):
			}
		}
		f.mu.Lock()
		notice := f.asking[key]
		f.mu.Unlock()
		query := dispatch.RepositoryFactsQuery{Repository: notice.repo.String(), Branch: notice.branch}
		if notice.id != 0 {
			query.RepositoryID = strconv.FormatUint(notice.id, 10)
		}
		ctx, cancel := context.WithTimeout(f.life, repositoryFactsAskLimit)
		facts, err := f.reader.RepositoryFacts(ctx, f.project, query)
		cancel()
		if dispatch.NoRoute(err) {
			f.mu.Lock()
			f.noRouteUntil = f.now().Add(repositoryFactsNoRouteWait)
			delete(f.asking, key)
			f.mu.Unlock()
			f.log.Info("repository cache: Dispatch serves no repository facts; a notice makes its entry due, and a retained notice leaves it",
				"project", f.project, "error", err)
			return
		}
		if err != nil {
			continue
		}
		if !f.apply(notice, facts) {
			continue
		}
		f.mu.Lock()
		latest := f.asking[key]
		done := latest.delivery == notice.delivery || f.holds(latest, facts)
		if done {
			delete(f.asking, key)
		}
		f.mu.Unlock()
		if done {
			return
		}
	}
	f.mu.Lock()
	notice := f.asking[key]
	f.mu.Unlock()
	f.end(key)
	f.log.Info("repository cache: Dispatch did not hold the change a notice is about; the notice keeps its effect without the value",
		"repository", notice.repo.String(), "branch", notice.branch, "repository_id", notice.id, "delivery", notice.delivery)
}

func (f *repositoryCacheFacts) end(key repositoryFactsKey) {
	f.mu.Lock()
	delete(f.asking, key)
	f.mu.Unlock()
}

func (f *repositoryCacheFacts) holds(notice repositoryCacheNotice, facts dispatch.RepositoryFacts) bool {
	if notice.branch != "" {
		return facts.Branch != nil && facts.Branch.Holds(notice.delivery, notice.issued)
	}
	return facts.DefaultBranch != nil && facts.DefaultBranch.Holds(notice.delivery, notice.issued)
}

// apply hands the value to its cache where Dispatch holds the notice's delivery or a later one, and
// reports whether it did.
func (f *repositoryCacheFacts) apply(notice repositoryCacheNotice, facts dispatch.RepositoryFacts) bool {
	if !f.holds(notice, facts) {
		return false
	}
	if notice.branch != "" {
		push := facts.Branch
		change := repositoryCacheChange{at: time.UnixMilli(push.ReceivedAt), received: time.UnixMilli(push.ReceivedAt)}
		if push.PushedAt > 0 {
			change.at = time.UnixMilli(push.PushedAt)
		}
		f.roles.pushedHead(notice.repo, notice.branch, repositoryRolePush{repositoryCacheChange: change, commit: push.Commit, before: push.Before})
		return true
	}
	event := facts.DefaultBranch
	name, err := ghrepo.Parse("Dispatch's repository facts", event.Repository)
	if err != nil {
		return false
	}
	at := time.UnixMilli(event.ReceivedAt)
	f.branches.changedTo(defaultBranchChange{repositoryCacheChange: repositoryCacheChange{at: at, received: at},
		repository: ghbranch.Repository{Name: name, DefaultBranch: event.Name, ID: notice.id}, previous: event.Previous})
	return true
}
