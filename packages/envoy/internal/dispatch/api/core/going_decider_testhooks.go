//go:build testhooks

package core

import (
	"context"
	"encoding/json"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
)

func (d *Decider) Model() string {
	return d.ModelForAPI.ID
}

func (d *Decider) Reachable(ctx context.Context) bool {
	_, err := d.ModelForAPI.Endpoint.Token(ctx)
	return err == nil
}

func (d *Decider) Decide(ctx context.Context, questions map[string]agentloop.Question, state json.RawMessage) (agentloop.DecideResult, error) {
	return d.DecideForAPI(ctx, questions, state, func(context.Context) error { return nil })
}
