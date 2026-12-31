//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/mergestate dispatch://INFRA-7349
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/mergestate"
)

const (
	mergeStateCaller = "merge_state"
	mergeStateHold   = "merge-state-reader"

	repositoryListsDropWait = 10 * time.Minute
)

type mergeStateReads struct {
	reader   *mergestate.Reader
	takeHold func(context.Context) (mergestate.Hold, error)
	watch    func(context.Context)
}

func (m *mergeStateReads) Pass(ctx context.Context) time.Time {
	return m.reader.Pass(githubrate.WithCaller(ctx, mergeStateCaller))
}

func (m *mergeStateReads) Run(ctx context.Context) {
	go m.watch(ctx)
	m.reader.Run(githubrate.WithCaller(ctx, mergeStateCaller), m.takeHold)
}

func mergeStateLoop(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase string, counted *githubrate.Counter,
	conditional *githubapp.ConditionalReads) (*mergeStateReads, error) {
	if natsClient == nil {
		return nil, nil
	}
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(ratelimit.New(database.Pool)), githubapp.WithRateCounter(counted),
		githubapp.WithConditionalReads(conditional), githubapp.WithRequestTimeout(mergestate.QueryTimeout))
	if err != nil || github == nil {
		return nil, err
	}
	logger := slog.Default().With(slog.String("loop", "merge-state"))
	bucket := &mergestate.Bound{Client: natsClient, Log: logger}
	writes := &mergestate.Writes{}
	reader := &mergestate.Reader{
		Bucket: func() (mergestate.Bucket, error) {
			if !natsClient.Connected() {
				return nil, errors.New("NATS is not connected, so the merge-state records cannot be read yet")
			}
			return bucket, nil
		},
		GitHub:       appMergeStates{github},
		Installation: appMergeStates{github}.Installation,
		Log:          logger,
		NewResolver:  (&appRepositoryCatalog{client: github}).resolver,
		Wake:         writes.Changed,
	}
	return &mergeStateReads{reader: reader, takeHold: mergeStateHolder(database.Pool, logger), watch: func(ctx context.Context) {
		mergestate.WatchWrites(ctx, natsClient, logger, writes.Wrote)
	}}, nil
}

func mergeStateHolder(pool duty.Holds, logger *slog.Logger) func(context.Context) (mergestate.Hold, error) {
	holder := uuid.New()
	options := duty.HoldOptions{TTL: 45 * time.Second, Renew: 5 * time.Second, Margin: 5 * time.Second, Logger: logger}
	return func(ctx context.Context) (mergestate.Hold, error) {
		hold, err := duty.TryHold(ctx, pool, mergeStateHold, holder, options)
		if hold == nil {
			return nil, err
		}
		return hold, nil
	}
}

type appMergeStates struct{ client *githubapp.Client }

func (g appMergeStates) MergeStates(ctx context.Context, installation int64, pulls []mergestate.PullRequest) (mergestate.Read, error) {
	if err := mergestate.CheckPulls(pulls); err != nil {
		return mergestate.Read{}, err
	}
	owner, repo := pulls[0].Owner, pulls[0].Repo
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return mergestate.Read{}, mergeStateError(err)
	}
	covers, err := g.Installation(ctx, owner, repo)
	if err != nil {
		return mergestate.Read{}, err
	}
	if covers != installation {
		return mergestate.Read{}, fmt.Errorf("installation %d now covers %s/%s, and no longer installation %d", covers, owner, repo, installation)
	}
	query, variables := mergestate.Query(pulls)
	body, status, _, times, err := g.client.GraphQLTimed(ctx, token, query, variables, githubapp.GraphQLBulk)
	read := mergestate.Read{Sent: times.Sent, Took: times.GitHub}
	if err != nil {
		return read, mergeStateError(err)
	}
	if status != http.StatusOK {
		return read, errors.New("the merge-state query answered " + githubapp.StatusText(status, body))
	}
	read.Answers, err = mergestate.ParseAnswer(pulls, body)
	return read, err
}

func (g appMergeStates) Installation(ctx context.Context, owner, repo string) (int64, error) {
	id, err := g.client.RepositoryInstallation(ctx, owner, repo)
	return id, mergeStateError(err)
}

func mergeStateError(err error) error {
	if limited, ok := githubapp.AsRateLimit(err); ok {
		return &mergestate.HeldError{Wait: limited.Wait, Err: err}
	}
	if errors.Is(err, githubapp.ErrNoInstallation) || errors.Is(err, githubapp.ErrInstallationSuspended) {
		return fmt.Errorf("%w: %w", mergestate.ErrNoInstalledRepository, err)
	}
	return err
}

type appRepositoryCatalog struct {
	client      *githubapp.Client
	hasKeptList bool
	dropped     time.Time
}

func (c *appRepositoryCatalog) resolver() mergestate.RepositoryResolver {
	c.hasKeptList = false
	resolve := mergestate.NewRepositoryResolver(c)
	return func(ctx context.Context, p mergestate.PullRequest) ([]mergestate.PullRequest, error) {
		matches, err := resolve(ctx, p)
		if !errors.Is(err, mergestate.ErrNoInstalledRepository) || !c.hasKeptList || time.Since(c.dropped) < repositoryListsDropWait {
			return matches, err
		}
		c.client.ForgetInstallationLists()
		c.hasKeptList, c.dropped = false, time.Now()
		resolve = mergestate.NewRepositoryResolver(c)
		return resolve(ctx, p)
	}
}

func readList[T any](ctx context.Context, c *appRepositoryCatalog, list func(context.Context) (T, error)) (T, error) {
	var asked atomic.Bool
	answer, err := list(githubapp.WithRequestObserver(ctx, func(githubapp.RequestAnswer) { asked.Store(true) }))
	if err == nil && !asked.Load() {
		c.hasKeptList = true
	}
	return answer, err
}

func (c *appRepositoryCatalog) ReadInstallations(ctx context.Context) ([]mergestate.Installation, error) {
	installations, err := readList(ctx, c, c.client.ListInstallations)
	if err != nil {
		return nil, err
	}
	read := make([]mergestate.Installation, len(installations))
	for i, installation := range installations {
		read[i] = mergestate.Installation{ID: installation.ID, AccountLogin: installation.AccountLogin}
	}
	return read, nil
}

func (c *appRepositoryCatalog) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	return readList(ctx, c, func(ctx context.Context) ([]string, error) {
		return c.client.ListInstallationRepositoriesByID(ctx, id)
	})
}
