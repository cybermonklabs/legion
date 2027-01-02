package legion

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/issueacts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueActs binds the acts on an issue's tasks and waits to handlers that run on the server that server
// answers.
func IssueActs(server func() *core.Server) []routing.Binding {
	handle, hooks := issueActs{server}, core.IssueProjectHooks(server)
	return []routing.Binding{
		routing.Bind(issueacts.EndWait, handle.endWait, hooks),
	}
}

type issueActs struct{ server func() *core.Server }

func (h issueActs) endWait(ctx context.Context, in *issueacts.EndWaitInput) (*issueacts.EndWaitAnswer, error) {
	s := &Server{Server: h.server()}
	wait, err := s.endWait(core.OperationRequest(ctx, "key", "id"), in.Body)
	if err != nil {
		return nil, core.SharedInputRefusal(err)
	}
	return &issueacts.EndWaitAnswer{Body: wait}, nil
}
