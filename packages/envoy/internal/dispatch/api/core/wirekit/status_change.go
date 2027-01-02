package wirekit

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	OptionUnlinkChildren = "unlink_children"
)

type StatusChangeAnswer struct {
	Issue   model.Issue         `json:"issue"`
	Changed []StatusChangeEntry `json:"changed" nullable:"false"`
}

// AnswersIssue has the repeat of each answer that holds this one cut to the issues that its caller sees.
func (StatusChangeAnswer) AnswersIssue() bool { return true }

type StatusChangeEntry struct {
	Key             string       `json:"key"`
	Status          string       `json:"status" closedset:"issue_status"`
	Parent          *string      `json:"parent"`
	PreviousLastSeq int          `json:"previous_last_seq"`
	Issue           *model.Issue `json:"issue,omitempty"`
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
