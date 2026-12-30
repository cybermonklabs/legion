package core

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const withdrawnAsk = `a.state = 'resolved' and a.resolution->>'kind' = '` + model.AskResolutionWithdrawn + `'`

const documentDeletedAsk = `a.state = 'resolved' and a.resolution->>'kind' = '` + model.AskResolutionDocumentDeleted + `'`

const askOfLiveDocument = `not exists (
		select from artifact_deletions d
		where d.deleted_at is not null and d.artifact_id = coalesce(a.block_artifact_id,
			case when a.kind = 'approval' then (a.approval->>'artifact_id')::uuid end))`

const RestorableAsk = withdrawnAsk + ` and ` + askOfLiveDocument

func WithdrawnReason(issueKey string) string {
	return fmt.Sprintf("Withdrawn by the close of %s.", issueKey)
}

func deleteWithdrawnReason(name string) string {
	return fmt.Sprintf("Withdrawn by the delete of %s.", name)
}

func (s *Server) SettleIssueBeforeClose(ctx context.Context, issueKey string) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return
	}
	if _, open, err := IssueStatus(ctx, issueKey, PooledOwnerRead(s.Deps.Store.Pool)); err != nil || !open {
		return
	}
	if err := s.Deps.Docs.SettleIssueDocuments(store.WithoutBeforeCommit(ctx), issueKey); err != nil {
		slog.Warn("dispatch: close an issue whose documents did not all settle first", "issue", issueKey, "error", docs.LoggedError(err))
	}
}

func (s *Server) prepareWithdrawal(ctx context.Context, tx pgx.Tx, issueKey string, actor model.Actor) (withdrawal, error) {
	open, shown, err := s.ReadOpenIssueAsks(ctx, tx, issueKey)
	if err != nil {
		return withdrawal{}, err
	}
	if _, err := s.Deps.Docs.WriteIssueAskStates(ctx, issueKey, shown, actor, false); err != nil {
		return withdrawal{}, err
	}
	return PlanWithdrawal(ctx, tx, issueKey, open, actor)
}

type withdrawal struct {
	asks    []askWithScope
	settled []asks.Settled
	held    []graphstore.Uncaused
}

func PlanWithdrawal(ctx context.Context, tx pgx.Tx, issueKey string, open []askWithScope, actor model.Actor) (withdrawal, error) {
	reason := WithdrawnReason(issueKey)
	planned := withdrawal{
		asks:    make([]askWithScope, len(open)),
		settled: make([]asks.Settled, len(open)),
		held:    make([]graphstore.Uncaused, len(open)),
	}
	for index, read := range open {
		settled, withdrawn, err := docs.PlanAskResolution(ctx, tx, read.ask, model.AskResolutionWithdrawn, reason, actor, time.Now(), &planned.held[index])
		if err != nil {
			return withdrawal{}, err
		}
		planned.asks[index], planned.settled[index] = askWithScope{ask: withdrawn, scope: read.scope}, settled
	}
	return planned, nil
}

func (s *Server) ReadOpenIssueAsks(ctx context.Context, tx pgx.Tx, issueKey string) ([]askWithScope, []model.Ask, error) {
	open, err := s.readIssueAsksWithScope(ctx, tx, `
		where a.issue_key = $1 and a.state = 'open'
		order by a.id
	`, issueKey)
	if err != nil {
		return nil, nil, err
	}
	shown := make([]model.Ask, len(open))
	for index, read := range open {
		ask := read.ask
		ask.State = "resolved"
		shown[index] = ask
	}
	return open, shown, nil
}

func (s *Server) RecordWithdrawnAsksTx(ledger *docs.Ledger, issueKey string, planned withdrawal, actor model.Actor) ([]model.Ask, []*model.Event, error) {
	withdrawn := make([]model.Ask, len(planned.asks))
	appended := make([]*model.Event, 0, len(planned.asks))
	for index, resolved := range planned.asks {
		ask := resolved.ask
		withdrawn[index] = ask
		if err := ledger.Queue(planned.settled[index].Queue); err != nil {
			return nil, nil, err
		}
		event, err := s.QueueLoggedEvent(ledger, IssueOwner(issueKey).Event(
			"ask.resolved", actor, model.NewAskEventPayload(ask, model.ReferenceChanges{}, resolved.scope),
		), events.ThreadLoginsOf(ask.ID), "", "")
		if err != nil {
			return nil, nil, err
		}
		held := planned.held[index]
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return nil, nil, err
		}
		appended = append(appended, event)
	}
	return withdrawn, appended, nil
}

