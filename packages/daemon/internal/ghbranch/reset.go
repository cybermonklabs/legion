package ghbranch

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

type Outcome string

const (
	Moved  Outcome = "moved"
	Made   Outcome = "made"
	Stands Outcome = "stands"
	Left   Outcome = "left"
)

type Result struct {
	Outcome Outcome
	Base    string
	Head    string
	Tip     string
}

func Reset(ctx context.Context, github, graphql githubrest.Client, repo ghrepo.Repository, branch, base, fallback, mergedHead string, rules *leakguard.RuleSet) (_ Result, err error) {
	defer func() { err = withRefusal(err) }()
	ref := "refs/heads/" + branch
	if rules != nil {
		if err := rules.Check(ctx, "the write", leakguard.RefRecord(ref)); err != nil {
			return Result{}, fmt.Errorf("reset a branch of %s: %w", repo, err)
		}
	}
	result := Result{Base: base}
	head, found, err := refCommit(ctx, github, repo, base)
	if err != nil {
		return Result{}, err
	}
	if !found && fallback != "" && fallback != base {
		result.Base = fallback
		if head, found, err = refCommit(ctx, github, repo, fallback); err != nil {
			return Result{}, err
		}
	}
	if !found {
		if _, err := Read(ctx, github, repo); err != nil {
			return Result{}, err
		}
		return Result{}, fmt.Errorf("read refs/heads/%s of %s: %w", result.Base, repo, errNoBase)
	}
	result.Head = head

	tip, found, err := refCommit(ctx, github, repo, branch)
	if err != nil {
		return Result{}, err
	}
	if !found {
		made := github.Post(ctx, "/git/refs", map[string]string{"ref": ref, "sha": head}, nil)
		if made == nil {
			result.Outcome = Made
			return result, nil
		}
		var answer *githubrest.Answer
		if !errors.As(made, &answer) || answer.Status != http.StatusUnprocessableEntity || !alreadyExists(answer.Body) {
			return Result{}, fmt.Errorf("create %s on %s at %s: %w", ref, repo, head, made)
		}
		if tip, found, err = refCommit(ctx, github, repo, branch); err != nil {
			return Result{}, err
		}
		if !found {
			return Result{}, fmt.Errorf("create %s on %s at %s: GitHub answered that it exists, and the branch is gone", ref, repo, head)
		}
	}
	if tip != head && tip != mergedHead {
		held, err := Holds(ctx, github, repo, tip, head)
		if err != nil {
			return Result{}, err
		}
		merged := false
		if !held && mergedHead != "" {
			if merged, err = Holds(ctx, github, repo, mergedHead, tip); err != nil {
				return Result{}, err
			}
		}
		if !merged {
			result.Tip, result.Outcome = tip, Left
			if held {
				result.Outcome = Stands
			}
			return result, nil
		}
	}
	if tip != head {
		moved, now, err := moveFrom(ctx, github, graphql, repo, branch, tip, head)
		if err != nil {
			return Result{}, err
		}
		if moved {
			result.Tip, result.Outcome = tip, Moved
			return result, nil
		}
		tip = now
	}
	result.Tip = tip
	if tip == head {
		result.Outcome = Stands
		return result, nil
	}
	held, err := Holds(ctx, github, repo, tip, head)
	if err != nil {
		return Result{}, err
	}
	result.Outcome = Left
	if held {
		result.Outcome = Stands
	}
	return result, nil
}

const updateRefsMutation = `mutation($repositoryId: ID!, $name: GitRefname!, $beforeOid: GitObjectID!, $afterOid: GitObjectID!, $force: Boolean!) {
  updateRefs(input: {repositoryId: $repositoryId, refUpdates: [{name: $name, beforeOid: $beforeOid, afterOid: $afterOid, force: $force}]}) { clientMutationId }
}`

func moveFrom(ctx context.Context, github, graphql githubrest.Client, repo ghrepo.Repository, branch, from, to string) (bool, string, error) {
	ref := "refs/heads/" + branch
	var repository struct {
		NodeID string `json:"node_id"`
	}
	if err := github.Get(ctx, "", &repository); err != nil {
		return false, "", fmt.Errorf("read the node id of %s: %w", repo, err)
	}
	if repository.NodeID == "" {
		return false, "", fmt.Errorf("read the node id of %s: %w", repo, errNoNodeID)
	}
	var moved struct {
		UpdateRefs *struct{} `json:"updateRefs"`
	}
	err := graphql.GraphQL(ctx, updateRefsMutation, map[string]any{
		"repositoryId": repository.NodeID, "name": ref, "beforeOid": from, "afterOid": to, "force": true,
	}, &moved)
	var refused githubrest.GraphQLErrors
	wasRefused := errors.As(err, &refused)
	if !wasRefused {
		if err != nil {
			return false, "", fmt.Errorf("move %s on %s from %s to %s: %w", ref, repo, from, to, mutationFailure{err})
		}
		if moved.UpdateRefs != nil {
			return true, "", nil
		}
	}
	now, found, readErr := refCommit(ctx, github, repo, branch)
	if readErr != nil {
		return false, "", readErr
	}
	if !wasRefused {
		switch {
		case found && now == to:
			return true, "", nil
		case !found:
			return false, "", fmt.Errorf("move %s on %s from %s to %s: GitHub answered with no update, and the branch is gone",
				ref, repo, from, to)
		case now == from:
			return false, "", fmt.Errorf("move %s on %s from %s to %s: GitHub answered with no update, and the branch still points at %s",
				ref, repo, from, to, from)
		}
		return false, now, nil
	}
	if !found || now == from {
		return false, "", fmt.Errorf("move %s on %s from %s to %s: %w", ref, repo, from, to, mutationFailure{err})
	}
	return false, now, nil
}

func refCommit(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string) (string, bool, error) {
	var read struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	err := github.Get(ctx, "/git/ref/heads/"+githubrest.RefPath(branch), &read)
	var answer *githubrest.Answer
	if errors.As(err, &answer) && answer.Status == http.StatusNotFound && !answer.RateLimited {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read refs/heads/%s of %s: %w", branch, repo, err)
	}
	if read.Object.SHA == "" {
		return "", false, fmt.Errorf("read refs/heads/%s of %s: %w", branch, repo, errNoCommit)
	}
	return read.Object.SHA, true, nil
}

func Holds(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, tip, head string) (bool, error) {
	var compared struct {
		Status string `json:"status"`
	}
	if err := github.Get(ctx, "/compare/"+head+"..."+tip+"?per_page=1", &compared); err != nil {
		return false, fmt.Errorf("compare %s with %s on %s: %w", tip, head, repo, err)
	}
	switch compared.Status {
	case "ahead", "identical":
		return true, nil
	case "behind", "diverged":
		return false, nil
	}
	return false, fmt.Errorf("compare %s with %s on %s: %w %q", tip, head, repo, errCompareStatus, compared.Status)
}
