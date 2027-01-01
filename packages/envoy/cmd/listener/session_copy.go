package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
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
	return sendProjectRefusal(request.Source, request.Project)
}

func sendProjectRefusal(source, project string) string {
	if source != "dispatch" {
		return projectField + " is taken only on a send whose source is dispatch"
	}
	if project != contracts.NoProject && !projectKey.MatchString(project) {
		return fmt.Sprintf("%s %.100q is neither %s, for no project, nor a project key: %s",
			projectField, project, contracts.NoProject, contracts.ProjectKeyRule)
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
	subject, topic, err := contracts.DispatchSessionCopyNames(project, session)
	if err != nil {
		logger.Warn("listener send stays on the session's agent subject: Dispatch's form cannot name the session",
			slog.String("session_id", session), slog.String("event_id", item.EventID), slog.String("dedupe_key", item.DedupeKey),
			slog.String("subject", subject), slog.String("error", err.Error()))
		return placed
	}
	placed.subject, item.Topic = subject, topic
	return placed
}
