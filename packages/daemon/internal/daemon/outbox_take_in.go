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
)

func (r *outbox) takeIn(ctx context.Context, row record.OutboxRow, write record.TakeInWrite) error {
	var take *record.TakeIn
	var subset *record.TaskClaim
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		take, err = r.records.TakeIn(ctx, tx, write.Operation)
		if err == nil && take == nil {
			subset, err = r.records.TaskClaim(ctx, tx, write.Operation)
		}
		return err
	}); err != nil {
		return err
	}
	if subset != nil && subset.State == record.TakeInPending {
		return r.takeInSubset(ctx, *subset)
	}
	if take == nil || take.State != record.TakeInPending {
		return nil
	}
	var issue dispatch.Issue
	var got dispatch.TakeInReceipt
	var err error
	checkParent := true
	want := dispatch.TakeInReceipt{Operation: take.Operation, Session: take.Session, BlockID: take.BlockID, Tree: take.Tree}
	takeover := take.Kind == record.TakeInKindTakeover
	if takeover {
		var parent *string
		if take.Parent != "" {
			parent = &take.Parent
		}
		var answer dispatch.TakeOverAnswer
		answer, err = r.dispatch.TakeOver(ctx, row.Issue, dispatch.TakeOverRequest{
			Tree: take.Tree, Parent: parent, Session: take.Session, Operation: take.Operation, ExpectedRevision: take.Revision,
			Acknowledged: take.Acknowledged, IncludeChildren: take.IncludeChildren, BlockID: take.BlockID,
		})
		issue, got, checkParent = answer.Issue, answer.TakenOver, answer.Changed
		want.Kind, want.Revision = string(take.Kind), take.Revision+1
	} else {
		var answer dispatch.TakeInAnswer
		answer, err = r.dispatch.TakeIn(ctx, row.Issue, dispatch.TakeInRequest{
			Parent: take.Parent, ExpectedParent: take.ExpectedParent, Tree: take.Tree, Session: take.Session,
			Operation: take.Operation, BlockID: take.BlockID, IncludeChildren: take.IncludeChildren,
		})
		issue, got = answer.Issue, answer.TakenIn
		if got.Kind == string(record.TakeInKindTakeIn) {
			want.Kind = got.Kind
		}
	}
	fact := intake.TakeInSettled{Operation: take.Operation, Architect: write.Architect}
	verdict := dispatch.VerdictOf(err)
	committed := verdict == dispatch.Committed
	permanent := verdict == dispatch.Refused || (err != nil && dispatch.NoRouteAtV2(err))
	if committed {
		if takeover {
			got, err = r.takeoverReceipt(ctx, take.Issue, take.Operation)
			if err != nil {
				return err
			}
		}
		issue, err = r.dispatch.IssueRow(ctx, take.Issue)
		permanent = takeInIssueMissing(err)
	}
	if err != nil {
		refusal, refused := takeInRefusal(err)
		if !permanent || !refused {
			return err
		}
		fact.Refusal = refusal
	} else if actualParent := intake.ParentKey(issue.Parent); takeInReceiptMismatch(take, issue.Key, actualParent, &got, &want, committed, checkParent) {
		fact.Refusal = &intake.Refusal{Status: http.StatusBadGateway, Code: "TAKE_IN_RECEIPT_MISMATCH",
			Message: fmt.Sprintf("Dispatch's receipt for issue %q under %q (%+v) does not match the reservation for %s under %q (%+v)",
				issue.Key, actualParent, got, take.Issue, take.Parent, want)}
	} else {
		fact.Taken = true
		keys := take.Issues
		if takeover {
			keys = got.Issues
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
		reading := intake.ObservedIssue(issue)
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
	return r.settleTakeIn(ctx, row.Issue, fact)
}

func (r *outbox) takeInSubset(ctx context.Context, c record.TaskClaim) error {
	want := dispatch.TakeInReceipt{Operation: c.Operation, Tree: c.Tree, Session: c.Session,
		Kind: string(record.TakeInKindSubset), BlockIDs: slices.Sorted(slices.Values(c.BlockIDs)), Generation: c.Generation}
	answer, err := r.dispatch.TakeIn(ctx, c.Issue, dispatch.TakeInRequest{Operation: c.Operation,
		Tree: c.Tree, Session: c.Session, Kind: want.Kind, BlockIDs: c.BlockIDs, Generation: c.Generation})
	fact := intake.TakeInSettled{Operation: c.Operation, Architect: c.Architect}
	if err != nil {
		refusal, refused := takeInRefusal(err)
		if verdict := dispatch.VerdictOf(err); (verdict != dispatch.Refused && !dispatch.NoRouteAtV2(err)) || !refused {
			return err
		}
		fact.Refusal = refusal
	} else if got := &answer.TakenIn; !matchesTakeInReceipt(got, &want) ||
		got.Generation != want.Generation || !slices.Equal(got.BlockIDs, want.BlockIDs) {
		return fmt.Errorf("Dispatch's receipt for %s (%+v) does not match the task claim (%+v)", c.Issue, answer.TakenIn, want)
	} else {
		fact.Taken = true
	}
	return r.settleTakeIn(ctx, c.Issue, fact)
}

func (r *outbox) settleTakeIn(ctx context.Context, issue string, fact intake.TakeInSettled) error {
	_, err := intake.ApplyFact(ctx, r.pool, "outbox", "take-in-settled:"+fact.Operation, fact, r.handlers...)
	if err != nil {
		return err
	}
	if fact.Refusal != nil {
		r.log.Info("take-in settled as refused", "issue", issue, "operation", fact.Operation,
			"code", fact.Refusal.Code, "message", fact.Refusal.Message)
	}
	return nil
}

func takeInRefusal(err error) (*intake.Refusal, bool) {
	var refused *dispatch.Error
	if !errors.As(err, &refused) {
		return nil, false
	}
	code := refused.Code
	if code == "" {
		code = "HTTP_" + strconv.Itoa(refused.Status)
	}
	return &intake.Refusal{Status: refused.Status, Code: code, Message: refused.Message}, true
}

func takeInReceiptMismatch(take *record.TakeIn, issue, parent string, got, want *dispatch.TakeInReceipt, committed, checkParent bool) bool {
	if issue != take.Issue {
		return true
	}
	takeover := take.Kind == record.TakeInKindTakeover
	if checkParent && take.Parent != "" && parent != take.Parent && !(committed && takeover) {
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
		if payload.Op == "suspend_session" {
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
