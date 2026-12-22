package ghbranch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// Outcome is what Reset did with an issue's branch.
type Outcome string

const (
	// Moved is a branch that stood at the merged head, or at a commit the merged head holds, and now
	// stands at the base's head.
	Moved Outcome = "moved"
	// Made is a branch GitHub did not have, now created at the base's head.
	Made Outcome = "made"
	// Stands is a branch that already stood at the base's head, or at a commit that holds it:
	// nothing was written.
	Stands Outcome = "stands"
	// Left is a branch whose tip is neither the merged head, nor a commit the merged head holds, nor
	// a commit that holds the base's head: it holds commits after the merge, or someone moved it.
	// Nothing was written, and the caller tells whoever must merge the base forward.
	Left Outcome = "left"
)

// Result is what Reset found and did: its Outcome, the base it read (Base: the base asked for, or
// the fallback where GitHub no longer has that one), the base's head commit (Head), and the
// branch's tip as Reset read it (Tip, empty where GitHub had no such branch).
type Result struct {
	Outcome Outcome
	Base    string
	Head    string
	Tip     string
}

// Reset moves branch on repo, whose REST API github calls, to the head of base, for the next
// change of its issue: base is the branch the merge that change starts from went into (the newest
// merge of the run in the issue's own repository), and mergedHead is the final head of that
// merge's pull request. It reads the branch's ref, and moves it only where its tip is
// mergedHead, or a commit mergedHead holds (GitHub's compare of the two answers `ahead`): the head
// of another task's branch that the task that merges joined. Either tip holds nothing the merge
// left out. The move is made with force, since a squash merge leaves the base on a commit that does
// not descend from the merged head. A branch GitHub does not have is created at the base's head (Made). A
// branch that already stands at the base's head, or at a commit that holds it (GitHub's compare of
// the two answers `ahead`), is left as it stands (Stands), so a second call for the same change
// writes nothing. Any other tip is left too (Left): it holds commits after the merge, which are
// someone's work. A base GitHub no longer has is replaced by fallback, the repository's recorded
// default branch. An empty mergedHead names no merged work, and moves no branch GitHub has.
//
// The move is GitHub's GraphQL mutation updateRefs through graphql, a client of GitHub's GraphQL
// endpoint with the same token, whose beforeOid makes it conditional on the ref still pointing at
// the tip it read (moveFrom): REST's ref update takes no expected old commit, so a push that landed
// between the read and the write would be lost to the force. A move GitHub refuses because the
// branch moved meanwhile reads the branch again and judges its new tip by the base alone (Left or
// Stands), so a push in that window stays on the branch. A create is no such risk: GitHub refuses
// the create of a ref that exists.
//
// The ref name passes the deployment's private-name rules first, rules, the set the daemon
// compiled at boot, as Create's does (leakguard.RuleSet.Check), and nothing is read or written for
// a name they refuse. Nil rules are a deployment that names no rule file.
//
// An error the same call meets again is a *Refusal naming its kind (refusalKind,
// PermanentRefusal): GitHub's refusal of the mutation, a repository read that names no node id,
// and a base and a fallback GitHub has neither of among them. Every other error may pass on a
// retry and is returned as it was met.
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
		// GitHub answers 404 for a branch it lacks and for a repository the token cannot see, so
		// the repository is read before the base is named missing: a hidden repository is GitHub's
		// not-found, as a create names it, and never no-base, which names a cause that is not one.
		if _, err := Read(ctx, github, repo); err != nil {
			return Result{}, err
		}
		return Result{}, fmt.Errorf("read refs/heads/%s of %s: %w", result.Base, repo, errNoBase)
	}
	result.Head = head

	tip, created, err := startRef(ctx, github, repo, branch, head)
	if err != nil {
		return Result{}, err
	}
	if created {
		result.Outcome = Made
		return result, nil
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
		moved, now, err := moveFrom(ctx, github, graphql, repo, branch, tip, head, false)
		if err != nil {
			return Result{}, err
		}
		if moved {
			result.Tip, result.Outcome = tip, Moved
			return result, nil
		}
		// The branch moved after the read: its new tip is judged below, as any other.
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

type RefStart struct {
	// Head is the immutable start commit, not the branch that supplied it.
	Head string
	// MergedHeads are recorded pull request heads, not the squash commits made on the base.
	MergedHeads []string
	// CanDiscard is an optional proof for the exact tip when neither the start nor a merged head holds it.
	CanDiscard func(ctx context.Context, tip string) (bool, error)
	// BeforeKnown binds the move to the registration read. An empty Before means the ref was absent.
	BeforeKnown bool
	Before      string
	BeforeKept  bool
}

// StartAt advances a retired ref only if the new start or a recorded merged head holds the tip,
// or CanDiscard proves that the extra commits can be replaced.
// BeforeKnown leaves a ref that appeared or changed since registration as found. A ref already at the start needs no move.
func StartAt(ctx context.Context, github, graphql githubrest.Client, repo ghrepo.Repository, branch string, start RefStart, rules *leakguard.RuleSet) (_ Result, err error) {
	defer func() { err = withRefusal(err) }()
	if _, err := refOf(ctx, repo, branch, rules); err != nil {
		return Result{}, err
	}
	head, tip := start.Head, ""
	for {
		if tip == "" {
			var created bool
			tip, created, err = startRef(ctx, github, repo, branch, head)
			if err != nil {
				return Result{}, err
			}
			if created {
				return Result{Head: head, Outcome: Made}, nil
			}
		}
		result := Result{Tip: tip, Head: head, Outcome: Left}
		if tip == head {
			result.Outcome = Stands
			return result, nil
		}
		if start.BeforeKnown && tip != start.Before {
			return result, nil
		}
		if !(start.BeforeKnown && start.BeforeKept && tip == start.Before) {
			kept, err := TaskStartKeeps(ctx, github, repo, head, tip, start.MergedHeads)
			if err != nil {
				return result, err
			}
			if !kept && start.CanDiscard != nil {
				kept, err = start.CanDiscard(ctx, tip)
			}
			if err != nil || !kept {
				return result, err
			}
		}
		moved, now, err := moveFrom(ctx, github, graphql, repo, branch, tip, head, true)
		switch {
		case err != nil:
			return Result{}, err
		case now == head:
			result.Tip, result.Outcome = now, Stands
			return result, nil
		case moved:
			result.Outcome = Moved
			return result, nil
		case start.BeforeKnown && now != "":
			result.Tip = now
			return result, nil
		default:
			tip = now
		}
	}
}

func TaskStartKeeps(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, start, tip string, mergedHeads []string) (bool, error) {
	if tip == start || slices.Contains(mergedHeads, tip) {
		return true, nil
	}
	kept, err := Holds(ctx, github, repo, start, tip)
	for _, merged := range mergedHeads {
		if kept || err != nil {
			break
		}
		kept, err = Holds(ctx, github, repo, merged, tip)
	}
	return kept, err
}

func startRef(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch, head string) (tip string, created bool, err error) {
	tip, found, err := refCommit(ctx, github, repo, branch)
	if err != nil || found {
		return tip, false, err
	}
	ref := "refs/heads/" + branch
	created, err = createRef(ctx, github, repo, ref, head)
	if err != nil || created {
		return "", created, err
	}
	tip, found, err = refCommit(ctx, github, repo, branch)
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, fmt.Errorf("create %s on %s at %s: GitHub answered that it exists, and the branch is gone", ref, repo, head)
	}
	return tip, false, nil
}

