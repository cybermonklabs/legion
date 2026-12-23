package main

// relay_per_session_forms.go is how the relay reads the four per-session forms
// (contracts.PerSessionFormOf): a copy on one reaches only the session its form names, whatever
// follow or interest took it into another session's consumer (sessionRelays.judgeFrame), and is
// judged as that session's own subject. Its frame names the session's agent subject
// (relayShownSubject), the one subject every deployed client takes as its own. Every judgement of
// the relay reads the stored subject, so the subject a frame shows gives no authority, and an edge
// listener's relay socket, which reads only the shown one, takes no form's subject from a frame
// (relaySocket.frameVerdict).

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// sessionsOwnForm reports whether subject is one of the per-session forms, well formed, naming
// sessionID (formSession).
func sessionsOwnForm(sessionID, subject string) bool {
	session, _ := formSession(subject)
	return session == sessionID
}

// sessionsOwnDispatchForm reports whether subject is Dispatch's form naming sessionID, the
// subject Dispatch stores a person's message to the session on, as it stores one on the session's
// agent subject (dispatchFrameWithheld, sessionsOwnAgentSubject).
func sessionsOwnDispatchForm(sessionID, subject string) bool {
	form, ok := contracts.PerSessionFormOf(subject)
	return ok && form.Kind == contracts.PerSessionFormDispatch && form.Session == sessionID
}

// relayShownSubject is the subject the frame of a message stored on subject names to sessionID
// (bus.RelayHeaderSubject): the session's agent subject in its old form for a copy on one of its
// own per-session forms, since every deployed client takes a frame as its own only under that
// subject and answers any other done unrendered, and subject itself for every other frame.
func relayShownSubject(sessionID, subject string) string {
	if sessionsOwnForm(sessionID, subject) {
		return contracts.LegacyAgentSubject(sessionID)
	}
	return subject
}

// ownNoProjectAgentSubject reports whether topic is sessionID's agent subject of no project
// (contracts.AgentSubject of contracts.NoProject), the topic Dispatch's copy of no project and
// catch-up's dead-letter notice carry on the session's own forms.
func ownNoProjectAgentSubject(sessionID, topic string) bool {
	rest, ok := strings.CutPrefix(topic, contracts.AgentTopicPrefix+contracts.NoProject+".")
	return ok && rest == sessionID
}

// edgeFormVerdict is the edge's verdict on a frame stored on subject, a subject under a
// per-session form's prefix, for sessionID, whose token lists projects, before the rules of the
// session's agent subject judge it (edgeFrameVerdict): a subject that names another session, or
// none, is withheld; Dispatch's form and the notice lane pass for a project the token lists or for
// no project; the merge-state copy is judged by the repository its payload names, as every GitHub
// event is (relayVerdict); and the broker's wake is a frame of no project.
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
