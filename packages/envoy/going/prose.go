package going

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

const (
	proseOutputTokens = 8000
	proseTime         = 5 * time.Minute
	proseStreamLimit  = 8 << 20
)

// ProseFault is a prose call that brought no whole answer.
type ProseFault struct {
	Fault  agentloop.Fault
	Status int
}

func (f ProseFault) Error() string {
	return fmt.Sprintf("the model: %s (status %d)", f.Fault, f.Status)
}

// Prose asks the chat model for the words of an answer, with no tools, and calls onText with
// each piece as the model writes it. It answers the whole text and the tokens the call spent.
func (a *Answerer) Prose(ctx context.Context, system, input string, onText func(string) error) (string, int, error) {
	messages := []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}}
	var held *modelpace.Reservation
	if a.pacer != nil {
		var err error
		if held, err = a.pacer.Reserve(ctx, PromptChars(system, messages, nil), proseOutputTokens); err != nil {
			return "", 0, err
		}
	}
	result, err := a.loop(ctx, agentloop.Request{
		Model: a.model, System: system, Input: messages, CacheSystem: true,
		Bounds:      agentloop.Bounds{Time: proseTime, Calls: 1, OutputTokens: proseOutputTokens},
		StreamLimit: proseStreamLimit, OnText: onText,
	})
	spent := 0
	for _, step := range result.Steps {
		spent += SpentTokens(step.Usage)
	}
	if held != nil && result.Usage.Metered {
		held.Settle(spent)
	}
	if err != nil {
		return "", spent, err
	}
	if result.Fault != "" && result.Fault != agentloop.FaultLength {
		return "", spent, ProseFault{Fault: result.Fault, Status: result.Status}
	}
	return result.Text, spent, nil
}
