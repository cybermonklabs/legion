// Package workflow holds the planted fourth caller of PutPullRequest.
package workflow

import "example.test/basestate/internal/record"

// Engine is the workflow's engine.
type Engine struct {
	store record.Postgres
}

// CloseFromRead writes a pull request closed outside the engine's one write path.
func (e *Engine) CloseFromRead(ctx, tx any) error {
	return e.closeFromRead(ctx, tx)
}

func (e *Engine) closeFromRead(ctx, tx any) error {
	return e.store.PutPullRequest(ctx, tx, record.PullRequest{Repo: "acme/widgets", Number: 7, State: "closed"})
}
