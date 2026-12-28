package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

type copyScope struct {
	reader  string
	session string
	subject string
	origin  string

	form   contracts.PerSessionForm
	isForm bool

	text   frameprojects.Text
	direct bool

	// restricted is whether the stored privacy answer says that something is hidden from somebody. A list with no private
	// project does not show that, since a person can be limited.
	restricted bool

	// dispatchJudges is whether Dispatch judges the copy for its reader next, by the rows that it stores. The listener then
	// leaves to it a source that the copy does not place, since Dispatch cannot give back what the listener takes out.
	dispatchJudges bool
}

func copyScopeOf(reader, subject, origin string, data []byte) copyScope {
	scope := copyScope{reader: reader, session: sessionNamedBy(subject), subject: subject, origin: origin, text: frameprojects.Read(data)}
	scope.form, scope.isForm = contracts.PerSessionFormOf(subject)
	if scope.text.Delivery != nil && errors.Is(scope.text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		var err error
		if scope.direct, err = scope.ownDirectMessage(); err != nil {
			scope.text.EventErr = err
		}
	}
	return scope
}

func messageScope(reader string, msg bus.SessionMessage) copyScope {
	return copyScopeOf(reader, msg.Subject, bus.KeepOf(msg.Subject, msg.Header).Origin, msg.Data)
}

func (m *sessionRelays) scopeOf(reader string, msg bus.SessionMessage) copyScope {
	scope := messageScope(reader, msg)
	scope.restricted = m.cfg.privacy.current() == bus.PrivacyAnswerRestricted
	scope.dispatchJudges = m.dispatchJudges()
	return scope
}

// dispatchJudges is whether judgeRecipient asks Dispatch: with nothing restricted it passes every item unasked.
func (m *sessionRelays) dispatchJudges() bool {
	return m.cfg.sessionAccess != nil && m.cfg.privacy.current() == bus.PrivacyAnswerRestricted
}

func (socket *relaySocket) scopeOf(subject, origin string, data []byte) copyScope {
	scope := copyScopeOf(socket.session, subject, origin, data)
	scope.dispatchJudges = socket.sockets.dispatchJudges != nil && socket.sockets.dispatchJudges()
	return scope
}

func scopeDecides(stored bus.SessionMessage, scope string) bool {
	var item contracts.Envelope
	return scope == stored.Subject || json.Unmarshal(stored.Data, &item) != nil || bus.OriginNamesMore(scope, item)
}

func (s copyScope) ownDirectMessage() (bool, error) {
	named, err := directMessageSession(s.text.Event, s.text.Delivery)
	if err != nil || named == "" {
		return false, err
	}
	return named == s.reader || s.subject == contracts.LegacyAgentSubject(s.reader) && named == sessionNamedBy(s.origin), nil
}

func sessionNamedBy(subject string) string {
	if form, ok := contracts.PerSessionFormOf(subject); ok {
		return form.Session
	}
	rest, agent := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if !agent {
		return ""
	}
	if _, target, scoped := strings.Cut(rest, "."); scoped {
		return target
	}
	return rest
}

func (s copyScope) ownForm() bool {
	return s.isForm && s.session == s.reader
}

func (s copyScope) ownDispatchForm() bool {
	return s.ownForm() && s.form.Kind == contracts.PerSessionFormDispatch
}

func (s copyScope) ownSubject() bool {
	return (s.session == s.reader && strings.HasPrefix(s.subject, contracts.AgentTopicPrefix)) || s.ownDispatchForm()
}

func (s copyScope) agentSubjectIsOwn(projects []string) bool {
	rest, agent := strings.CutPrefix(s.subject, contracts.AgentTopicPrefix)
	if !agent || s.session != s.reader {
		return false
	}
	project, _, scoped := strings.Cut(rest, ".")
	return !scoped || slices.Contains(projects, project)
}

func (s copyScope) topicIsOwn(projects []string) bool {
	rest, agent := strings.CutPrefix(s.text.Topic, contracts.AgentTopicPrefix)
	if !agent {
		return false
	}
	if rest == s.reader {
		return true
	}
	project, target, scoped := strings.Cut(rest, ".")
	return scoped && target == s.reader && (project == contracts.NoProject && s.ownForm() || slices.Contains(projects, project))
}

func (s copyScope) originVerdict(repositories *edgeRepositories, projects []string) frameVerdict {
	if s.origin == s.subject {
		return framePasses()
	}
	if form, ok := contracts.PerSessionFormOf(s.origin); ok {
		return perSessionFormVerdict(repositories, projects, form.Kind, s.origin, s.text.Data)
	}
	for _, project := range contracts.SubjectProjects(s.origin) {
		if !slices.Contains(projects, project) {
			return frameDrops(withheldProjectNotHeld)
		}
	}
	return framePasses()
}
