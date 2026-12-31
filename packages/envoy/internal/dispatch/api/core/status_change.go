package core

import (
	"cmp"
	"context"
	"encoding/json"

	"fmt"

	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	OptionIncludeChildren = "include_children"
	OptionUnlinkChildren  = "unlink_children"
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

type StatusChangeAnswer struct {
	Issue   model.Issue         `json:"issue"`
	Changed []StatusChangeEntry `json:"changed"`
}

type IssueStateAnswer struct {
	StatusChangeAnswer
	ReasonMessageID string                    `json:"reason_message_id,omitempty"`
	Advice          *displaymodel.WriteAdvice `json:"advice,omitempty"`
}

type StatusChangeEntry struct {
	Key             string       `json:"key"`
	Status          string       `json:"status" closedset:"issue_status"`
	Parent          *string      `json:"parent"`
	PreviousLastSeq int          `json:"previous_last_seq"`
	Issue           *model.Issue `json:"issue,omitempty"`
}

func AnsweredStatusChangeEntry(issue model.Issue, previousLastSeq int) StatusChangeEntry {
	return StatusChangeEntry{Key: issue.Key, Status: issue.Status, Parent: issue.Parent, PreviousLastSeq: previousLastSeq, Issue: &issue}
}

// and its request key's (refuseStatusChangeKey): its code and its message, and the entries of the
type StatusChangeRefusal struct {
	Code    string              `json:"code"`
	Error   string              `json:"error"`
	Changed []StatusChangeEntry `json:"changed"`
}

type StatusChangeConflict struct {
	Code    string                      `json:"code"`
	Error   string                      `json:"error"`
	Issues  []parentStatusConflictIssue `json:"issues"`
	Changed []StatusChangeEntry         `json:"changed"`
}

type StatusChange struct {
	Status string `json:"-" dispatch:"private"`
	statusChangeOptions
	DryRun      bool   `json:"-" dispatch:"private"`
	ExpectedSeq *int64 `json:"-" dispatch:"private"`
	closeEdit   *CloseBasisEdit
}

func ParseStatusChange(input StatusChangeInput) (StatusChange, error) {
	status := strings.TrimSpace(input.Status)
	if status == "" {
		return StatusChange{}, InputErrorf("status", apicode.StatusChangeInput, "status is required")
	}
	if !model.IsIssueStatus(status) {
		return StatusChange{}, Errorf(apicode.InvalidStatus, "status is not in the Legion lifecycle")
	}
	if input.IncludeChildren && input.UnlinkChildren {
		return StatusChange{}, Errorf(apicode.StatusChangeInput,
			"include_children and unlink_children cannot both be set: pick what happens to the open issues under the issue")
	}
	edit, err := input.proposedCloseBasis(status)
	if err != nil {
		return StatusChange{}, err
	}
	return StatusChange{
		Status: status,
		statusChangeOptions: statusChangeOptions{
			includeChildren: input.IncludeChildren,
			unlinkChildren:  input.UnlinkChildren,
		},
		DryRun:      input.DryRun,
		ExpectedSeq: input.ExpectedSeq,
		closeEdit:   edit,
	}, nil
}

type StatusChangeStep struct {
	IssueWriteStep `dispatch:"private"`
	Option         string `json:"-" dispatch:"private"`
	LastSeq        int    `json:"-" dispatch:"private"`
	ProvenSessions bool   `json:"-" dispatch:"private"`
}

type StatusChangeRead struct {
	named       ruleIssue
	descendants []refs.IssueDescendant
}

func ReadStatusChange(ctx context.Context, q Queryer, key string, change StatusChange) (StatusChangeRead, error) {
	read := StatusChangeRead{named: ruleIssue{key: key}}
	if err := q.QueryRow(ctx, `select status, parent_key from issues where key = $1`, key).Scan(&read.named.status, &read.named.parent); err != nil {
		return StatusChangeRead{}, err
	}
	if change.includeChildren || change.unlinkChildren {
		descendants, err := refs.IssueDescendantRows(ctx, q, key)
		if err != nil {
			return StatusChangeRead{}, err
		}
		read.descendants = descendants
	}
	return read, nil
}

func (read StatusChangeRead) Steps(change StatusChange) []StatusChangeStep {
	var steps []StatusChangeStep
	named := read.named.key
	if change.unlinkChildren {
		for _, child := range read.descendants {
			if child.Depth != 1 || StatusGroup(child.Status) == GroupDone {
				continue
			}
			steps = append(steps, StatusChangeStep{Option: OptionUnlinkChildren, IssueWriteStep: IssueWriteStep{
				Key: child.Key, StatusBefore: child.Status, ParentBefore: &named, Reparent: true,
			}})
		}
	}
	var moved []StatusChangeStep
	if change.includeChildren {
		for _, descendant := range read.descendants {
			if StatusGroup(descendant.Status) == GroupDone || StatusGroup(descendant.Status) == StatusGroup(change.Status) {
				continue
			}
			parent := descendant.Parent
			moved = append(moved, StatusChangeStep{Option: OptionIncludeChildren, IssueWriteStep: IssueWriteStep{
				Key: descendant.Key, StatusBefore: descendant.Status, StatusAfter: &change.Status, ParentBefore: &parent,
			}})
		}
	}
	intoWork := StatusGroup(change.Status) == groupInWork
	if !intoWork {
		depths := make(map[string]int, len(read.descendants))
		for _, descendant := range read.descendants {
			depths[descendant.Key] = descendant.Depth
		}
		slices.SortStableFunc(moved, func(a, b StatusChangeStep) int { return cmp.Compare(depths[b.Key], depths[a.Key]) })
		steps = append(steps, moved...)
	}
	steps = append(steps, StatusChangeStep{IssueWriteStep: IssueWriteStep{
		Key: named, StatusBefore: read.named.status, StatusAfter: &change.Status, ParentBefore: read.named.parent,
	}})
	if intoWork {
		steps = append(steps, moved...)
	}
	return steps
}

func (read StatusChangeRead) Walked() []string {
	keys := make([]string, 0, 1+len(read.descendants))
	keys = append(keys, read.named.key)
	for _, descendant := range read.descendants {
		keys = append(keys, descendant.Key)
	}
	return keys
}

func (read StatusChangeRead) LeftOut(hidden func(key string) bool) map[string]bool {
	out := map[string]bool{}
	for _, descendant := range read.descendants {
		if out[descendant.Parent] || hidden(descendant.Key) {
			out[descendant.Key] = true
		}
	}
	return out
}

type StatusChangeMove struct {
	Key    string `json:"key"`
	Option string `json:"option"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
}

func (move StatusChangeMove) Line(named string) string {
	key := IssueBelowForComment(LegionProjectOf(named), move.Key)
	if move.Option == OptionUnlinkChildren {
		return fmt.Sprintf("- %s removed from %s (`%s`)", key, named, move.Option)
	}
	if key != move.Key {
		return fmt.Sprintf("- %s moved (`%s`)", key, move.Option)
	}
	return fmt.Sprintf("- %s moved from `%s` to `%s` (`%s`)", move.Key, move.From, move.To, move.Option)
}
