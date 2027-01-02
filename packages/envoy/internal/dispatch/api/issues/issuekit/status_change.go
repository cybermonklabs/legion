package issuekit

import (
	"context"
	"encoding/json"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const StatusChangeRuleSentence = "Dispatch keeps a parent's status in line with its children's: a closed issue has no open " +
	"issue below it."

type StatusChangeInput struct {
	Status          string                `json:"status" required:"true"`
	IncludeChildren bool                  `json:"include_children,omitempty"`
	UnlinkChildren  bool                  `json:"unlink_children,omitempty"`
	IncludeParent   bool                  `json:"include_parent,omitempty"`
	DryRun          bool                  `json:"dry_run,omitempty"`
	ExternalLinks   *[]model.ExternalLink `json:"external_links,omitempty"`
	Repo            json.RawMessage       `json:"repo,omitempty"`
	Parent          json.RawMessage       `json:"parent,omitempty"`
	ExpectedSeq     *int64                `json:"expected_sequence"`
	Actor           *model.Actor          `json:"actor"`
}

func AnsweredStatusChangeEntry(issue model.Issue, previousLastSeq int) core.StatusChangeEntry {
	return core.StatusChangeEntry{Key: issue.Key, Status: issue.Status, Parent: issue.Parent, PreviousLastSeq: previousLastSeq, Issue: &issue}
}

func ParseStatusChange(input StatusChangeInput) (core.StatusChange, error) {
	status := strings.TrimSpace(input.Status)
	if status == "" {
		return core.StatusChange{}, core.InputErrorf("status", apicode.StatusChangeInput, "status is required")
	}
	if !model.IsIssueStatus(status) {
		return core.StatusChange{}, core.Errorf(apicode.InvalidStatus, "status is not in the Legion lifecycle")
	}
	if input.IncludeChildren && input.UnlinkChildren {
		return core.StatusChange{}, core.Errorf(apicode.StatusChangeInput,
			"include_children and unlink_children cannot both be set: pick what happens to the open issues under the issue")
	}
	edit, err := input.proposedCloseBasis(status)
	if err != nil {
		return core.StatusChange{}, err
	}
	return core.StatusChange{
		Status: status,
		StatusChangeOptions: core.StatusChangeOptions{
			IncludeChildren: input.IncludeChildren,
			UnlinkChildren:  input.UnlinkChildren,
		},
		DryRun:      input.DryRun,
		ExpectedSeq: input.ExpectedSeq,
		CloseEdit:   edit,
	}, nil
}

func ReadStatusChange(ctx context.Context, q core.Queryer, key string, change core.StatusChange) (core.StatusChangeRead, error) {
	read := core.StatusChangeRead{Named: core.RuleIssue{Key: key}}
	if err := q.QueryRow(ctx, `select status, parent_key from issues where key = $1`, key).Scan(&read.Named.Status, &read.Named.Parent); err != nil {
		return core.StatusChangeRead{}, err
	}
	if edit := change.CloseEdit; edit != nil {
		var links []string
		if edit.Links != nil {
			links = *edit.Links
		}
		if err := refuseOtherRepositories(ctx, q, edit.Repo, links, heldByIssue(key)); err != nil {
			return core.StatusChangeRead{}, err
		}
	}
	if change.IncludeChildren || change.UnlinkChildren {
		descendants, err := refs.IssueDescendantRows(ctx, q, key)
		if err != nil {
			return core.StatusChangeRead{}, err
		}
		read.Descendants = descendants
	}
	return read, nil
}
