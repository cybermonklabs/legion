package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) validateIssueBranch(ctx context.Context, row record.OutboxRow, payload record.IssueBranch) (record.Issue, outboxkit.Verdict, error) {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return record.Issue{}, outboxkit.Verdict{}, err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox issue branch serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", issue.Generation)
		return issue, outboxkit.Verdict{Drop: fmt.Sprintf("generation %d is not current generation %d", payload.Generation, issue.Generation)}, nil
	}
	return issue, outboxkit.Verdict{}, nil
}

type superviseValidation struct {
	issue        record.Issue
	prevalidated bool
	stopChecked  bool
	machine      *supervise.Machine
	found        bool
	held         supervise.Claim
	stoppable    bool
}

func (r *outbox) validateSupervise(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (superviseValidation, outboxkit.Verdict, error) {
	var read superviseValidation
	if (payload.Op != "start" && payload.Op != "suspend" && payload.Op != "step_stop" && payload.Op != "issue_close") || payload.CheckLook > 0 || payload.RetroRun > 0 || payload.RetroWake || (payload.Op != "start" && payload.Entry > 0) {
		return read, outboxkit.Verdict{}, nil
	}
	if r.supervisor == nil {
		return read, outboxkit.Verdict{}, errors.New("supervise executor has no claim supervisor")
	}
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	token, err := payload.ClaimOf(r.project, row.Issue)
	if err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("derive claim for outbox row %d: %w", row.ID, err)
	}
	if payload.Op == "suspend" && payload.Tree != issue.Tree {
		return superviseValidation{}, outboxkit.Verdict{}, nil
	}
	if payload.Op == "start" && workflowStart(payload) {
		if _, err := r.retireUnstartedOfLeftIssue(ctx, row, issue.Key); err != nil {
			return read, outboxkit.Verdict{}, err
		}
	}
	read = superviseValidation{issue: issue, prevalidated: true}
	current := issue.GenerationOf(payload.Op, payload.Role)
	why := ""
	if payload.Generation != current {
		r.log.Info("outbox supervise row serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", current, "op", payload.Op, "role", payload.Role)
		why = "the generation moved"
	} else if payload.Phase != "" && !issue.HoldsStart(payload) {
		r.log.Info("outbox start serves a phase the issue has left; finished without acting", "row", row.ID, "issue", issue.Key,
			"phase", payload.Phase, "current", issue.Phase, "role", payload.Role)
		why = "the phase moved"
	}
	if why != "" {
		if err := r.settleKept(ctx, row, payload, false); err != nil {
			return read, outboxkit.Verdict{}, err
		}
		return read, outboxkit.Verdict{Drop: why}, nil
	}
	if payload.Tree == issue.Tree && (payload.Op == "suspend" || payload.Op == "step_stop" || payload.Op == "issue_close") {
		read.machine, read.found = r.supervisor.Machine(token)
		read.stopChecked = true
		if read.found {
			var last int64
			if payload.Op == "issue_close" {
				last = read.machine.View().Claim.LastStartRow
			} else {
				read.held, read.stoppable = claimToStop(read.machine)
				if !read.stoppable {
					return read, outboxkit.Verdict{}, nil
				}
				last = read.held.LastStartRow
			}
			if !workflow.StopActs(row.ID, payload, last, nil) {
				if payload.Op == "issue_close" {
					r.log.Info("outbox issue close superseded by a newer start; finished without acting", "row", row.ID, "issue", issue.Key, "role", payload.Role, "start-row", last)
				} else {
					r.log.Info("outbox "+string(payload.Op)+" superseded by a newer start; finished without acting", "row", row.ID, "issue", issue.Key, "role", payload.Role, "phase", issue.Phase, "start-row", last)
				}
				if err := r.settleKept(ctx, row, payload, false); err != nil {
					return read, outboxkit.Verdict{}, err
				}
				return read, outboxkit.Verdict{Drop: "a newer start superseded the stop"}, nil
			}
		}
	}
	return read, outboxkit.Verdict{}, nil
}

type noticeValidation struct {
	issue     record.Issue
	tree      treeSnapshot
	payload   record.Notice
	architect claim.Token
	withheld  bool
}

