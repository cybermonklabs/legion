package legion

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/issueacts"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueActs binds the acts on an issue's tasks and waits to handlers that run on the server that server
// answers.
func IssueActs(server func() *core.Server) []routing.Binding {
	handle, hooks := issueActs{server}, core.IssueProjectHooks(server)
	return []routing.Binding{
		routing.Bind(issueacts.ReleaseTask, handle.releaseTask, hooks),
		routing.Bind(issueacts.HandBackTask, handle.handBackTask, hooks),
		routing.Bind(issueacts.EndWait, handle.endWait, hooks),
	}
}

type issueActs struct{ server func() *core.Server }

func (h issueActs) releaseTask(ctx context.Context, in *issueacts.ReleaseTaskInput) (*issueacts.ReleaseTaskAnswer, error) {
	s, input := &Server{Server: h.server()}, in.Body
	var act taskWrite
	switch {
	case input.State == report.TaskOpened && input.Attempt != "":
		return nil, apicode.RefuseInput("attempt", apicode.InvalidInput, "an open names its launches in ended, and no attempt")
	case input.State == report.TaskOpened:
		act = closeTaskAs(report.TaskCloseInput{TeamRun: input.TeamRun, ReleaseID: input.ReleaseID})
		_ = s.openTaskAs(report.TaskOpenInput{TeamRun: input.TeamRun, ReleaseID: input.ReleaseID, Ended: append([]report.LaunchEnd{}, input.Ended...), VerifiedTeamStop: input.VerifiedTeamStop})
	case input.Ended != nil || input.VerifiedTeamStop:
		return nil, apicode.RefuseInput("ended", apicode.InvalidInput, "a close takes no proof of an end: ended and verified_team_stop are an open's")
	default:
		act = closeTaskAs(report.TaskCloseInput{TeamRun: input.TeamRun, Attempt: input.Attempt, ReleaseID: input.ReleaseID})
	}
	released, err := s.writeTask(ctx, true, act)
	if err != nil {
		return nil, err
	}
	return &issueacts.ReleaseTaskAnswer{Body: released}, nil
}

func (h issueActs) handBackTask(ctx context.Context, in *issueacts.HandBackTaskInput) (*issueacts.HandBackTaskAnswer, error) {
	given, err := (&Server{Server: h.server()}).writeTask(ctx, true, handBackTaskAs(report.TaskHandBackInput{TeamRun: in.Body.TeamRun, Attempt: in.Body.Attempt, Launch: in.Body.Launch, BindingID: in.Body.BindingID, ReleaseID: in.Body.Attempt}))
	if err != nil {
		return nil, err
	}
	return &issueacts.HandBackTaskAnswer{Body: given}, nil
}

func (s *Server) writeTask(ctx context.Context, personAllowed bool, act taskWrite) (report.TaskRelease, error) {
	answer, err := core.UnderWriteSchema(s.Server, ctx, func(ctx context.Context) (any, error) {
		return s.writeTeamTask(core.OperationRequest(ctx, "key", "task"), &taskTeam{}, personAllowed, nil, act)
	})
	if err != nil {
		return report.TaskRelease{}, core.SharedInputRefusal(err)
	}
	return answer.(report.TaskRelease), nil
}

func (h issueActs) endWait(ctx context.Context, in *issueacts.EndWaitInput) (*issueacts.EndWaitAnswer, error) {
	s := &Server{Server: h.server()}
	wait, err := s.endWait(core.OperationRequest(ctx, "key", "id"), in.Body)
	if err != nil {
		return nil, core.SharedInputRefusal(err)
	}
	return &issueacts.EndWaitAnswer{Body: wait}, nil
}
