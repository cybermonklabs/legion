package agentloop

import (
	"context"
	"errors"
	"slices"
)

// refusal is the sentence the run asks the model again with, and whether it asks again at all.
// The call after a dropped reply out of form is the run's last, so it leaves no ask. A CallOneOf
// refusal also names the tools the ask that answers it must first call one of (prepareStep); any
// other refusal clears them.
func (r *run) refusal(ctx context.Context, result Result) (string, bool) {
	if r.req.Check == nil || result.Fault != "" || result.Value == nil || r.asked >= r.req.AskAgain ||
		len(result.Steps) >= r.bound || ctx.Err() != nil {
		return "", false
	}
	if err := r.req.Check(result.Value); err != nil {
		r.required = nil
		var one CallOneOf
		if errors.As(err, &one) {
			r.required = r.offered(one.Tools)
		}
		return err.Error(), true
	}
	return "", false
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
