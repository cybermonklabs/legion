package main

import (
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/natsgrant"
)

type edgeRules struct {
	scope     copyScope
	canonical func(string) string
	list      []session.ExpiryAccessRule
	refused   bool
}

func edgeFrameRules(scope copyScope, canonical func(string) string) []session.ExpiryAccessRule {
	rules := edgeRules{scope: scope, canonical: canonical}
	switch {
	case scope.topicErr != nil:
		rules.refuse(frameKeyWithheld(scope.topicErr).reason)
	case bus.IsTaskSubagentAgentTopic(scope.subject) || bus.IsTaskSubagentAgentTopic(scope.topic):
		rules.taskSubagent()
	default:
		rules.dispatch()
		rules.subject()
		rules.origin()
	}
	return rules.list
}

func (r *edgeRules) add(rule session.ExpiryAccessRule) {
	if !r.refused {
		r.list = append(r.list, rule)
	}
}

func (r *edgeRules) refuse(reason string) {
	r.add(session.ExpiryAccessRule{Reason: reason})
	r.refused = true
}

func (r *edgeRules) need(project string) {
	if project == "" {
		r.refuse(withheldProjectNotHeld)
		return
	}
	r.add(session.ExpiryAccessRule{Project: project})
}

func (r *edgeRules) repository(subject string) {
	if contracts.IsGithubCIKindSubject(subject) {
		subject = r.canonical(subject)
	}
	rule := session.ExpiryAccessRule{ReadRepository: true}
	owner, name, named, err := eventRepository(subject, r.scope.data)
	switch {
	case err != nil:
		rule.Reason = frameKeyWithheld(err).reason
	case !named:
		rule.Reason = withheldNotInProject
	default:
		rule.Repository = foldedKey(owner + "/" + name)
	}
	r.add(rule)
	r.refused = r.refused || rule.Reason != ""
}

func (r *edgeRules) taskSubagent() {
	scope := r.scope
	owner, ok := contracts.TaskSubagentTopicOwner(scope.subject)
	if scope.topic != scope.subject || !ok || owner != scope.reader || !frameIsJSON(scope.data) {
		r.refuse(withheldProjectNotHeld)
		return
	}
	if project, _, concrete := strings.Cut(scope.subject[len(contracts.AgentTopicPrefix):], "."); concrete {
		if project == "*" {
			project = ""
		}
		r.need(project)
	}
	switch {
	case scope.sourceErr != nil:
		r.refuse(frameKeyWithheld(scope.sourceErr).reason)
	case scope.roleErr != nil:
		r.refuse(frameKeyWithheld(scope.roleErr).reason)
	case scope.source != "agent" || scope.roleMark != "":
		r.refuse(withheldProjectNotHeld)
	}
}

func (r *edgeRules) dispatch() {
	scope := r.scope
	switch {
	case scope.sourceErr != nil:
		r.refuse(frameKeyWithheld(scope.sourceErr).reason)
	case scope.source != "dispatch":
	case scope.eventErr != nil:
		r.refuse(frameKeyWithheld(scope.eventErr).reason)
	case scope.event == nil:
		r.refuse(withheldDispatchProjectUnread)
	case scope.projectsErr != nil:
		r.refuse(frameKeyWithheld(scope.projectsErr).reason)
	case scope.owner != "":
		r.need(scope.owner)
		if scope.child != "" {
			r.need(scope.child)
		}
	case scope.directErr != nil:
		r.refuse(frameKeyWithheld(scope.directErr).reason)
	case !scope.direct || !scope.ownSubject():
		r.refuse(withheldDispatchProjectUnread)
	default:
		if project, scoped := scope.agentSubjectProject(); scoped {
			r.add(session.ExpiryAccessRule{Project: project, Reason: withheldDispatchProjectUnread})
		}
	}
}