func (r *outbox) validateNotice(ctx context.Context, row record.OutboxRow, payload record.Notice) (noticeValidation, outboxkit.Verdict, error) {
	var read noticeValidation
	original := payload
	if r.notices == nil {
		return read, outboxkit.Verdict{}, errors.New("notice executor has no Envoy publisher")
	}
	if r.supervisor == nil {
		return read, outboxkit.Verdict{}, errors.New("notice executor has no claim supervisor")
	}
	drop := func(why string) (noticeValidation, outboxkit.Verdict, error) {
		if err := r.settleTold(ctx, row, original); err != nil {
			return read, outboxkit.Verdict{}, err
		}
		return read, outboxkit.Verdict{Drop: why}, nil
	}
	issue, tree, recomposed, err := r.readNoticeTree(ctx, row, payload)
	if errors.Is(err, errNoticeRowGone) {
		r.log.Info("outbox notice finished without publishing: its row was deleted under its lease", "row", row.ID, "kind", payload.Kind, "issue", row.Issue)
		if err := r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect, "not delivered: its outbox row was deleted before it ran"); err != nil {
			return read, outboxkit.Verdict{}, err
		}
		return drop("the row was deleted under its lease")
	}
	var superseded changesSuperseded
	if errors.As(err, &superseded) {
		r.log.Info("outbox changes request finished without publishing: the person's approval followed it", "row", row.ID, "issue", row.Issue, "version", payload.Version, "approved", superseded.approved)
		return drop("the person's approval followed the request")
	}
	if errors.Is(err, errNoticeUnroutable) {
		r.log.Error("outbox notice finished undelivered: it has no architect", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "error", err)
		if err := r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect, "not delivered: the issue has no architect the notice can reach"); err != nil {
			return read, outboxkit.Verdict{}, err
		}
		return drop("the notice has no architect")
	}
	if err != nil {
		return read, outboxkit.Verdict{}, err
	}
	architect, err := noticeArchitect(tree.project, tree.issues, issue, payload, r.holdsItsRole)
	if err != nil {
		return read, outboxkit.Verdict{}, fmt.Errorf("the architect of %s: %w", row.Issue, err)
	}
	var withheld bool
	if payload.CatchUp != nil {
		held := r.supervisedClaim(architect).Claim
		if catchUpSuperseded(*payload.CatchUp, held, &issue) {
			if payload.CatchUp.Kept != nil {
				_, told := payload.Published(row.ID)
				if err := r.supersededKept(ctx, tree.root.Key, row.ID, told); err != nil {
					return read, outboxkit.Verdict{}, err
				}
			}
			r.log.Info("outbox catch-up finished without publishing: a newer catch-up supersedes it", "row", row.ID, "issue", row.Issue,
				"generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return drop("a newer catch-up supersedes it")
		}
		if !claim.IsTreeRoot(issue.Key, issue.Tree) && !record.InWorkflow(issue) {
			r.log.Info("outbox catch-up finished undelivered: its issue is out of the workflow", "row", row.ID, "issue", row.Issue,
				"status", issue.Status, "phase", issue.Phase, "generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch)
			return drop("the issue is out of the workflow")
		}
		delivered := *payload.CatchUp
		delivered.CatchUpTree, delivered.Decided = recomposed.tree, recomposed.decided
		payload.CatchUp, payload.Reason = &delivered, recomposed.reason
		withheld = recomposed.withheld
	}
	if payload.StoppedBy == architect {
		r.log.Info("outbox notice finished without publishing: its architect stopped the task itself", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect)
		return drop("its architect stopped the task")
	}
	if payload.OwnerStep != nil {
		runs, err := r.ownerStepRuns(ctx, row.Issue, *payload.OwnerStep)
		if err != nil {
			return read, outboxkit.Verdict{}, err
		}
		if !runs {
			r.log.Info(ownerStepStaleLine, "row", row.ID, "issue", row.Issue, "architect", architect, "phase", payload.Phase,
				"task", payload.OwnerStep.Task, "place", payload.OwnerStep.Place, "starts", payload.OwnerStep.Starts)
			return drop("the owner step no longer runs")
		}
		if payload.Reason, err = withTextInForce(ctx, r.pool, r.records, row.Issue, issue.Generation, issue.Generation, payload.OwnerStep.Task, payload.Reason); err != nil {
			return read, outboxkit.Verdict{}, fmt.Errorf("read the text of the task of %s's owner-step: %w", row.Issue, err)
		}
	}
	if phaseRead := tree.phaseRead; phaseRead != nil && !phaseRead.holds {
		r.log.Info("outbox notice finished without publishing: its issue left verifying", append([]any{"row", row.ID, "kind", payload.Kind, "issue", row.Issue}, phaseRead.fields()...)...)
		return drop("the issue left the phase")
	}
	return noticeValidation{issue: issue, tree: tree, payload: payload, architect: architect, withheld: withheld}, outboxkit.Verdict{}, nil
}
