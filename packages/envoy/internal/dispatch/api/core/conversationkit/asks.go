package conversationkit

import (
	"context"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	askHintLimit         = 8
	askQuestionHintLimit = 120
)

func (s *Server) askIDInputForOwner(ctx context.Context, q core.Queryer, who model.Actor, owner core.Owner) error {
	answer, err := s.AskReads().In(q).Read(ctx, asks.Reader{Who: who}, asks.OfOwner(owner.IssueKey, owner.ArtifactID, asks.StateOpen, nil))
	if err != nil {
		return err
	}
	scope := "this document's"
	if owner.IssueKey != nil {
		scope = "this issue's"
	}
	hints := make([]string, 0, min(len(answer.Asks), askHintLimit))
	for index, ask := range answer.Asks {
		if index == askHintLimit {
			break
		}
		hints = append(hints, ask.ID[:8]+"… "+askQuestionHint(ask.Question))
	}
	if len(hints) == 0 {
		hints = append(hints, "none")
	}
	return core.Errorf(apicode.AskIDInput, "ask IDs are UUIDs; use the full ask ID; %s open asks: %s", scope, strings.Join(hints, ", "))
}

func askQuestionHint(question string) string {
	oneLine := strings.Join(strings.Fields(question), " ")
	runes := []rune(oneLine)
	if len(runes) <= askQuestionHintLimit {
		return oneLine
	}
	return string(runes[:askQuestionHintLimit]) + "…"
}
