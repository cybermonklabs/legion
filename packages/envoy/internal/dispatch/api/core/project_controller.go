package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

type ProjectControllerInput struct {
	Session       json.RawMessage `json:"session" required:"true"`
	StatusSession json.RawMessage `json:"status_session"`
	Revision      json.RawMessage `json:"revision"`
	Actor         *model.Actor    `json:"actor"`
}

func (writer IssueWriter) ProvesProjectDaemon(project string) bool {
	return writer.Actor.Proven && CredentialProvesSession(writer.Actor) &&
		writer.Actor.ID == LegionDaemonSessionPrefix+project && writer.CallerProject == project &&
		writer.Credential.Holds(model.ScopeLegionStatus) && writer.Credential.Session == writer.Actor.ID &&
		!writer.Credential.Holds(model.ScopePerson)
}

const (
	controllerStatusSessionSelect = `select 1 from project_controllers where project_key = $1 and status_session = $2`
	controllerP0SessionSelect     = `select 1 from project_controllers where project_key = $1 and session = $2`
)

func projectStatusControllerMatches(ctx context.Context, q Queryer, writer IssueWriter, project string) (bool, error) {
	return projectControllerMatches(ctx, q, writer, project, controllerStatusSessionSelect)
}

func lockProjectStatusControllerMatch(ctx context.Context, q Queryer, writer IssueWriter, project string) (bool, error) {
	return projectControllerMatches(ctx, q, writer, project, controllerStatusSessionSelect+` for share`)
}

func projectP0ControllerMatches(ctx context.Context, q Queryer, writer IssueWriter, project string) (bool, error) {
	defer AuthTimeOf(ctx).Span()()
	return projectControllerMatches(ctx, q, writer, project, controllerP0SessionSelect)
}

func LockProjectP0ControllerMatch(ctx context.Context, q Queryer, project, session string) (bool, error) {
	defer AuthTimeOf(ctx).Span()()
	return queryProjectControllerMatch(ctx, q, controllerP0SessionSelect+` for share`, project, session)
}

func readProjectP0ControllerMatch(ctx context.Context, q Queryer, project, session string) (bool, error) {
	defer AuthTimeOf(ctx).Span()()
	return queryProjectControllerMatch(ctx, q, controllerP0SessionSelect, project, session)
}

func projectControllerMatches(ctx context.Context, q Queryer, writer IssueWriter, project, statement string) (bool, error) {
	if !writer.Actor.Proven || !CredentialProvesSession(writer.Actor) ||
		(writer.CallerProject != "" && writer.CallerProject != project) {
		return false, nil
	}
	return queryProjectControllerMatch(ctx, q, statement, project, writer.Actor.ID)
}

func queryProjectControllerMatch(ctx context.Context, q Queryer, statement, project, session string) (bool, error) {
	var matched int
	err := q.QueryRow(ctx, statement, project, session).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check the controller of %s: %w", project, err)
	}
	return true, nil
}

const ControllerPublicationRefusal = "only this project's Legion daemon can publish a controller, with its own broker credential holding legion-status"

func ControllerSessions(r *http.Request, input ProjectControllerInput) (session, statusSession *string, invalid string) {
	session, sent, err := controllerSessionInput(r, "session", input.Session)
	if !sent || err != nil {
		return nil, nil, "session must be a non-empty session ID or null"
	}
	statusSession, sent, err = controllerSessionInput(r, "status_session", input.StatusSession)
	if err != nil {
		return nil, nil, "status_session must be a non-empty session ID or null"
	}
	if !sent {
		statusSession = session
	}
	if session != nil && statusSession != nil && *session != *statusSession {
		return nil, nil, "session and status_session must name the same controller when both are non-null"
	}
	return session, statusSession, ""
}

func controllerClears(r *http.Request, input ProjectControllerInput) bool {
	session, statusSession, invalid := ControllerSessions(r, input)
	return invalid == "" && session == nil && statusSession == nil
}

func refuseControllerWriter(_ *Server, w http.ResponseWriter, r *http.Request, rule CallerRule) {
	message := ControllerPublicationRefusal
	if decoded, ok := DecodedV2(r); ok && decoded.BodyRead {
		if input, ok := decoded.Body.(ProjectControllerInput); ok && controllerClears(r, input) {
			message = "only this project's Legion daemon, with its own broker credential holding legion-status, or a person, with a credential holding the " +
				model.ScopePerson + " scope, can clear its controller"
		}
	}
	WriteError(w, r, CallerRuleRefusalCode(rule), message)
}

func controllerSessionInput(r *http.Request, field string, raw json.RawMessage) (session *string, sent bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var session string
		if err := json.Unmarshal(raw, &session); err != nil {
			return nil, err
		}
		apiform.WarnLoneCR(r.Context(), field, session)
		if session == "" || strings.TrimSpace(session) != session {
			return nil, errors.New("the session ID is empty or has spaces around it")
		}
		return &session, nil
	})
}
