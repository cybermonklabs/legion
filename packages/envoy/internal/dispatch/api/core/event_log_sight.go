package core

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	agentMarkEvent   = "user_agent_state.updated"
	priorityEvent    = "priority.updated"
	resultRecorded   = "result.recorded"
	resultRetired    = "result.retracted"
	resultSuperseded = "result.superseded"
)

// EventLogSightSQL is true of an event e of the log that the viewer of viewerParam may read. An event follows its project, else the
// project of its issue or its document, and a document of a session that session. An event that names a second issue follows that
// one too. conversation is the condition of an event of a direct conversation, and session the session that it is with. Who sees
// every project reads an event that nothing places, one that reached no holder of a role, and one that names two results by their ids
// alone: the event does not tell which projects are in it.
func EventLogSightSQL(viewerParam, conversation, session string) string {
	second := func(field string) string {
		key := `e.payload->>'` + field + `'`
		return `(` + key + ` is null or ` + access.ProjectClause(access.KeyProjectSQL(`(`+key+`)`), viewerParam) + `)`
	}
	child := contracts.DispatchChildEventTypes()
	return `(case
		when e.type = '` + priorityEvent + `' then true
		when e.type = '` + agentMarkEvent + `' then ` + access.SessionClause(`e.payload->>'session_id'`, viewerParam) + `
		when e.type in ('` + model.RoleUndeliveredEventType + `', '` + resultSuperseded + `') then ` + access.EveryProjectClause(viewerParam) + `
		when e.project_key is not null then ` + access.ProjectClause("e.project_key", viewerParam) + `
		when e.issue_key is not null then ` + access.ProjectClause(access.KeyProjectSQL("e.issue_key"), viewerParam) + `
		when e.artifact_id is not null then exists (select 1 from artifacts event_document where event_document.id = e.artifact_id
			and ` + access.DocumentClause("event_document", viewerParam) + ` offset 0)
		when ` + conversation + ` and ` + session + ` is not null then ` + access.SessionContentClause(session, viewerParam) + `
		else ` + access.EveryProjectClause(viewerParam) + ` end
		and case
		when e.type in ('` + strings.Join(child, `', '`) + `') then ` + second(contracts.DispatchSecondIssueField(child[0])) + `
		when e.type in ('` + resultRecorded + `', '` + resultRetired + `') then ` + second(contracts.DispatchSecondIssueField(resultRecorded)) + `
		else true end)`
}
