package main

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/visible"
)

type copyScope struct {
	reader  string
	session string
	subject string
	origin  string

	form   contracts.PerSessionForm
	isForm bool

	text frameprojects.Text
}

func copyScopeOf(reader, subject, origin string, data []byte) copyScope {
	scope := copyScope{reader: reader, session: visible.SessionOf(subject), subject: subject, origin: origin, text: frameprojects.Read(data)}
	scope.form, scope.isForm = contracts.PerSessionFormOf(subject)
	return scope
}

func (s copyScope) copied() visible.Copy {
	return visible.Copy{Subject: s.subject, Origin: s.origin, Text: s.text, ProjectsKnown: true}
}

func messageScope(reader string, msg bus.SessionMessage) copyScope {
	return copyScopeOf(reader, msg.Subject, bus.KeepOf(msg.Subject, msg.Header).Origin, msg.Data)
}

func scopeDecides(stored bus.SessionMessage, scope string) bool {
	var item contracts.Envelope
	return scope == stored.Subject || json.Unmarshal(stored.Data, &item) != nil || bus.OriginNamesMore(scope, item)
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
