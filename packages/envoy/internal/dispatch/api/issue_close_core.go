package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueCloseCoreFact struct {
	requestID string
	reason    string
	basis     *engineCloseBasis
	issue     engineIssue
}

type issueCloseCoreSweep struct {
	key       string
	actor     model.Actor
	withdrawn []model.Ask
}

type issueCloseCoreCommit struct {
	ledgers []*docs.Ledger
	sweeps  []issueCloseCoreSweep
}

func (c *issueCloseCoreCommit) Commit(ctx context.Context, tx pgx.Tx) error {
	return docs.CommitFlushed(ctx, tx, c.ledgers...)
}

func (c *issueCloseCoreCommit) Discard() {
	for _, ledger := range c.ledgers {
		ledger.Discard()
	}
	c.ledgers = nil
	c.sweeps = nil
}

func (c *issueCloseCoreCommit) Sweep(ctx context.Context, s *server) {
	for _, sweep := range c.sweeps {
		s.sweepClosedIssueAsks(ctx, sweep.key, sweep.withdrawn, sweep.actor)
	}
}

func (s *server) applyEngineIssueClose(ctx context.Context, tx pgx.Tx, commit *issueCloseCoreCommit, before model.Issue, actor model.Actor, fact issueCloseCoreFact) (int64, []model.Event, error) {
	key := before.Key
	if s.afterIssueLoad != nil {
		s.afterIssueLoad(ctx, key)
	}
	if before.ClosedAt != nil {
		return 0, nil, errorf(apicode.IssueClosed, "issue is closed")
	}
	writer := issueWriter{
		actor: actor.Recorded(), credential: actor.Credential, caller: actor,
		callerProject: projectOfWorkActor(actor),
	}
	var parents map[string]string
	if s.deps.ParentStatusRule.On() {
		var err error
		parents, err = s.closeBasisParents(ctx, tx, key, nil)
		if err != nil {
			return 0, nil, err
		}
	}
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	ledgerPassed := false
	defer func() {
		if !ledgerPassed {
			ledger.Discard()
		}
	}()
	closingAsks, err := s.prepareWithdrawal(documentCtx, tx, key, writer.actor)
	if err != nil {
		return 0, nil, err
	}
	if err := writeLockedIssueRow(ctx, tx, key, []string{issueStatusAssignment("$2")}, []any{key, "done"}, before.Claim != nil); err != nil {
		return 0, nil, err
	}
	withdrawn, appended, err := s.recordWithdrawnAsksTx(ledger, key, closingAsks, writer.actor)
	if err != nil {
		return 0, nil, err
	}
	after, err := s.loadIssue(ctx, tx, key)
	if err != nil {
		return 0, nil, err
	}
	queued, err := s.queueLockedIssueEvents(ctx, tx, ledger, before, &after, issueMutationEventInput{
		writer: writer, statusChanged: true, closing: true, closeFact: &fact,
	}, appended)
	if err != nil {
		return 0, nil, err
	}
	if err := s.queueParentCloseBases(ctx, tx, ledger, parents, writer.actor, &queued.appended); err != nil {
		return 0, nil, err
	}
	if err := ledger.FlushWrites(ctx); err != nil {
		return 0, nil, err
	}
	if queued.ordinary.Type != "issue.closed" {
		return 0, nil, fmt.Errorf("close %s did not append its ordinary close event", key)
	}
	commit.ledgers = append(commit.ledgers, ledger)
	commit.sweeps = append(commit.sweeps, issueCloseCoreSweep{key: key, actor: writer.actor, withdrawn: withdrawn})
	ledgerPassed = true
	return int64(queued.ordinary.Seq), appendedEvents(queued.appended...), nil
}

func issueStatusAssignment(value string) string {
	return "status = " + value + ", closed_at = case when " + value + " = 'done' then now() else null end"
}

func writeLockedIssueRow(ctx context.Context, tx pgx.Tx, key string, sets []string, args []any, releaseClaim bool) error {
	sets = append(sets, "updated_at = "+issueUpdatedNow)
	if _, err := tx.Exec(ctx, `update issues set `+strings.Join(sets, ", ")+` where key = $1`, args...); err != nil {
		return err
	}
	if releaseClaim {
		return writeIssueClaim(ctx, tx, key, nil)
	}
	return nil
}

type issueMutationEventInput struct {
	writer                                                    issueWriter
	statusChanged, parentChanged, closing                     bool
	authority                                                 statusAuthorization
	p0Role, writeID, acceptancePreviousStatus, projectDefault string
	projects                                                  []string
	closeFact                                                 *issueCloseCoreFact
}

