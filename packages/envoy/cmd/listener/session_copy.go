package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const projectField = "project"

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func projectRefusal(r *http.Request, dispatchPrincipal string, request listenerwire.SendRequest) string {
	if request.Project == "" {
		return ""
	}
	if refusal := dispatchFieldRefusal(r, dispatchPrincipal, projectField); refusal != "" {
		return refusal
	}
	if request.Source != "dispatch" {
		return projectField + " is taken only on a send whose source is dispatch"
	}
	if request.Project != contracts.NoProject && !projectKey.MatchString(request.Project) {
		return fmt.Sprintf("%s %q is neither %s, for no project, nor a project key: %s",
			projectField, request.Project, contracts.NoProject, contracts.ProjectKeyRule)
	}
	return ""
}

type sessionCopy struct {
	subject string
	msgID   string
}

func placeSessionCopy(logger *logging.Logger, item *contracts.Envelope, session, project string, keyed bool) sessionCopy {
	agent := contracts.LegacyAgentSubject(session)
	placed := sessionCopy{subject: agent, msgID: bus.StoredMsgID(*item)}
	if keyed {
		placed.msgID = bus.KeyedMsgID(*item, agent)
	}
	if project == "" {
		return placed
	}
	form, err := native.DispatchAgentSubject(project, session)
	if err != nil {
		logger.Warn("listener send stays on the session's agent subject: Dispatch's form cannot name the session",
			slog.String("session_id", session), slog.String("event_id", item.EventID), slog.String("dedupe_key", item.DedupeKey),
			slog.String("subject", agent), slog.String("error", err.Error()))
		return placed
	}
	placed.subject, item.Topic = form, contracts.AgentSubject(project, session)
	return placed
}
