package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/task-state-set", Auth: authAny, Versions: onlyV2,
		Resource: "task-state-set", Kind: kindSingleton,
		Description: "Replace the issue's task-state snapshot with a newer (plan_generation, seq). " +
			"An empty tasks array clears it. Each state is waiting, running, held, passed, done, stopped or left. " +
			"A replay acknowledges the same revision. An older write acknowledges the stored revision with superseded=true. No issue event is appended. " +
			"Only a proven Legion daemon writes it, including one that runs a claim across projects. Other writers get 403 STEP_WRITER. " +
			"An invalid snapshot gets 400 INVALID_BODY. A key outside the credential's project access or of no known project gets 403 PROJECT_SCOPE.",
		Handler: s.putTaskStates,
		Body:    requestBody{Kind: bodyJSON, Type: workflowstore.TaskStatesWrite{}},
		Shape:   routeShape{Status: http.StatusOK, Response: workflowstore.TaskStatesAck{}},
		Scope:   scopeProject, ProjectOf: projectPathIssue, ProjectScopedCallers: true,
		NoCommand: "The Legion daemon publishes task states from its outbox.",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal, stepWriterRefusal,
			{Condition: apicode.TaskStatesInvalid, Code: apicode.InvalidBody}},
	}
})

func (s *server) putTaskStates(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project, scoped := s.callerProject(r)
	if !scoped || !s.callerIsProjectDaemon(r, project) {
		writeError(w, r, apicode.StepWriter, "only a proven Legion daemon can publish task states")
		return
	}
	ctx := r.Context()
	issue := r.PathValue("key")
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, ok := s.lockRecordedIssue(w, r, tx, issue); !ok {
		return
	}
	ack, err := workflowstore.PutTaskStates(ctx, tx, issue, v2Body[workflowstore.TaskStatesWrite](r))
	if errors.Is(err, workflowstore.ErrTaskStatesInput) {
		writeError(w, r, apicode.InvalidBody, err.Error())
		return
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, ack)
}
