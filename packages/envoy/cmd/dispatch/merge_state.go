package main

import (
	"context"
	"errors"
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

// mergeStateCaller is the caller kind of the merge-state reader's calls to GitHub
// (githubrate.WithCaller): its installation and repository reads, its token mints and its
// merge-state queries, which the rate reading and the github_rate messages count under it.
const mergeStateCaller = "merge_state"

// mergeStateLoop builds the loop of Dispatch's half of the merge-state path (internal/mergestate):
// the read of GitHub's `mergeable` for each pull request whose record in the merge-state bucket
// owes one, as the App whose key Dispatch holds, under the GitHub rate limits every process shares
// and on counted, the process's one count of its calls to GitHub, under mergeStateCaller. Its
// client keeps its answers in conditional, the process's one store of conditional reads
// (githubapp.ConditionalReads), since it lists the App's installations and their repositories
// afresh for each discovery pass; nil gives the client a store of its own. It returns nil when it
// cannot run: no NATS to read the records from, or no App private key. A pass while NATS is not
// connected reads nothing and says so; mergestate.Bound opens the bucket again on each new
// connection, so a bus that is down at boot does not stop the boot. The reads need no lease: each
// record is claimed for its read (mergestate.Record.Take), so two processes never read one pull
// request at once.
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
		GitHub: appMergeStates{github},
		Log:    logger,
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(appRepositoryCatalog{github})
		},
	}
	return &duty.WokenLoop{MinGap: mergestate.PassInterval, Pass: func(ctx context.Context) time.Time {
		return reader.Pass(githubrate.WithCaller(ctx, mergeStateCaller))
	}}, nil
}

// appMergeStates reads the merge state of up to mergestate.QueryChunk pull requests of one
// repository in one GraphQL query, as the App's installation of that repository.
type appMergeStates struct{ client *githubapp.Client }

func (g appMergeStates) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	if err := mergestate.CheckNumbers(numbers); err != nil {
		return nil, err
	}
	token, err := g.client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return nil, err
	}
	body, status, _, err := g.client.GraphQL(ctx, token, mergestate.Query(numbers), map[string]any{"owner": owner, "name": repo})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, errors.New("the merge-state query for " + owner + "/" + repo + " answered " + githubapp.StatusText(status, body))
	}
	return mergestate.ParseAnswer(owner, repo, numbers, body)
}

// appRepositoryCatalog reads the App's installations and their repositories fresh, for a
// discovery pass (mergestate.NewRepositoryResolver).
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
