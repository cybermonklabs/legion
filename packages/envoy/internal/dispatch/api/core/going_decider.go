package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/going"
)

var ErrDecisionModelUnreachable = errors.New("the decision model cannot be reached")

type Decider struct {
	ModelForAPI  agentloop.Model `json:"-" dispatch:"private"`
	RecordForAPI going.Record    `json:"-" dispatch:"private"`
	Timeout      time.Duration   `json:"-" dispatch:"private"`
}

func (d *Decider) Model() string {
	return d.ModelForAPI.ID
}

func (d *Decider) Record() going.Record {
	return d.RecordForAPI
}

func (d *Decider) Reachable(ctx context.Context) bool {
	_, err := d.ModelForAPI.Endpoint.Token(ctx)
	return err == nil
}

func (d *Decider) Decide(ctx context.Context, questions map[string]agentloop.Question, state json.RawMessage) (agentloop.DecideResult, error) {
	return d.decide(ctx, questions, state, nil)
}

func (d *Decider) decide(ctx context.Context, questions map[string]agentloop.Question, state json.RawMessage, authorize func(context.Context) error) (agentloop.DecideResult, error) {
	model := d.ModelForAPI
	read := model.Endpoint.Token
	var unread, unauthorized error
	model.Endpoint.Token = func(ctx context.Context) (string, error) {
		token, err := read(ctx)
		if err != nil {
			unread = err
			return "", err
		}
		if authorize != nil {
			if err := authorize(ctx); err != nil {
				unauthorized = err
				return "", err
			}
		}
		return token, nil
	}
	result, err := agentloop.Decide(ctx, agentloop.DecideRequest{
		Model:     model,
		State:     state,
		Questions: questions,
		Bounds:    agentloop.Bounds{Time: d.Timeout},
	})
	if unauthorized != nil {
		return agentloop.DecideResult{}, unauthorized
	}
	if err == nil && unread != nil {
		return agentloop.DecideResult{}, fmt.Errorf("%w: %w", ErrDecisionModelUnreachable, unread)
	}
	return result, err
}
