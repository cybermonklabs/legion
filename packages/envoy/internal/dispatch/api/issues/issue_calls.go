package issues

import (
	"context"
	"net/url"

	"github.com/sjawhar/envoy/dispatchops/issuecalls"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// IssueCallOperations binds the calls about an issue that write to its runs to handlers that run on
// the server that server answers.
func IssueCallOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{reportBinding(reportCalls{server})}
}

func reportBinding(calls reportCalls) routing.Binding {
	return routing.Bind(issuecalls.Report, calls.take, routing.Hooks{
		Project:            calls.project,
		AuthorizeBeforeRun: calls.authorize, AuthorizeRequestKey: calls.authorize,
		BeforeClaim: calls.decided, KeepsDecision: calls.keepsDecision,
		Recovery: routing.Recover(calls.replay, routing.ReplaysEach),
	})
}

type reportCalls struct{ server func() *core.Server }

func (calls reportCalls) on() *Server { return &Server{Server: calls.server()} }

func (calls reportCalls) project(ctx context.Context, path routing.PathValues) (project string, private bool, err error) {
	return core.IssueProject(ctx, calls.server().Database(), path.PathValue("key"))
}

func (calls reportCalls) take(ctx context.Context, in *issuecalls.ReportInput) (*issuecalls.ReportAnswer, error) {
	request, _ := routing.RequestOf(ctx)
	write, err := sentReport(ctx, request)
	if err != nil {
		return nil, err
	}
	s := calls.on()
	answer, err := s.writeRunReport(ctx, write, false, nil, s.takeRunReport)
	if err != nil {
		return nil, err
	}
	return &issuecalls.ReportAnswer{Body: answer.(report.Receipt)}, nil
}

func (calls reportCalls) authorize(ctx context.Context, request *routing.Request) error {
	sent, err := sentReport(ctx, request)
	if err != nil {
		return err
	}
	return calls.on().checkRunReportKeyCaller(ctx, sent.writer, sent.RunReportTarget, sent.submitted)
}

func (calls reportCalls) keepsDecision(ctx context.Context, _ *routing.Request, owner, key string) (bool, error) {
	return calls.on().holdsReportDecision(ctx, owner, key)
}

func (calls reportCalls) decided(ctx context.Context, request *routing.Request, owner, key, digest string) (routing.Recovered, bool, error) {
	s := calls.on()
	kept, found, err := s.readKeptReport(ctx, owner, key)
	if err != nil || !found {
		return routing.Recovered{}, false, err
	}
	sent, err := sentReport(ctx, request)
	if err != nil {
		return routing.Recovered{}, false, err
	}
	answer, replayed, err := s.keptReportAnswer(ctx, sent, kept, digest)
	return routing.Recovered{Body: answer}, replayed, err
}

func (calls reportCalls) replay(ctx context.Context, request *routing.Request, point core.RunReportRecovery) (*issuecalls.ReportAnswer, error) {
	sent, err := sentReport(ctx, request)
	if err != nil {
		return nil, err
	}
	target, err := core.NewRunReportTarget(sent.Issue, sent.Run, point.Receipt)
	if err != nil {
		return nil, err
	}
	answer, err := calls.on().replayedRunReport(ctx, sent.writer, target, sent.submitted, point.Answer, nil)
	if err != nil {
		return nil, err
	}
	return &issuecalls.ReportAnswer{Body: answer}, nil
}

func sentReport(ctx context.Context, request *routing.Request) (runReportWrite, error) {
	writer, err := core.OperationWriter(routing.WithRequest(ctx, request))
	if err != nil {
		return runReportWrite{}, err
	}
	key, run := request.PathValue("key"), request.PathValue("run")
	target, err := core.NewRunReportTarget(key, run, "")
	if err != nil {
		return runReportWrite{}, err
	}
	return runReportWrite{RunReportTarget: target, writer: writer, submitted: &submittedReport{
		method: "POST",
		Submission: request.Body.(report.Submission), key: key, run: run, query: url.Values(request.Values).Encode(),
		headers: request.Headers, raw: request.Raw, members: request.Members,
	}}, nil
}
