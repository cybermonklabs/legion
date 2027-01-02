package documents

import (
	"cmp"
	"context"

	"github.com/sjawhar/envoy/dispatchops/approvals"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// ApprovalOperations binds the operations of package approvals whose path names a document to handlers that
// run on the server that server answers.
func ApprovalOperations(server func() *core.Server) []routing.Binding {
	handle, hooks := approvalHandlers{server}, requestkit.DocumentHooks(server)
	return []routing.Binding{
		routing.Bind(approvals.Request, handle.request, hooks),
		routing.Bind(approvals.ReviewPlan, handle.reviewPlan, hooks),
	}
}

type approvalHandlers struct{ server func() *core.Server }

func (h approvalHandlers) request(ctx context.Context, in *approvals.RequestInput) (*approvals.RequestAnswer, error) {
	s, input := &Server{Server: h.server()}, cmp.Or(in.Body, &approvals.ApprovalRequestInput{})
	document, err := documentkit.LoadLiveArtifactRowByID(ctx, s.Deps.Store.Pool, in.ID)
	if err != nil {
		return nil, err
	}
	summary, err := ApprovalSummaryOf(input.Summary)
	if err != nil {
		return nil, err
	}
	actor, err := in.Callers().From(input.Actor)
	if err != nil {
		return nil, err
	}
	caller, _, _ := core.AdmittedCallerIn(ctx)
	written := apiasks.Of(s.Server).AskRoutes().WrittenBy(caller)
	call, _ := routing.RequestOf(ctx)
	trees := texttrees.WantedBy(call.Headers)
	requested, err := s.requestApproval(ctx, approvalRequest{
		document: document, actor: actor.(model.Actor), summary: summary, withVerification: input.IncludeVerification,
		trees: trees, readBack: written.ReadBack,
	})
	if err != nil {
		return nil, err
	}
	answer := requested.answer
	reply := approvals.ApprovalRequestV2{
		ArtifactID: answer.ArtifactID, Version: answer.Version, Approval: answer.Approval,
		Coverage: answer.Coverage, CoverageUnread: answer.CoverageUnread, IndexOwed: answer.IndexOwed, SpecForm: answer.SpecForm,
	}
	if answer.Ask != nil {
		ask, err := written.Shown(ctx, trees)
		if err != nil {
			return nil, err
		}
		reply.Ask = &ask
	}
	return &approvals.RequestAnswer{Status: requested.status, Body: reply}, nil
}

func (h approvalHandlers) reviewPlan(ctx context.Context, in *approvals.ReviewPlanInput) (*approvals.ReviewPlanAnswer, error) {
	s := &Server{Server: h.server()}
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	review, err := s.recordPlanReview(ctx, in.ID, actor.(model.Actor), in.Body.Version)
	if err != nil {
		return nil, err
	}
	return &approvals.ReviewPlanAnswer{Body: review}, nil
}
