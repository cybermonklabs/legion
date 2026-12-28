package daemon

import (
	"context"
	"fmt"
	"iter"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type issuePods interface {
	IssueSandbox(issue string) (name string, present bool)
	runtime.IssuePodReader
	runtime.IssueVolumeReader
}

var _ issuePods = (*sandbox.Runtime)(nil)
var _ runtime.IssuePodRoles = (*sandbox.Runtime)(nil)

func podRepository(ctx context.Context, rt runtime.Runtime, claims iter.Seq[supervise.Claim]) (string, error) {
	var current, awaited supervise.Claim
	for c := range claims {
		switch {
		case c.Locator != nil && (current.Locator == nil || c.Token < current.Token):
			current = c
		case c.Locator == nil && c.AwaitsPod != nil && (awaited.AwaitsPod == nil || c.Token < awaited.Token):
			awaited = c
		}
	}
	if current.Locator == nil {
		if readIssuePod(rt, awaited.Issue, podOf(podLocator(awaited))) != podRead {
			return "", nil
		}
		current = awaited
	}
	repository, err := rt.PodRepository(ctx, runtime.Known{Claim: current.Token, Locator: podLocator(current)})
	if err != nil {
		return "", fmt.Errorf("ask the pod through the claim %s: %w", current.Token, err)
	}
	return repository, nil
}
