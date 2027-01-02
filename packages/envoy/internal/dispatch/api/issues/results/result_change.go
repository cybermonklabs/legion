package results

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	resultops "github.com/sjawhar/envoy/dispatchops/results"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (h resultHandlers) change(ctx context.Context, in *resultops.ChangeInput) (*resultops.ReadOutput, error) {
	s, body := &Server{Server: h.server()}, in.Body
	caller, err := changer(in.Callers(), body)
	if err == nil {
		err = s.refuseUnreadResult(ctx, caller, in.ID)
	}
	if err == nil {
		err = body.Refusal()
	}
	if err != nil {
		return nil, err
	}
	writer, err := in.Callers().From(body.Actor)
	if err != nil {
		return nil, err
	}
	actor := writer.(model.Actor)
	if body.Retracted != nil {
		err = s.retract(ctx, caller, actor, in.ID, body)
	} else {
		_, err = s.checks().SupersedeResult(ctx, in.ID, displaymodel.CheckResultSupersession{
			Supersedes: *body.Supersedes, Reason: body.Reason, Actor: actor,
			EarlierContext: *body.EarlierContext, LaterContext: *body.LaterContext, LegacyBranchesAttested: body.AttestLegacyBranches,
		}, core.TieOf(caller))
	}
	if err != nil {
		return nil, unfitValue(err)
	}
	row, err := s.readResult(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	rows := []resultops.ListedResult{row}
	if err := s.completeResults(ctx, resultops.Form{}, row.CheckIssueKey, rows); err != nil {
		return nil, err
	}
	return &resultops.ReadOutput{Body: rows[0]}, nil
}

// recordingProject is the project of the issue that the result of the path was recorded on, and whether it is private.
func (h resultHandlers) recordingProject(ctx context.Context, path routing.PathValues) (string, bool, error) {
	s := h.server()
	return requestkit.Of(s).ProjectOfCheckResult(ctx, s.Deps.Store.Pool, path)
}

func (s *Server) checks() *checks.Server { return &checks.Server{Server: s.Server} }

func (s *Server) retract(ctx context.Context, caller, actor model.Actor, id string, body resultops.ChangeBody) error {
	reason := checks.RetractionReason(body.Reason)
	if err := checks.RetractionReasonRefusal(reason); err != nil {
		return err
	}
	_, err := s.checks().RetractResult(ctx, checks.Retraction{
		ResultID: id, Reason: reason, Actor: actor, Person: caller.Credential.Holds(model.ScopePerson), CallerProject: core.TieOf(caller),
		Unchanged: checks.RetractionUnchangedBy(checks.RetractResultStateInput{Actor: body.Actor, State: "retracted", Reason: reason}, actor),
	})
	return err
}

// unfitValue is err with the one code for a value that does not fit, where the older address of a change has its own.
func unfitValue(err error) error {
	refused, is := errors.AsType[*apicode.Refused](err)
	if is && (refused.Code == apicode.RetractionInput || refused.Code == apicode.ResultSupersessionInput) {
		return apicode.Refuse(apicode.InvalidInput, "%s", refused.Message)
	}
	return err
}

// changer is the caller of a request for the change that body names, and the refusal of one who may not ask for it.
func changer(callers routing.Callers, body resultops.ChangeBody) (model.Actor, error) {
	admitted, human, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, err
	}
	caller := admitted.(model.Actor)
	if body.Supersedes != nil && body.Retracted == nil {
		err = checks.SupersessionRefusal(caller, human, body.AttestLegacyBranches)
	}
	return caller, err
}

// refuseUnreadResult answers a result that caller does not read as an id that no result has, and a caller whose token is
// held to one project with the refusal of that project.
func (s *Server) refuseUnreadResult(ctx context.Context, caller model.Actor, id string) error {
	missing := resultops.Missing(id)
	viewer, err := s.RequestViewer(core.WithRequestViewer(ctx, caller))
	if err != nil {
		return err
	}
	found, sees, err := core.ReadCallerRow(ctx, s.Deps.Store.Pool, routing.ProjectPathResult, resultPath(id), viewer)
	switch tie := core.TieOf(caller); {
	case err != nil:
		return err
	case found && sees:
	case tie.Tied():
		return core.OutsideScopeRefusal(tie, caller.Credential != nil && caller.Credential.Delegated)
	default:
		return missing
	}
	core.MarkReadCheckPassed(ctx)
	if _, err := uuid.Parse(id); err != nil {
		return missing
	}
	return nil
}

// resultPath is the path of the result with this id.
type resultPath string

func (id resultPath) PathValue(string) string { return string(id) }

// admitKeyedChange holds a request with an Idempotency-Key to its caller before the key is read, since the agents of a
// person share their keys.
func (h resultHandlers) admitKeyedChange(_ context.Context, request *routing.Request) error {
	var body resultops.ChangeBody
	if json.Unmarshal(request.Raw, &body) != nil {
		return nil
	}
	_, err := changer(request.Callers, body)
	return err
}

// keptChange is the kept answer of a change without what its caller does not see now. It refuses the repeat of a
// replacement as it refuses a new one.
func (h resultHandlers) keptChange(ctx context.Context, request *routing.Request, stored []byte) ([]byte, error) {
	s := &Server{Server: h.server()}
	var body resultops.ChangeBody
	var kept resultops.ListedResult
	if err := json.Unmarshal(request.Raw, &body); err != nil {
		return nil, fmt.Errorf("decode a repeated change of a result: %w", err)
	}
	if err := json.Unmarshal(stored, &kept); err != nil {
		return nil, fmt.Errorf("decode a kept result: %w", err)
	}
	var unseen []string
	if kept.Supersession != nil {
		if body.Supersedes != nil {
			if err := s.checks().RefuseKeptSupersession(ctx, *kept.Supersession); err != nil {
				return nil, unfitValue(err)
			}
		}
		if err := core.WithholdUnseenSupersession(ctx, s.Deps.Store.Pool, &kept.CheckResult); err != nil {
			return nil, err
		}
		if kept.Supersession == nil {
			unseen = append(unseen, "supersession")
		}
	}
	if kept.SupersededBy != "" {
		seen, err := core.SeesResult(ctx, s.Deps.Store.Pool, kept.SupersededBy)
		if err != nil {
			return nil, err
		}
		if !seen {
			unseen = append(unseen, "superseded_by")
		}
	}
	if len(unseen) == 0 {
		return stored, nil
	}
	return contracts.WithoutMembers(stored, unseen...)
}
