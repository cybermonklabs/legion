// Package store stands for internal/dispatch/store: a Queryer is what a read issues its
// statements on.
package store

import "context"

// Queryer is what a read issues its statements on.
type Queryer interface {
	Query(ctx context.Context, sql string) error
}
