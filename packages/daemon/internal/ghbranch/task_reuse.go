package ghbranch

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var ErrTaskComparisonIncomplete = errors.New("GitHub did not return a complete task ref comparison")

func TaskMergedHeads(issue record.Issue, pulls []githubrest.PullRequest) []string {
	var heads []string
	if head := issue.NextChangeStart.Head; head != "" {
		heads = append(heads, head)
	}
	for _, pull := range pulls {
		if pull.State == "closed" && pull.IsMerged() && pull.Base.Ref == issue.DefaultBranch && pull.Head.SHA != "" {
			heads = append(heads, pull.Head.SHA)
		}
	}
	return heads
}

// Merge messages are not provenance: a manual repair can use the same message and parents.
func UnkeptTaskCommits(ctx context.Context, github githubrest.Client, joins map[string]record.TaskRefMerge, joinRef, start, tip string, needs []string) ([]string, error) {
	if tip == start {
		return nil, nil
	}
	extras, complete, err := github.CompareCommits(ctx, start, tip)
	if err != nil {
		return nil, fmt.Errorf("read commits at %s not kept by %s: %w", tip, start, err)
	}
	if !complete {
		return nil, ErrTaskComparisonIncomplete
	}
	if len(extras) == 0 {
		return nil, nil
	}
	pending := make(map[string]bool, len(extras))
	var oldNeeds []string
	firstJoinSeen := false
	for _, commit := range extras {
		if !commitid.Valid(commit.SHA) {
			return nil, ErrTaskComparisonIncomplete
		}
		merge, recorded := joins[commit.SHA]
		if !recorded {
			pending[commit.SHA] = false
			continue
		}
		if len(commit.Parents) < 2 {
			return nil, ErrTaskComparisonIncomplete
		}
		if !firstJoinSeen && merge.Branch == joinRef {
			firstJoinSeen = true
			// An earlier merge may be outside the comparison, so this parent must be a recorded need.
			if first := commit.Parents[0].SHA; first != "" && first == merge.FirstNeedHead {
				oldNeeds = append(oldNeeds, first)
			}
		}
		if merge.JoinsNeed {
			// The second parent of a merge of the whole join ref can contain a repair.
			for _, parent := range commit.Parents[1:] {
				if !commitid.Valid(parent.SHA) {
					return nil, ErrTaskComparisonIncomplete
				}
				oldNeeds = append(oldNeeds, parent.SHA)
			}
		}
	}
	if len(pending) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(needs)+len(oldNeeds)+1)
	seen[start] = struct{}{}
	for _, heads := range [][]string{needs, oldNeeds} {
		for _, head := range heads {
			if _, ok := seen[head]; ok {
				continue
			}
			if head == tip {
				return nil, nil
			}
			seen[head] = struct{}{}
			ahead, complete, err := github.CompareCommits(ctx, head, tip)
			if err != nil {
				return nil, fmt.Errorf("read commits at %s not held by need %s: %w", tip, head, err)
			}
			if !complete {
				return nil, ErrTaskComparisonIncomplete
			}
			// A commit in tip but not in head...tip is already held by head.
			for _, commit := range ahead {
				if !commitid.Valid(commit.SHA) {
					return nil, ErrTaskComparisonIncomplete
				}
				if _, ok := pending[commit.SHA]; ok {
					pending[commit.SHA] = true
				}
			}
			for sha, notHeld := range pending {
				if notHeld {
					pending[sha] = false
				} else {
					delete(pending, sha)
				}
			}
			if len(pending) == 0 {
				return nil, nil
			}
		}
	}
	unkept := make([]string, 0, len(pending))
	for _, commit := range extras {
		if _, ok := pending[commit.SHA]; ok {
			unkept = append(unkept, commit.SHA)
		}
	}
	return unkept, nil
}

func TaskStartHead(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue record.Issue, branch, base string) (string, error) {
	if branch == claim.IssueBranch(issue.Key) && base == issue.DefaultBranch {
		if from := record.IssueBranchOf(issue).From; from != nil && from.Base != "" && from.Base != base {
			head, err := Head(ctx, github, repo, from.Base)
			if !NoBranch(err) {
				return head, err
			}
		}
	}
	return Head(ctx, github, repo, base)
}
