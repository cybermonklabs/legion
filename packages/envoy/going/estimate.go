package going

import (
	"context"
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

// compactLen is the length of the JSON value raw without the whitespace between its tokens, as a
// request carries it: encoding/json compacts a json.RawMessage it encodes.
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

// paced is the answerer's model with the quota's pacing taken in its endpoint's Token, which
// agentloop calls before every HTTP attempt, the retry included, so the quota is charged for each
// attempt the service is sent. Each attempt is charged the estimate of what it
// sends: the system prompt, the question and its items, the tool definitions, and the tool
// output so far. With nil AnswererConfig.Pace, no estimate is charged. An unlimited limiter holds
// no attempt but still records its charge. Either way the wrapper sets callOut once an HTTP
// attempt has cleared the pacer and read its credential, as the attempt is sent, so faultCode
// tells a window that ended while a model call waited on its reply from one that ended while
// the run waited on anything else.
func (a *Answerer) paced(run *answerRun) agentloop.Model {
	model := a.model
	token := model.Endpoint.Token
	model.Endpoint.Token = func(ctx context.Context) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if a.pacer != nil {
			tokens := run.estimate()
			held, err := a.pacer.WaitHeld(ctx, tokens)
			if err != nil {
				run.charge(held, 0, err)
				return "", err
			}
			run.charge(held, tokens, nil)
		}
		key, err := token(ctx)
		if err == nil {
			run.callOut.Store(true)
		}
		return key, err
	}
	return model
}

// estimate is what the next HTTP attempt is charged against the quota before it is made: the
// characters it sends, at modelpace.CharsPerToken. It counts the request alone, which is what a call can
// be charged for before its reply exists.
func (r *answerRun) estimate() int {
	return modelpace.Charge(r.prompt+int(r.toolChars.Load()), 0)
}

// charge keeps what the pacer did with one HTTP attempt of the model call in flight
// (Answerer.paced): the tokens it drew for it, or, where it refused it with refused, that the
// quota failed to pace the call. Where the pacer held the attempt, its wait joins the run's steps,
// ending now, so the model call starts after it.
func (r *answerRun) charge(held time.Duration, drawn int, refused error) {
	if held > 0 {
		r.steps.paced(held, time.Now())
	}
	if refused != nil {
		r.paceFailed.Store(true)
		r.callOut.Store(false)
		return
	}
	r.drawn.Add(int64(drawn))
}

// settle charges the pacer, as a model call ends, the tokens the call spent past those drawn for
// its HTTP attempts (modelpace.Caller.Owe), keeps both for the run's log line (answerSteps.settled), and
// starts the count of the next call's draws.
func (r *answerRun) settle(usage agentloop.Usage) {
	charged := callCharge{drawn: int(r.drawn.Swap(0)), spent: SpentTokens(usage)}
	r.pacer.Owe(charged.spent - charged.drawn)
	r.steps.settled(charged)
}
