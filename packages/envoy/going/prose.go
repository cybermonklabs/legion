package going

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// ProseTime is how long one model call of an answer may go without a piece of its reply: each
// piece gives the call ProseTime again, so a reply that keeps coming has no limit. The pacer's
// wait comes before any piece, so a call the pacer cannot serve inside ProseTime is refused.
const ProseTime = 5 * time.Minute

const proseStreamLimit = 8 << 20

// ProseFault is a prose call that brought no whole answer.
type ProseFault struct {
	Fault  agentloop.Fault
	Status int
}

func (f ProseFault) Error() string {
	return fmt.Sprintf("the model: %s (status %d)", f.Fault, f.Status)
}

// Bound is what one call of the chat model may spend under its run's level (R10): the most
// output tokens it writes and the reasoning effort it asks for.
type Bound struct {
	OutputTokens int
	Effort       string
}

// Prosed is what one prose call wrote: its words, the tokens it spent, and how long it waited
// for its share of the model's quota before it called the model, which is no time of the model's.
type Prosed struct {
	Words  string
	Tokens int
	Paced  time.Duration
}

// Prose asks the chat model for the words of an answer, with no tools and within bound, and calls
// onText with each piece as the model writes it. It answers the whole text, the tokens the call
// spent and its wait for quota. An answer the model cut at the bound's output tokens is a
// ProseFault, never a whole answer.
func (a *Answerer) Prose(ctx context.Context, bound Bound, system, input string, onText func(string) error) (Prosed, error) {
	messages := []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}}
	var prosed Prosed
	var held *modelpace.Reservation
	if a.pacer != nil {
		var err error
		if held, err = a.pacer.ReserveBy(ctx, time.Now().Add(ProseTime), PromptChars(system, messages, nil), bound.OutputTokens); err != nil {
			var refused *modelpace.ReserveError
			if errors.As(err, &refused) {
				prosed.Paced = refused.Waited
			}
			return prosed, err
		}
		prosed.Paced = held.Waited()
	}
	model := a.model
	model.Effort = bound.Effort
	result, err := a.loop(ctx, agentloop.Request{
		Model: model, System: system, Input: messages, CacheSystem: true,
		Bounds:      agentloop.Bounds{Time: ProseTime, Restarts: true, Calls: 1, OutputTokens: bound.OutputTokens},
		StreamLimit: proseStreamLimit, OnText: onText,
	})
	for _, step := range result.Steps {
		prosed.Tokens += SpentTokens(step.Usage)
	}
	if held != nil && result.Usage.Metered {
		held.Settle(prosed.Tokens)
	}
	if err != nil {
		return prosed, err
	}
	if result.Fault != "" {
		return prosed, ProseFault{Fault: result.Fault, Status: result.Status}
	}
	prosed.Words = result.Text
	return prosed, nil
}
