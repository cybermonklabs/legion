package admit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (a *Admission) tellStalledTrees(ctx context.Context, tx pgx.Tx, judged *passJudgement, gate passGate) error {
	if a.stalledTreeNotice <= 0 {
		return nil
	}
	facts := judged.judgedFacts
	if !facts.RankCurrent && !facts.RankFallback && facts.RankRanked == 0 && len(judged.line) > 0 {
		unread := facts.RankState.Unread
		if unread == nil || unread.Since.IsZero() || facts.Now.Sub(unread.Since) <= a.stalledTreeNotice {
			return nil
		}
	}
	now := a.now()
	running := record.RunningRoots(judged.issues, facts)
	recorded := record.QuietTrees(judged.issues, nil, now)
	var candidates []record.Issue
	for _, issue := range judged.issues {
		measure := recorded[issue.Key]
		if _, runs := running[issue.Key]; runs && !measure.MovedAt.IsZero() && measure.Quiet > a.stalledTreeNotice {
			candidates = append(candidates, issue)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	pause, found, err := store.OpenOrLastPauseTx(ctx, tx, a.project)
	if err != nil {
		return err
	}
	if found && (!pause.Ended() || now.Sub(pause.EndedAt) <= a.stalledTreeNotice) {
		return nil
	}

	members := make(map[string][]record.Issue)
	memberOf := make(map[string]string)
	var keys []string
	for _, issue := range judged.issues {
		if record.TreeMember(issue) {
			members[issue.Tree] = append(members[issue.Tree], issue)
			memberOf[issue.Key] = issue.Tree
			keys = append(keys, issue.Key)
		}
	}
	project, err := claim.ProjectToken(a.project)
	if err != nil {
		return err
	}
	claims, working, err := stalledTreeClaims(ctx, tx, project, keys, memberOf)
	if err != nil {
		return err
	}
	quiet := record.QuietTrees(judged.issues, claims, now)
	holds := stalledLineOf(judged)
	canMove := a.stalledLineCanMove(judged, holds, working, gate)
	for _, root := range candidates {
		measure := quiet[root.Key]
		if measure.Quiet <= a.stalledTreeNotice || working[root.Key] || holds.allWait(members[root.Key], canMove) {
			continue
		}
		stands, err := a.lockOrOwePass(ctx, tx, root)
		if err != nil {
			return err
		}
		if !stands {
			continue
		}
		marked, err := markTreeStallNotice(ctx, tx, a.project, root.Key, measure.MovedAt)
		if err != nil {
			return err
		}
		if !marked {
			continue
		}
		notice, err := a.stalledTreeNoticeFor(ctx, tx, root.Key, measure, members[root.Key])
		if err != nil {
			return err
		}
		if err := a.enqueue(ctx, tx, root.Key, notice, now); err != nil {
			return err
		}
		// control (1, r2) sends to both: the old controller notice of the same stall as well, as 4e4000c0 queued it.
		if err := a.enqueue(ctx, tx, root.Key, record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: notice.Reason}, now); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: told the controller a tree has stopped", "issue", root.Key,
				"quiet", measure.Quiet, "movedAt", measure.MovedAt)
		})
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: told the root's architect its tree has stopped", "issue", root.Key,
				"quiet", measure.Quiet, "movedAt", measure.MovedAt)
		})
	}
	return nil
}

func stalledTreeClaims(ctx context.Context, tx pgx.Tx, project string, keys []string, memberOf map[string]string) ([]record.TreeClaim, map[string]bool, error) {
	rows, err := tx.Query(ctx, `select token, issue, state, step_at, turn_started_at, last_turn_start, last_turn_end
		from claims where issue = any($1) and project = $2`, keys, project)
	if err != nil {
		return nil, nil, fmt.Errorf("read claims for the quiet trees of %s: %w", project, err)
	}
	defer rows.Close()
	working := make(map[string]bool)
	var claims []record.TreeClaim
	for rows.Next() {
		var held record.TreeClaim
		var state supervise.ClaimState
		var stepAt, turnAt *time.Time
		var lastTurnStart, lastTurnEnd sql.NullTime
		if err := rows.Scan(&held.Token, &held.Issue, &state, &stepAt, &turnAt, &lastTurnStart, &lastTurnEnd); err != nil {
			return nil, nil, err
		}
		if stepAt != nil {
			held.StepAt = *stepAt
		}
		if turnAt != nil {
			held.TurnStartedAt = *turnAt
		}
		claims = append(claims, held)
		switch state {
		case supervise.StateQueued, supervise.StateIdle, supervise.StateFailed, supervise.StateExhausted:
		case supervise.StateReady:
			if _, open := supervise.OpenTurnOf(lastTurnStart.Time, lastTurnEnd.Time); open {
				working[memberOf[held.Issue]] = true
			}
		default:
			working[memberOf[held.Issue]] = true
		}
	}
	return claims, working, rows.Err()
}