type restoration struct {
	Restored         []askWithScope `json:"-" dispatch:"private"`
	restoredHeld     []graphstore.Uncaused
	LeftResolved     []askWithScope `json:"-" dispatch:"private"`
	leftResolvedHeld []graphstore.Uncaused
	versions         []docs.ClosedIssueVersion
	at               time.Time
}

func (s *Server) PrepareRestoration(ctx context.Context, tx pgx.Tx, issueKey string, actor model.Actor) (restoration, error) {
	withdrawn, err := s.readIssueAsksWithScope(ctx, tx, `
		where a.issue_key = $1 and `+RestorableAsk+`
		order by a.id
	`, issueKey)
	if err != nil {
		return restoration{}, err
	}
	result := restoration{at: time.Now().UTC()}
	requests, others := splitRestoredAsks(withdrawn)
	othersHeld := make([]graphstore.Uncaused, len(others))
	if err := docs.WriteRestoredAsks(ctx, tx, others, actor, result.at, othersHeld); err != nil {
		return restoration{}, err
	}
	if _, err := s.Deps.Docs.WriteIssueAskStates(ctx, issueKey, others, actor, false); err != nil {
		return restoration{}, err
	}
	if err := s.Deps.Docs.MarkReopenOwedAskDocuments(ctx, issueKey); err != nil {
		return restoration{}, err
	}
	if result.versions, err = s.Deps.Docs.ClosedIssueVersions(ctx, issueKey); err != nil {
		return restoration{}, err
	}
	return s.openRestoredRequests(ctx, tx, result, withdrawn, requests, others, othersHeld, actor)
}

func reopenedAsk(ask model.Ask) model.Ask {
	ask.State = "open"
	ask.Answer = nil
	ask.Resolution = nil
	return ask
}

func splitRestoredAsks(closed []askWithScope) (requests []askWithScope, others []model.Ask) {
	for _, read := range closed {
		if read.ask.Kind == "approval" && read.ask.Approval != nil {
			requests = append(requests, read)
			continue
		}
		others = append(others, reopenedAsk(read.ask))
	}
	return requests, others
}

func (s *Server) openRestoredRequests(ctx context.Context, tx pgx.Tx, restore restoration, closed, requests []askWithScope, others []model.Ask, othersHeld []graphstore.Uncaused, actor model.Actor) (restoration, error) {
	left := map[string]bool{}
	opening := make([]model.Ask, 0, len(requests))
	for _, request := range requests {
		ask := request.ask
		form, err := s.Deps.SpecForm.SpecFormOf(ctx, tx, docs.FollowedDocuments(ask.Approval.Documents, restore.versions), specform.ActRestore)
		if err != nil {
			return restoration{}, err
		}
		if refusal := form.refusal(specform.ActRestore); refusal != nil {
			told, err := refusal.heldToAskReaders(ctx, tx, ask.ID)
			if err != nil {
				return restoration{}, err
			}
			var held graphstore.Uncaused
			resolved, err := docs.WriteAskResolution(ctx, tx, ask, specFormRestoreResolution, told.Error(), actor, &held)
			if err != nil {
				return restoration{}, err
			}
			restore.LeftResolved = append(restore.LeftResolved, askWithScope{ask: resolved, scope: request.scope})
			restore.leftResolvedHeld = append(restore.leftResolvedHeld, held)
			left[ask.ID] = true
			continue
		}
		opening = append(opening, reopenedAsk(ask))
	}
	openingHeld := make([]graphstore.Uncaused, len(opening))
	if err := docs.WriteRestoredAsks(ctx, tx, opening, actor, restore.at, openingHeld); err != nil {
		return restoration{}, err
	}
	held := make(map[string]graphstore.Uncaused, len(others)+len(opening))
	for index, ask := range others {
		held[ask.ID] = othersHeld[index]
	}
	for index, ask := range opening {
		held[ask.ID] = openingHeld[index]
	}
	restore.Restored = make([]askWithScope, 0, len(closed)-len(left))
	restore.restoredHeld = make([]graphstore.Uncaused, 0, len(closed)-len(left))
	for _, read := range closed {
		if !left[read.ask.ID] {
			restore.Restored = append(restore.Restored, askWithScope{ask: reopenedAsk(read.ask), scope: read.scope})
			restore.restoredHeld = append(restore.restoredHeld, held[read.ask.ID])
		}
	}
	return restore, nil
}

const specFormRestoreResolution = "resolved"

