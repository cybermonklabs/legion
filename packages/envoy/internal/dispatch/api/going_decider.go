package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

const goingDecisionTime = time.Second

var ErrDecisionModelUnreachable = errors.New("the decision model cannot be reached")

type Decider struct {
	model            agentloop.Model
	record           going.Record
	timeout          time.Duration
	ReviewConfidence float64
}

func NewDecider(model agentloop.Model) (*Decider, bool) {
	record, measured := going.DecisionRecord(model.ID)
	if !measured {
		return nil, false
	}
	return &Decider{model: model, record: record, timeout: goingDecisionTime}, true
}

func (d *Decider) Model() string {
	return d.model.ID
}

func (d *Decider) Record() going.Record {
	return d.record
}

func (d *Decider) Reachable(ctx context.Context) bool {
	_, err := d.model.Endpoint.Token(ctx)
	return err == nil
}

func (d *Decider) Decide(ctx context.Context, questions map[string]agentloop.Question, state json.RawMessage) (agentloop.DecideResult, error) {
	return d.decide(ctx, questions, state, nil)
}

func (d *Decider) decide(ctx context.Context, questions map[string]agentloop.Question, state json.RawMessage, authorize func(context.Context) error) (agentloop.DecideResult, error) {
	model := d.model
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
		Bounds:    agentloop.Bounds{Time: d.timeout},
	})
	if unauthorized != nil {
		return agentloop.DecideResult{}, unauthorized
	}
	if err == nil && unread != nil {
		return agentloop.DecideResult{}, fmt.Errorf("%w: %w", ErrDecisionModelUnreachable, unread)
	}
	return result, err
}