// markTreeStallNotice records the notice of a stall once per movement of the root. A queued notice of either
// recipient, the root's architect or the controller an earlier release told, holds the next one back.
func markTreeStallNotice(ctx context.Context, tx pgx.Tx, project, root string, movedAt time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update issues set tree_stalled_told_at = $3
		where project = $1 and key = $2 and tree = $2 and moved_at <= $3
		and (tree_stalled_told_at is null or tree_stalled_told_at < $3)
		and not exists (select 1 from outbox where project = $1 and issue = $2
			and kind in ('notice', 'controller_notice') and payload->>'kind' = 'tree-stalled')`, project, root, movedAt)
	if err != nil {
		return false, fmt.Errorf("record the quiet-tree notice for %s: %w", root, err)
	}
	return tag.RowsAffected() == 1, nil
}

type stalledLine struct {
	entries map[string]record.LineEntry
	words   map[string]record.HeldReason
	live    map[string]bool
	facts   record.LineFacts
}

func stalledLineOf(judged *passJudgement) stalledLine {
	line := stalledLine{entries: make(map[string]record.LineEntry, len(judged.line)), words: make(map[string]record.HeldReason),
		live: make(map[string]bool, len(judged.issues)), facts: judged.judgedFacts}
	for _, entry := range judged.line {
		line.entries[entry.Issue.Key] = entry
	}
	for _, row := range judged.dropped {
		if _, seen := line.words[row.Issue]; !seen {
			line.words[row.Issue] = row.Reason
		}
	}
	for _, issue := range judged.issues {
		line.live[issue.Key] = record.InWorkflow(issue)
	}
	return line
}

func (h stalledLine) waitsByDesign(issue record.Issue) bool {
	if issue.AwaitingPerson() {
		return true
	}
	if _, waits := h.facts.DeclaredWaits[issue.Key]; waits {
		return true
	}
	if entry, waits := h.entries[issue.Key]; waits {
		return !entry.Holds
	}
	firstPhase := issue.Phase == phase.Admitted && !record.QueuedRoot(issue, h.facts.Lifecycles[issue.Key], h.facts.Gates[issue.Key])
	if !h.live[issue.Key] || !firstPhase && issue.Phase != phase.AwaitingChildren {
		return false
	}
	switch h.words[issue.Key] {
	case record.HeldRootAwaitingPerson, record.HeldDesignGate, record.HeldDispatchBlocker,
		record.HeldChildrenFirst, record.HeldAwaitingChildren, record.HeldCloseWaits:
		return true
	default:
		return false
	}
}

func (h stalledLine) waitsForChecks(issue record.Issue) bool {
	if issue.Phase != phase.Verifying {
		return false
	}
	if len(issue.CloseWait) == 0 {
		return true
	}
	var wait record.StoredWait
	if err := json.Unmarshal(issue.CloseWait, &wait); err != nil {
		return false
	}
	return !slices.ContainsFunc(wait.OpenChildren, func(child record.WaitIssue) bool { return !h.live[child.Key] })
}

func (h stalledLine) waitsOutsideTree(issue record.Issue) bool {
	var open []record.OpenChild
	if issue.Phase == phase.AwaitingChildren {
		open = h.facts.StartedParentWaits[issue.Key].Open
		if len(open) == 0 {
			return false
		}
	} else {
		entry, stands := h.entries[issue.Key]
		if !stands || entry.Kind != record.LineWaitingOnIssue || len(entry.Waits) == 0 && entry.WaitingOn == "" {
			return false
		}
		open = h.facts.ChildWaits[issue.Key].Open
	}
	project := claim.ProjectOfKey(issue.Key)
	return !slices.ContainsFunc(open, func(child record.OpenChild) bool {
		return !child.Released && claim.KeyOfProject(project, child.Key)
	})
}

func (h stalledLine) allWait(members []record.Issue, canMove bool) bool {
	return !slices.ContainsFunc(members, func(issue record.Issue) bool {
		return !h.waitsForChecks(issue) && !h.waitsOutsideTree(issue) && !(canMove && h.waitsByDesign(issue))
	})
}

func (a *Admission) stalledLineCanMove(judged *passJudgement, holds stalledLine, working map[string]bool, gate passGate) bool {
	if len(working) > 0 {
		return true
	}
	holders := make(map[string]bool, len(judged.slots))
	for _, slot := range judged.slots {
		holders[slot.Issue] = true
	}
	var held record.SlotHolders
	for _, issue := range judged.issues {
		if holders[issue.Key] {
			held.Add(issue)
			if !holds.waitsByDesign(issue) {
				return true
			}
		}
	}
	for _, entry := range judged.line {
		facts := judged.judgedFacts
		if !facts.RankCurrent && !facts.RankFallback && entry.Band == "" {
			continue
		}
		if len(blockers.LineWaitsOn(judged.rows, entry)) == 0 && entry.WaitingOn == "" && a.capLets(entry, held, facts, gate) {
			return true
		}
	}
	return false
}

const stalledTreeNoticeReasonBytes = 8 << 10

func (a *Admission) stalledTreeNoticeFor(ctx context.Context, tx pgx.Tx, root string, measure record.TreeQuiet, members []record.Issue) (record.Notice, error) {
	keys := make([]string, 0, len(members))
	for _, issue := range members {
		keys = append(keys, issue.Key)
	}
	requests, err := a.store.PullRequestSetsOf(ctx, tx, keys)
	if err != nil {
		return record.Notice{}, err
	}
	const action = "\nRead the tree and decide what it needs. You can ask a role what it waits on."
	const omissionSpace = len("\n18446744073709551615 details omitted.")
	var reason strings.Builder
	fmt.Fprintf(&reason, "%s has stopped. The tree has been quiet for %.1f hours. No agent of the tree is at work.", root, measure.Quiet.Hours())
	omitted := 0
	appendDetail := func(detail string) bool {
		if reason.Len()+len(detail)+omissionSpace+len(action) > stalledTreeNoticeReasonBytes {
			omitted++
			return false
		}
		reason.WriteString(detail)
		return true
	}
	for _, issue := range members {
		var description strings.Builder
		fmt.Fprintf(&description, "\n%s is in %s. ", issue.Key, issue.Phase)
		var roles []claim.Role
		for _, step := range issue.Running {
			if !slices.Contains(roles, step.Role) {
				roles = append(roles, step.Role)
			}
		}
		stopped, found, err := a.store.StoppedStep(ctx, tx, issue, "")
		if err != nil {
			return record.Notice{}, err
		}
		if found && !slices.Contains(roles, stopped.Role) {
			roles = append(roles, stopped.Role)
		}
		if len(roles) == 0 {
			description.WriteString("No role works this phase. ")
		}
		for _, role := range roles {
			fmt.Fprintf(&description, "The %s has the turn. ", role)
		}
		pullRequests := requests[issue.Key]
		if len(pullRequests) == 0 {
			description.WriteString("The record holds no pull request.")
		}
		if !appendDetail(description.String()) {
			omitted += len(pullRequests)
			continue
		}
		for _, pr := range pullRequests {
			appendDetail(fmt.Sprintf("Pull request %s#%d is %s. ", pr.Repo, pr.Number, pr.State))
		}
	}
	if omitted > 0 {
		fmt.Fprintf(&reason, "\n%d details omitted.", omitted)
	}
	reason.WriteString(action)
	return record.Notice{Kind: record.TreeStalledNotice, Role: claim.RoleArchitect, Reason: reason.String()}, nil
}
