package question

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
)

var errNoCall = errors.New("question: the run keeps its last model calls for writing the answer")

const noCallLeft = "The level of this answer allows no more model calls, so Dispatch wrote no answer"

const (
	doLook      = "judge what the question asks for"
	doChoose    = "choose which of Dispatch's records to read for the question beyond the issues it names"
	doList      = "work out which issues or asks the question lists or counts"
	doCatalogue = "read more of Dispatch's records for the question"
	doOutside   = "read GitHub or the web for the question"
)

func (a *answer) kept() int {
	calls := 2
	if !a.shaped && !a.listed {
		calls++
	}
	if a.look.general {
		calls++
	}
	return calls
}

func (a *answer) keptToFill() int {
	if a.shaped || a.listed {
		return a.kept()
	}
	return a.kept() - 1
}

func (a *answer) spare(kept int) bool {
	left, bounded := a.run.CallsLeft()
	return !bounded || left > kept
}

func (a *answer) decideRead(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question, doing string) (decisions, error) {
	return a.decideKeeping(ctx, state, questions, doing, a.kept())
}

func (a *answer) decideKeeping(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question, doing string, kept int) (decisions, error) {
	if !a.spare(kept) {
		a.uncalled = append(a.uncalled, doing)
		return nil, errNoCall
	}
	return a.run.Decide(ctx, state, questions)
}

func (a *answer) sayUncalled() {
	uncalled := a.uncalled
	if a.request.ThenPlan {
		uncalled = slices.DeleteFunc(slices.Clone(uncalled), func(step string) bool { return step == doLook })
	}
	if len(uncalled) == 0 || a.request.PlanAsks != "" {
		return
	}
	level := "this answer's level"
	if a.request.Level != "" {
		level += ", " + strings.ToUpper(a.request.Level[:1]) + a.request.Level[1:] + ","
	}
	a.facts = append(a.facts, fmt.Sprintf("Dispatch made no more model calls for this answer, as %s allows no more, so it did not %s. "+
		"Say so in a few words, and that a deeper level reads more.", level, strings.Join(uncalled, ", nor ")))
}
