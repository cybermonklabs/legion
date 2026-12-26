package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type TreeClaim struct {
	Token         claim.Token
	Issue         string
	StepAt        time.Time
	TurnStartedAt time.Time
}

var restingStates = []supervise.ClaimState{supervise.StateIdle, supervise.StateQueued, supervise.StateFailed}

func TreeClaimsOf(claims []supervise.Claim) []TreeClaim {
	read := make([]TreeClaim, 0, len(claims))
	for _, c := range claims {
		read = append(read, TreeClaim{
			Token:         c.Token,
			Issue:         c.Issue,
			StepAt:        c.Step.At,
			TurnStartedAt: c.Step.TurnStartedAt,
		})
	}
	return read
}

type TreeQuiet struct {
	MovedAt time.Time
	Quiet   time.Duration
}

func TreeMember(issue Issue) bool {
	return claim.IsTreeRoot(issue.Key, issue.Tree) || InWorkflow(issue)
}

func QuietTrees(issues []Issue, claims []TreeClaim, now time.Time) map[string]TreeQuiet {
	trees := make(map[string]TreeQuiet, len(issues))
	member := make(map[string]string, len(issues))
	for _, issue := range issues {
		if !TreeMember(issue) {
			continue
		}
		member[issue.Key] = issue.Tree
		measure := trees[issue.Tree]
		if issue.MovedAt.After(measure.MovedAt) {
			measure.MovedAt = issue.MovedAt
		}
		trees[issue.Tree] = measure
	}
	for _, held := range claims {
		tree, stands := member[held.Issue]
		if !stands {
			continue
		}
		measure := trees[tree]
		if held.StepAt.After(measure.MovedAt) {
			measure.MovedAt = held.StepAt
		}
		if held.TurnStartedAt.After(measure.MovedAt) {
			measure.MovedAt = held.TurnStartedAt
		}
		trees[tree] = measure
	}
	for tree, measure := range trees {
		measure.Quiet = max(0, now.Sub(measure.MovedAt))
		trees[tree] = measure
	}
	return trees
}
