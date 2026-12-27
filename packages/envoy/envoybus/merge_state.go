package envoybus

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/mergestate"
)

const MergeStatePassInterval time.Duration = mergestate.PassInterval

// MergeStateInstallation identifies an installation read fresh for one merge-state pass.
type MergeStateInstallation struct {
	ID           int64
	AccountLogin string
}

// MergeStateAnswer is GitHub's state for one validated pull request.
type MergeStateAnswer struct {
	Owner     string
	Repo      string
	Number    string
	State     string
	Head      string
	Base      string
	Mergeable string
}

// MergeStateCallbacks keeps GitHub credentials and attribution with the calling application.
type MergeStateCallbacks struct {
	Query         func(context.Context, string, string, string) ([]byte, error)
	Installations func(context.Context) ([]MergeStateInstallation, error)
	Repositories  func(context.Context, int64) ([]string, error)
}

// MergeStateReader reads and updates the existing merge-state records on its publisher's connection.
type MergeStateReader struct{ reader *mergestate.Reader }

// MergeStateReader builds a scheduled reader without opening a second hub connection.
func (p *Publisher) MergeStateReader(log *slog.Logger, callbacks MergeStateCallbacks) *MergeStateReader {
	bound := &mergestate.Bound{Client: p.client, Log: log}
	reader := &mergestate.Reader{
		Bucket: func() (mergestate.Bucket, error) {
			if !p.client.Connected() {
				return nil, errors.New("NATS is not connected, so the merge-state records cannot be read yet")
			}
			return bound, nil
		},
		GitHub: mergeStateQueries{query: callbacks.Query}, Log: log,
		NewResolver: func() mergestate.RepositoryResolver {
			return mergestate.NewRepositoryResolver(mergeStateCatalog{callbacks: callbacks})
		},
	}
	return &MergeStateReader{reader: reader}
}

// Pass reads the due pull requests and returns the existing reader's next scheduled time.
func (r *MergeStateReader) Pass(ctx context.Context) time.Time { return r.reader.Pass(ctx) }

// ReadMergeStates validates every number before invoking query, then decodes its GitHub response.
func ReadMergeStates(ctx context.Context, owner, repo string, numbers []string, query func(context.Context, string, string, string) ([]byte, error)) (map[string]MergeStateAnswer, error) {
	answers, err := (mergeStateQueries{query: query}).MergeStates(ctx, owner, repo, numbers)
	if err != nil {
		return nil, err
	}
	result := make(map[string]MergeStateAnswer, len(answers))
	for number, answer := range answers {
		result[number] = MergeStateAnswer{Owner: answer.Owner, Repo: answer.Repo, Number: answer.Number, State: answer.State, Head: answer.Head, Base: answer.Base, Mergeable: answer.Mergeable}
	}
	return result, nil
}

type mergeStateQueries struct {
	query func(context.Context, string, string, string) ([]byte, error)
}

func (g mergeStateQueries) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]mergestate.Answer, error) {
	if err := mergestate.CheckNumbers(numbers); err != nil {
		return nil, err
	}
	body, err := g.query(ctx, owner, repo, mergestate.Query(numbers))
	if err != nil {
		return nil, err
	}
	return mergestate.ParseAnswer(owner, repo, numbers, body)
}

type mergeStateCatalog struct{ callbacks MergeStateCallbacks }

func (c mergeStateCatalog) ReadInstallations(ctx context.Context) ([]mergestate.Installation, error) {
	installations, err := c.callbacks.Installations(ctx)
	if err != nil {
		return nil, err
	}
	read := make([]mergestate.Installation, len(installations))
	for i, installation := range installations {
		read[i] = mergestate.Installation{ID: installation.ID, AccountLogin: installation.AccountLogin}
	}
	return read, nil
}
func (c mergeStateCatalog) ReadInstallationRepositoriesByID(ctx context.Context, id int64) ([]string, error) {
	return c.callbacks.Repositories(ctx, id)
}
