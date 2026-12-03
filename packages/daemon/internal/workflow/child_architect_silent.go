package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ChildArchitectDebt is the earliest notice, message or task the daemon owes a child issue's own
// architect claim that has had no turn since.
type ChildArchitectDebt struct {
	Kind  string
	Since time.Time
}

// ChildArchitectSilenceFinding is one child issue's own architect claim the silence sweep found
// with owed work and no turn started past the bound.
type ChildArchitectSilenceFinding struct {
	Token         claim.Token
	Issue         string
	Launch        uint64
	LastTurnStart time.Time
}

// ChildArchitectSilenceEligible reports whether a child issue's own architect claim in state,
// suspended by by, is read by the child architect silence check: every state except working,
// failed and retired, and suspended only when the idle release suspended it.
func ChildArchitectSilenceEligible(state supervise.ClaimState, by supervise.SuspendSource) bool {
	return supervise.HoldsRole(state, by) && state != supervise.StateWorking
}

// ClaimLastTurnStart is when a claim last started a turn: the later of its recorded turn start
// and its step record's turn start.
func ClaimLastTurnStart(lastTurnStart, stepTurnStarted time.Time) time.Time {
	if stepTurnStarted.After(lastTurnStart) {
		return stepTurnStarted
	}
	return lastTurnStart
}

// SilentChildArchitects reads, in tx, which of candidates — child issue architect claims in
// eligible states — belong to a running issue in a live tree and have started no turn past bound
// since the earliest notice, message or task the daemon owes them. While the project is paused it
// reports none.
func SilentChildArchitects(ctx context.Context, tx pgx.Tx, records record.Store, dispatchProject string,
	candidates []supervise.Claim, bound time.Duration, now time.Time,
) ([]ChildArchitectSilenceFinding, error) {
	if len(candidates) == 0 || bound <= 0 {
		return nil, nil
	}
	if paused, err := projectPaused(ctx, tx, dispatchProject); err != nil || paused {
		return nil, err
	}
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return nil, err
	}
	var treeOrder []string
	byTree := map[string][]supervise.Claim{}
	for _, c := range candidates {
		if c.Role != claim.RoleArchitect || c.Issue == "" || c.Tree == "" || claim.IsTreeRoot(c.Issue, c.Tree) {
			continue
		}
		if !ChildArchitectSilenceEligible(c.State, c.SuspendedBy) || c.ReportedSilent() {
			continue
		}
		if _, seen := byTree[c.Tree]; !seen {
			treeOrder = append(treeOrder, c.Tree)
		}
		byTree[c.Tree] = append(byTree[c.Tree], c)
	}
	var findings []ChildArchitectSilenceFinding
	for _, treeKey := range treeOrder {
		members, err := records.TreeIssues(ctx, tx, treeKey)
		if err != nil {
			return nil, err
		}
		tree := record.TreeByKey(members)
		root, ok := tree[treeKey]
		if !ok || !record.InWorkflow(root) || root.Lingers() {
			continue
		}
		claimsByToken, err := readTreeArchitectClaims(ctx, tx, records, project, tree)
		if err != nil {
			return nil, err
		}
		notices, err := record.TreeNotices(ctx, tx, treeKey)
		if err != nil {
			return nil, err
		}
		for _, cand := range byTree[treeKey] {
			issue, ok := tree[cand.Issue]
			if !ok || claim.IsTreeRoot(issue.Key, issue.Tree) || !record.InWorkflow(issue) {
				continue
			}
			stored := claimsByToken[cand.Token]
			if stored == nil || !ChildArchitectSilenceEligible(stored.State, stored.SuspendedBy) || stored.ReportedSilent() {
				continue
			}
			lastTurn := ClaimLastTurnStart(stored.LastTurnStart, stored.Step.TurnStartedAt)
			debt, owed, err := readChildArchitectDebt(ctx, tx, project, tree, issue, cand.Token, stored, lastTurn, claimsByToken, notices)
			if err != nil {
				return nil, err
			}
			if !owed || !PastBound(debt.Since, bound, now) {
				continue
			}
			findings = append(findings, ChildArchitectSilenceFinding{
				Token:         cand.Token,
				Issue:         cand.Issue,
				Launch:        stored.Launch,
				LastTurnStart: lastTurn,
			})
		}
	}
	return findings, nil
}

