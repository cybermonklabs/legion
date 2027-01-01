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

// WriteTime is how long one call that writes words without a stream may take, such as the call
// that writes a plan's new issue titles.
const WriteTime = 45 * time.Second

// ModelFault is a call to a model that brought no whole answer: a prose call, or a typed decision.
// Detail says which call, or the status the provider answered.
type ModelFault struct {
	Fault  agentloop.Fault
	Detail string
}

func (f ModelFault) Error() string { return "the model: " + string(f.Fault) + ": " + f.Detail }

// Bound is what one call of the chat model may spend under its run's level (R10): the most
// output tokens it writes and the reasoning effort it asks for.
type Bound struct {
	OutputTokens int
	Effort       string
}

// Written is what one call of the chat model wrote: its words, the tokens it spent, and how long
// it waited for its share of the model's quota before it called the model, which is no time of
// the model's. A caller records Paced apart from the call's own time.
type Written struct {
	Words  string
	Tokens int
	Paced  time.Duration
}

// Writer is the chat model that writes words with no tools: the words of a plan that a person did
// not give, such as a new issue's title, and the words of an answer as they stream. Pace, when
// set, is its share of the model's quota. Loop runs a call, agentloop.Run where it is nil.
type Writer struct {
	Model agentloop.Model
	Pace  *modelpace.Caller
	Loop  func(context.Context, agentloop.Request) (agentloop.Result, error)
}

// Write asks the model for its words on input under system, within bound and WriteTime, in one
// call with no stream.
func (w *Writer) Write(ctx context.Context, bound Bound, system, input string) (Written, error) {
	return w.call(ctx, bound, system, input, nil)
}

// Prose asks the model for the words of an answer within bound, and calls onText with each piece
// as the model writes it: the call may go ProseTime without a piece, and the pacer's wait counts
// against the first. An answer the model cut at the bound's output tokens is a ModelFault, never
// a whole answer.
func (w *Writer) Prose(ctx context.Context, bound Bound, system, input string, onText func(string) error) (Written, error) {
	return w.call(ctx, bound, system, input, onText)
}

func (w *Writer) call(ctx context.Context, bound Bound, system, input string, onText func(string) error) (Written, error) {
	messages := []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: input}}}}
	model := w.Model
	model.Effort = bound.Effort
	request := agentloop.Request{Model: model, System: system, Input: messages, NoCache: true,
		Bounds: agentloop.Bounds{Time: WriteTime, Calls: 1, OutputTokens: bound.OutputTokens}}
	var deadline time.Time
	if onText != nil {
		deadline = time.Now().Add(ProseTime)
		request.NoCache, request.CacheSystem, request.StreamLimit, request.OnText = false, true, proseStreamLimit, onText
		request.Bounds.Time, request.Bounds.Restarts = ProseTime, true
	}
	var written Written
	var held *modelpace.Reservation
	if w.Pace != nil {
		var err error
		if held, err = w.Pace.ReserveBy(ctx, deadline, PromptChars(system, messages, nil), bound.OutputTokens); err != nil {
			var refused *modelpace.ReserveError
			if errors.As(err, &refused) {
				written.Paced = refused.Waited
			}
			return written, err
		}
		written.Paced = held.Waited()
	}
	loop := w.Loop
	if loop == nil {
		loop = agentloop.Run
	}
	result, err := loop(ctx, request)
	for _, step := range result.Steps {
		written.Tokens += SpentTokens(step.Usage)
	}
	if held != nil && result.Usage.Metered {
		held.Settle(written.Tokens)
	}
	if err != nil {
		return written, err
	}
	if result.Fault != "" {
		return written, ModelFault{Fault: result.Fault, Detail: fmt.Sprintf("status %d", result.Status)}
	}
	written.Words = result.Text
	return written, nil
}
