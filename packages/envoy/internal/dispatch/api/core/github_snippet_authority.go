package core

import (
	"context"
	"encoding/json"
	"errors"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubauthority"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func GitHubReaderReadKey(key githubauthority.ReaderKey) string {
	encoded, _ := json.Marshal(key)
	return store.GitHubCacheKey(string(encoded))
}

func (c *GitHubSnippetFiles) WaitForClaim(ctx context.Context, key string) error {
	if c.lost != nil {
		c.lost(key)
	}
	return clock.Real().Sleep(ctx, 25*time.Millisecond)
}

func GitHubSnippetPublication(claim store.GitHubReadClaim, generation int64, reader githubauthority.Reader, as githubapp.Credential, repo githubapp.Repository, err error) store.GitHubPublication {
	result := store.GitHubPublication{Generation: generation, RepositoryID: repo.ID}
	if repo.ID > 0 {
		visibility, _ := githubauthority.ParseVisibility(repo.Visibility)
		result.Decision = &githubauthority.Decision{Visibility: visibility, DecidedAt: claim.StartedAt, Generation: generation}
		if as.GitHubUserID() != 0 && reader.Linked && (visibility == githubauthority.Private || visibility == githubauthority.Internal) {
			result.Reader = &reader.Key
			result.Proof = &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt}
		}
	} else if as.GitHubUserID() != 0 && reader.Linked && errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		result.Reader = &reader.Key
		result.Proof = &githubauthority.Proof{MadeAt: claim.StartedAt}
	}
	return result
}
