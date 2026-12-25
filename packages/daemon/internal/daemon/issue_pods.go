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
	var pod supervise.Claim
	found := false
	for c := range claims {
		if c.Locator != nil && (!found || c.Token < pod.Token) {
			pod, found = c, true
		}
	}
	if !found {
		return "", nil
	}
	repository, err := rt.PodRepository(ctx, runtime.Known{Claim: pod.Token, Locator: pod.Locator})
	if err != nil {
		return "", fmt.Errorf("ask the pod through the claim %s: %w", pod.Token, err)
	}
	return repository, nil
}
