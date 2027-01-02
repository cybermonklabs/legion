package core

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	resultRecorded   = "result.recorded"
	resultRetired    = "result.retracted"
	resultSuperseded = "result.superseded"
)

// ConversationPostSQL is the id of the post that the event e of a direct conversation is of, a message or a comment.
const ConversationPostSQL = `coalesce(e.payload->>'message_id', e.payload->>'comment_id', e.payload->>'id')`

// EventLogSightSQL is true of an event e of the log that the viewer of viewerParam may read. An event follows its project, else the
// project of its issue or its document, and a document of a session that session. A person's mark on an agent follows the agent. An
// event that names a second issue follows that one too. conversation is the condition of an event of a direct conversation, which its
// parties read, by access.DirectEventClause; nobody reads one of a post that no row holds. One that tells what became of a delivery also
// needs a reader of that (access.ReceiptClause). Who sees every project reads an event that nothing places, one that reached no
// holder of a role, and one that names two results by their ids alone: the event does not tell which projects are in it.
func EventLogSightSQL(viewerParam, conversation string) string {
	second := func(field string) string {
		key := `e.payload->>'` + field + `'`
		return `(` + key + ` is null or ` + access.ProjectClause(access.KeyProjectSQL(`(`+key+`)`), viewerParam) + `)`
	}
	child := contracts.DispatchChildEventTypes()
	return `(case
		when e.type = '` + model.PriorityUpdatedEventType + `' then true
		when e.type = '` + model.UserAgentStateUpdatedEventType + `' then ` + access.SessionClause(`(e.payload->>'session_id')`, viewerParam) + `
		when e.type in ('` + model.RoleUndeliveredEventType + `', '` + resultSuperseded + `') then ` + access.EveryProjectClause(viewerParam) + `
		when e.project_key is not null then ` + access.ProjectClause("e.project_key", viewerParam) + `
		when e.issue_key is not null then ` + access.ProjectClause(access.KeyProjectSQL("e.issue_key"), viewerParam) + `
		when e.artifact_id is not null then exists (select 1 from artifacts event_document where event_document.id = e.artifact_id
			and ` + access.DocumentClause("event_document", viewerParam) + ` offset 0)
		when ` + conversation + ` then ` + access.DirectEventClause("e.type", ConversationPostSQL, viewerParam) + `
		else ` + access.EveryProjectClause(viewerParam) + ` end
		and case
		when e.type in ('` + strings.Join(child, `', '`) + `') then ` + second(contracts.DispatchSecondIssueField(child[0])) + `
		when e.type in ('` + resultRecorded + `', '` + resultRetired + `') then ` + second(contracts.DispatchSecondIssueField(resultRecorded)) + `
		when e.type in ('` + strings.Join(contracts.DispatchReceiptEventTypes(), `', '`) + `') then ` + receiptSightSQL(viewerParam) + `
		else true end)`
}

func receiptSightSQL(viewerParam string) string {
	message := `(starts_with(e.type, 'message.') or ` + access.SentAsMessageSQL("told.post", "told.target") + `)`
	return `(select ` + access.ReceiptClause(message, "told.target", `(e.payload->>'session_id')`, `(e.payload->>'state')`, viewerParam) + `
		from (select post.id as post, coalesce(nullif(e.payload->>'target', ''), ` + MessageMentionSQL("post.id") + `) as target
			from (select ` + store.CastableUUID(`coalesce(e.payload->>'comment_id', e.payload->>'message_id')`) + ` as id offset 0) post offset 0) told)`
}
