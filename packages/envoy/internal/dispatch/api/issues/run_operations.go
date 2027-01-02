package issues

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/runs"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var errRunHasNoReport = core.Errorf(apicode.RunHasNoReport, "the run has no report")

// RunOperations binds the operations on the runs of an issue's tasks to handlers that run on the server that server
// answers.
func RunOperations(server func() *core.Server) []routing.Binding {
	handle := runHandlers{server}
	return []routing.Binding{
		routing.Bind(runs.ReadReport, handle.readReport, routing.Hooks{}),
		routing.Bind(runs.BindLaunch, handle.bindLaunch, routing.Hooks{Project: handle.projectOfIssue}),
		routing.Bind(runs.ReadTask, handle.readTask, routing.Hooks{}),
	}
}

type runHandlers struct{ server func() *core.Server }

func (h runHandlers) readReport(ctx context.Context, in *runs.ReadReportInput) (*runs.ReadReportAnswer, error) {
	receipt, missing := in.Receipt, legionkit.ErrReportMissing
	if receipt == runs.LatestReceipt {
		receipt, missing = "", errRunHasNoReport
	}
	writer, err := core.WriterOf(in.Callers(), nil)
	if err != nil {
		return nil, err
	}
	target, err := core.NewRunReportTarget(in.Key, in.Run, receipt)
	if err != nil {
		return nil, err
	}
	read, err := (&Server{Server: h.server()}).readRunReport(ctx, writer, target, missing, in.Trees == "1")
	if err != nil {
		return nil, err
	}
	return &runs.ReadReportAnswer{Body: read}, nil
}

func (h runHandlers) projectOfIssue(ctx context.Context, path routing.PathValues) (project string, private bool, err error) {
	s := h.server()
	return requestkit.Of(s).ProjectOfIssue(ctx, s.Database(), path)
}

func (h runHandlers) bindLaunch(ctx context.Context, in *runs.BindLaunchInput) (*runs.BindLaunchAnswer, error) {
	s := &Server{Server: h.server()}
	write, err := newRunReportWrite(in.Callers(), in.Key, in.Run, "")
	if err != nil {
		return nil, err
	}
	prepare, bind := s.runLaunchSteps(submittedLaunch{Binding: in.Body, named: in.Number, writeRoute: in.ReportWriteRoute})
	bound, err := s.writeRunReport(ctx, write, true, prepare, bind)
	if err != nil {
		return nil, err
	}
	// A launch of a step run, which holds no placement, answers an empty object.
	confirmation, _ := bound.(report.Confirmation)
	return &runs.BindLaunchAnswer{Body: confirmation}, nil
}

func (h runHandlers) readTask(ctx context.Context, in *runs.ReadTaskInput) (*runs.ReadTaskAnswer, error) {
	s := &Server{Server: h.server()}
	writer, err := core.WriterOf(in.Callers(), nil)
	if err != nil {
		return nil, err
	}
	task, err := core.InWriteSchema(ctx, s.Server, func(ctx context.Context) (report.AgentTask, error) {
		return s.agentTask(ctx, writer, in.Session, in.Reported)
	})
	if err != nil {
		return nil, err
	}
	return &runs.ReadTaskAnswer{Body: task}, nil
}

// newRunReportWrite is the write of an operation on a run, for writeRunReport.
func newRunReportWrite(callers routing.Callers, issue, run, receipt string) (runReportWrite, error) {
	writer, err := core.WriterOf(callers, nil)
	if err != nil {
		return runReportWrite{}, err
	}
	target, err := core.NewRunReportTarget(issue, run, receipt)
	if err != nil {
		return runReportWrite{}, err
	}
	return runReportWrite{RunReportTarget: target, writer: writer, recheck: callers.Recheck}, nil
}
