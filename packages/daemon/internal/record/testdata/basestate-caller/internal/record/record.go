// Package record holds the store whose PutPullRequest the planted caller calls.
package record

// PullRequest is a pull request's record.
type PullRequest struct {
	Repo   string
	Number int
	State  string
}

// Postgres is the record's store.
type Postgres struct{}

// PutPullRequest writes a pull request's record; the fixture sends no statement.
func (Postgres) PutPullRequest(ctx, tx any, pr PullRequest) error { return nil }
