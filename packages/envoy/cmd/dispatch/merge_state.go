//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/mergestate dispatch://INFRA-7349
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/mergestate"
)

const mergeStateCaller = "merge_state"

func mergeStateLoop(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string, counted *githubrate.Counter,
	conditional *githubapp.ConditionalReads) (*duty.WokenLoop, error) {
	if natsClient == nil {
		return nil, nil
	}
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)), githubapp.WithRateCounter(counted),
		githubapp.WithConditionalReads(conditional))
	if err != nil || github == nil {
		return nil, err
	}
	logger := slog.Default().With(slog.String("loop", "merge-state"))
	bucket := &mergestate.Bound{Client: natsClient, Log: logger}
	reader := &mergestate.Reader{
		Bucket: func() (mergestate.Bucket, error) {
			if !natsClient.Connected() {
				return nil, errors.New("NATS is not connected, so the merge-state records cannot be read yet")
			}
			return bucket, nil
		},
		GitHub: newAppMergeStates(github),
		Log:    logger,
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(appRepositoryCatalog{github})
		},
	}
	return &duty.WokenLoop{MinGap: mergestate.PassInterval, Pass: func(ctx context.Context) time.Time {
		return reader.Pass(githubrate.WithCaller(ctx, mergeStateCaller))
	}}, nil
}

// A refusal (403, or NOT_FOUND for the repository) looks the installation up, and a lookup that finds
// it live quiets the lookups of the repository for recheckQuiet. Inside that window recheckAfter more
// refusals read again on the ladder, and the next looks the installation up anyway, so one suspended
// or removed after the lookup found it live waits for its installation event within a few retries.
const (
	recheckQuiet = 10 * time.Minute
	recheckAfter = 4
)

type appMergeStates struct {
	client   *githubapp.Client
	mu       sync.Mutex
	checked  map[string]time.Time
	refusals map[string]int
	stale    map[string]bool
}

func newAppMergeStates(client *githubapp.Client) *appMergeStates {
	return &appMergeStates{client: client, checked: map[string]time.Time{}, refusals: map[string]int{}, stale: map[string]bool{}}
}

func (g *appMergeStates) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	if err := mergestate.CheckNumbers(numbers); err != nil {
		return nil, err
	}
	name := owner + "/" + repo
	g.mu.Lock()
	fresh := mergestate.FreshToken(ctx) || g.stale[name]
	g.mu.Unlock()
	var token string
	var err error
	if fresh {
		token, err = g.client.RepositoryToken(ctx, owner, repo, githubapp.FreshToken)
	} else {
		token, err = g.client.RepositoryToken(ctx, owner, repo)
	}
	switch {
	case lastingAuthority(err):
		return nil, fmt.Errorf("%w: %w", mergestate.ErrNoInstalledRepository, err)
	case refused(err):
		return nil, g.recheck(ctx, owner, repo, err, false)
	case err != nil:
		return nil, err
	}
	if fresh {
		g.mu.Lock()
		delete(g.stale, name)
		g.mu.Unlock()
		mergestate.FreshTokenMinted(ctx)
	}
	body, status, _, err := g.client.GraphQL(ctx, token, mergestate.Query(numbers), map[string]any{"owner": owner, "name": repo})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		err := errors.New("the merge-state query for " + owner + "/" + repo + " answered " + githubapp.StatusText(status, body))
		if status == http.StatusForbidden || status == http.StatusNotFound {
			return nil, g.recheck(ctx, owner, repo, err, status == http.StatusNotFound)
		}
		return nil, err
	}
	answers, err := mergestate.ParseAnswer(owner, repo, numbers, body)
	if errors.Is(err, mergestate.ErrNoRepository) {
		return nil, g.recheck(ctx, owner, repo, err, true)
	}
	if err == nil {
		g.mu.Lock()
		delete(g.refusals, name)
		g.mu.Unlock()
	}
	return answers, err
}

func (g *appMergeStates) recheck(ctx context.Context, owner, repo string, err error, notFound bool) error {
	name := owner + "/" + repo
	g.mu.Lock()
	quiet := time.Since(g.checked[name]) < recheckQuiet
	if quiet {
		g.refusals[name]++
		quiet = g.refusals[name] <= recheckAfter
	}
	if !quiet {
		delete(g.refusals, name)
	}
	g.mu.Unlock()
	if quiet {
		return err
	}
	installed, lookupErr := g.client.Installed(ctx, owner, repo)
	switch {
	case lookupErr == nil && !installed:
		return fmt.Errorf("%w: GitHub has no installation of the App on %s/%s: %w", mergestate.ErrNoInstalledRepository, owner, repo, err)
	case lastingAuthority(lookupErr):
		return fmt.Errorf("%w: %w: %w", mergestate.ErrNoInstalledRepository, lookupErr, err)
	}
	g.mu.Lock()
	g.checked[name] = time.Now()
	if notFound && lookupErr == nil {
		g.stale[name] = true
	}
	g.mu.Unlock()
	return err
}

func lastingAuthority(err error) bool {
	return errors.Is(err, githubapp.ErrInstallationSuspended) || errors.Is(err, githubapp.ErrNoInstallation)
}

func refused(err error) bool {
	if _, limited := githubapp.AsRateLimit(err); limited || err == nil {
		return false
	}
	status := 0
	if mint, ok := errors.AsType[*githubapp.TokenRefusedError](err); ok {
		status = mint.Status
	} else if read, ok := errors.AsType[*githubapp.StatusError](err); ok {
		status = read.Status
	}
	return status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound
}

type appRepositoryCatalog struct{ client *githubapp.Client }

func (c appRepositoryCatalog) ReadInstallations(ctx context.Context) ([]mergestate.Installation, error) {
	installations, err := c.client.ReadInstallations(ctx)
	if err != nil {
		return nil, err
	}
	read := make([]mergestate.Installation, len(installations))
	for i, installation := range installations {
		read[i] = mergestate.Installation{ID: installation.ID, AccountLogin: installation.AccountLogin, Suspended: !installation.Live()}
	}
	return read, nil
}

func (c appRepositoryCatalog) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	if !mergestate.FreshToken(ctx) {
		return c.client.ReadInstallationRepositoriesByID(ctx, id)
	}
	repositories, err := c.client.ReadInstallationRepositoriesByID(ctx, id, githubapp.FreshToken)
	mergestate.FreshTokenMinted(ctx)
	return repositories, err
}
