package agentloop

import (
	"context"
	"errors"
	"slices"
)

// refusal is the sentence the run asks the model again with, and whether it asks again at all.
// The call after a dropped reply out of form is the run's last, so it leaves no ask. A CallOneOf
// refusal also names the tools the ask that answers it must first call one of (prepareStep); any
// other refusal clears them. On a model that refuses a forced tool choice (run.unforced), that
// call is not forced, so a reply whose ask's first call called none of them is asked again with
// the CallOneOf's own sentence before the check reads it.
func (r *run) refusal(ctx context.Context, result Result) (string, bool) {
	if r.req.Check == nil || result.Fault != "" || result.Value == nil || r.asked >= r.req.AskAgain ||
		len(result.Steps) >= r.bound || ctx.Err() != nil {
		return "", false
	}
	if r.unforced && len(r.required) > 0 && !callsOneOf(result.Steps[r.before], r.required) {
		return r.oneOf, true
	}
	if err := r.req.Check(result.Value); err != nil {
		r.required, r.oneOf = nil, ""
		var one CallOneOf
		if errors.As(err, &one) {
			r.required, r.oneOf = r.offered(one.Tools), err.Error()
		}
		return err.Error(), true
	}
	return "", false
}

// callsOneOf is whether step called one of the tools names.
func callsOneOf(step Step, names []string) bool {
	return slices.ContainsFunc(step.Blocks, func(block Block) bool {
		return block.Kind == ToolCallBlock && slices.Contains(names, block.Name)
	})
}

func (r *run) offered(names []string) []string {
	var offered []string
	for _, name := range names {
		if !slices.Contains(offered, name) && slices.ContainsFunc(r.req.Tools, func(tool Tool) bool { return tool.Name == name }) {
			offered = append(offered, name)
		}
	}
	return offered
}
