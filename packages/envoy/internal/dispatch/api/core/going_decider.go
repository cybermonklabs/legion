package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

var ErrDecisionModelUnreachable = errors.New("the decision model cannot be reached")

const decisionWarmTime = 10 * time.Second

var decisionUses sync.Map

type Decider struct {
	ModelForAPI  agentloop.Model `json:"-" dispatch:"private"`
	RecordForAPI going.Record    `json:"-" dispatch:"private"`
	Timeout      time.Duration   `json:"-" dispatch:"private"`
}

// Warm opens the decision model's connection beside the caller, at a server's start and whenever
// no decision and no earlier warm-up has used it for as long as the pool keeps a connection idle,
// so that the first line the bar reads does not wait for the connection. It does not wait, sends
// no words, makes no model call, and a failure changes nothing.
func (d *Decider) Warm() {
	endpoint := d.ModelForAPI.Endpoint
	used := decisionUse(endpoint.BaseURL)
	now := time.Now()
	last := used.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < decisionIdle() {
		return
	}
	if !used.CompareAndSwap(last, now.UnixNano()) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), decisionWarmTime)
		defer cancel()
		_ = agentloop.Warm(ctx, endpoint)
	}()
}

func decisionUse(endpoint string) *atomic.Int64 {
	use, _ := decisionUses.LoadOrStore(endpoint, new(atomic.Int64))
	return use.(*atomic.Int64)
}

func decisionIdle() time.Duration {
	if pool, ok := http.DefaultTransport.(*http.Transport); ok && pool.IdleConnTimeout > 0 {
		return pool.IdleConnTimeout
	}
	return 90 * time.Second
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
	decisionUse(model.Endpoint.BaseURL).Store(time.Now().UnixNano())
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
