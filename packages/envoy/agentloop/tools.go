package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"

	aisdk "github.com/grafana/ai-sdk"
	"github.com/grafana/ai-sdk/schema"
)

// rememberToolName checks a tool before adding it to the request's set of names.
func rememberToolName(named map[string]bool, name, verb string) error {
	switch {
	case name == "":
		return errors.New("agentloop: a tool has no name")
	case named[name]:
		return fmt.Errorf("agentloop: tool %s is %s twice", name, verb)
	}
	named[name] = true
	return nil
}

// sdkTool converts an offered tool's description and input schema. A Run adds its callbacks;
// a Call leaves them unset so the SDK returns tool calls unrun.
func sdkTool(name, description string, raw json.RawMessage) (aisdk.Tool, error) {
	input, err := schema.SchemaFromJSON(raw)
	if err != nil {
		return aisdk.Tool{}, fmt.Errorf("agentloop: tool %s's schema: %w", name, err)
	}
	return aisdk.Tool{Description: description, InputSchema: input}, nil
}

func (r *run) toolSet() (aisdk.ToolSet, error) {
	if len(r.req.Tools) == 0 {
		return nil, nil
	}
	set := make(aisdk.ToolSet, len(r.req.Tools))
	for _, t := range r.req.Tools {
		tool, err := sdkTool(t.Name, t.Description, t.Schema)
		if err != nil {
			return nil, err
		}
		tool.Execute = func(ctx context.Context, raw json.RawMessage, opts aisdk.ToolExecutionOptions) (json.RawMessage, error) {
			output, isError := r.call(ctx, t, opts.ToolCallID, raw)
			if isError {
				return nil, errors.New(output)
			}
			return json.Marshal(output)
		}
		// The SDK announces calls in the model's order before it runs any of the step's tools.
		tool.OnInputAvailable = func(_ json.RawMessage, opts aisdk.ToolExecutionOptions) {
			r.index(opts.ToolCallID)
			r.order.announce(opts.ToolCallID)
		}
		set[t.Name] = tool
	}
	return set, nil
}

func (r *run) call(ctx context.Context, t Tool, id string, input json.RawMessage) (output string, isError bool) {
	r.order.take(ctx, id)
	defer r.order.give(id)
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("agentloop: a tool panicked", "tool", t.Name, "panic", recovered, "stack", string(debug.Stack()))
			output, isError = fmt.Sprintf("the tool %s failed: it panicked (%v)", t.Name, recovered), true
		}
	}()
	return t.Run(ctx, ToolCall{Index: r.index(id), ID: id, Input: input})
}

func (r *run) index(id string) int {
	r.numbering.Lock()
	defer r.numbering.Unlock()
	if i, taken := r.indexes[id]; taken {
		return i
	}
	i := r.next
	r.indexes[id] = i
	r.next++
	return i
}

type callOrder struct {
	mu        sync.Mutex
	running   bool
	announced []string
	waiting   []*waitingCall
}

type waitingCall struct {
	id   string
	late bool
	turn chan struct{}
}

func (o *callOrder) announce(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !slices.Contains(o.announced, id) {
		o.announced = append(o.announced, id)
	}
}

func (o *callOrder) forget() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.announced = o.announced[:0]
	o.handOn()
}

func (o *callOrder) take(ctx context.Context, id string) {
	o.mu.Lock()
	if !o.running && (ctx.Err() != nil || o.due(id)) {
		o.running = true
		o.mu.Unlock()
		return
	}
	w := &waitingCall{id: id, turn: make(chan struct{})}
	o.waiting = append(o.waiting, w)
	o.mu.Unlock()
	select {
	case <-w.turn:
		return
	case <-ctx.Done():
	}
	o.mu.Lock()
	w.late = true
	o.handOn()
	o.mu.Unlock()
	<-w.turn
}

func (o *callOrder) give(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.running = false
	if i := slices.Index(o.announced, id); i >= 0 {
		o.announced = slices.Delete(o.announced, i, i+1)
	}
	o.handOn()
}

func (o *callOrder) handOn() {
	if o.running {
		return
	}
	for i, w := range o.waiting {
		if w.late || o.due(w.id) {
			o.waiting = slices.Delete(o.waiting, i, i+1)
			o.running = true
			close(w.turn)
			return
		}
	}
}

func (o *callOrder) due(id string) bool {
	return slices.Index(o.announced, id) <= 0
}
