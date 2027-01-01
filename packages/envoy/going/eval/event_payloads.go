package eval

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func issueCreatedPayload(ctx context.Context, tx pgx.Tx, key string, created func(*model.Issue)) (model.IssueEventPayload, error) {
	issue, err := seededIssue(ctx, tx, key)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	created(&issue)
	changes, err := issuekit.IssueEdgeChanges(ctx, tx, issuekit.UnsetIssue, issue, false)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	return issuekit.NewIssueEventPayload(ctx, tx, issue, changes, issuekit.IssueChangedFields(issuekit.UnsetIssue, issue))
}

func issueUpdatedPayload(ctx context.Context, tx pgx.Tx, key string, before, after func(*model.Issue)) (model.IssueEventPayload, error) {
	from, err := seededIssue(ctx, tx, key)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	to := from
	to.Labels, to.BlockedBy = slices.Clone(from.Labels), slices.Clone(from.BlockedBy)
	before(&from)
	after(&to)
	changed := issuekit.IssueChangedFields(from, to)
	changes, err := issuekit.IssueEdgeChanges(ctx, tx, from, to, slices.Contains(changed, "title"))
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	return issuekit.NewIssueEventPayload(ctx, tx, to, changes, changed)
}

func issueClaimedPayload(ctx context.Context, tx pgx.Tx, key string, claimed func(*model.Issue)) (model.IssueClaimEventPayload, error) {
	issue, err := seededIssue(ctx, tx, key)
	if err != nil {
		return model.IssueClaimEventPayload{}, err
	}
	ancestors, err := issuekit.IssueAncestors(ctx, tx, issue)
	if err != nil {
		return model.IssueClaimEventPayload{}, err
	}
	claimed(&issue)
	if issue.Claim == nil {
		return model.IssueClaimEventPayload{}, fmt.Errorf("issue %s holds no claim", key)
	}
	return model.IssueClaimed.Payload(issuekit.ClaimEvent(model.IssueClaimed, key, issue.Claim.Actor, issue, nil, "claimed", ancestors))
}

func seededIssue(ctx context.Context, tx pgx.Tx, key string) (model.Issue, error) {
	issue, _, err := issuekit.LoadIssueForm(ctx, tx, key, issuekit.IssueRowForm{Progress: true, Eligibility: true})
	return issue, err
}

func artifactCreatedPayload(ctx context.Context, tx pgx.Tx, id string, changes model.ReferenceChanges) (model.ArtifactCreatedEventPayload, error) {
	artifact, err := core.LoadArtifactRowByID(ctx, tx, id)
	if err != nil {
		return model.ArtifactCreatedEventPayload{}, err
	}
	if err := core.LoadArtifactDetails(ctx, tx, []*model.Artifact{&artifact}); err != nil {
		return model.ArtifactCreatedEventPayload{}, err
	}
	return docs.ArtifactCreatedEventPayload(artifact, changes), nil
}
