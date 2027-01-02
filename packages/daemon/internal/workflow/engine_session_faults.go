package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) sessionLost(ctx context.Context, tx pgx.Tx, fact intake.SessionLost) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	subject, runner := fmt.Sprintf("The %s of %s", fact.Role, issue.Key), "The "+string(fact.Role)
	if recordsSteps(*issue) {
		token, err := claimOf(*issue, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		if _, agent, ok := token.Cut(); ok {
			stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return intake.Result{}, err
			}
			keyed := false
			if stored != nil {
				for _, steps := range stored.Steps {
					if slices.ContainsFunc(steps, func(step record.PlanStep) bool {
						return step.AgentKey != "" && step.AgentName() == agent
					}) {
						keyed = true
						break
					}
				}
			}
			if keyed {
				subject = fmt.Sprintf("The agent %s of %s", agent, issue.Key)
				runner = "The agent " + string(agent)
				run, found, err := e.store.RunOfClaim(ctx, tx, issue.Key, issue.Generation, token)
				if err != nil {
					return intake.Result{}, err
				}
				if found && run.Mark == record.RunOpen && run.Ref.Generation() == issue.Generation && run.Ref.Kind() == record.PlaceStep {
					if s, ok := scopeOn(*issue, stored, run.Ref.Task().String()); ok && s.at() == plan.RunsAs(string(run.Role)) &&
						s.walk.Place.StepPlace(s.walk.Task) == run.Ref.Place() {
						step, found := record.StepAt(s.walk.Steps, s.walk.Place)
						if found && step.Role == string(run.Role) && step.AgentKey != "" && step.AgentName() == agent {
							subject += fmt.Sprintf(", on its %s step,", run.Role)
						}
					}
				}
			}
		}
	}
	kind := record.NoticeKind("session-lost")
	told := fmt.Sprintf("%s lost the session it recorded: %s. It is running a fresh agent, which has read none of its own earlier turns; only what it pushed and committed survives.",
		subject, strconv.Quote(fact.Detail))
	line := "workflow: a worker's recorded session was in no session store"
	fields := []any{"issue", issue.Key, "role", fact.Role, "claim", fact.Claim, "detail", fact.Detail}
	switch fact.Cause {
	case supervise.SessionLossTaskModelChanged:
		told = fmt.Sprintf("%s replaced its recorded session %s: %s. %s is running a fresh agent with no earlier turns.",
			subject, strconv.Quote(fact.Session), strconv.Quote(fact.Detail), runner)
		line = "workflow: a worker replaced a session incompatible with its task launch"
		fields = []any{"issue", issue.Key, "role", fact.Role, "claim", fact.Claim, "session", fact.Session, "cause", fact.Cause, "detail", fact.Detail}
	case supervise.SessionLossNotResumedByID:
		kind = "session-forgotten"
		told = fmt.Sprintf("%s forgot the session it recorded, %s: its pod's launcher is older than this release and could not look the session up by its id, and Oh My Pi did not resume it by that id. "+
			"The daemon deleted nothing of that session. %s is running a fresh agent, which has read none of its own earlier turns; only what it pushed and committed survives.",
			subject, strconv.Quote(fact.Session), runner)
		line = "workflow: a worker forgot its recorded session, which its pod's launcher could not look up and Oh My Pi did not resume by its id"
		fields = []any{"issue", issue.Key, "role", fact.Role, "claim", fact.Claim, "session", fact.Session, "cause", fact.Cause, "detail", fact.Detail}
	case supervise.SessionLossResumeDirectoryUnknown:
		kind = "session-forgotten"
		told = fmt.Sprintf("The %s of %s did not resume the session it recorded, %s: its pod, which an earlier release made on another worker image, cannot show that its Oh My Pi takes --resume-in-cwd, "+
			"and without that option the session could run in the directory it was saved in rather than the workspace. "+
			"The daemon deleted nothing of that session or of the workspace. The %s is running a fresh agent in the workspace, which has read none of its own earlier turns, and any task the claim holds goes to that agent.",
			fact.Role, issue.Key, strconv.Quote(fact.Session), fact.Role)
		line = "workflow: a worker did not resume its recorded session in a pod that cannot show its Oh My Pi takes --resume-in-cwd, and runs a fresh agent"
		fields = []any{"issue", issue.Key, "role", fact.Role, "claim", fact.Claim, "session", fact.Session, "cause", fact.Cause, "detail", fact.Detail}
	case supervise.SessionLossBackendChanged, supervise.SessionLossClaudeRoleChanged:
		kind = "session-forgotten"
		told = fmt.Sprintf("%s forgot the session it recorded, %s: %s. "+
			"The daemon did not delete the transcript. %s starts a fresh session with no earlier turns.",
			subject, strconv.Quote(fact.Session), strconv.Quote(fact.Detail), runner)
		line = "workflow: a worker forgot a session incompatible with its next launch"
		fields = []any{"issue", issue.Key, "role", fact.Role, "claim", fact.Claim, "session", fact.Session, "cause", fact.Cause, "detail", fact.Detail}
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.MessagePost{Body: told}); err != nil {
		return intake.Result{}, err
	}
	e.warnOnCommit(ctx, line, fields...)
	return intake.Result{}, e.notice(ctx, tx, issue.Key, record.Notice{
		Kind: kind, Role: fact.Role, Phase: issue.Phase, Reason: told})
}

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

func claimWriteRefusedReason(issue string, fact intake.ClaimWriteRefused, tellsArchitect bool) string {
	var out strings.Builder
	fmt.Fprintf(&out, "The daemon did not keep the new state of the %s claim of %s at generation %d, because the store refused the claim write. ",
		fact.Role, issue, fact.Generation)
	fmt.Fprintf(&out, "The store call was %s. The state in the store is %s, and the refused state was %s. ", fact.Store, fact.Stored, fact.Refused)
	switch {
	case fact.SQLState == "" && fact.Constraint == supervise.RuleOtherDelivery:
		fmt.Fprintf(&out, "The store found that the claim's row holds another delivery than the one the daemon retired, so there is no SQLSTATE, and the constraint is the store's rule %s. ",
			strconv.Quote(fact.Constraint))
	case fact.SQLState == "" && fact.Constraint == supervise.RuleStaleWriter:
		fmt.Fprintf(&out, "The store found that the claim's row is of a later launch generation, or that the claim's issue is in another tree than the write says, so there is no SQLSTATE, and the constraint is the store's rule %s. ",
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
		out.WriteString("Architect: if the role stays stuck for more than one probe interval (probe_interval_seconds), send the claim and this notice to the project's controller, whose role topic is `" +
			notify.RoleTopicPrefix + string(claim.ControllerToken(strings.ToLower(claim.ProjectOfKey(issue)))) + "`. ")
	}
	fmt.Fprintf(&out, "Operator: treat this as a defect of the daemon. In the daemon's log, find the lines %s and %s for this claim. "+
		"File the defect with the claim, the SQLSTATE and the constraint.", strconv.Quote(supervise.RefusedWriteLine), strconv.Quote(supervise.RereadLine))
	return out.String()
}
