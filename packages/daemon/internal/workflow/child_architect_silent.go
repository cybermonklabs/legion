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

// ChildArchitectSilenceCandidate reports whether the silence sweep hands c to the child architect
// silence check (SilentChildArchitects): the architect claim of a child issue of a tree, in a state
// the check reads (childArchitectSilenceEligible), with no silence report standing on it. The check
// judges the claim again as its own transaction reads it (silenceTree.judge).
func ChildArchitectSilenceCandidate(c supervise.Claim) bool {
	return c.Role == claim.RoleArchitect && c.Issue != "" && c.Tree != "" && !claim.IsTreeRoot(c.Issue, c.Tree) &&
		childArchitectSilenceEligible(c.State, c.SuspendedBy) && !c.ReportedSilent()
}

// childArchitectSilenceEligible reports whether a child issue's own architect claim in state,
// suspended by by, is read by the child architect silence check: every state except working,
// failed and retired, and suspended only when the idle release suspended it.
func childArchitectSilenceEligible(state supervise.ClaimState, by supervise.SuspendSource) bool {
	return supervise.HoldsRole(state, by) && state != supervise.StateWorking
}

// SilentChildArchitects reads, in tx, which of candidates, the claims the silence sweep hands the
// check (ChildArchitectSilenceCandidate), the check finds silent (silenceTree.judge), reading the
// tree of each once. While the project is paused it reports none.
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
	byTree := map[string][]string{}
	for _, c := range candidates {
		if _, seen := byTree[c.Tree]; !seen {
			treeOrder = append(treeOrder, c.Tree)
		}
		byTree[c.Tree] = append(byTree[c.Tree], c.Issue)
	}
	var findings []ChildArchitectSilenceFinding
	for _, key := range treeOrder {
		tree, live, err := readSilenceTree(ctx, tx, records, project, key)
		if err != nil {
			return nil, err
		}
		if !live {
			continue
		}
		for _, issue := range byTree[key] {
			child, silent, err := tree.judge(ctx, tx, issue, bound, now)
			if err != nil {
				return nil, err
			}
			if silent {
				findings = append(findings, ChildArchitectSilenceFinding{Token: child.token, Issue: issue,
					Launch: child.claim.Launch, LastTurnStart: child.lastTurn})
			}
		}
	}
	return findings, nil
}

// childArchitectSilent applies one intake.ChildArchitectSilent inside its own transaction. It
// judges the child's claim again as this transaction reads it (silenceTree.judge), and where the
// claim is silent and has started no turn since the sweep read it, it marks the claim reported
// silent until its next turn and queues one child-architect-silent notice to the architect above
// the child, or to the project's controller where no architect above the child holds its role.
// Every other fact is left unspent.
func (e *Engine) childArchitectSilent(ctx context.Context, tx pgx.Tx, fact intake.ChildArchitectSilent) (intake.Result, error) {
	if paused, err := projectPaused(ctx, tx, e.cfg.Project); err != nil || paused {
		return intake.Result{Unspent: err == nil}, err
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{Unspent: err == nil}, err
	}
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return intake.Result{}, err
	}
	tree, live, err := readSilenceTree(ctx, tx, e.store, project, issue.Tree)
	if err != nil || !live {
		return intake.Result{Unspent: err == nil}, err
	}
	now := e.now()
	child, silent, err := tree.judge(ctx, tx, issue.Key, fact.Bound, now)
	if err != nil || !silent || child.lastTurn.After(fact.LastTurnStart) {
		return intake.Result{Unspent: err == nil}, err
	}
	if err := store.MarkClaimSilentReportedTx(ctx, tx, child.token, now); err != nil {
		return intake.Result{}, err
	}
	stateWords := childArchitectStateWords(*child.claim)
	notice := record.Notice{
		Kind:   record.ChildArchitectSilentNotice,
		Role:   claim.RoleArchitect,
		Phase:  child.issue.Phase,
		Reason: childArchitectSilentRecord(child.issue, stateWords, child.debt, fact.Bound, now),
	}
	if tree.ancestorHoldsRole(child.issue) {
		if err := e.notice(ctx, tx, child.issue.Key, notice); err != nil {
			return intake.Result{}, err
		}
	} else {
		if err := e.enqueue(ctx, tx, child.issue.Key, record.ControllerNotice(notice)); err != nil {
			return intake.Result{}, err
		}
	}
	e.warnOnCommit(ctx, "workflow: a child issue's own architect claim started no turn past the bound; reported",
		"issue", child.issue.Key, "claim", child.token, "state", stateWords, "owed", child.debt.Kind, "since", child.debt.Since.UTC())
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

// silenceTree is what the child architect silence check reads of one live tree, once, in the
// caller's transaction (readSilenceTree): the tree's key, its claim project token, its issues
// (record.TreeByKey), their architect claims as the store records them, and its unfinished
// notices.
type silenceTree struct {
	records    record.Store
	project    string
	key        string
	issues     map[string]record.Issue
	architects record.ArchitectClaims
	notices    []record.OutboxRow
}