func (s *Server) RecordRestoredAsksTx(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issueKey string, restore restoration, actor model.Actor) ([]*model.Event, error) {
	appended, err := s.queueRestoredAskEvents(ctx, tx, ledger, IssueOwner(issueKey), restore, actor)
	if err != nil {
		return nil, err
	}
	if err := s.Deps.Docs.FollowClosedIssueVersions(ctx, issueKey, restore.versions); err != nil {
		return nil, err
	}
	return appended, nil
}

func (s *Server) queueRestoredAskEvents(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, eventOwner Owner, restore restoration, actor model.Actor) ([]*model.Event, error) {
	appended := make([]*model.Event, 0, len(restore.Restored)+len(restore.LeftResolved))
	for index, restored := range restore.Restored {
		ask := restored.ask
		blockHeld, err := refs.AskBlockHeld(ctx, tx, ask)
		if err != nil {
			return nil, err
		}
		changes, err := s.QueueAskParts(ctx, ledger, ask, refs.AskIndexedText(ask, blockHeld), nil, restore.at, false, model.ReferenceChanges{})
		if err != nil {
			return nil, err
		}
		event, err := s.QueueLoggedEvent(ledger, eventOwner.Event(
			"ask.opened", actor, model.NewAskEventPayload(ask, changes, restored.scope),
		), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
		if err != nil {
			return nil, err
		}
		held := restore.restoredHeld[index]
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	for index, resolved := range restore.LeftResolved {
		ask := resolved.ask
		event, err := s.QueueLoggedEvent(ledger, eventOwner.Event(
			"ask.resolved", actor, model.NewAskEventPayload(ask, model.ReferenceChanges{}, resolved.scope),
		), events.ThreadLoginsOf(ask.ID), "", "")
		if err != nil {
			return nil, err
		}
		held := restore.leftResolvedHeld[index]
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}

const documentAsksOf = `
		where (a.block_artifact_id = $1::uuid or (a.kind = 'approval' and a.approval->>'artifact_id' = $1::text))
			and `

func (s *Server) WithdrawDocumentAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, actor model.Actor) ([]*model.Event, error) {
	closing, err := s.readIssueAsksWithScope(ctx, tx, documentAsksOf+`(a.state = 'open' or `+withdrawnAsk+`)
		order by a.id
	`, artifact.ID)
	if err != nil {
		return nil, err
	}
	var copied []model.Ask
	for _, read := range closing {
		if read.ask.State == "open" && read.ask.BlockID != nil {
			copied = append(copied, read.ask)
		}
	}
	if err := s.Deps.Docs.SettleCopiesOfWithdrawn(ctx, copied...); err != nil {
		return nil, err
	}
	reason := deleteWithdrawnReason(artifact.Name)
	eventOwner := OwnerForArtifact(artifact)
	appended := make([]*model.Event, 0, len(closing))
	for _, read := range closing {
		ask := read.ask
		var held graphstore.Uncaused
		withdrawn, err := docs.WriteAskResolution(ctx, tx, ask, model.AskResolutionDocumentDeleted, reason, actor, &held)
		if err != nil {
			return nil, err
		}
		payload := model.NewAskEventPayload(withdrawn, model.ReferenceChanges{}, read.scope)
		var logins *events.Logins
		if ask.State == "open" {
			logins = events.ThreadLoginsOf(withdrawn.ID)
		} else {
			payload.Quiet = true
			payload.ThreadLogins = []string{}
		}
		event, err := s.QueueLoggedEvent(ledger, eventOwner.Event("ask.resolved", actor, payload), logins, "", "")
		if err != nil {
			return nil, err
		}
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}

func (s *Server) RestoreDocumentAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, open bool, actor model.Actor) ([]*model.Event, error) {
	withdrawn, err := s.readIssueAsksWithScope(ctx, tx, documentAsksOf+documentDeletedAsk+`
		order by a.id
	`, artifact.ID)
	if err != nil || len(withdrawn) == 0 {
		return nil, err
	}
	if !open {
		reason := WithdrawnReason(*artifact.IssueKey)
		closed := make([]model.Ask, len(withdrawn))
		closedHeld := make([]graphstore.Uncaused, len(withdrawn))
		for index, read := range withdrawn {
			ask, err := docs.WriteAskResolution(ctx, tx, read.ask, model.AskResolutionWithdrawn, reason, actor, &closedHeld[index])
			if err != nil {
				return nil, err
			}
			closed[index] = ask
		}
		if err := s.Deps.Docs.WriteDocumentAskStates(ctx, artifact.ID, closed, actor); err != nil {
			return nil, err
		}
		eventOwner := OwnerForArtifact(artifact)
		appended := make([]*model.Event, 0, len(closed))
		for index, ask := range closed {
			payload := model.NewAskEventPayload(ask, model.ReferenceChanges{}, withdrawn[index].scope)
			payload.Quiet = true
			payload.ThreadLogins = []string{}
			event, err := s.QueueEvent(ledger, eventOwner.Event("ask.resolved", actor, payload))
			if err != nil {
				return nil, err
			}
			held := closedHeld[index]
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				graphstore.QueueCaused(b, held, graphstore.LatestEvent)
				return nil
			}); err != nil {
				return nil, err
			}
			appended = append(appended, event)
		}
		return appended, nil
	}
	restore := restoration{at: time.Now().UTC()}
	requests, others := splitRestoredAsks(withdrawn)
	othersHeld := make([]graphstore.Uncaused, len(others))
	if err := docs.WriteRestoredAsks(ctx, tx, others, actor, restore.at, othersHeld); err != nil {
		return nil, err
	}
	if err := s.Deps.Docs.WriteDocumentAskStates(ctx, artifact.ID, others, actor); err != nil {
		return nil, err
	}
	restore, err = s.openRestoredRequests(ctx, tx, restore, withdrawn, requests, others, othersHeld, actor)
	if err != nil {
		return nil, err
	}
	return s.queueRestoredAskEvents(ctx, tx, ledger, OwnerForArtifact(artifact), restore, actor)
}

