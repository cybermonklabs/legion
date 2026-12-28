//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
//envoyboundary:allow import github.com/sjawhar/envoy/internal/mergestate dispatch://INFRA-7349
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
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
		GitHub:       appMergeStates{github},
		Installation: appMergeStates{github}.Installation,
		Log:          logger,
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(appRepositoryCatalog{github})
		},
	}
	return &duty.WokenLoop{MinGap: mergestate.PassInterval, Pass: func(ctx context.Context) time.Time {
		return reader.Pass(githubrate.WithCaller(ctx, mergeStateCaller))
	}}, nil
}

type appMergeStates struct{ client *githubapp.Client }

func (g appMergeStates) MergeStates(ctx context.Context, pulls []mergestate.PullRequest) (mergestate.Read, error) {
	if err := mergestate.CheckPulls(pulls); err != nil {
		return mergestate.Read{}, err
	}
	token, err := g.client.RepositoryToken(ctx, pulls[0].Owner, pulls[0].Repo)
	if err != nil {
		return mergestate.Read{}, mergeStateError(err)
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
