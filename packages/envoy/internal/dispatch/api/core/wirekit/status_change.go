package wirekit

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	OptionUnlinkChildren = "unlink_children"
)

type (
	StatusChangeAnswer = model.StatusChangeAnswer
	StatusChangeEntry  = model.StatusChangeEntry
)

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
