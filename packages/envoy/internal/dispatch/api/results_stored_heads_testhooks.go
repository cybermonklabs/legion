//go:build testhooks

package api

import "context"

// storedHeadsReadContext is the context the results read reads the stored pull request heads of
// sha in repo under (comparisonReader.headStoredAt): the one a test's serverHooks.storedHeadsRead
// gives for it, so a test can make that read fail, and ctx where no test set one.
func (s *server) storedHeadsReadContext(ctx context.Context, repo, sha string) context.Context {
	if read := s.hooks.storedHeadsRead; read != nil {
		return read(ctx, repo, sha)
	}
	return ctx
}
