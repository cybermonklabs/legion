package agentrun

import (
	"context"
	"errors"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
)

func (r *runner) agent(conn *acpclient.Conn) acp.InitializeResponse {
	agent := conn.Agent()
	if _, copies := r.program.(Forker); !copies {
		agent.AgentCapabilities.SessionCapabilities.Fork = nil
	}
	return agent
}

func (a asked) Fork(context.Context) (acp.UnstableForkSessionResponse, *acp.RequestError) {
	program, copies := a.program.(Forker)
	if !copies {
		return acp.UnstableForkSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionFork)
	}
	copied, answer, err := program.Fork(a.life, a.openSession())
	if err != nil {
		return answer, refusalOf(err)
	}
	a.mu.Lock()
	a.copies[string(copied.ID())] = copied
	a.mu.Unlock()
	answer.ConfigOptions = a.withoutPlan(answer.ConfigOptions)
	if answer.Modes != nil {
		modes := *answer.Modes
		modes.AvailableModes = withoutPlanMode(modes.AvailableModes)
		answer.Modes = &modes
	}
	return answer, nil
}

func (a asked) PromptCopy(ctx context.Context, copied string, prompt []acp.ContentBlock) (acp.PromptResponse, *acp.RequestError) {
	if reason := a.program.Withholds()[commandIn(prompt)]; reason != "" {
		return acp.PromptResponse{}, acp.NewInvalidRequest(map[string]string{"reason": reason})
	}
	response, err := a.copyOf(copied).Prompt(ctx, acp.PromptRequest{Prompt: a.taken(prompt)})
	if err != nil {
		return response, refusalOf(err)
	}
	return response, nil
}

func (a asked) StopCopy(copied string) {
	if err := a.copyOf(copied).Cancel(a.life); err != nil {
		a.log.Error("the stop of a side question did not reach the program", "session", copied, "error", err)
	}
}

func (a asked) EndCopy(copied string) {
	session := a.copyOf(copied)
	a.mu.Lock()
	delete(a.copies, copied)
	a.mu.Unlock()
	if err := session.Delete(a.life); err != nil && a.life.Err() == nil && !errors.Is(err, acpclient.ErrLost) {
		a.log.Error("the copy of a side question is still there", "session", copied, "error", err)
	}
}

func (r *runner) copyOf(id string) *acpclient.Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.copies[id]
}
