package issues

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/issueacts"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueActs binds the acts on an issue's plan, reports and launches to handlers that run on the server that server answers.
func IssueActs(server func() *core.Server) []routing.Binding {
	handle, hooks := issueActs{server}, core.IssueProjectHooks(server)
	return []routing.Binding{
		routing.Bind(issueacts.SelectPlan, handle.selectPlan, hooks),
		routing.Bind(issueacts.SettleReport, handle.settleReport, hooks),
		routing.Bind(issueacts.EndLaunch, handle.endLaunch, hooks),
		routing.Bind(issueacts.ReadLaunch, handle.readLaunch, hooks),
		routing.Bind(issueacts.RecordExecution, handle.recordExecution, hooks),
	}
}

type issueActs struct{ server func() *core.Server }

func (h issueActs) writeReport(ctx context.Context, daemonOnly bool, run func(*runReportWrite) (any, error), path ...string) (any, error) {
	s := &Server{Server: h.server()}
	answer, err := core.UnderWriteSchema(s.Server, ctx, func(ctx context.Context) (any, error) {
		return s.writeRunReport(core.OperationRequest(ctx, path...), daemonOnly, nil, run)
	})
	return answer, core.SharedInputRefusal(err)
}

func (h issueActs) settleReport(ctx context.Context, in *issueacts.SettleReportInput) (*issueacts.SettleReportAnswer, error) {
	settle := applyReport
	switch {
	case in.Body.State == report.Returned:
		settle = returnReport(in.Body.Reason)
	case in.Body.Reason != "":
		return nil, apicode.RefuseInput("reason", apicode.InvalidInput, "an applied report takes no reason")
	}
	settled, err := h.writeReport(ctx, true, settle, "key", "run", "receipt")
	if err != nil {
		return nil, err
	}
	return &issueacts.SettleReportAnswer{Body: settled.(report.Receipt)}, nil
}

func (h issueActs) endLaunch(ctx context.Context, in *issueacts.EndLaunchInput) (*issueacts.EndLaunchAnswer, error) {
	var end runLaunchRetirementQuery
	switch in.Body.State {
	case report.LaunchCancelled:
		end.Cancel = true
	case report.LaunchSealed:
		end.Downgrade = true
	case report.CheckoutMismatch:
		end.Result = report.CheckoutMismatch
	}
	if in.Body.BindingID != "" && end.Result == "" {
		return nil, apicode.RefuseInput("binding_id", apicode.InvalidInput, "binding_id is for checkout_mismatch alone")
	}
	ended, err := h.writeReport(ctx, true, func(write *runReportWrite) (any, error) {
		return (&Server{Server: h.server()}).retireReportLaunch(write, end, in.Body.BindingID)
	}, "key", "run", "number")
	if err != nil {
		return nil, err
	}
	return &issueacts.EndLaunchAnswer{Body: ended.(report.Retirement)}, nil
}

func (h issueActs) readLaunch(ctx context.Context, in *issueacts.ReadLaunchInput) (*issueacts.ReadLaunchAnswer, error) {
	eligible, err := (&Server{Server: h.server()}).readTaskLaunch(core.OperationRequest(ctx, "key", "run", "number"), in.Task)
	if err != nil {
		return nil, core.SharedInputRefusal(err)
	}
	return &issueacts.ReadLaunchAnswer{Body: eligible}, nil
}

func (h issueActs) recordExecution(ctx context.Context, in *issueacts.RecordExecutionInput) (*issueacts.RecordExecutionAnswer, error) {
	recorded, err := h.writeReport(ctx, false, (&Server{Server: h.server()}).recordTaskLaunchExecution(in.Body), "key", "run", "number")
	if err != nil {
		return nil, err
	}
	return &issueacts.RecordExecutionAnswer{Body: recorded.(report.LaunchExecutionReceipt)}, nil
}

func (h issueActs) selectPlan(ctx context.Context, in *issueacts.SelectPlanInput) (*issueacts.SelectPlanAnswer, error) {
	s := &Server{Server: h.server()}
	if err := s.RefuseUnseenIssueV2(ctx, in.Key); err != nil {
		return nil, err
	}
	input, err := s.readDocumentTasks(ctx, in.Key, core.SelectedPlan(in.Body))
	if err != nil {
		return nil, err
	}
	gitHub := planGitHubReads{pulls: originalTaskPulls{}}
	record, err := core.UnderWriteSchema(s.Server, ctx, func(ctx context.Context) (model.PlanRecord, error) {
		return s.putIssuePlanUnderSchema(core.OperationRequest(ctx, "key"), in.Body.ID, input, repeatsPlan(input), &gitHub)
	})
	if err != nil {
		return nil, err
	}
	return &issueacts.SelectPlanAnswer{Body: record}, nil
}
