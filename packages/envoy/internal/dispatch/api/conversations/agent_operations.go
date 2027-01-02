package conversations

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/dispatchops/agents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// AgentOperations binds the change of an agent's session, the stop of its turn and the read of what
// people wrote to it to handlers that run on the server that server answers.
func AgentOperations(server func() *core.Server) []routing.Binding {
	handle := agentHandlers{server}
	return []routing.Binding{
		routing.Bind(agents.Change, handle.change, routing.Hooks{}),
		routing.Bind(agents.Interrupt, handle.interrupt, routing.Hooks{
			Recovery: routing.Recover(handle.repeatedInterrupt, routing.ReplaysLost),
		}),
		routing.Bind(agents.ListAnswers, handle.answers, routing.Hooks{}),
	}
}

type agentHandlers struct{ server func() *core.Server }

func (h agentHandlers) change(ctx context.Context, in *agents.ChangeInput) (*agents.ChangeAnswer, error) {
	session, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	held := in.Body.HeldMessages
	if err := (&Server{Server: h.server()}).writeHeldMessages(ctx, session.(model.Actor), held); err != nil {
		return nil, err
	}
	return &agents.ChangeAnswer{Body: agents.AgentSettingResponse{Outcome: "set", HeldMessages: &held}}, nil
}

func (h agentHandlers) interrupt(ctx context.Context, in *agents.InterruptInput) (*agents.InterruptAnswer, error) {
	return (&Server{Server: h.server()}).interruptAgent(ctx, in)
}

func (h agentHandlers) repeatedInterrupt(ctx context.Context, request *routing.Request, point core.InterruptRecovery) (*agents.InterruptAnswer, error) {
	return (&Server{Server: h.server()}).replayAgentInterrupt(ctx, request, point)
}

func (h agentHandlers) answers(ctx context.Context, in *agents.AnswersInput) (*agents.AnswersAnswer, error) {
	s := &Server{Server: h.server()}
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return nil, core.ErrNoAdmittedCaller
	}
	session, err := core.RequestSessionID(core.StepPath{"session_id": in.SessionID})
	if err != nil {
		return nil, err
	}
	hidden, err := s.refuseAnswersOfAnotherPerson(ctx, caller, session)
	if err != nil {
		return nil, err
	}
	now, atCut := s.answersTime(ctx)
	from := now.Add(-sessionAnswersWindow)
	if in.From.Set {
		if from, err = sessionAnswersStart("from", in.From.Value, now, atCut); err != nil {
			return nil, err
		}
	}
	if in.To.Set && !in.To.Value.After(from) {
		return nil, core.Errorf(apicode.InvalidQuery, "to must be after from")
	}
	if err := s.recordAnswersRead(ctx, session, hidden); err != nil {
		return nil, err
	}
	items := []model.SessionAnswer{}
	if !hidden && !from.After(now) {
		viewer, err := s.ViewerAt(ctx, caller)
		if err != nil {
			return nil, err
		}
		items, err = sessionanswers.List(ctx, s.Deps.Store.Pool, viewer, session, from, in.CommandOutcomes, true)
		if err != nil {
			return nil, err
		}
	}
	answer := agents.SessionAnswersV2{SessionID: session, From: from}
	if in.To.Set {
		answer.To = &in.To.Value
		items = slices.DeleteFunc(items, func(item model.SessionAnswer) bool { return !item.At.Before(in.To.Value) })
	}
	paged := routing.PageOf(items, routing.PageQuery{Limit: in.Limit, Offset: in.Offset})
	if in.MaxChars.Set {
		paged.Items = sessionAnswersWithin(paged.Items, in.MaxChars.Value)
	}
	answer.Page = core.Page[displaymodel.SessionAnswerWithTrees]{
		Items: displaymodel.SessionAnswersWithTrees(paged.Items), Total: paged.Total, Limit: paged.Limit, Offset: paged.Offset,
	}
	request, _ := routing.RequestOf(ctx)
	trees := texttrees.WantedBy(request.Headers)
	if err := s.sessionAnswersAtTheCut(ctx, answer.Items, trees); err != nil {
		return nil, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	shapeSessionAnswers(reader, answer.Items)
	reader.Resolve()
	return &agents.AnswersAnswer{Body: answer}, nil
}
