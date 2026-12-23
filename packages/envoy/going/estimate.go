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
// agentloop reads before every HTTP attempt, the retry included, on every kind but
// azure-anthropic, so the quota is charged for each attempt the service is sent. On
// azure-anthropic, which cmd/dispatch never builds (it builds openai-chat or
// anthropic-messages), the token is read once for each model call and again for the resend after
// a 401, so a retry after an outage is sent uncharged. Each attempt that reads it reserves the
// estimate of its answer call's request, the system prompt and the call's input
// (answerRun.prompt), with a reply bound of 0 (modelpace.Caller.Reserve), though the request
// bounds each reply at answerOutputTokens. The model call settles that reservation as it ends
// (answerRun.settle); an attempt whose credential could not be read is never sent, so its
// reservation is settled to nothing at once. With nil AnswererConfig.Pace, no estimate is
// charged. Either way the wrapper sets callOut once an HTTP attempt has cleared the pacer and
// read its credential, as the attempt is sent, so faultCode tells a window that ended while a
// model call waited on its reply from one that ended while the run waited on anything else.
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

// promptChars is the characters the next HTTP attempt sends, which the quota charges it before it
// is made (modelpace.Charge, Answerer.paced). It counts the request alone, which is what a call can
// be charged for before its reply exists.
func (r *answerRun) promptChars() int {
	return r.prompt
}

// held joins the pacer's wait for an HTTP attempt of the model call in flight (Answerer.paced) to
// the run's steps, ending now, so the model call starts after it. The pacer measures the wait from
// a clock reading it takes once it holds its lock (modelpace.Reservation.Waited), so an attempt it
// served at once still reads the microseconds between its two readings; a wait shorter than the
// millisecond the log line counts in held nothing, and adds no step.
func (r *answerRun) held(waited time.Duration) {
	if waited >= time.Millisecond {
		r.steps.paced(waited, time.Now())
	}
}

// paceRefused keeps that the pacer refused an HTTP attempt of the model call in flight with err
// (Answerer.paced): the quota failed to pace the call. The wait the refusal says the attempt made
// first (modelpace.ReserveError) joins the run's steps.
func (r *answerRun) paceRefused(err error) {
	var refused *modelpace.ReserveError
	if errors.As(err, &refused) {
		r.held(refused.Waited)
	}
	r.paceFailed.Store(true)
	r.callOut.Store(false)
}

// reserved keeps the reservation the pacer served an HTTP attempt of the model call in flight
// (Answerer.paced), in place of an earlier attempt's, which keeps its charge, and adds the tokens
// it was charged to the call's, for the call to settle as it ends (settle).
func (r *answerRun) reserved(reservation *modelpace.Reservation, drawn int) {
	r.pace.Lock()
	defer r.pace.Unlock()
	r.reservation = reservation
	r.drawn += drawn
}

// settle settles, as a model call ends, the reservation of its last HTTP attempt to the tokens the
// call spent as its provider reported them (modelpace.Reservation.Settle), since that attempt's
// reply is the one the usage counts: what the call did not use goes back to the quota at once, and
// what it used past that reservation is debt the calls after it wait out. An attempt before it,
// which the service answered with no reply, keeps its charge, and so does every attempt of a call
// whose provider reported no usage, since what it used is then unknown. settle keeps what the call
// drew and spent for the run's log line (answerSteps.settled), adds its usage to the run's
// (Request.OnUsage), and starts the count of the next call's draws.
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

// tellUsage tells Request.OnUsage, where the caller set it, what the run's model calls used, as
// Run returns: every call that ended has settled its usage by then (settle), on every path.
func (r *answerRun) tellUsage() {
	if r.request.OnUsage == nil {
		return
	}
	r.pace.Lock()
	used := r.used
	r.pace.Unlock()
	r.request.OnUsage(used)
}