// silentChild is a child issue's own architect claim the check finds silent (silenceTree.judge):
// its issue, its token, its claim as the store records it, when it last started a turn, and the
// earliest work it is owed since.
type silentChild struct {
	issue    record.Issue
	token    claim.Token
	claim    *record.RoleClaim
	lastTurn time.Time
	debt     ChildArchitectDebt
}

// readSilenceTree reads in tx the tree key for the child architect silence check, and whether the
// tree is live: its root is recorded, in the workflow, and does not linger. Of a tree that is not
// live it reads nothing more. project is the claim project token (claim.ProjectToken).
func readSilenceTree(ctx context.Context, tx pgx.Tx, records record.Store, project, key string) (silenceTree, bool, error) {
	members, err := records.TreeIssues(ctx, tx, key)
	if err != nil {
		return silenceTree{}, false, err
	}
	issues := record.TreeByKey(members)
	if root, ok := issues[key]; !ok || !record.InWorkflow(root) || root.Lingers() {
		return silenceTree{}, false, nil
	}
	architects, err := record.ReadArchitectClaims(ctx, records, tx, project, issues)
	if err != nil {
		return silenceTree{}, false, err
	}
	notices, err := records.EarlierNotices(ctx, tx, key, 0)
	if err != nil {
		return silenceTree{}, false, err
	}
	return silenceTree{records: records, project: project, key: key, issues: issues, architects: architects, notices: notices}, true, nil
}

// judge is the silence check of the architect claim of key, an issue of t. The claim is silent
// where key is a child issue of the tree in the workflow, and the claim as the store records it is
// in a state the check reads (childArchitectSilenceEligible), carries no standing silence report
// (record.RoleClaim.ReportedSilent), and has started no turn past bound before now since the
// earliest notice, message or task the daemon owes it (readChildArchitectDebt). Every other claim
// is not, and judge returns false for it.
func (t silenceTree) judge(ctx context.Context, tx pgx.Tx, key string, bound time.Duration, now time.Time) (silentChild, bool, error) {
	issue, ok := t.issues[key]
	if !ok || claim.IsTreeRoot(issue.Key, issue.Tree) || !record.InWorkflow(issue) {
		return silentChild{}, false, nil
	}
	token, err := claim.NewToken(t.project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return silentChild{}, false, nil
	}
	c := t.architects[token]
	if c == nil || !childArchitectSilenceEligible(c.State, c.SuspendedBy) || c.ReportedSilent() {
		return silentChild{}, false, nil
	}
	lastTurn := c.LastTurnStarted()
	debt, owed, err := t.readChildArchitectDebt(ctx, tx, issue, token, c, lastTurn)
	if err != nil || !owed || !PastBound(debt.Since, bound, now) {
		return silentChild{}, false, err
	}
	return silentChild{issue: issue, token: token, claim: c, lastTurn: lastTurn, debt: debt}, true, nil
}

// readChildArchitectDebt returns the earliest notice, message or task the daemon owes c, the
// architect claim token of issue, an issue of t, that has had no turn since lastTurn, and whether
// any such debt exists: the claim's pending task, its message mark, an open message wake of its
// role (store.OpenMessageWakeTx), each notice of the tree the owner walk over the claims the store
// records sends to token (record.ArchitectClaims.Runs), and each start, role message, hook prompt
// or phase-ended message queued for it (record.Store.ArchitectOwedRows).
func (t silenceTree) readChildArchitectDebt(ctx context.Context, tx pgx.Tx, issue record.Issue, token claim.Token,
	c *record.RoleClaim, lastTurn time.Time,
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

	if c.Pending != nil && c.Pending.ConfirmedAt.IsZero() && !c.Pending.Relaunch() && unanswered(c.Pending.QueuedAt) {
		consider("task", c.Pending.QueuedAt)
	}

	if unanswered(c.MessageMarkAt) {
		consider("message", c.MessageMarkAt)
	}

	if at, open, err := store.OpenMessageWakeTx(ctx, tx, t.project, issue.Key, claim.RoleArchitect); err != nil {
		return ChildArchitectDebt{}, false, err
	} else if open && unanswered(at) {
		consider("message", at)
	}

	for _, row := range t.notices {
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
		rowIssue, ok := t.issues[row.Issue]
		if !ok {
			continue
		}
		owner, err := record.NoticeArchitect(t.project, t.issues, rowIssue, notice, t.architects.Runs)
		if err == nil && owner == token {
			consider("notice", row.CreatedAt)
		}
	}

	owedRows, err := t.records.ArchitectOwedRows(ctx, tx, t.key, issue.Key, token)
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
			if pods.IsMessageWake(p.WakeKind) {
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

// ancestorHoldsRole reports whether the architect the owner walk finds above issue in t, from its
// parent up to the tree root, holds its role and carries no standing silence report. Where it does
// not, no architect above the child will hear a notice, and the controller is told instead.
func (t silenceTree) ancestorHoldsRole(issue record.Issue) bool {
	runs := func(token claim.Token) bool {
		return t.architects.Runs(token) && !t.architects[token].ReportedSilent()
	}
	above, err := record.OwningArchitect(t.project, t.issues, issue, true, runs)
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
