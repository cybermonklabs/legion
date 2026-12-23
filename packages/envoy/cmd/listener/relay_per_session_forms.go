package main

// Every judgement of the relay reads the stored subject, so the subject a frame shows gives no
// authority, and an edge listener's relay socket, which reads only the shown one, takes no form's
// subject from a frame (relaySocket.frameVerdict).

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

func sessionsOwnForm(sessionID, subject string) bool {
	session, _ := formSession(subject)
	return session == sessionID
}

// Dispatch stores a person's message to the session on its form as on its agent subject.
func sessionsOwnDispatchForm(sessionID, subject string) bool {
	form, ok := contracts.PerSessionFormOf(subject)
	return ok && form.Kind == contracts.PerSessionFormDispatch && form.Session == sessionID
}

// Every deployed client takes a frame as its own only under the session's agent subject in its old
// form, and answers any other done unrendered.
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
