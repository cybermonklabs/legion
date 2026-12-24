package record

import (
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type PersonAsk struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
	Urgency  string   `json:"urgency,omitempty"`
	Episode  string   `json:"episode"`
}

func (PersonAsk) OutboxKind() OutboxKind { return OutboxKindPersonAsk }

func (ask PersonAsk) validate(issue string) error {
	if !claim.IsIssueKey(issue) || strings.TrimSpace(ask.Question) == "" || strings.TrimSpace(ask.Episode) == "" {
		return fmt.Errorf("a person ask needs an issue key, a question and an episode")
	}
	return nil
}
