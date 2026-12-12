// Package record holds the planted second writer of pull_requests.state.
package record

type querier interface {
	Exec(any, string, ...any) (any, error)
}

// Postgres is the record's store.
type Postgres struct{}

// SetPullRequestState writes a pull request's state outside PutPullRequest's upsert.
func (Postgres) SetPullRequestState(ctx any, tx querier, repo string, number int, state string) error {
	_, err := tx.Exec(ctx, `update pull_requests set state = $3 where lower(repo) = lower($1) and number = $2`, repo, number, state)
	return err
}
