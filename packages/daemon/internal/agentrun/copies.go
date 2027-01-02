package agentrun

import (
	"context"
	"errors"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
)

func (r *runner) agent(conn *acpclient.Conn) acp.InitializeResponse {
	agent := conn.Agent()
	session := &agent.AgentCapabilities.SessionCapabilities
	if program, copies := r.program.(Forker); !copies || !program.Forks(session.Fork) {
		session.Fork = nil
	}
	return agent
}

func (a asked) Fork(context.Context) (acp.UnstableForkSessionResponse, *acp.RequestError) {
	program, copies := a.program.(Forker)
	if !copies {
		return acp.UnstableForkSessionResponse{}, acp.NewMethodNotFound(acp.AgentMethodSessionFork)
	}
	a.mu.Lock()
	admits := a.admits()
	a.mu.Unlock()
	if !admits {
		return acp.UnstableForkSessionResponse{}, acphub.AdmissionClosed()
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
	session, refusal := a.copyOf(copied)
	if refusal != nil {
		return acp.PromptResponse{}, refusal
	}
	response, err := session.Prompt(ctx, acp.PromptRequest{Prompt: a.taken(prompt)})
	if err != nil {
		return response, refusalOf(err)
	}
	return response, nil
}

func (a asked) StopCopy(copied string) {
	session, refusal := a.copyOf(copied)
	if refusal != nil {
		return
	}
	if err := session.Cancel(a.life); err != nil {
		a.log.Error("the stop of a side question did not reach the program", "session", copied, "error", err)
	}
}

func (a asked) EndCopy(copied string) {
	session, refusal := a.copyOf(copied)
	if refusal != nil {
		return
	}
	a.mu.Lock()
	delete(a.copies, copied)
	a.mu.Unlock()
	err := session.Delete(a.life)
	if errors.Is(err, acpclient.ErrNotOffered) {
		err = session.Close(a.life)
	}
	if err != nil && a.life.Err() == nil && !errors.Is(err, acpclient.ErrLost) {
		a.log.Error("the copy of a side question is still there", "session", copied, "error", err)
	}
}

func (r *runner) copyOf(id string) (*acpclient.Session, *acp.RequestError) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if copied := r.copies[id]; copied != nil {
		return copied, nil
	}
	return nil, acp.NewRequestError(legionacp.CodeSessionNotFound, "Session not found", map[string]string{"sessionId": id})
}
