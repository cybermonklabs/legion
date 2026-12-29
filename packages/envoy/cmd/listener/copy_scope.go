package main

import (
	"encoding/json"
	"slices"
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
