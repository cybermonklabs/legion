package results

import (
	"context"

	"github.com/sjawhar/envoy/commitid"
	resultops "github.com/sjawhar/envoy/dispatchops/results"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// ResultOperations binds the operations of the results to handlers that run on the server that server
// answers.
func ResultOperations(server func() *core.Server) []routing.Binding {
	handle := resultHandlers{server}
	return []routing.Binding{
		routing.Bind(resultops.List, handle.list, routing.Hooks{}),
		routing.Bind(resultops.Read, handle.read, routing.Hooks{}),
		routing.Bind(resultops.Change, handle.change, routing.Hooks{
			AuthorizeRequestKey: handle.admitKeyedChange, AuthorizeStoredSuccess: handle.keptChange,
		}),
	}
}

type resultHandlers struct{ server func() *core.Server }

func (h resultHandlers) list(ctx context.Context, in *resultops.ListInput) (*resultops.ListOutput, error) {
	s := &Server{Server: h.server()}
	if err := beginResultsRead(ctx, in.Form); err != nil {
		return nil, err
	}
	if in.Commit != "" && !commitid.Valid(in.Commit) {
		return nil, core.InputErrorf("commit", apicode.InvalidInput, "commit must be a commit of %s", commitid.Words)
	}
	page, err := resultops.Pages.Open(in.Address(), in.Limit)
	if err != nil {
		return nil, err
	}
	list, err := s.listResults(ctx, in.Filters, page)
	if err == nil {
		err = s.completeResults(ctx, in.Form, in.Issue, list.Items)
	}
	if err != nil {
		return nil, err
	}
	return &resultops.ListOutput{Body: list}, nil
}

func (h resultHandlers) read(ctx context.Context, in *resultops.ReadInput) (*resultops.ReadOutput, error) {
	s := &Server{Server: h.server()}
	if err := beginResultsRead(ctx, in.Form); err != nil {
		return nil, err
	}
	row, err := s.readResult(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	rows := []resultops.ListedResult{row}
	if err := s.completeResults(ctx, in.Form, row.CheckIssueKey, rows); err != nil {
		return nil, err
	}
	return &resultops.ReadOutput{Body: rows[0]}, nil
}

func beginResultsRead(ctx context.Context, form resultops.Form) error {
	request, _ := routing.RequestOf(ctx)
	httpanswer.DeclareReadBound(request.Writer(), issuekit.CheckResultsReadBound)
	if err := apiform.RefuseFormAtCut(ctx, form.Standing(), "include=standing", "where a result stands is a read of the present"); err != nil {
		return err
	}
	switch {
	case form.At == checkkit.NoCommitNamed:
		return nil
	case !form.Standing():
		return core.InputErrorf("at", apicode.InvalidInput, "at goes with include=standing, which says where each result stands")
	case !commitid.Valid(form.At):
		return core.InputErrorf("at", apicode.InvalidInput, "at must be a commit of %s", commitid.Words)
	}
	return nil
}

// completeResults adds to rows, which are results of the issue's checks, what the request wants beside what
// is stored of them.
func (s *Server) completeResults(ctx context.Context, form resultops.Form, issue string, rows []resultops.ListedResult) error {
	request, _ := routing.RequestOf(ctx)
	if form.Standing() {
		caller, _, err := request.Callers.Admitted()
		if err != nil {
			return err
		}
		credential := caller.(model.Actor).Credential
		if err := s.addStanding(ctx, issue, form.At, credential != nil && credential.ReadOnly, rows); err != nil {
			return err
		}
	}
	trees := s.ReadDisplayTrees(ctx, request.Headers.Get(texttrees.Header) == "1")
	for index := range rows {
		trees.Text(&rows[index].ObservedTree, rows[index].Observed)
	}
	trees.Resolve()
	return nil
}
