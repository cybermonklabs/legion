package issues

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SeedIssueCreatedPayload(ctx context.Context, tx pgx.Tx, key string, created func(*model.Issue)) (model.IssueEventPayload, error) {
	issue, err := seededIssue(ctx, tx, key)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	created(&issue)
	changes, err := core.IssueEdgeChanges(ctx, tx, core.UnsetIssue, issue, false)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	return core.NewIssueEventPayload(ctx, tx, issue, changes, core.IssueChangedFields(core.UnsetIssue, issue))
}

func SeedIssueUpdatedPayload(ctx context.Context, tx pgx.Tx, key string, before, after func(*model.Issue)) (model.IssueEventPayload, error) {
	from, err := seededIssue(ctx, tx, key)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	to := from
	to.Labels, to.BlockedBy = slices.Clone(from.Labels), slices.Clone(from.BlockedBy)
	before(&from)
	after(&to)
	changed := core.IssueChangedFields(from, to)
	changes, err := core.IssueEdgeChanges(ctx, tx, from, to, slices.Contains(changed, "title"))
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	return core.NewIssueEventPayload(ctx, tx, to, changes, changed)
}

func SeedIssueClaimedPayload(ctx context.Context, tx pgx.Tx, key string, claimed func(*model.Issue)) (model.IssueClaimEventPayload, error) {
	issue, err := seededIssue(ctx, tx, key)
	if err != nil {
		return model.IssueClaimEventPayload{}, err
	}
	ancestors, err := core.IssueAncestors(ctx, tx, issue)
	if err != nil {
		return model.IssueClaimEventPayload{}, err
	}
	claimed(&issue)
	if issue.Claim == nil {
		return model.IssueClaimEventPayload{}, fmt.Errorf("issue %s holds no claim", key)
	}
	return model.IssueClaimed.Payload(core.ClaimEvent(model.IssueClaimed, key, issue.Claim.Actor, issue, nil, "claimed", ancestors))
}

func seededIssue(ctx context.Context, tx pgx.Tx, key string) (model.Issue, error) {
	issue, _, err := core.LoadIssueForm(ctx, tx, key, core.IssueRowForm{Progress: true, Eligibility: true})
	return issue, err
}
