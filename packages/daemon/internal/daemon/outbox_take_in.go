package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *outbox) takeIn(ctx context.Context, row record.OutboxRow, write record.TakeInWrite) error {
	var take *record.TakeIn
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		take, err = r.records.TakeIn(ctx, tx, write.Operation)
		return err
	}); err != nil || take == nil || take.State != record.TakeInPending {
		return err
	}
	if take.Kind == intake.SubWorkflowTakeIn {
		return r.takeInSubWorkflow(ctx, *take, write.Architect)
	}
	request := dispatch.TakeInRequest{ExpectedParent: take.ExpectedParent, Tree: take.Tree, Session: take.Session,
		Operation: take.Operation, BlockID: take.BlockID, IncludeChildren: take.IncludeChildren}
	if take.Parent != "" {
		request.Parent = &take.Parent
	}
	receipt := dispatch.TakeInReceipt{Operation: take.Operation, Session: take.Session, BlockID: take.BlockID, Tree: take.Tree}
	takeover := take.Kind == record.TakeInKindTakeover
	if takeover {
		request.Kind, request.ExpectedRevision, request.Acknowledged = string(take.Kind), &take.Revision, take.Acknowledged
		receipt.Kind, receipt.Revision = request.Kind, take.Revision+1
	}
	answer, err := r.dispatch.TakeIn(ctx, row.Issue, request)
	fact := intake.TakeInSettled{Operation: take.Operation, Architect: write.Architect}
	verdict := dispatch.VerdictOf(err)
	committed := verdict == dispatch.Committed
	permanent := verdict == dispatch.Refused || (err != nil && dispatch.NoRouteAtV2(err))
	if committed {
		if takeover {
			answer.TakenIn, err = r.takeoverReceipt(ctx, take.Issue, take.Operation)
			if err != nil {
				return err
			}
		}
		answer.Issue, err = r.dispatch.IssueRow(ctx, take.Issue)
		permanent = takeInIssueMissing(err)
	}
	if !takeover && answer.TakenIn.Kind == string(record.TakeInKindTakeIn) {
		receipt.Kind = answer.TakenIn.Kind
	}
	if err != nil {
		var refused *dispatch.Error
		if !permanent || !errors.As(err, &refused) {
			return err
		}
		code := refused.Code
		if code == "" {
			code = "HTTP_" + strconv.Itoa(refused.Status)
		}
		fact.Refusal = &intake.Refusal{Status: refused.Status, Code: code, Message: refused.Message}
	} else if parent := intake.ParentKey(answer.Issue.Parent); takeInReceiptMismatch(take, answer.Issue.Key, parent, &answer.TakenIn, &receipt, committed) {
		fact.Refusal = &intake.Refusal{Status: http.StatusBadGateway, Code: "TAKE_IN_RECEIPT_MISMATCH",
			Message: fmt.Sprintf("Dispatch's receipt for issue %q under %q (%+v) does not match the reservation for %s under %q (%+v)",
				answer.Issue.Key, parent, answer.TakenIn, take.Issue, take.Parent, receipt)}
	} else {
		fact.Taken = true
		keys := take.Issues
		if takeover {
			keys = answer.TakenIn.Issues
			fact.Issues = keys
		}
		known, err := store.ReadOnly(ctx, r.pool, "read recorded take-in members", func(ctx context.Context, tx pgx.Tx) (map[string]bool, error) {
			issues, err := r.records.IssuesOf(ctx, tx, r.dispatchProject, keys)
			if err != nil {
				return nil, err
			}
			known := make(map[string]bool, len(issues))
			for _, issue := range issues {
				known[issue.Key] = true
			}
			return known, nil
		})
		if err != nil {
			return err
		}
		reading := intake.ObservedIssue(answer.Issue)
		if !known[take.Issue] {
			reading, err = r.prepareTakeIn(ctx, reading)
			if err != nil {
				return err
			}
		}
		fact.Readings = append(fact.Readings, reading)
		for _, key := range keys {
			if key == take.Issue || known[key] {
				continue
			}
			child, err := r.dispatch.IssueRow(ctx, key)
			if takeInIssueMissing(err) {
				continue
			}
			if err != nil {
				return err
			}
			reading, err := r.prepareTakeIn(ctx, intake.ObservedIssue(child))
			if err != nil {
				return err
			}
			fact.Readings = append(fact.Readings, reading)
		}
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", "take-in-settled:"+take.Operation, fact, r.handlers...)
	if err != nil {
		return err
	}
	if fact.Refusal != nil {
		r.log.Info("take-in settled as refused", "issue", row.Issue, "operation", take.Operation,
			"code", fact.Refusal.Code, "message", fact.Refusal.Message)
	}
	return nil
}