// childArchitectSilent applies one intake.ChildArchitectSilent inside its own transaction. It
// re-reads the child's tree, claim and owed work, marks the claim reported silent until its next
// turn, and queues one child-architect-silent notice to the architect above the child, or to the
// project's controller where no architect above the child holds its role.
func (e *Engine) childArchitectSilent(ctx context.Context, tx pgx.Tx, fact intake.ChildArchitectSilent) (intake.Result, error) {
	if paused, err := projectPaused(ctx, tx, e.cfg.Project); err != nil || paused {
		return intake.Result{Unspent: err == nil}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil || claim.IsTreeRoot(issue.Key, issue.Tree) || !record.InWorkflow(*issue) {
		return intake.Result{Unspent: true}, nil
	}
	members, err := e.store.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	tree := record.TreeByKey(members)
	root, ok := tree[issue.Tree]
	if !ok || !record.InWorkflow(root) || root.Lingers() {
		return intake.Result{Unspent: true}, nil
	}
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return intake.Result{Unspent: true}, nil
	}
	claimsByToken, err := readTreeArchitectClaims(ctx, tx, e.store, project, tree)
	if err != nil {
		return intake.Result{}, err
	}
	c := claimsByToken[token]
	if c == nil || !ChildArchitectSilenceEligible(c.State, c.SuspendedBy) {
		return intake.Result{Unspent: true}, nil
	}
	if c.ReportedSilent() {
		return intake.Result{}, nil
	}
	lastTurn := ClaimLastTurnStart(c.LastTurnStart, c.Step.TurnStartedAt)
	if lastTurn.After(fact.LastTurnStart) {
		return intake.Result{Unspent: true}, nil
	}
	notices, err := record.TreeNotices(ctx, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	debt, owed, err := readChildArchitectDebt(ctx, tx, project, tree, *issue, token, c, lastTurn, claimsByToken, notices)
	if err != nil {
		return intake.Result{}, err
	}
	now := e.now()
	if !owed || !PastBound(debt.Since, fact.Bound, now) {
		return intake.Result{Unspent: true}, nil
	}
	if err := store.MarkClaimSilentReportedTx(ctx, tx, token, now); err != nil {
		return intake.Result{}, err
	}
	stateWords := childArchitectStateWords(*c)
	reason := childArchitectSilentRecord(*issue, stateWords, debt, fact.Bound, now)
	notice := record.Notice{
		Kind:   record.ChildArchitectSilentNotice,
		Role:   claim.RoleArchitect,
		Phase:  issue.Phase,
		Reason: reason,
	}
	if ancestorHoldsRole(project, tree, *issue, claimsByToken) {
		if err := e.notice(ctx, tx, issue.Key, notice); err != nil {
			return intake.Result{}, err
		}
	} else {
		if err := e.enqueue(ctx, tx, issue.Key, record.ControllerNotice(notice)); err != nil {
			return intake.Result{}, err
		}
	}
	e.warnOnCommit(ctx, "workflow: a child issue's own architect claim started no turn past the bound; reported",
		"issue", issue.Key, "claim", token, "state", stateWords, "owed", debt.Kind, "since", debt.Since.UTC())
	return intake.Result{}, nil
}

// projectPaused reports whether project currently has an open pause.
func projectPaused(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	open, found, err := store.OpenOrLastPauseTx(ctx, tx, project)
	if err != nil {
		return false, err
	}
	return found && open.EndedAt.IsZero(), nil
}

// readTreeArchitectClaims reads the stored architect claim for every issue in tree in one query.
func readTreeArchitectClaims(ctx context.Context, tx pgx.Tx, records record.Store, project string,
	tree map[string]record.Issue,
) (map[claim.Token]*record.RoleClaim, error) {
	tokens := make([]claim.Token, 0, len(tree))
	for key := range tree {
		if token, err := claim.NewToken(project, key, claim.RoleArchitect); err == nil {
			tokens = append(tokens, token)
		}
	}
	return records.RoleClaims(ctx, tx, tokens)
}

// readChildArchitectDebt returns the earliest notice, message or task the daemon owes issue's own
// architect claim token that has had no turn since lastTurn, and whether any such debt exists.
func readChildArchitectDebt(ctx context.Context, tx pgx.Tx, project string, tree map[string]record.Issue,
	issue record.Issue, token claim.Token, c *record.RoleClaim, lastTurn time.Time,
	claimsByToken map[claim.Token]*record.RoleClaim, notices []record.OutboxRow,
) (ChildArchitectDebt, bool, error) {
	var best ChildArchitectDebt
	consider := func(kind string, at time.Time) {
		if at.IsZero() {
			return
		}
		if best.Since.IsZero() || at.Before(best.Since) {
			best = ChildArchitectDebt{Kind: kind, Since: at.UTC()}
		}
	}
	unanswered := func(at time.Time) bool {
		return !at.IsZero() && (lastTurn.IsZero() || at.After(lastTurn))
	}

	// 1. Pending task on the claim itself.
	if c.Pending != nil && c.Pending.ConfirmedAt.IsZero() && !c.Pending.Relaunch() && unanswered(c.Pending.QueuedAt) {
		consider("task", c.Pending.QueuedAt)
	}

	// 2. Standing Envoy message mark on the claim.
	if unanswered(c.MessageMarkAt) {
		consider("message", c.MessageMarkAt)
	}

	// 3. Open message wake in pod_resumes.
	if at, open, err := store.OpenMessageWakeTx(ctx, tx, project, issue.Key, claim.RoleArchitect); err != nil {
		return ChildArchitectDebt{}, false, err
	} else if open && unanswered(at) {
		consider("message", at)
	}

	// 4. Unfinished notice rows in the tree routed to this architect under HoldsRole.
	rawRuns := func(tok claim.Token) bool {
		held := claimsByToken[tok]
		return held != nil && supervise.HoldsRole(held.State, held.SuspendedBy)
	}
	for _, row := range notices {
		if !unanswered(row.CreatedAt) {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			continue
		}
		notice, ok := payload.(record.Notice)
		if !ok {
			continue
		}
		rowIssue, ok := tree[row.Issue]
		if !ok {
			continue
		}
		owner, err := noticeArchitectForDebt(project, tree, rowIssue, notice, rawRuns)
		if err == nil && owner == token {
			consider("notice", row.CreatedAt)
		}
	}

	// 5. Unfinished start, role-message, hook-prompt or phase-ended rows queued for this architect.
	owedRows, err := record.ArchitectOwedRows(ctx, tx, issue.Key, token)
	if err != nil {
		return ChildArchitectDebt{}, false, err
	}
	for _, row := range owedRows {
		if !unanswered(row.CreatedAt) {
			continue
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			continue
		}
		switch p := payload.(type) {
		case record.SuperviseRequest:
			if p.WakeKind == pods.WakeRoleMessage || p.WakeKind == pods.WakeAgentMessage || p.WakeKind == pods.WakeFollowedTopic {
				consider("message", row.CreatedAt)
			} else if p.Task != "" {
				consider("task", row.CreatedAt)
			}
		case record.RoleMessage, record.HookPrompt, record.PhaseEnded:
			consider("message", row.CreatedAt)
		}
	}

	return best, !best.Since.IsZero(), nil
}

// noticeArchitectForDebt resolves which architect claim a notice targets under runs, matching
// internal/daemon's noticeArchitect: catch-ups and owner-steps target the issue's own architect,
// and every other notice walks from the issue or its parent.
func noticeArchitectForDebt(project string, tree map[string]record.Issue, issue record.Issue,
	notice record.Notice, runs func(claim.Token) bool,
) (claim.Token, error) {
	if notice.CatchUp != nil || notice.Kind == record.OwnerStepNotice {
		return claim.NewToken(project, issue.Key, claim.RoleArchitect)
	}
	return record.OwningArchitect(project, tree, issue, record.NoticeStartsAtParent(notice.Kind, notice.Role), runs)
}

// ancestorHoldsRole reports whether the architect the owner walk finds above issue in tree, from
// its parent up to the tree root, holds its role and carries no standing silence report. Where it
// does not, no architect above the child will hear a notice, and the controller is told instead.
func ancestorHoldsRole(project string, tree map[string]record.Issue, issue record.Issue,
	claims map[claim.Token]*record.RoleClaim,
) bool {
	runs := func(token claim.Token) bool {
		c := claims[token]
		return c != nil && supervise.HoldsRole(c.State, c.SuspendedBy) && !c.ReportedSilent()
	}
	above, err := record.OwningArchitect(project, tree, issue, true, runs)
	return err == nil && runs(above)
}

// childArchitectStateWords describes the claim's state in plain words for the silence report.
func childArchitectStateWords(c record.RoleClaim) string {
	state := string(c.State)
	if c.State == supervise.StateSuspended && c.SuspendedBy == supervise.SuspendedByReleased {
		state = "released"
	} else if c.Launch > 1 && (c.State == supervise.StateQueued || c.State == supervise.StateLaunching ||
		c.State == supervise.StateLaunchUncertain || c.State == supervise.StateShimConnected || c.State == supervise.StateRegistered) {
		state = fmt.Sprintf("relaunching (%s, launch %d)", c.State, c.Launch)
	}
	if c.ProviderErrorRun > 0 {
		word := "errors"
		if c.ProviderErrorRun == 1 {
			word = "error"
		}
		state = fmt.Sprintf("%s, after %d provider %s in a row", state, c.ProviderErrorRun, word)
	}
	return state
}

// childArchitectSilentRecord formats the plain-words reason of a child-architect-silent notice.
func childArchitectSilentRecord(issue record.Issue, state string, debt ChildArchitectDebt, bound time.Duration, now time.Time) string {
	what := "a " + debt.Kind
	if debt.Kind == "message" {
		what = "a role message"
	}
	return fmt.Sprintf(
		"The architect claim of %s (%s) has started no turn for %s (past worker_silence_minutes, %s) since the daemon owed it %s at %s. "+
			"Until this claim starts a turn, the daemon sends notices for %s to the architect above it.",
		issue.Key, state, now.Sub(debt.Since).Round(time.Second), bound.Round(time.Second),
		what, debt.Since.UTC().Format(time.RFC3339), issue.Key,
	)
}
