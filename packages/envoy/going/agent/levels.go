package agent

import (
	"fmt"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

// Level is the budget the person chose for a run (R10): the most model calls it makes, the most
// time it works, the most output tokens each of its model calls writes, the reasoning tokens the
// pacer reserves for each call beside them, and the reasoning effort each call asks for. Time the
// run waits for its person counts against none of it.
type Level struct {
	Calls           int
	Time            time.Duration
	OutputTokens    int
	ReasoningTokens int
	Effort          string
}

// Levels is each level by the name going_runs.level holds: Fast, Standard and Deep (the spec's
// design values, which the eval may change). The output tokens of each are about twice the most
// output and reasoning tokens one call of the level wrote in the measurement they come from,
// p50 / p99 / max: Fast 111 / 433 / 504, Standard 213 / 965 / 1163, Deep 326 / 2217 / 2217;
// a call that reaches its bound ends the run with ReasonOutputTokens and offers Continue
// (cut). The reasoning tokens of each are the p99 of the
// reasoning tokens one call of the level wrote: the model's max_tokens bounds its
// completion tokens alone, so a call cut at 150 output tokens also wrote 129 reasoning tokens,
// and calls under a bound of 150 wrote up to 522.
var Levels = map[string]Level{
	"fast":     {Calls: 6, Time: 90 * time.Second, OutputTokens: 1000, ReasoningTokens: 353, Effort: "low"},
	"standard": {Calls: 24, Time: 5 * time.Minute, OutputTokens: 2500, ReasoningTokens: 865, Effort: "medium"},
	"deep":     {Calls: 80, Time: 20 * time.Minute, OutputTokens: 5000, ReasoningTokens: 1967, Effort: "high"},
}

func (l Level) estimate(prompt int) int {
	return prompt/modelpace.CharsPerToken + l.OutputTokens + l.ReasoningTokens
}

// ModelCallTime is the most one model call of a run may take, its tool calls included, within
// what is left of the run's working time; the watchdog gives up a step that runs past it and
// watchdogGrace. The short answer's window, contracts.GoingRunWindow, is
// contracts.GoingModelCallMax of them, which cmd/dispatch's TestEachBoundOfABackgroundRun holds.
const ModelCallTime = 5 * time.Minute

const watchdogGrace = 10 * time.Second

// The codes of the reasons a bound of its level stops a run with; each run so stopped offers
// Continue.
const (
	ReasonCallBudget   = "CALL_BUDGET"
	ReasonTimeBudget   = "TIME_BUDGET"
	ReasonOutputTokens = "OUTPUT_TOKEN_BUDGET"
)

func (l Level) spent(name string, used agentwire.Budget) string {
	switch {
	case used.Calls >= l.Calls:
		return fmt.Sprintf("%s: this run made the %d model calls a %s run may; Continue starts a follow-up with a new budget", ReasonCallBudget, l.Calls, name)
	case time.Duration(used.WorkingMS)*time.Millisecond >= l.Time:
		busy := ""
		if 2*used.PaceMS > used.WorkingMS {
			busy = fmt.Sprintf(busyWords, (time.Duration(used.PaceMS) * time.Millisecond).Round(time.Second))
		}
		return fmt.Sprintf("%s: this run worked the %s a %s run may%s; Continue starts a follow-up with a new budget", ReasonTimeBudget, l.Time, name, busy)
	}
	return ""
}

const busyWords = ", and the model was busy for %s of it"

func (l Level) cut(name string) string {
	return fmt.Sprintf("%s: a model call of this run wrote the %d tokens a call of a %s run may; Continue starts a follow-up with a new budget",
		ReasonOutputTokens, l.OutputTokens, name)
}

func (l Level) request(model agentloop.Model, used agentwire.Budget) agentloop.Request {
	left := l.Time - time.Duration(used.WorkingMS)*time.Millisecond
	model.Effort = l.Effort
	return agentloop.Request{
		Model:       model,
		Bounds:      agentloop.Bounds{Time: min(left, ModelCallTime), Calls: 1, OutputTokens: l.OutputTokens},
		StreamLimit: runStreamLimit,
		ReplyLimit:  runReplyLimit,
	}
}
