package main

import (
	"encoding/json"
	"errors"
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
	scope.dispatchJudges = m.dispatchJudges()
	return scope
}

func (m *sessionRelays) dispatchJudges() bool { return m.cfg.dispatchJudges() }

func (cfg listenerDeliveryHandlerConfig) dispatchJudges() bool {
	return cfg.privacy.current() == bus.PrivacyAnswerRestricted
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
	if err == nil && named == "" {
		named, err = directPostSession(s.text.Event, s.text.Delivery)
	}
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

func (s copyScope) agentSubjectProject() (project string, scoped bool) {
	rest, agent := strings.CutPrefix(s.subject, contracts.AgentTopicPrefix)
	project, _, scoped = strings.Cut(rest, ".")
	return project, agent && scoped
}

func (s copyScope) ownTopicProject() (project string, own bool) {
	rest, agent := strings.CutPrefix(s.text.Topic, contracts.AgentTopicPrefix)
	if !agent {
		return "", false
	}
	project, target, scoped := strings.Cut(rest, ".")
	switch {
	case rest == s.reader:
		return "", true
	case !scoped || target != s.reader || project == "":
		return "", false
	case project == contracts.NoProject && s.ownForm():
		return "", true
	}
	return project, true
}

func (s copyScope) topicIsFormersOwn() bool {
	form, ok := contracts.PerSessionFormOf(s.origin)
	return ok && s.text.Topic == contracts.AgentSubject(contracts.NoProject, form.Session)
}
