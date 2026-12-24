package agentloop

import (
	"context"
	"errors"
	"slices"
)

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
