package core

import (
	"cmp"

	"fmt"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	OptionIncludeChildren = "include_children"
	OptionUnlinkChildren  = "unlink_children"
)

type StatusChangeAnswer struct {
	Issue   model.Issue         `json:"issue"`
	Changed []StatusChangeEntry `json:"changed"`
}

type StatusChangeEntry struct {
	Key             string       `json:"key"`
	Status          string       `json:"status" closedset:"issue_status"`
	Parent          *string      `json:"parent"`
	PreviousLastSeq int          `json:"previous_last_seq"`
	Issue           *model.Issue `json:"issue,omitempty"`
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
	Issues  []ParentStatusConflictIssue `json:"issues"`
	Changed []StatusChangeEntry         `json:"changed"`
}

type StatusChange struct {
	Status              string `json:"-" dispatch:"private"`
	StatusChangeOptions `dispatch:"private"`
	DryRun              bool                     `json:"-" dispatch:"private"`
	ExpectedSeq         *int64                   `json:"-" dispatch:"private"`
	CloseEdit           *delivery.CloseBasisEdit `json:"-" dispatch:"private"`
}

type StatusChangeStep struct {
	IssueWriteStep `dispatch:"private"`
	Option         string `json:"-" dispatch:"private"`
	LastSeq        int    `json:"-" dispatch:"private"`
	ProvenSessions bool   `json:"-" dispatch:"private"`
}

func (step StatusChangeStep) Closes() bool {
	return step.ChangesStatus() && *step.StatusAfter == "done"
}

type StatusChangeRead struct {
	Named       RuleIssue              `json:"-" dispatch:"private"`
	Descendants []refs.IssueDescendant `json:"-" dispatch:"private"`
}

func (read StatusChangeRead) Steps(change StatusChange) []StatusChangeStep {
	var steps []StatusChangeStep
	named := read.Named.Key
	if change.UnlinkChildren {
		for _, child := range read.Descendants {
			if child.Depth != 1 || StatusGroup(child.Status) == GroupDone {
				continue
			}
			steps = append(steps, StatusChangeStep{Option: OptionUnlinkChildren, IssueWriteStep: IssueWriteStep{
				Key: child.Key, StatusBefore: child.Status, ParentBefore: &named, Reparent: true,
			}})
		}
	}
	var moved []StatusChangeStep
	if change.IncludeChildren {
		for _, descendant := range read.Descendants {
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
		depths := make(map[string]int, len(read.Descendants))
		for _, descendant := range read.Descendants {
			depths[descendant.Key] = descendant.Depth
		}
		slices.SortStableFunc(moved, func(a, b StatusChangeStep) int { return cmp.Compare(depths[b.Key], depths[a.Key]) })
		steps = append(steps, moved...)
	}
	steps = append(steps, StatusChangeStep{IssueWriteStep: IssueWriteStep{
		Key: named, StatusBefore: read.Named.Status, StatusAfter: &change.Status, ParentBefore: read.Named.Parent,
	}})
	if intoWork {
		steps = append(steps, moved...)
	}
	return steps
}

func (read StatusChangeRead) Walked() []string {
	keys := make([]string, 0, 1+len(read.Descendants))
	keys = append(keys, read.Named.Key)
	for _, descendant := range read.Descendants {
		keys = append(keys, descendant.Key)
	}
	return keys
}

func (read StatusChangeRead) LeftOut(hidden func(key string) bool) map[string]bool {
	out := map[string]bool{}
	for _, descendant := range read.Descendants {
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
