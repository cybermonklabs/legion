package going

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// PromptChars is the characters a model call sends the model, which the quota's estimate counts a
// token for each four of (modelpace.Charge): its system prompt; the text, tool calls' arguments and
// tool results of its messages; and each tool's name, description and argument schema, the schema
// as the request carries it, without the whitespace between its tokens (compactLen). A call sends
// its tools even where it offers none, as a run's last call does with a tool choice of none, so
// they count on every call that sends them.
func PromptChars(system string, messages []agentloop.Message, tools []agentloop.Tool) int {
	chars := len(system)
	for _, message := range messages {
		for _, block := range message.Blocks {
			chars += len(block.Text) + len(block.Input)
			for _, part := range block.Content {
				chars += len(part.Text)
			}
		}
	}
	for _, tool := range tools {
		chars += len(tool.Name) + len(tool.Description) + compactLen(tool.Schema)
	}
	return chars
}

// LeastCallChars is the system prompt's size, which every call sends. The question, seed and
// structured-output instructions add to it.
func LeastCallChars() int {
	return PromptChars(answerRules, nil, nil)
}

func compactLen(raw []byte) int {
	n := 0
	inString, escaped := false, false
	for _, b := range raw {
		switch {
		case escaped:
			escaped = false
		case inString && b == '\\':
			escaped = true
		case b == '"':
			inString = !inString
		case !inString && (b == ' ' || b == '\t' || b == '\n' || b == '\r'):
			continue
		}
		n++
	}
	return n
}

// SpentTokens is the tokens a model call spent as its provider counts them: its prompt, what the
// provider's cache served and took among it, and its output, its reasoning among it
// (agentloop.Usage).
func SpentTokens(usage agentloop.Usage) int {
	return usage.Input + usage.CacheRead + usage.CacheWrite + usage.Output
}

func (a *Answerer) paced(run *answerRun) agentloop.Model {
	model := a.model
	token := model.Endpoint.Token
	model.Endpoint.Token = func(ctx context.Context) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var reservation *modelpace.Reservation
		chars := run.promptChars()
		if a.pacer != nil {
			var err error
			if reservation, err = a.pacer.Reserve(ctx, chars, 0); err != nil {
				run.paceRefused(err)
				return "", err
			}
			run.held(reservation.Waited())
		}
		key, err := token(ctx)
		if err != nil {
			if reservation != nil {
				reservation.Settle(0)
			}
			return "", err
		}
		if reservation != nil {
			run.reserved(reservation, modelpace.Charge(chars, 0))
		}
		run.callOut.Store(true)
		return key, nil
	}
	return model
}

func (r *answerRun) promptChars() int {
	return r.prompt
}

func (r *answerRun) held(waited time.Duration) {
	if waited >= time.Millisecond {
		r.steps.paced(waited, time.Now())
	}
}

func (r *answerRun) paceRefused(err error) {
	var refused *modelpace.ReserveError
	if errors.As(err, &refused) {
		r.held(refused.Waited)
	}
	r.paceFailed.Store(true)
	r.callOut.Store(false)
}

func (r *answerRun) reserved(reservation *modelpace.Reservation, drawn int) {
	r.pace.Lock()
	defer r.pace.Unlock()
	r.reservation = reservation
	r.drawn += drawn
}

func (r *answerRun) settle(usage agentloop.Usage) {
	r.pace.Lock()
	charged := callCharge{drawn: r.drawn, spent: SpentTokens(usage)}
	if r.reservation != nil && usage.Metered {
		r.reservation.Settle(charged.spent)
	}
	r.reservation, r.drawn = nil, 0
	r.used = agentloop.SumUsage(r.used, usage)
	if r.settled == 0 {
		r.firstCall = usage
	}
	r.settled++
	r.pace.Unlock()
	r.steps.settled(charged)
}

func (r *answerRun) tellUsage() {
	if r.request.OnUsage == nil {
		return
	}
	r.pace.Lock()
	used := r.used
	r.pace.Unlock()
	r.request.OnUsage(used)
}
