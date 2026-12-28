package main

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

type copyScope struct {
	reader  string
	session string
	subject string
	origin  string
	data    []byte

	form   contracts.PerSessionForm
	isForm bool

	topic      string
	topicNamed bool
	topicErr   error
	roleMark   string
	roleErr    error
	frame      roleframe.Frame
	frameErr   error
	source     string
	sourceErr  error

	event       map[string]json.RawMessage
	delivery    json.RawMessage
	eventErr    error
	owner       string
	child       string
	placed      bool
	projectsErr error
	direct      bool
	directErr   error
}

func copyScopeOf(reader, subject, origin string, data []byte) copyScope {
	scope := copyScope{reader: reader, session: sessionNamedBy(subject), subject: subject, origin: origin, data: data}
	scope.form, scope.isForm = contracts.PerSessionFormOf(subject)
	scope.topic, scope.topicNamed, scope.topicErr = exactFrameTopic(data)
	scope.roleMark, _, scope.roleErr = exactFrameField(data, "role")
	scope.frame, scope.frameErr = roleframe.Read(data)
	scope.source, _, scope.sourceErr = exactFrameField(data, "source")
	if scope.sourceErr != nil || scope.source != "dispatch" {
		return scope
	}
	scope.event, scope.delivery, scope.eventErr = dispatchFrameEvent(data)
	if scope.eventErr != nil || scope.event == nil {
		return scope
	}
	scope.owner, scope.child, scope.placed, scope.projectsErr = dispatchEventProjects(scope.event)
	if scope.projectsErr == nil && scope.owner == "" && !scope.placed && scope.delivery != nil {
		scope.direct, scope.directErr = scope.ownDirectMessage()
	}
	return scope
}

func messageScope(reader string, msg bus.SessionMessage) copyScope {
	return copyScopeOf(reader, msg.Subject, bus.KeepOf(msg.Subject, msg.Header).Origin, msg.Data)
}

func scopeDecides(stored bus.SessionMessage, scope string) bool {
	var item contracts.Envelope
	return scope == stored.Subject || json.Unmarshal(stored.Data, &item) != nil || bus.OriginNamesMore(scope, item)
}

func (s copyScope) ownDirectMessage() (bool, error) {
	named, err := directMessageSession(s.event, s.delivery)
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
	rest, agent := strings.CutPrefix(s.topic, contracts.AgentTopicPrefix)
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

func (s copyScope) projection() dispatchProjectableFrame {
	if s.owner == "" {
		return dispatchProjectableFrame{}
	}
	return dispatchProjectableFrame{event: s.event, delivery: s.delivery}
}