func (r *outbox) takeInSubWorkflow(ctx context.Context, take record.TakeIn, architect claim.Token) error {
	fact := intake.TakeInSettled{Kind: intake.SubWorkflowTakeIn, Operation: take.Operation, Architect: architect}
	request, err := r.reserveSubWorkflowSend(ctx, take, &fact)
	if err != nil || request == nil && fact.Refusal == nil {
		return err
	}
	if request != nil {
		answer, err := r.dispatch.TakeIn(ctx, take.Parent, *request)
		if err != nil {
			var refused *dispatch.Error
			if dispatch.VerdictOf(err) != dispatch.Refused || !errors.As(err, &refused) {
				return err
			}
			code := refused.Code
			if code == "" {
				code = "HTTP_" + strconv.Itoa(refused.Status)
			}
			fact.Refusal = &intake.Refusal{Status: refused.Status, Code: code, Message: refused.Message}
		} else {
			receipt := answer.TakenIn
			if receipt.Operation != take.Operation || receipt.Kind != intake.SubWorkflowTakeIn || len(receipt.Children) != len(take.Issues) {
				return fmt.Errorf("Dispatch did not return the complete receipt of sub-workflow operation %s", take.Operation)
			}
			seen := make(map[string]bool, len(take.Issues))
			for _, child := range receipt.Children {
				if child.ManagementRevision <= 0 || !slices.Contains(take.Issues, child.Child) || seen[child.Child] {
					return fmt.Errorf("Dispatch returned an invalid child receipt for %s in sub-workflow operation %s", child.Child, take.Operation)
				}
				seen[child.Child] = true
				fact.SubWorkflowChildren = append(fact.SubWorkflowChildren, intake.SubWorkflowChildReceipt(child))
			}
			fact.Taken = true
			fact.Issues = take.Issues
			for _, child := range take.Issues {
				reading, err := r.dispatch.IssueRow(ctx, child)
				if err != nil {
					return err
				}
				view := intake.ObservedIssue(reading)
				known, err := r.recordedIssue(ctx, child)
				if err != nil {
					return err
				}
				if known == nil {
					view, err = r.prepareTakeIn(ctx, view)
					if err != nil {
						return err
					}
				}
				fact.Readings = append(fact.Readings, view)
			}
		}
	}
	_, err = intake.ApplyFact(ctx, r.pool, "outbox", "take-in-settled:"+take.Operation, fact, r.handlers...)
	return err
}

