package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func currentStatusArchitect(ctx context.Context, q queryer, writer issueWriter, key string) (bool, error) {
	if key == "" || !writer.actor.Proven || !credentialProvesSession(writer.actor) || writer.credential == nil || writer.credential.Delegated {
		return false, nil
	}
	var authorized bool
	err := q.QueryRow(ctx, `select exists (
		select from issues i where i.key=$1 and i.claimed_by->>'kind'='session' and i.claimed_by->>'id'=$2
		and (coalesce(i.architect_authority_epoch,0)=0 or exists (
			select from issue_session_facts f where f.issue_key=i.key and f.run_epoch=i.run_epoch
			and f.payload->>'session_attempt'=i.architect_session_attempt::text
			and f.payload->>'session_id'=$2 and f.payload->>'role' in ('architect','owner')
			and f.payload->>'state' in ('starting','running')
		))
	)`, key, writer.actor.ID).Scan(&authorized)
	return authorized, err
}

func workingStatus(status string) bool {
	return status == "in_progress" || status == "testing" || status == "needs_review"
}

func displayStatusTransition(from, to string) bool {
	return from == "in_progress" && to == "testing" || from == "testing" && to == "needs_review" ||
		(from == "testing" || from == "needs_review") && to == "in_progress"
}

func (s *server) authorizeEngineStatus(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, labels *[]string) (statusAuthorization, bool, error) {
	var authorization statusAuthorization
	if !step.changesStatus() || personOrStatusRepair(writer) {
		return authorization, false, nil
	}
	var ownLabels []string
	var mode string
	if err := q.QueryRow(ctx, `select labels,mode from issues where key=$1`, step.key).Scan(&ownLabels, &mode); err != nil {
		return authorization, true, err
	}
	parent := step.parentBefore
	if step.reparent {
		parent = step.parentAfter
	}
	managed := carriesLegion(ownLabels) || labels != nil && carriesLegion(*labels)
	if !managed && (parent == nil || !s.deps.ParentStatusRule.holds(step.project)) {
		return authorization, false, nil
	}
	if !managed {
		scope, err := readChildStatusScope(ctx, q, step.key, parent, labels, "")
		if err != nil || !scope.managed {
			return authorization, err != nil, err
		}
	}
	from, to := step.statusBefore, *step.statusAfter
	refuse := func(reason string) (statusAuthorization, bool, error) {
		return authorization, true, statusWriteRefusal(fmt.Sprintf("%s stays %s; cannot move to %s: %s", step.key, from, to, reason))
	}
	controller, err := readStatusController(ctx, q, writer, step.project)
	if err != nil {
		return authorization, true, err
	}
	if parent == nil && slices.Contains(model.IssueStatusesParked, from) && (to == "todo" || workingStatus(to)) {
		return refuse("only a person can set a paused root to todo.")
	}
	if parent == nil && (to == "icebox" || to == "triage") {
		return authorization, false, nil
	}
	if writer.provesProjectDaemon(step.project) {
		if mode == "a1" && parent != nil && s.deps.ParentStatusRule.holds(step.project) {
			return authorization, false, nil
		}
		return refuse("use the project's admission grant or the existing authorized close route.")
	}
	if controller {
		if displayStatusTransition(from, to) || to == "in_progress" && from != "in_progress" {
			return refuse("a controller cannot directly start work or set an architect's display stage.")
		}
		return statusAuthorization{marked: true, controller: true, controllerGranted: true}, true, nil
	}
	if displayStatusTransition(from, to) {
		current, err := currentStatusArchitect(ctx, q, writer, step.key)
		if err != nil {
			return authorization, true, err
		}
		if current && !step.changesParent() {
			return statusAuthorization{architect: true}, true, nil
		}
		return refuse("only the current issue architect or a person can change its display stage.")
	}
	if parent != nil && !step.changesParent() && (to == "todo" || to == "backlog" && workingStatus(from)) {
		current, err := currentStatusArchitect(ctx, q, writer, *parent)
		if err != nil {
			return authorization, true, err
		}
		if current {
			switch {
			case to == "backlog":
				return statusAuthorization{architect: true}, true, nil
			case from == "triage", from == "backlog":
				var eligible, allowed bool
				if err := q.QueryRow(ctx, `select coalesce((select eligible from issue_eligibility where issue_key=$1),false),
					case when $2='triage' then true else coalesce((select engine_payload->'payload'->>'writer_kind'='architect' and actor->>'id'=$3
						from events where engine_issue_key=$1 and type='issue.status_changed'
						and engine_payload->'payload'->>'new_status'='backlog' order by event_seq desc limit 1),false) end`,
					step.key, from, writer.actor.ID).Scan(&eligible, &allowed); err != nil {
					return authorization, true, err
				}
				if eligible && allowed {
					return statusAuthorization{architect: true}, true, nil
				}
			}
		}
		if to == "todo" && mode == "a1" && s.deps.ParentStatusRule.holds(step.project) {
			return authorization, false, nil
		}
	}
	if to == "done" {
		return refuse("use dispatch work close as the authorized architect; a status write is an administrative close.")
	}
	if to == "todo" && slices.Contains(model.IssueStatusesParked, from) {
		return refuse("a person or the project's controller must resume this paused child.")
	}
	if to == "todo" && workingStatus(from) {
		return refuse("the issue has already started.")
	}
	return refuse("this writer is not authorized for that change. A current architect can change its display stage; only the proven daemon can commit a workflow admission grant.")
}