type queuedIssueMutation struct {
	ordinary  *model.Event
	appended  []*model.Event
	ancestors []string
}

func (s *server) queueLockedIssueEvents(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, before model.Issue, after *model.Issue,
	write issueMutationEventInput, appended []*model.Event,
) (queuedIssueMutation, error) {
	var zero queuedIssueMutation
	key, actor := before.Key, write.writer.actor
	eventType := "issue.updated"
	if write.statusChanged && after.Status == "done" {
		eventType = "issue.closed"
	}
	changed := issueChangedFields(before, *after)
	payload, err := buildIssueWriteEventPayload(ctx, tx, before, *after, changed)
	if err != nil {
		return zero, err
	}
	payload.P0Role = write.p0Role
	payload.StatusRights = write.authority.marked
	if write.authority.controller {
		payload.StatusRole = "controller"
	}
	payload.WriteID = write.writeID
	payload.AcceptancePreviousStatus = write.acceptancePreviousStatus
	payload.ClosedByPerson = write.closing && write.writer.credential.IsPerson()
	var movedAssignees []string
	if slices.Contains(changed, "assignee") {
		reached := func(side *string) string {
			if side == nil {
				return write.projectDefault
			}
			return *side
		}
		movedAssignees = []string{reached(before.Assignee), reached(after.Assignee)}
	}
	var logins *events.Logins
	if write.statusChanged || movedAssignees != nil {
		if write.statusChanged && slices.Contains(changed, "closed_at") {
			logins = events.IssueLoginsOf(key, movedLogins(nil, movedAssignees...)...)
		} else {
			payload.ThreadLogins = movedLogins(nil, movedAssignees...)
		}
	}
	var issueNode graphstore.Uncaused
	if len(changed) > 0 {
		issueNode, err = graphstore.PlanChangedForRun(ctx, time.Now().UTC(), actor, func() (graphstore.Node, error) {
			var creator model.Actor
			if before.CreatedBy != nil {
				creator = *before.CreatedBy
			}
			return graphstore.IssueNode(key, before.Project, creator, before.CreatedAt), nil
		})
		if err != nil {
			return zero, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, issueNode)
			return nil
		}); err != nil {
			return zero, err
		}
	}
	if write.parentChanged {
		if err := s.deps.SpecForm.lockSpecTermsOfMove(ctx, tx, before.Parent, after.Parent); err != nil {
			return zero, err
		}
	}
	if write.closing {
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			b.Queue("", `
				update issues set closed_at = clock_timestamp() where key = $1 and closed_at is not null returning closed_at
			`, key).QueryRow(func(row pgx.Row) error { return row.Scan(&after.ClosedAt) })
			return nil
		}); err != nil {
			return zero, err
		}
	}
	event, err := s.queueIssueChangeEvent(ledger, eventType, actor, payload, logins)
	if err != nil {
		return zero, err
	}
	if write.writeID != "" {
		if err := queueWriteID(ledger, write.writeID, key); err != nil {
			return zero, err
		}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, issueNode, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return zero, err
	}
	appended = append(appended, event)
	engineController := write.authority.controller
	if write.statusChanged && !engineController && !s.deps.ParentStatusRule.holds(before.Project) {
		engineController, err = lockStatusControllerForIssueWrite(ctx, tx, write.writer, before.Project)
		if err != nil {
			return zero, err
		}
	}
	if err := events.LockEngineProjects(ctx, tx, write.projects); err != nil {
		return zero, err
	}
	if fact := write.closeFact; fact != nil && fact.basis != nil {
		if err := s.persistEngineCloseBasis(ctx, tx, fact.issue, actor, *fact.basis, false); err != nil {
			return zero, err
		}
	}
	if err := queueIssueEngineEvents(ledger, write.writer, engineController, before, *after, changed, write.writeID, write.closeFact); err != nil {
		return zero, err
	}
	if write.closing && before.Claim != nil {
		released, err := s.queueEvent(ledger, claimEvent("issue.released", key, actor, *after, before.Claim, "closed", payload.Ancestors))
		if err != nil {
			return zero, err
		}
		appended = append(appended, released)
	}
	if write.statusChanged && after.Parent != nil {
		childEvent, err := s.queueChildStatusEvent(ledger, actor, before.Status, *after)
		if err != nil {
			return zero, err
		}
		appended = append(appended, childEvent)
	}
	return queuedIssueMutation{ordinary: event, appended: appended, ancestors: payload.Ancestors}, nil
}
