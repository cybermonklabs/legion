// Package treelocks keeps issue trees from changing while a transaction decides on the wait graph.
// The tree of an issue is the root above it and every issue below that root.
package treelocks

import "context"

// Holder keeps the issue trees that a walk of the wait graph reads from changing. The walk calls
// Hold before it reads the issues, those that it may not find included.
type Holder interface {
	Hold(ctx context.Context, issues []string) error
}
