package main

import (
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/visible"
)

type copyScope struct {
	reader  string
	session string
	subject string
	origin  string

	form   contracts.PerSessionForm
	isForm bool

	copied  visible.Copy
	text    frameprojects.Text
	refusal string
}

func checkedCopyScope(reader, origin string, frame copyrules.StoredFrame) copyScope {
	copied := visible.CopyOf(frame, origin)
	copied.ProjectsKnown = true
	if refusal := frame.Refusal(); refusal != "" {
		return copyScope{reader: reader, origin: origin, copied: copied, refusal: refusal}
	}
	subject := frame.Subject()
	scope := copyScope{reader: reader, session: contracts.SubjectSession(subject), subject: subject, origin: origin, copied: copied, text: copied.Text()}
	scope.form, scope.isForm = contracts.PerSessionFormOf(subject)
	if project, verdict, record := privateRecordFrame(scope); record && verdict.action == framePass {
		scope.copied = copied.OfPrivateRecord(project)
	}
	return scope
}

func scopeDecides(stored bus.SessionMessage, scope string) bool {
	if scope == stored.Subject {
		return true
	}
	item, err := roleframe.DecodeEnvelope(stored.Data)
	return err != nil || bus.OriginNamesMore(scope, item)
}

func (s copyScope) ownForm() bool {
	return s.isForm && s.session == s.reader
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
