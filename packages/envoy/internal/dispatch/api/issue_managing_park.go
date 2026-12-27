package api

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	managingParentParkRole = "managing_parent"
	personParkRole         = "person"
	controllerStatusRole   = "controller"
)

func requireManagingParentPark(ctx context.Context, q queryer, step issueWriteStep, session string, managingIssues []string) error {
	var role, parent, status, actorKind, actorID string
	var proven, moved, reparented, sameScope bool
	err := q.QueryRow(ctx, `select coalesce(payload->>'status_role', ''), coalesce(payload->>'parent', ''),
		coalesce(payload->>'status', ''), coalesce(actor->>'kind', ''), coalesce(actor->>'id', ''),
		coalesce(actor->'proven' = 'true'::jsonb, false), coalesce(payload->'changed' ? 'status', false),
		coalesce(payload->'changed' ? 'parent', false), coalesce(payload->'ancestors' ?| $2::text[], false)
		from events
		where issue_key = $1 and type in ('issue.created', 'issue.updated', 'issue.closed')
		and (type <> 'issue.updated' or payload->'changed' ?| array['status', 'parent']
			or (payload->>'status' = 'backlog' and payload->'status_rights' is distinct from 'false'::jsonb))
		order by seq desc limit 1`, step.key, managingIssues).
		Scan(&role, &parent, &status, &actorKind, &actorID, &proven, &moved, &reparented, &sameScope)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the last park or stop of %s: %w", step.key, err)
	}
	if err == nil {
		switch {
		case reparented && !moved:
			return childResumeRefusal(step, "The child's parent changed after it was parked.")
		case role == personParkRole || (actorKind == "user" && moved):
			return childResumeRefusal(step, "A person stopped this child.")
		case role == controllerStatusRole:
			return childResumeRefusal(step, "The project's controller stopped this child.")
		case !moved && status == "backlog":
			return childResumeRefusal(step, "Dispatch cannot verify the last stop.")
		case moved && status == "backlog" && step.statusBefore == status && proven && actorKind == "session" && actorID != "":
			if role != managingParentParkRole {
				return childResumeRefusal(step, "Dispatch cannot verify the permission used to park this child.")
			}
			if *step.parentBefore != parent || !sameScope {
				return childResumeRefusal(step, "The child's parent changed after it was parked.")
			}
			if actorID != session {
				return childResumeRefusal(step, "Another session parked this child.")
			}
			return nil
		}
	}
	return childResumeRefusal(step, "Dispatch cannot verify who parked this child.")
}

func childResumeRefusal(step issueWriteStep, reason string) error {
	return statusWriteRefusal(fmt.Sprintf("%s stays in %s. %s A person or the project's controller can resume a paused child.",
		step.key, step.statusBefore, reason))
}

func markParkUnchanged(payload *model.IssueEventPayload) {
	if payload.Parent != nil && payload.Status == "backlog" {
		payload.StatusRights = new(false)
	}
}

func requireRunnableChild(ctx context.Context, q queryer, key string) error {
	var blocked bool
	err := q.QueryRow(ctx, `select exists (
		select from issue_links l join issues i on i.key = l.target_key
		where l.issue_key = $1 and l.kind = 'blocked_by' and i.status <> 'done'
	)`, key).Scan(&blocked)
	if err != nil {
		return fmt.Errorf("read the open dependencies of %s: %w", key, err)
	}
	if blocked {
		return statusWriteRefusal(fmt.Sprintf("%s stays in backlog. The child has an open dependency.", key))
	}
	return nil
}
