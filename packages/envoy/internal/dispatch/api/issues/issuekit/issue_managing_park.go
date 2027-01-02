package issuekit

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	managingParentParkRole = "managing_parent"
	personParkRole         = "person"
	controllerStatusRole   = "controller"
	// managingArchitectStatusRole names the managing architect's permitted move of its child to
	// todo. The task launch gate (workflow_task_issue_lifecycle) reads it as a resume. It is not
	// managingParentParkRole, which the daemon reads on any move as the managing parent's park.
	managingArchitectStatusRole = "managing_architect"
)

func requireManagingParentPark(ctx context.Context, q core.Queryer, step core.IssueWriteStep, session string, managingIssues []string) error {
	var role, parent, status, actorKind, actorID string
	var proven, moved, reparented, sameScope bool
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		return q.QueryRow(ctx, `with park as (
		select seq, actor, payload, type = '`+contracts.DispatchIssueStopped+`' as notice
		from events event where issue_key = $1 and (
			(type in ('issue.created', 'issue.updated', 'issue.closed') and
				(type <> 'issue.updated' or payload->'changed' ?| array['status', 'parent']
					or (payload->>'status' = 'backlog' and payload->'status_rights' is distinct from 'false'::jsonb)))
			or `+legion.ManagingParentParkNoticeSQL+`
		) order by seq desc limit 1
	)
	select case when park.notice then '`+managingParentParkRole+`' else coalesce(park.payload->>'status_role', '') end,
		coalesce(child.payload->>'parent', ''), coalesce(child.payload->>'status', ''),
		coalesce(park.actor->>'kind', ''), coalesce(park.actor->>'id', ''),
		coalesce(park.actor->'proven' = 'true'::jsonb, false),
		park.notice or coalesce(park.payload->'changed' ? 'status', false),
		coalesce(park.payload->'changed' ? 'parent', false),
		coalesce(child.payload->'ancestors' ?| $2::text[], false)
	from park cross join lateral (
		select case when park.notice then (
			select prior.payload from events prior
			where prior.issue_key = $1 and prior.seq < park.seq
				and prior.type in ('issue.created', 'issue.updated', 'issue.closed')
			order by prior.seq desc limit 1
		) else park.payload end as payload
	) child`, step.Key, managingIssues).
			Scan(&role, &parent, &status, &actorKind, &actorID, &proven, &moved, &reparented, &sameScope)
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the last park or stop of %s: %w", step.Key, err)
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
		case moved && status == "backlog" && step.StatusBefore == status && proven && actorKind == "session" && actorID != "":
			if role != managingParentParkRole {
				return childResumeRefusal(step, "Dispatch cannot verify the permission used to park this child.")
			}
			if *step.ParentBefore != parent || !sameScope {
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

func childResumeRefusal(step core.IssueWriteStep, reason string) error {
	return core.StatusWriteRefusal(fmt.Sprintf("%s stays in %s. %s Only a person or the project's controller can resume a paused child.",
		step.Key, step.StatusBefore, reason))
}

func markParkUnchanged(payload *model.IssueEventPayload) {
	if payload.Parent != nil && payload.Status == "backlog" {
		payload.StatusRights = new(false)
	}
}

func RequireRunnableChild(ctx context.Context, q core.Queryer, key string) error {
	var blocked bool
	err := q.QueryRow(ctx, `select exists (
		select from issue_links l join issues i on i.key = l.target_key
		where l.issue_key = $1 and l.kind = 'blocked_by' and i.status <> 'done'
	)`, key).Scan(&blocked)
	if err != nil {
		return fmt.Errorf("read the open dependencies of %s: %w", key, err)
	}
	if blocked {
		return core.StatusWriteRefusal(fmt.Sprintf("%s stays in backlog. The child has an open dependency.", key))
	}
	return nil
}
