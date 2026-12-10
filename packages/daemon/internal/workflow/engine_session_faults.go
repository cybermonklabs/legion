package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// sessionLost tells the issue and its architect that a worker forgot its recorded session, so the
// agent working the issue now has read none of its own earlier work: it runs from a fresh session,
// and only what it pushed and committed survives. Nothing of the issue moves — the worker is
// running — and nothing is held: the report is the whole point, since a worker that lost its
// memory is otherwise indistinguishable from one that is merely slow. The controller gets no copy:
// the architect is the one who acts on it, and a person reads the issue (#4065). An issue the
// record does not hold tells nobody.
//
// The fact's cause chooses the words, the notice kind and the warning line. A session no store
// holds (gone, and a fact with no cause) and a Claude Code claim's session with no transcript file
// are told as lost, in a notice of the kind session-lost. A session that the pod's launcher, older
// than this release, could not look up by its id, and that Oh My Pi did not resume by that id, is
// told as forgotten, in a notice of the kind session-forgotten, and nothing says it was lost:
// nothing of it was deleted, and a store may hold it still (dispatch://INFRA-4108 R3). The kind is
// part of what the architect hears, since the outbox publishes each notice as `<kind> on <issue>`
// (the daemon's noticeSummary), so that forget has a kind of its own.
//
// The detail of a lost session can be the runtime's own account of the failed resume, which
// carries a session file name and a transport error from outside the daemon, and this sentence is
// read into an agent's prompt, so it is quoted as a Go string (strconv.Quote): the quotes bound it,
// and a quote or a newline inside it is escaped rather than closing the one around it.
// sessionStoreFault quotes its own detail for the same reason. The words of a forgotten session
// carry no detail; they name the session the claim forgot (intake.SessionLost.Session), which the
// agent's registration chose, quoted the same way.
func (e *Engine) sessionLost(ctx context.Context, tx pgx.Tx, fact intake.SessionLost) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	kind := record.NoticeKind("session-lost")
	told := fmt.Sprintf("The %s of %s lost the session it recorded: %s. It is running a fresh agent, which has read none of its own earlier turns; only what it pushed and committed survives.",
		fact.Role, issue.Key, strconv.Quote(fact.Detail))
	line := "workflow: a worker's recorded session was in no session store"
	fields := []any{"issue", issue.Key, "role", fact.Role, "detail", fact.Detail}
	if fact.Cause == supervise.SessionLossNotResumedByID {
		kind = "session-forgotten"
		told = fmt.Sprintf("The %s of %s forgot the session it recorded, %s: its pod's launcher is older than this release and could not look the session up by its id, and Oh My Pi did not resume it by that id. "+
			"The daemon deleted nothing of that session. The %s is running a fresh agent, which has read none of its own earlier turns; only what it pushed and committed survives.",
			fact.Role, issue.Key, strconv.Quote(fact.Session), fact.Role)
		line = "workflow: a worker forgot its recorded session, which its pod's launcher could not look up and Oh My Pi did not resume by its id"
		fields = []any{"issue", issue.Key, "role", fact.Role, "session", fact.Session, "cause", fact.Cause, "detail", fact.Detail}
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: told}); err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, line, fields...)
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{
		Kind: kind, Role: fact.Role, Phase: issue.Phase, Reason: told})
}

// sessionStoreFault tells the issue and the controller that no worker of the issue can start
// because the session store cannot be asked. It is not the claim's failure and holds no phase: the
// daemon keeps the session and starts again every minute, and this is how the people who can fix
// the store learn that they must. The supervisor decides how often it is told — at the first such
// start, then hourly — so every fact that reaches here is reported.
func (e *Engine) sessionStoreFault(ctx context.Context, tx pgx.Tx, fact intake.SessionStoreFault) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	told := fmt.Sprintf("The %s of %s cannot be started: the session store could not be asked for its session: %s. Nothing is lost and nothing is charged; the daemon tries again every minute, and no worker of this issue runs until the store answers.",
		fact.Role, issue.Key, strconv.Quote(fact.Detail))
	if err := e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: told}); err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, "workflow: the session store could not be asked for a start", "issue", issue.Key, "role", fact.Role, "detail", fact.Detail)
	return intake.Result{}, e.enqueue(ctx, tx, issue.Key, record.ControllerNotice(record.Notice{
		Kind: "session-store-fault", Role: fact.Role, Phase: issue.Phase, Reason: told}))
}

