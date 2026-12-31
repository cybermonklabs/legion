package conversations

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func readUndeliveredEvent(ctx context.Context, tx pgx.Tx, eventID int64) (core.UndeliveredEvent, error) {
	var event core.UndeliveredEvent
	document := &event.Document
	err := tx.QueryRow(ctx, `
		select e.type, e.issue_key, e.artifact_id::text, coalesce(e.payload ->> 'id', ''), e.created_at, now(),
		       ar.id::text, ar.issue_key, coalesce(ar.project_key, ''), ar.session_id, coalesce(ar.slug, ''),
		       coalesce(ar.kind, ''), coalesce(ar.is_primary, false), e.payload
		from events e
		left join artifacts ar on ar.id::text = coalesce(e.artifact_id::text, e.payload ->> 'artifact_id')
		where e.id = $1
	`, eventID).Scan(&event.EventType, &event.IssueKey, &event.ArtifactID, &event.PostID, &event.WrittenAt, &event.Stopped,
		&document.Id, &document.IssueKey, &document.Project, &document.Session, &document.Slug, &document.Kind, &document.Primary,
		&event.Payload)
	return event, err
}
