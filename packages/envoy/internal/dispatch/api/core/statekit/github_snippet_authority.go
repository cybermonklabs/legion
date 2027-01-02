package statekit

import (
	"context"
	"encoding/json"
	"errors"

	"time"

	"github.com/sjawhar/envoy/clock"

	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func GitHubReaderReadKey(key dispatchgithub.ReaderKey) string {
	encoded, _ := json.Marshal(key)
	return dispatchgithub.CacheKey(string(encoded))
}

func (c *GitHubSnippetFiles) WaitForClaim(ctx context.Context, key string) error {
	c.Hooks.beforeClaimWait(key)
	return clock.Real().Sleep(ctx, 25*time.Millisecond)
}

func GitHubSnippetPublication(claim dispatchgithub.ReadClaim, generation int64, reader dispatchgithub.Reader, as githubapp.Credential, repo githubapp.Repository, err error) dispatchgithub.Publication {
	result := dispatchgithub.Publication{Generation: generation, RepositoryID: repo.ID}
	if repo.ID > 0 {
		visibility, _ := dispatchgithub.ParseVisibility(repo.Visibility)
		result.Decision = &dispatchgithub.Decision{Visibility: visibility, DecidedAt: claim.StartedAt, Generation: generation}
		if as.GitHubUserID() != 0 && reader.Linked && (visibility == dispatchgithub.Private || visibility == dispatchgithub.Internal) {
			result.Reader = &reader.Key
			result.Proof = &dispatchgithub.Proof{Granted: true, MadeAt: claim.StartedAt}
		}
	} else if errors.Is(err, githubapp.ErrNoRepositoryID) {
		result.Decision = &dispatchgithub.Decision{DecidedAt: claim.StartedAt, Generation: generation}
	} else if as.GitHubUserID() != 0 && reader.Linked && errors.Is(err, githubapp.ErrRepositoryUnreadable) {
		result.Reader = &reader.Key
		result.Proof = &dispatchgithub.Proof{MadeAt: claim.StartedAt}
	}
	return result
}
