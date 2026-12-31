package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var (
	PriorityBacklogStatuses = model.IssueStatusesParked
)

func BacklogMoveLateral(issue, gate string) string {
	if gate != "" {
		gate += `
			and `
	}
	return `left join lateral (
			select backlog_move_event.created_at, backlog_move_event.actor
			from events backlog_move_event
			where ` + gate + `backlog_move_event.issue_key = ` + issue + `.key and backlog_move_event.type = 'issue.updated'
				and backlog_move_event.payload->'changed' @> '"status"'::jsonb
				and backlog_move_event.payload->>'status' in (` + store.QuoteLiterals(PriorityBacklogStatuses) + `)
			order by backlog_move_event.seq desc
			limit 1
		) moved on true`
}
