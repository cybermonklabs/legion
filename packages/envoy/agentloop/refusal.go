package agentloop

import (
	"context"
	"errors"
	"slices"
)

// refusal is the sentence the run asks the model again with, and whether it asks again at all:
// it does where the last reply answered with a value, Request.Check refuses that value, and the
// run has an ask, a model call and time left; the call after a dropped reply out of form is the
// run's last, so it leaves none. A run that does not ask again returns its last reply as it
// stands. A CallOneOf refusal also names the tools the ask that answers it must first call one of
// (prepareStep); any other refusal clears them.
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

// offered is the names of tools the request offers, in the order names gives them, each once.
func (r *run) offered(names []string) []string {
	var offered []string
	for _, name := range names {
		if !slices.Contains(offered, name) && slices.ContainsFunc(r.req.Tools, func(tool Tool) bool { return tool.Name == name }) {
			offered = append(offered, name)
		}
	}
	return offered
}
