package daemon

import (
	"context"
	"fmt"

	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (w *workflowRuntime) readOwnerImplementationBase(ctx context.Context, recorded ghrepo.Repository, branch, fallback string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := w.servedClient(ctx, recorded)
	if err != nil {
		return "", err
	}
	head, err := ghbranch.Head(ctx, github, repo, branch)
	if !ghbranch.NoBranch(err) {
		return head, err
	}
	return ghbranch.Head(ctx, github, repo, fallback)
}

func (w *workflowRuntime) compareAttesterHistory(ctx context.Context, recorded ghrepo.Repository, base, head, session string,
	roles []string, ownerRuns []record.OwnerImplementationRange,
) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := w.servedClient(ctx, recorded)
	if err != nil {
		return false, err
	}
	baseHead, err := ghbranch.Head(ctx, github, repo, base)
	if err != nil {
		return false, err
	}
	return anyImplementationCommit(ctx, github, baseHead, head, session, roles, ownerRuns)
}

func anyImplementationCommit(ctx context.Context, github githubrest.Client, base, head, session string,
	roles []string, ownerRuns []record.OwnerImplementationRange,
) (bool, error) {
	var architectCommits map[string]bool
	matched, err := github.AnyComparedCommit(ctx, base, head, func(sha, message string) bool {
		if coreworkflow.AuthoredImplementation(session, roles, message) {
			return true
		}
		// An older owner slot kept its launch role when it did implementation.
		// An architect trailer alone therefore does not identify the work role.
		if len(ownerRuns) != 0 && coreworkflow.AuthoredImplementation(session, []string{"architect"}, message) {
			if architectCommits == nil {
				architectCommits = map[string]bool{}
			}
			architectCommits[sha] = true
		}
		return false
	})
	if err != nil || matched || len(architectCommits) == 0 {
		return matched, err
	}
	for _, run := range ownerRuns {
		if len(run.Bases) == 0 || run.Head == "" {
			continue
		}
		var candidates []string
		matched, err := github.AnyComparedCommit(ctx, run.Bases[0], run.Head, func(sha, _ string) bool {
			if !architectCommits[sha] {
				return false
			}
			if len(run.Bases) == 1 {
				return true
			}
			candidates = append(candidates, sha)
			return false
		})
		if err != nil || matched {
			return matched, err
		}
		for _, candidate := range candidates {
			own, err := outsideOwnerInputs(ctx, github, candidate, run.Bases[1:])
			if err != nil || own {
				return own, err
			}
		}
	}
	return false, nil
}

func outsideOwnerInputs(ctx context.Context, github githubrest.Client, candidate string, inputs []string) (bool, error) {
	for _, input := range inputs {
		if candidate == input {
			return false, nil
		}
		compared, err := github.Compare(ctx, candidate, input)
		if err != nil {
			return false, err
		}
		switch compared.Status {
		case "ahead", "identical":
			return false, nil
		case "diverged", "behind":
		default:
			return false, fmt.Errorf("compare %s with owner input %s: unknown status %q", candidate, input, compared.Status)
		}
	}
	return true, nil
}
