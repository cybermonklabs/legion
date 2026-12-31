package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
)

var (
	AskMissingRefusal = apicode.Refusal{Condition: apicode.AskMissing, Code: apicode.AskNotFound}
)

type storedMarks struct {
	Rows, Seen, Order string `json:"-" dispatch:"private"`
}

var StoredMarksOf = map[string]storedMarks{
	"issue": {
		Rows: `select issue_key, pinned, last_read_seq, dismissed, seq from user_issue_state
		where login = $1 and ($2::text is null or issue_key = $2)`,
		Seen:  access.ProjectClause(access.KeyProjectSQL("issue_key"), "$3"),
		Order: ` order by issue_key`,
	},
	"document": {
		Rows: `select r.artifact_id::text, r.version, r.read_at from user_document_reads r
		where r.login = $1 and ($2::text is null or r.artifact_id::text = $2)
		  and not exists (select 1 from artifact_deletions d where d.artifact_id = r.artifact_id and d.deleted_at is not null)`,
		Seen:  `exists (select 1 from artifacts marked where marked.id = r.artifact_id and ` + access.DocumentClause("marked", "$3") + ` offset 0)`,
		Order: ` order by r.artifact_id`,
	},
	"thread": {
		Rows: `select thread_id::text, read_through, dismissed_at, version from user_threads
		where login = $1 and ($2::text is null or thread_id::text = $2)`,
		Seen:  access.ProjectClause("project_key", "$3"),
		Order: ` order by thread_id`,
	},
	"message": {
		Rows: `select r.message_id::text, r.dismissed_at from user_agent_thread_dismissed r
		where r.login = $1 and ($2::text is null or r.message_id::text = $2)`,
		Seen:  `exists (select 1 from messages marked where marked.id = r.message_id and ` + access.MessageClause("marked", "$3") + ` offset 0)`,
		Order: ` order by r.message_id`,
	},
	"ask": {
		Rows: `select s.ask_id::text, s.snoozed_until from ` + askrows.SnoozedUnchecked + ` s
	where s.login = $1 and ($2::text is null or s.ask_id::text = $2)`,
		Seen:  `exists (select 1 from ` + askrows.Seen("$3", askrows.ID) + ` marked where marked.id = s.ask_id offset 0)`,
		Order: ` order by s.ask_id`,
	},
}
