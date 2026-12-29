//envoyboundary:allow import github.com/cybermonklabs/legion/packages/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow import github.com/cybermonklabs/legion/packages/envoy/internal/mergestate dispatch://INFRA-7349
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/mergestate"
)

const (
	mergeStateCaller = "merge_state"
	mergeStateHold   = "merge-state-reader"
)

type mergeStateReads struct {
	reader   *mergestate.Reader
	takeHold func(context.Context) (mergestate.Hold, error)
}

func (m *mergeStateReads) Pass(ctx context.Context) time.Time {
	return m.reader.Pass(githubrate.WithCaller(ctx, mergeStateCaller))
}

func (m *mergeStateReads) Run(ctx context.Context) {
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
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(appRepositoryCatalog{github})
		},
	}
	return &mergeStateReads{reader: reader, takeHold: mergeStateHolder(database.Pool, logger)}, nil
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

type appRepositoryCatalog struct{ client *githubapp.Client }

func (c appRepositoryCatalog) ReadInstallations(ctx context.Context) ([]mergestate.Installation, error) {
	installations, err := c.client.ReadInstallations(ctx)
	if err != nil {
		return nil, err
	}
	read := make([]mergestate.Installation, len(installations))
	for i, installation := range installations {
		read[i] = mergestate.Installation{ID: installation.ID, AccountLogin: installation.AccountLogin}
	}
	return read, nil
}

func (c appRepositoryCatalog) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	return c.client.ReadInstallationRepositoriesByID(ctx, id)
}
