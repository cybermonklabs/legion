package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

func sessionsOwnForm(sessionID, subject string) bool {
	session, _ := formSession(subject)
	return session == sessionID
}

func sessionsOwnDispatchForm(sessionID, subject string) bool {
	form, ok := contracts.PerSessionFormOf(subject)
	return ok && form.Kind == contracts.PerSessionFormDispatch && form.Session == sessionID
}

func relayShownSubject(sessionID, subject string) string {
	if sessionsOwnForm(sessionID, subject) {
		return contracts.LegacyAgentSubject(sessionID)
	}
	return subject
}

func ownNoProjectAgentSubject(sessionID, topic string) bool {
	rest, ok := strings.CutPrefix(topic, contracts.AgentTopicPrefix+contracts.NoProject+".")
	return ok && rest == sessionID
}

func edgeFormVerdict(repositories *edgeRepositories, sessionID string, projects []string, subject string, data []byte) frameVerdict {
	form, ok := contracts.PerSessionFormOf(subject)
	if !ok || form.Session != sessionID {
		return frameDrops(withheldAnotherSessionForm)
	}
	switch form.Kind {
	case contracts.PerSessionFormBrokerWake:
		return framePasses()
	case contracts.PerSessionFormMergeState:
		if repositories == nil {
			return frameAnswerUnknownVerdict()
		}
		return repositories.relayVerdict(projects, subject, data)
	}
	if project, _, _ := contracts.SubjectProject(subject); project != contracts.NoProject && !slices.Contains(projects, project) {
		return frameDrops(withheldProjectNotHeld)
	}
	return framePasses()
}