func (r *outbox) reserveSubWorkflowSend(ctx context.Context, take record.TakeIn, fact *intake.TakeInSettled) (*dispatch.TakeInRequest, error) {
	var request *dispatch.TakeInRequest
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select key from issues where key = any($1::text[]) order by key for no key update`, take.Issues); err != nil {
			return err
		}
		var sentAtGeneration *uint64
		err := tx.QueryRow(ctx, `select sub_workflow_send_generation from take_ins where operation = $1 and state = 'pending' for update`,
			take.Operation).Scan(&sentAtGeneration)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		staged, err := r.records.StagedPlanVersion(ctx, tx, take.Operation)
		if err != nil {
			return err
		}
		if staged == nil || staged.State != "pending" {
			return fmt.Errorf("sub-workflow operation %s has no pending plan", take.Operation)
		}
		children, err := workflow.StagedSubWorkflowChildren(*staged)
		if err != nil {
			return err
		}
		generation := staged.Generation
		if sentAtGeneration == nil {
			for _, child := range take.Issues {
				holder, err := r.engine.SubWorkflowLiveHolder(ctx, tx, child, true)
				if err != nil {
					return err
				}
				if holder != "" {
					fact.Refusal = intake.TakeInRefused(child, take.Tree, "TAKE_IN_HELD", fmt.Sprintf("%s started work before the binding was reserved", holder))
					return nil
				}
			}
			// Once Dispatch may have acted, a retry must read that same receipt with the same body.
			if _, err := tx.Exec(ctx, `update take_ins set sub_workflow_send_generation = $2 where operation = $1`, take.Operation, int64(generation)); err != nil {
				return err
			}
		} else {
			generation = *sentAtGeneration
		}
		request = &dispatch.TakeInRequest{Kind: intake.SubWorkflowTakeIn, Tree: take.Tree, Session: take.Session, Operation: take.Operation,
			Parent: &take.Parent, Generation: generation, Children: make([]dispatch.SubWorkflowChild, len(children))}
		for i, child := range children {
			request.Children[i] = dispatch.SubWorkflowChild(child)
		}
		return nil
	})
	return request, err
}

func takeInReceiptMismatch(take *record.TakeIn, issue, parent string, got, want *dispatch.TakeInReceipt, committed bool) bool {
	if issue != take.Issue {
		return true
	}
	takeover := take.Kind == record.TakeInKindTakeover
	if take.Parent != "" && parent != take.Parent && !(committed && takeover) {
		return true
	}
	if committed && !takeover {
		return false
	}
	return !matchesTakeInReceipt(got, want) || takeover && !slices.Contains(got.Issues, take.Issue)
}

func matchesTakeInReceipt(got, want *dispatch.TakeInReceipt) bool {
	return got.Operation == want.Operation && got.Session == want.Session && got.BlockID == want.BlockID &&
		got.Tree == want.Tree && got.Kind == want.Kind && got.Revision == want.Revision
}

func (r *outbox) takeoverReceipt(ctx context.Context, key, operation string) (dispatch.TakeInReceipt, error) {
	var after int64
	for {
		page, err := r.dispatch.EventsPage(ctx, key, after)
		if err != nil {
			return dispatch.TakeInReceipt{}, err
		}
		for _, raw := range page.Events {
			var event struct {
				Type    string `json:"type"`
				Payload struct {
					TakenIn dispatch.TakeInReceipt `json:"taken_in"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				return dispatch.TakeInReceipt{}, fmt.Errorf("read takeover receipt of %s: %w", key, err)
			}
			if event.Type == "issue.updated" && event.Payload.TakenIn.Operation == operation {
				return event.Payload.TakenIn, nil
			}
		}
		if !page.More {
			return dispatch.TakeInReceipt{}, fmt.Errorf("Dispatch committed takeover %s but the event log of %s holds no receipt", operation, key)
		}
		after = page.Last
	}
}

func takeInIssueMissing(err error) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == dispatch.IssueNotFound
}

func (r *outbox) takeoverSession(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, token claim.Token) error {
	machine, release, found, err := r.supervisor.MachineOf(ctx, token)
	if err != nil {
		return err
	}
	if release != nil {
		defer release()
	}
	if found && machine.Claim().Session == payload.Session {
		if payload.Op == "suspend" {
			if _, stoppable := claimToStop(machine); !stoppable {
				return nil
			}
			return machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: payload.Reason})
		}
		if err := machine.Handle(ctx, supervise.RequestForgetSession{Claim: token, Session: payload.Session, By: supervise.SuspendedByDaemon}); err != nil {
			return err
		}
		if machine.Claim().Session == payload.Session {
			return fmt.Errorf("takeover still waits for %s to forget session %s", token, payload.Session)
		}
	}
	if payload.Op == "forget_session" {
		_, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("takeover-claim-ended:%d", row.ID),
			intake.TakeoverClaimEnded{Issue: row.Issue}, r.handlers...)
		return err
	}
	return nil
}
