package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingjudge"
)

const (
	ReasonNoPlanPolicy       = "NO_PLAN_POLICY: this worker has no typed planning confidence policy"
	ReasonIncompleteChildren = "INCOMPLETE_CHILDREN: Dispatch could not confirm the complete child list"
)

func (w *worker) plansChange() bool {
	return w.agent.client.Private() && w.run.Line == agentwire.LineDo && w.run.Kind == "" && !w.run.HasPlan && len(w.run.Rows) == 0
}

func (w *worker) planChange(ctx context.Context, level Level, step int) (state, reason string, offers []string, err error) {
	confidence := w.agent.config.PlanConfidence
	if !(confidence > .5 && confidence <= 1) {
		return agentwire.StateFailed, ReasonNoPlanPolicy, nil, nil
	}
	if w.run.ActingLogin == "" {
		return agentwire.StateFailed, "NO_SIGN_IN: typed planning needs the run's signed-in person", nil, nil
	}
	var page struct {
		Issue string `json:"issue"`
	}
	if len(w.run.Context) != 0 {
		if err := json.Unmarshal(w.run.Context, &page); err != nil {
			return "", "", nil, err
		}
	}
	readIssue := func(ctx context.Context, tool string, args json.RawMessage) (agentwire.CallAnswer, error) {
		return w.call(ctx, agentwire.CallRequest{Kind: agentwire.KindIssueCandidates, Tool: tool, Arguments: args})
	}
	ports := goingjudge.Ports{
		ActingLogin:    w.run.ActingLogin,
		Decide:         w.planDecision,
		ReadCandidates: readIssue,
		ReadSpec: func(ctx context.Context, key string) (agentwire.CallAnswer, error) {
			return readIssue(ctx, "dispatch_doc_read", encode(map[string]string{"issue": key}))
		},
		ReadType: func(ctx context.Context, kind string) (agentwire.CallAnswer, error) {
			return w.call(ctx, agentwire.CallRequest{Kind: agentwire.KindReadType, Arguments: encode(map[string]string{"type": kind})})
		},
		ReadPeopleCandidates: func(ctx context.Context, query string, limit int) (agentwire.CallAnswer, error) {
			args := struct {
				Query string `json:"query"`
				Limit int    `json:"limit"`
			}{query, limit}
			return w.call(ctx, agentwire.CallRequest{Kind: agentwire.KindPeopleCandidates, Arguments: encode(args)})
		},
		ReadCompleteChildren: func(ctx context.Context, tool string, args json.RawMessage) (agentwire.CallAnswer, bool, error) {
			answer, err := readIssue(ctx, tool, args)
			return answer, answer.CompleteChildren, err
		},
	}
	if w.agent.config.Model.ID != "" {
		ports.Prose = func(ctx context.Context, draft agentloop.Request) (agentloop.Result, error) {
			return w.planProse(ctx, level, draft)
		}
	}
	proposal, clarify, err := goingjudge.Plan(ctx, goingjudge.Input{Words: w.run.Words, PageIssue: page.Issue}, ports, confidence)
	if errors.Is(err, goingjudge.ErrIncompleteChildren) {
		return agentwire.StateFailed, ReasonIncompleteChildren, nil, nil
	}
	if err != nil {
		return "", "", nil, err
	}
	if clarify != nil {
		reply := clarify.Question
		if len(clarify.Choices) > 0 {
			reply += "\n\n- " + strings.Join(clarify.Choices, "\n- ")
		}
		w.turn.WorkingMS = time.Since(w.began).Milliseconds()
		frame := agentwire.Frame{Name: "reply", Data: encode(map[string]any{
			"step": step, "text": reply, "tools": []string{}, "labels": []string{},
		})}
		err := w.save(ctx, step, agentwire.StepModel, savedProse{Text: reply, Used: w.turn, Clarification: true}, note(reply), frame)
		return agentwire.StateDone, "", nil, err
	}
	if proposal == nil {
		return "", "", nil, errors.New("the typed planner did not return a draft or a question")
	}
	if err := ctx.Err(); err != nil {
		return "", "", nil, err
	}
	w.turn.WorkingMS = time.Since(w.began).Milliseconds()
	answer, err := w.call(ctx, agentwire.CallRequest{Kind: agentwire.KindPlan, Step: step, Proposal: proposal, ParkPlan: &w.turn})
	if err != nil {
		return "", "", nil, err
	}
	if answer.Status != http.StatusOK {
		return "", "", nil, errors.New("Dispatch did not keep the plan")
	}
	return agentwire.StateWaiting, "", nil, nil
}