// updateRefsMutation is GitHub's GraphQL mutation updateRefs over one ref: its update to afterOid
// is made only while the ref points at beforeOid, and force allows an update that is no
// fast-forward (GitHub's GraphQL reference, the Git category: updateRefs and RefUpdate).
const updateRefsMutation = `mutation($repositoryId: ID!, $name: GitRefname!, $beforeOid: GitObjectID!, $afterOid: GitObjectID!, $force: Boolean!) {
  updateRefs(input: {repositoryId: $repositoryId, refUpdates: [{name: $name, beforeOid: $beforeOid, afterOid: $afterOid, force: $force}]}) { clientMutationId }
}`

// moveFrom moves branch of repo from the commit from to the commit to, with force, only while its
// ref points at from (updateRefs's beforeOid), and answers whether it moved. The mutation names the
// repository by its node id, which the REST API answers beside its name (`node_id`). A failure of
// the mutation itself is a mutationFailure, so its refusal reads as the GraphQL API's. A refusal
// GitHub answers in the mutation's errors reads the branch again: GitHub answers a stale beforeOid
// with an error of no type and a generic message (a 200 with no data, seen when it was tried on a
// scratch branch), so the refusal is judged by the branch rather than by its words. Where the
// branch no longer points at from, it moved after the caller's read, and moveFrom answers false
// and the branch's tip now. Where it still does, or GitHub no longer has it, the refusal is an
// error naming GitHub's words. An answer with no errors and no update (a null updateRefs) moved
// nothing GitHub says it moved, so it is judged by the branch the same way, and a branch that
// points at to is the move: no answer that updated nothing is reported as a move. A rate limit or
// any other failure is an error.
func moveFrom(ctx context.Context, github, graphql githubrest.Client, repo ghrepo.Repository, branch, from, to string, allowMissing bool) (bool, string, error) {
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
	if !found && allowMissing {
		return false, "", nil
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

// refCommit is the commit refs/heads/<branch> of repo names, and whether GitHub has that branch:
// GitHub's 404 for the ref is no such branch, and every other answer other than 2xx is an error
// naming the ref and wrapping GitHub's *githubrest.Answer.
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

// Holds says whether tip holds head: GitHub's compare of head with tip answers `ahead` (tip
// descends from head) or `identical`. One commit to a page keeps the answer small, and its status
// still reads the whole comparison.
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