func (s *Server) SweepClosedIssueAsks(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) {
	if err := s.SweepClosedIssueAsksTx(ctx, issueKey, withdrawn, actor); err != nil {
		s.Log().Error("dispatch: sweep the ask blocks of a closed issue", "issue", issueKey, "error", docs.LoggedError(err))
	}
}

func (s *Server) SweepClosedIssueAsksTx(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var closed bool
	if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issueKey), `
		select closed_at is not null from issues where key = $1
	`, []any{issueKey}, &closed); err != nil {
		return fmt.Errorf("lock the closed issue: %w", err)
	}
	if !closed {
		return nil
	}
	ids := make([]string, len(withdrawn))
	for index, ask := range withdrawn {
		ids[index] = ask.ID
	}
	if _, err := s.SweepIssueAskBlocksTx(documentCtx, tx, issueKey, ids, nil, actor); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

func (s *Server) SweepIssueAskBlocksTx(ctx context.Context, tx pgx.Tx, issueKey string, withdrawnIDs []string, withdrawing []model.Ask, actor model.Actor) ([]docs.BlockRef, error) {
	current, err := s.readIssueAsks(ctx, tx, `
		where a.issue_key = $1 and (a.id = any($2::uuid[]) or (a.state in ('resolved', 'answered') and a.block_id is not null))
		order by a.id
	`, issueKey, withdrawnIDs)
	if err != nil {
		return nil, err
	}
	marked, err := s.Deps.Docs.WriteIssueAskStates(ctx, issueKey, append(current, withdrawing...), actor, true)
	if err != nil {
		return nil, err
	}
	// kept for one release: roll-window-attributes
	return marked, nil
}

type askWithScope struct {
	ask   model.Ask
	scope string
}

func ScopedAskIDs(asks []askWithScope) []string {
	ids := make([]string, len(asks))
	for index, read := range asks {
		ids[index] = read.ask.ID
	}
	return ids
}

func (s *Server) readIssueAsks(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]model.Ask, error) {
	rows, err := tx.Query(ctx, `select `+inboxsql.AskRowColumns+` `+inboxsql.AskRowFrom+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	asks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Ask, error) {
		return ScanAskRow(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	pointers := make([]*model.Ask, len(asks))
	for index := range asks {
		pointers[index] = &asks[index]
	}
	if err := s.AttachOpenedEventIDs(ctx, tx, pointers); err != nil {
		return nil, err
	}
	return asks, nil
}

func (s *Server) readIssueAsksWithScope(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]askWithScope, error) {
	rows, err := tx.Query(ctx, `select `+inboxsql.AskRowColumns+`, `+AskScopeColumn+` `+inboxsql.AskRowFrom+AskScopeJoin+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (askWithScope, error) {
		var scope *string
		ask, err := ScanAskRow(row, &scope)
		return askWithScope{ask: ask, scope: Deref(scope)}, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	pointers := make([]*model.Ask, len(read))
	for index := range read {
		pointers[index] = &read[index].ask
	}
	if err := s.AttachOpenedEventIDs(ctx, tx, pointers); err != nil {
		return nil, err
	}
	return read, nil
}
