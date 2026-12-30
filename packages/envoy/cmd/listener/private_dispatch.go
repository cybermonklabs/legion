package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
)

func privateSubject(subject, origin string) string {
	for _, named := range [...]string{subject, origin} {
		if strings.HasPrefix(named, contracts.PrivatePrefix) {
			return named
		}
	}
	return ""
}

func privateFrame(scope copyScope) (project string, verdict frameVerdict, private bool) {
	subject := privateSubject(scope.subject, scope.origin)
	if subject == "" || subject != "" {
		return "", framePasses(), false
	}
	text := scope.text
	for _, err := range []error{text.TopicErr, text.SourceErr, text.RoleErr} {
		if err != nil {
			return "", frameUnread(err), true
		}
	}
	if text.Topic != subject && text.Topic != contracts.PublicForm(subject) || text.Source != "dispatch" || text.RoleMark != "" {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	owner, valid := privateEventOwnerOf(subject)
	if !valid {
		return "", frameDrops(withheldProjectNotHeld), true
	}
	if text.EventErr != nil && !errors.Is(text.EventErr, frameprojects.ErrDispatchProjectUnread) {
		return "", frameUnread(text.EventErr), true
	}
	if text.Delivery != nil || !owner.owns(text.Event) || owner.kind == contracts.TaskDependencyChangedEvent && !isTaskDependencyWake(subject, text.Data) {
		return "", frameDrops(withheldDispatchProjectUnread), true
	}
	return owner.project, framePasses(), true
}

type privateEventOwner struct {
	project, issue, kind string
	document             bool
}

func privateEventOwnerOf(subject string) (privateEventOwner, bool) {
	project, issue, kind, valid := contracts.DispatchRecordSubjectParts(subject)
	if !valid {
		project, issue, kind, valid = contracts.PrivateDispatchIssueSubjectParts(subject)
	}
	if valid {
		return privateEventOwner{project: project, issue: issue, kind: kind}, true
	}
	if project, kind, valid = contracts.PrivateDispatchProjectSubjectParts(subject); valid {
		return privateEventOwner{project: project, kind: kind}, true
	}
	project, _, kind, valid = contracts.PrivateDispatchDocumentSubjectParts(subject)
	return privateEventOwner{project: project, kind: kind, document: true}, valid
}

func (o privateEventOwner) owns(event map[string]json.RawMessage) bool {
	if roleframe.JSONText(event["project"]) != o.project || roleframe.JSONText(event["type"]) != o.kind ||
		roleframe.JSONText(event["issue_key"]) != o.issue {
		return false
	}
	return o.issue != "" || (roleframe.JSONText(event["artifact_id"]) != "") == o.document
}

func isTaskDependencyWake(subject string, data []byte) bool {
	project, issue, named := contracts.DispatchTaskDependencySubjectParts(subject)
	payload, _, err := roleframe.Payload(data)
	if !named || err != nil {
		return false
	}
	var wake report.TaskDependencyWake
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&wake) != nil || wake.ID <= 0 || wake != report.NewTaskDependencyWake(wake.ID, issue, project) {
		return false
	}
	var item contracts.Envelope
	source := strconv.FormatInt(wake.ID, 10)
	return json.Unmarshal(data, &item) == nil && item.EventID == "dispatch-"+source && item.SourceEventID == source &&
		item.TraceID == item.EventID && item.DedupeKey == item.EventID+":dependency:"+issue
}
