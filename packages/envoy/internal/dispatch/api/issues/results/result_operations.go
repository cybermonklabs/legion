package results

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	resultops "github.com/sjawhar/envoy/dispatchops/results"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
		routing.Bind(resultops.Record, handle.record, routing.Hooks{}),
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
	page, err := resultops.Pages.Open(in.Page())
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

func (h resultHandlers) record(ctx context.Context, in *resultops.RecordInput) (*resultops.RecordOutput, error) {
	s := &Server{Server: h.server()}
	request, _ := routing.RequestOf(ctx)
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	sent, err := resultSent(in.Body)
	if err != nil {
		return nil, err
	}
	if sent, err = storedForm(ctx, sent); err != nil {
		return nil, err
	}
	writer, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (*resultops.RecordOutput, error) {
		asked, err := s.askedResult(ctx, in.Owner().ID, core.TieOf(caller.(model.Actor)), writer.(model.Actor), sent)
		if err != nil {
			return nil, err
		}
		if request.DryRun {
			previewed, err := s.previewAskedResult(ctx, &asked)
			if err != nil {
				return nil, err
			}
			return &resultops.RecordOutput{Status: http.StatusOK, Body: resultops.PreviewedResult{Line: previewed.Line}}, nil
		}
		recorded, err := s.recordAskedResult(ctx, &asked)
		if err != nil {
			return nil, err
		}
		return &resultops.RecordOutput{Status: http.StatusCreated, Body: resultops.RecordedResult{
			Line: recorded.Line, Result: resultops.ListedResult{CheckResult: recorded.Result}, RoleNotice: recorded.RoleNotice,
		}}, nil
	})
}

func resultSent(sent resultops.NewResult) (checkkit.ResultWrite, error) {
	if sent.CarriedFrom == nil {
		if sent.Reason != "" {
			return checkkit.ResultWrite{}, core.InputErrorf("reason", apicode.ResultInput, "reason goes with carried_from, the earlier commit whose pass is carried")
		}
		return checkkit.ResultWrite{CheckResultInput: checkkit.CheckResultInput{
			Actor: sent.Actor, Check: sent.Check, Surface: sent.Surface, Run: sent.Run, RunBranch: sent.RunBranch, Observed: sent.Observed,
			Commit: sent.Commit, NegativeControl: sent.NegativeControl, Verdict: sent.Verdict,
			Failed: sent.Failed, Skipped: sent.Skipped, Excluded: sent.Excluded,
			Screenshots: sent.Screenshots, RequestID: sent.RequestID, Ran: sent.Ran,
		}}, nil
	}
	for _, member := range []struct {
		name string
		sent bool
	}{
		{"verdict", sent.Verdict != "" && sent.Verdict != "pass"},
		{"surface", sent.Surface != ""}, {"run", sent.Run != ""}, {"run_branch", sent.RunBranch != ""},
		{"observed", sent.Observed != ""}, {"negative_control", sent.NegativeControl != ""},
		{"failed", sent.Failed != 0}, {"skipped", sent.Skipped != 0}, {"excluded", sent.Excluded != 0},
		{"request_id", sent.RequestID != ""}, {"ran", sent.Ran != nil},
	} {
		if member.sent {
			return checkkit.ResultWrite{}, core.InputErrorf(member.name, apicode.ResultInput,
				"%s does not go with carried_from: a carried pass takes its words from the pass at that commit", member.name)
		}
	}
	return checkkit.CarryCheckResultInput{
		Actor: sent.Actor, Check: sent.Check, Commit: sent.Commit, CarriedFrom: *sent.CarriedFrom, Reason: sent.Reason, Screenshots: sent.Screenshots,
	}.Write()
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
	_, atCut := asof.CutFrom(ctx)
	trees := s.ReadDisplayTrees(ctx, texttrees.WantedBy(request.Headers))
	for index := range rows {
		if atCut {
			rows[index].NotCounted = checkkit.RoleNotCounted(rows[index].CheckResult)
		}
		trees.Text(&rows[index].ObservedTree, rows[index].Observed)
	}
	trees.Resolve()
	return nil
}
