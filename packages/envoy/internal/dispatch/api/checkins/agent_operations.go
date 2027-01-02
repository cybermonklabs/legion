package checkins

import (
	"cmp"
	"context"
	"strings"

	"github.com/sjawhar/envoy/dispatchops/agents"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AgentOperations binds the read of the check-ins that name an agent's session to a handler that runs on
// the server that server answers.
func AgentOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{
		routing.Bind(agents.ListCheckIns, agentHandlers{server}.checkIns, routing.Hooks{}),
	}
}

type agentHandlers struct{ server func() *core.Server }

func (h agentHandlers) checkIns(ctx context.Context, in *agents.CheckInsInput) (*agents.CheckInsAnswer, error) {
	s := &Server{Server: h.server()}
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return nil, core.ErrNoAdmittedCaller
	}
	named := &model.Actor{Kind: "session", ID: cmp.Or(strings.TrimSpace(in.Address().Query().Get("session")), in.SessionID)}
	if named.ID == in.SessionID {
		_, hidden, err := s.NamedSessionViewer(ctx, caller, named.ID)
		if err != nil {
			return nil, err
		}
		if hidden {
			return &agents.CheckInsAnswer{Body: agents.SessionCheckInsView{Now: s.CheckInClock().Now(), CheckIns: []agents.SessionCheckInView{}}}, nil
		}
	}
	acting, err := in.Callers().From(named)
	if err != nil {
		return nil, err
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		return nil, err
	}
	where := `ci.session_id = $1 and ci.state <> 'removed' and ` + access.ProjectClause("i.project_key", access.ResolveArgumentSQL("$2"))
	found, err := readCheckIns(ctx, pool, false, where, acting.(model.Actor).ID, credential)
	if err != nil {
		return nil, err
	}
	now := s.CheckInClock().Now()
	answer := agents.SessionCheckInsView{Now: now, CheckIns: make([]agents.SessionCheckInView, 0, len(found))}
	for _, one := range found {
		row := one.row
		_, next := checkins.Judge(row, nil, now)
		answer.CheckIns = append(answer.CheckIns, agents.SessionCheckInView{
			ID: row.ID, IssueKey: row.IssueKey, ThreadID: row.ThreadID, ThreadURL: checkins.ThreadURL(row.IssueKey, row.ThreadID),
			State: row.State, IssueOpen: row.IssueOpen, IntervalHours: row.IntervalHours, Prompt: row.Prompt, NextDueAt: next,
		})
	}
	return &agents.CheckInsAnswer{Body: answer}, nil
}
