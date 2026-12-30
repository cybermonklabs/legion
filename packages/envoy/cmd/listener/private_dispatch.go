package main

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

type privateEventOwner struct {
	project, issue, kind string
	record, document     bool
}

func privateEventOwnerOf(subject string) (privateEventOwner, bool) {
	project, issue, kind, record := contracts.DispatchRecordSubjectParts(subject)
	valid := record
	if !valid {
		project, issue, kind, valid = contracts.PrivateDispatchIssueSubjectParts(subject)
	}
	if valid {
		return privateEventOwner{project: project, issue: issue, kind: kind, record: record}, true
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