// claimWriteRefused tells who must know that the store refused a claim write for good
// (intake.ClaimWriteRefused): the architect the notice's walk reaches, unless the claim is the
// tree root's own architect, and the controller, in a row of its own (noticeWithController, or
// that row alone where no architect is told). The roles told are those a run of provider errors
// tells (the daemon's providerErrorRunReached):
//
//   - a phase worker's claim tells the architect that owns the issue and the controller;
//   - the tree root's architect's own claim tells the controller alone, since its notice would
//     reach the claim it is about;
//   - a child's own architect's claim tells the architect above that child, where the walk of
//     the notice's kind starts (record.NoticeStartsAtParent), and the controller.
//
// The fact's event id keeps the telling to once for each claim, generation, SQLSTATE and
// constraint (the daemon's workflowRuntime.claimWriteRefused), so nothing here counts. An issue
// the record does not hold tells nobody.
func (e *Engine) claimWriteRefused(ctx context.Context, tx pgx.Tx, fact intake.ClaimWriteRefused) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	tellsArchitect := !claim.IsTreeArchitect(fact.Role, issue.Key, fact.Tree)
	notice := record.Notice{Kind: record.ClaimWriteRefusedNotice, Role: fact.Role,
		Reason: claimWriteRefusedReason(issue.Key, fact, tellsArchitect)}
	if tellsArchitect {
		return intake.Result{}, e.noticeWithController(ctx, tx, issue.Key, notice)
	}
	return intake.Result{}, e.enqueue(ctx, tx, issue.Key, record.ControllerNotice(notice))
}

// claimWriteRefusedReason is the reason of a claim-write-refused notice, built from the fact's
// fields alone: what the store refused and what the daemon did, then what each reader does. The
// architect's part is left out where no architect is told (tellsArchitect). The controller's part
// names supervise's two log lines whole (supervise.RefusedWriteLine, supervise.RereadLine): the
// refused write, with its store call, states, SQLSTATE and constraint, and the read of the claim's
// row after it. The constraint is the server's name for it or the store's rule word, so it is
// quoted as a Go string (strconv.Quote), as the session faults quote their detail: a quote or a
// newline in it stays inside the sentence. A refusal with no SQLSTATE is the store's own, and the
// reason says what the store found: another delivery in the claim's row than the one a retirement
// deletes (supervise.RuleOtherDelivery), which the store found by its statements, or else a row it
// refused before it sent a statement.
func claimWriteRefusedReason(issue string, fact intake.ClaimWriteRefused, tellsArchitect bool) string {
	var out strings.Builder
	fmt.Fprintf(&out, "The daemon did not keep the new state of the %s claim of %s at generation %d, because the store refused the claim write. ",
		fact.Role, issue, fact.Generation)
	fmt.Fprintf(&out, "The store call was %s. The state in the store is %s, and the refused state was %s. ", fact.Store, fact.Stored, fact.Refused)
	switch {
	case fact.SQLState == "" && fact.Constraint == supervise.RuleOtherDelivery:
		fmt.Fprintf(&out, "The store found that the claim's row holds another delivery than the one the daemon retired, so there is no SQLSTATE, and the constraint is the store's rule %s. ",
			strconv.Quote(fact.Constraint))
	case fact.SQLState == "":
		fmt.Fprintf(&out, "The store refused the write before it sent a statement, so there is no SQLSTATE, and the constraint is the store's rule %s. ",
			strconv.Quote(fact.Constraint))
	case fact.Constraint == "":
		fmt.Fprintf(&out, "The SQLSTATE is %s, and the server named no constraint. ", fact.SQLState)
	default:
		fmt.Fprintf(&out, "The SQLSTATE is %s, and the constraint is %s. ", fact.SQLState, strconv.Quote(fact.Constraint))
	}
	out.WriteString("The daemon put the claim back to the row in the store, and it asks the agent for its state. ")
	if tellsArchitect {
		out.WriteString("Architect: act only if the role stays stuck for more than one probe interval (probe_interval_seconds). " +
			"Then send the claim and this notice to the controller. ")
	}
	fmt.Fprintf(&out, "Controller: treat this as a defect of the daemon. In the daemon's log, find the lines %s and %s for this claim. "+
		"File the defect with the claim, the SQLSTATE and the constraint.", strconv.Quote(supervise.RefusedWriteLine), strconv.Quote(supervise.RereadLine))
	return out.String()
}