func (w *worker) applyPlan(ctx context.Context, step int) (string, string, []string, error) {
	failed := false
	for _, row := range w.run.Rows {
		answer, err := w.call(ctx, agentwire.CallRequest{
			Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool,
			Arguments: row.Arguments, Step: step, Call: 1,
		})
		if err != nil {
			var refusal *agentwire.Error
			if errors.As(err, &refusal) {
				switch refusal.Code {
				case agentwire.CodeRowWaits:
					return agentwire.StateWaiting, "", nil, nil
				case agentwire.CodeRowSkipped:
					failed = true
					step++
					continue
				}
			}
			return "", "", nil, err
		}
		if answer.Status < 200 || answer.Status >= 300 || answer.Cut {
			failed = true
			step++
			continue
		}
		body := map[string]any{
			"call":   map[string]any{"tool": row.Tool, "arguments": row.Arguments},
			"result": fmt.Sprintf("step %d, call 1: status %d\n%s", step, answer.Status, answer.Body),
		}
		if err := w.save(ctx, step, agentwire.StepTool, body, "Applied approved change"); err != nil {
			return "", "", nil, err
		}
		step++
	}
	if failed {
		return agentwire.StateFailed, agentwire.CodeCallFailed, nil, nil
	}
	return agentwire.StateDone, "", nil, nil
}

func (w *worker) planDecision(ctx context.Context, req agentloop.DecideRequest) (agentloop.DecideResult, error) {
	answer, err := w.call(ctx, agentwire.CallRequest{Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: req.State, Questions: req.Questions}})
	if err != nil {
		return agentloop.DecideResult{}, err
	}
	if answer.Status != http.StatusOK || answer.Decision == nil {
		return agentloop.DecideResult{}, errors.New("Dispatch did not return a typed decision")
	}
	// The server has already charged this batch. Keep the live count for
	// subsequent prose, but do not report it as worker usage a second time.
	w.used.Calls = answer.Decision.CallsUsed
	return agentloop.DecideResult{Answers: answer.Decision.Answers, Fault: answer.Decision.Fault}, nil
}

func (w *worker) planProse(ctx context.Context, level Level, draft agentloop.Request) (agentloop.Result, error) {
	if w.used.Calls+w.turn.Calls >= level.Calls {
		return agentloop.Result{}, &agentwire.Error{Code: agentwire.CodeCallBudget, Message: "no call remains to draft prose"}
	}
	request := level.request(w.agent.config.Model, w.used)
	request.System, request.Input = draft.System, draft.Input
	lease := agentwire.Lease{Run: w.run.ID, LeaseToken: w.run.LeaseToken}
	var authorityError error
	var authorized bool
	request.Model.Endpoint.Token = func(ctx context.Context) (string, error) {
		token, err := w.agent.client.Chat(ctx, lease)
		if err != nil {
			authorityError = err
		} else {
			authorized = true
		}
		return token, err
	}
	estimate := level.estimate(going.PromptChars(request.System, request.Input, nil))
	var drawn int
	request.Model = w.agent.pacer.Paced(request.Model, func() int { return estimate }, func(charge going.Charge) {
		w.turn.PaceMS += charge.Held.Milliseconds()
		drawn += charge.Drawn
	})
	started := time.Now()
	result, err := agentloop.Run(ctx, request)
	w.turn.ModelMS += time.Since(started).Milliseconds()
	if authorized {
		w.turn.Calls++
	}
	w.turn.Tokens += result.Usage.Output
	w.agent.pacer.Owe(going.SpentTokens(result.Usage) - drawn)
	if authorityError != nil {
		return agentloop.Result{}, authorityError
	}
	if err != nil {
		return agentloop.Result{}, err
	}
	return result, nil
}
