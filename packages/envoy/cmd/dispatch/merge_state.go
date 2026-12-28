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

// A refusal (403, or NOT_FOUND for the repository) makes the repository's next try look its
// installation up, and a lookup that finds it live quiets the lookups of the repository for
// recheckQuiet. Inside that window recheckAfter more refusals read again on the ladder, and the next
// makes the try after it look the installation up anyway, so one suspended or removed after the
// lookup found it live waits for its installation event within a few retries. A 401 to a query, or
// a NOT_FOUND for the repository its installation's lookup finds live, makes the next try mint a new
// token. The lookup or the mint is that try's one request, in place of its query, so a refusal costs
// no request beyond the one each try sends (pendingRepair), as on the release before this one.
const (
	recheckQuiet = 10 * time.Minute
	recheckAfter = 4
)

type appMergeStates struct {
	client   *githubapp.Client
	mu       sync.Mutex
	checked  map[string]time.Time
	refusals map[string]int
	repairs  map[string]pendingRepair
}

// pendingRepair is the call a repository's next try sends in place of its query, after the refusal
// it answers: an installation lookup, or a new token (remint). A repair older than recheckQuiet
// answers no try: the repository's reads stopped, and its next read starts with a query.
type pendingRepair struct {
	remint, notFound bool
	refusal          error
	at               time.Time
}

func newAppMergeStates(client *githubapp.Client) *appMergeStates {
	return &appMergeStates{client: client, checked: map[string]time.Time{}, refusals: map[string]int{}, repairs: map[string]pendingRepair{}}
}

func (g *appMergeStates) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	if err := mergestate.CheckNumbers(numbers); err != nil {
		return nil, err
	}
	name := owner + "/" + repo
	g.mu.Lock()
	repair, repairing := g.repairs[name]
	delete(g.repairs, name)
	g.mu.Unlock()
	if repairing && time.Since(repair.at) < recheckQuiet {
		return nil, g.repair(ctx, owner, repo, repair)
	}
	fresh := mergestate.FreshToken(ctx)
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
		return nil, g.recheck(owner, repo, err, false)
	case err != nil:
		return nil, err
	}
	if fresh {
		mergestate.FreshTokenMinted(ctx)
	}
	body, status, _, err := g.client.GraphQL(ctx, token, mergestate.Query(numbers), map[string]any{"owner": owner, "name": repo})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		err := errors.New("the merge-state query for " + owner + "/" + repo + " answered " + githubapp.StatusText(status, body))
		switch status {
		case http.StatusForbidden, http.StatusNotFound:
			return nil, g.recheck(owner, repo, err, status == http.StatusNotFound)
		case http.StatusUnauthorized:
			g.mu.Lock()
			g.repairs[name] = pendingRepair{remint: true, refusal: err, at: time.Now()}
			g.mu.Unlock()
		}
		return nil, err
	}
	answers, err := mergestate.ParseAnswer(owner, repo, numbers, body)
	if errors.Is(err, mergestate.ErrNoRepository) {
		return nil, g.recheck(owner, repo, err, true)
	}
	if err == nil {
		g.mu.Lock()
		delete(g.refusals, name)
		g.mu.Unlock()
	}
	return answers, err
}

// recheck counts a refusal and decides whether the repository's next try looks its installation up
// in place of its query: outside the quiet window of the last live lookup, and inside it after
// recheckAfter more refusals.
func (g *appMergeStates) recheck(owner, repo string, err error, notFound bool) error {
	name := owner + "/" + repo
	g.mu.Lock()
	defer g.mu.Unlock()
	quiet := time.Since(g.checked[name]) < recheckQuiet
	if quiet {
		g.refusals[name]++
		quiet = g.refusals[name] <= recheckAfter
	}
	if !quiet {
		delete(g.refusals, name)
		g.repairs[name] = pendingRepair{notFound: notFound, refusal: err, at: time.Now()}
	}
	return err
}

// repair sends the call a refusal left for this try, and answers the try with that refusal unless
// the call finds no installation of the App on the repository.
func (g *appMergeStates) repair(ctx context.Context, owner, repo string, repair pendingRepair) error {
	name := owner + "/" + repo
	if repair.remint {
		_, err := g.client.RepositoryToken(ctx, owner, repo, githubapp.FreshToken)
		switch {
		case lastingAuthority(err):
			return fmt.Errorf("%w: %w", mergestate.ErrNoInstalledRepository, err)
		case refused(err):
			return g.recheck(owner, repo, err, false)
		case err != nil:
			return err
		}
		if mergestate.FreshToken(ctx) {
			mergestate.FreshTokenMinted(ctx)
		}
		return fmt.Errorf("minted a new token for the next try: %w", repair.refusal)
	}
	installed, lookupErr := g.client.Installed(ctx, owner, repo)
	switch {
	case lookupErr == nil && !installed:
		return fmt.Errorf("%w: GitHub has no installation of the App on %s/%s: %w", mergestate.ErrNoInstalledRepository, owner, repo, repair.refusal)
	case lastingAuthority(lookupErr):
		return fmt.Errorf("%w: %w: %w", mergestate.ErrNoInstalledRepository, lookupErr, repair.refusal)
	}
	g.mu.Lock()
	g.checked[name] = time.Now()
	if repair.notFound && lookupErr == nil {
		// The installation sees the repository, so a cached token minted before the repository was
		// added to it may be why the query found none: the next try mints a new one.
		g.repairs[name] = pendingRepair{remint: true, refusal: repair.refusal, at: time.Now()}
	}
	g.mu.Unlock()
	return fmt.Errorf("looked the installation up for the next try: %w", repair.refusal)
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