func (r *edgeRules) subject() {
	scope := r.scope
	switch {
	case contracts.UnderPerSessionFormPrefix(scope.subject):
		if !scope.ownForm() {
			r.refuse(withheldAnotherSessionForm)
			return
		}
		r.form(scope.form.Kind, scope.subject)
		r.ownSubject()
	case strings.HasPrefix(scope.subject, contracts.GithubTopicPrefix):
		if (scope.topicNamed && !strings.HasPrefix(scope.topic, contracts.GithubTopicPrefix)) ||
			(contracts.IsGithubCIKindSubject(scope.subject) && scope.topic != scope.subject) {
			r.refuse(withheldProjectNotHeld)
			return
		}
		r.repository(scope.subject)
	case strings.HasPrefix(scope.subject, contracts.AgentTopicPrefix):
		if !scope.ownSubject() {
			r.refuse(withheldProjectNotHeld)
			return
		}
		if project, scoped := scope.agentSubjectProject(); scoped {
			r.need(project)
		}
		r.ownSubject()
	default:
		r.projectOf(scope.subject)
	}
}

func (r *edgeRules) form(kind contracts.PerSessionFormKind, subject string) {
	switch kind {
	case contracts.PerSessionFormBrokerWake:
	case contracts.PerSessionFormMergeState:
		r.repository(subject)
	default:
		if project, _, _ := contracts.SubjectProject(subject); project != contracts.NoProject {
			r.need(project)
		}
	}
}

func (r *edgeRules) ownSubject() {
	scope := r.scope
	if scope.roleErr != nil {
		r.refuse(frameKeyWithheld(scope.roleErr).reason)
		return
	}
	if scope.frameErr == nil && scope.frame.Role != "" && r.role(scope.frame) {
		return
	}
	if !scope.topicNamed || !frameIsJSON(scope.data) {
		r.refuse(withheldProjectNotHeld)
		return
	}
	if project, own := scope.ownTopicProject(); own {
		if project != "" {
			r.need(project)
		}
		return
	}
	if strings.HasPrefix(scope.topic, contracts.GithubTopicPrefix) || strings.HasPrefix(scope.topic, contracts.AgentTopicPrefix) {
		r.refuse(withheldProjectNotHeld)
		return
	}
	r.projectOf(scope.topic)
}

func (r *edgeRules) role(frame roleframe.Frame) (judged bool) {
	if mark, _ := roleframe.FieldText("role", frame.Mark); mark != "" {
		if role := store.RoleClaimKeyOf(mark); role != "" {
			project, _ := contracts.ParseRoleClaimKey(role)
			r.need(project)
		}
	}
	topic, _ := roleframe.FieldText("topic", frame.Topic)
	if _, lane := roleframe.RoleOfTopic(topic); !lane {
		rest, agent := strings.CutPrefix(topic, contracts.AgentTopicPrefix)
		project, target, scoped := strings.Cut(rest, ".")
		if !scoped {
			target = project
		}
		if !agent || !natsgrant.SessionToken(target) || (scoped && project == contracts.NoProject) {
			return false
		}
		if scoped {
			r.need(project)
		}
	}
	project, _ := contracts.ParseRoleClaimKey(frame.Role)
	r.need(project)
	return true
}

func (r *edgeRules) projectOf(subject string) {
	project, _, ok := contracts.SubjectProject(subject)
	if !ok {
		r.refuse(withheldProjectNotHeld)
		return
	}
	r.need(project)
	if r.scope.topicNamed {
		if topicProject, _, ok := contracts.SubjectProject(r.scope.topic); !ok || topicProject != project {
			r.refuse(withheldProjectNotHeld)
		}
	}
}

func (r *edgeRules) origin() {
	scope := r.scope
	if scope.origin == scope.subject {
		return
	}
	if form, ok := contracts.PerSessionFormOf(scope.origin); ok {
		r.form(form.Kind, scope.origin)
		return
	}
	for _, project := range contracts.SubjectProjects(scope.origin) {
		r.need(project)
	}
}
