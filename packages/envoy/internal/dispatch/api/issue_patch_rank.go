package api

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const rankMoveAttempts = 3

const renumberRetryWindow = 5 * time.Second
const renumberRetryDelay = 20 * time.Millisecond

const closeCheckAttempts = 3

const closeLockRetryWindow = 2 * time.Second
const closeLockRetryDelay = 100 * time.Millisecond

var errCloseLocksContended = errors.New("close locks contended after sampling an exact branch")

type closeLockRetry struct {
	ctx  context.Context
	stop context.CancelFunc
}

func (s *server) writeIssue(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	if call.fields.Rank != nil {
		call.window = s.newRenumberWindow(ctx)
		defer call.window.finish()
		ctx = call.window.ctx
	}
	retry := &closeLockRetry{}
	if call.close != nil {
		call.closeRetry = retry
	}
	defer func() {
		if retry.stop != nil {
			retry.stop()
		}
	}()
	for changed := 0; changed < closeCheckAttempts && ctx.Err() == nil && (retry.ctx == nil || retry.ctx.Err() == nil); {
		written, err := s.writeIssueWithRank(ctx, call)
		switch {
		case errors.Is(err, errCloseLocksContended):
			delay := s.clock().NewTimer(closeLockRetryDelay)
			select {
			case <-delay.C():
			case <-retry.ctx.Done():
			}
			delay.Stop()
		case errors.Is(err, errStaleCloseChecks):
			changed++
		default:
			return written, err
		}
		call.closeRead = nil
	}
	if call.window.spent() {
		return issueWriteResult{}, renumberWindowSpent()
	}
	if err := ctx.Err(); err != nil {
		return issueWriteResult{}, err
	}
	return issueWriteResult{}, closeCheckInputsChanged(call.key)
}

func (s *server) writeIssueWithRank(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	move := call.fields.Rank
	if move == nil {
		return s.writeIssueAttemptOrDeadlockRetry(ctx, call)
	}
	for _, neighbour := range []*string{move.After, move.Before} {
		if neighbour != nil {
			*neighbour = strings.TrimSpace(*neighbour)
		}
	}
	if move.After != nil || move.Before != nil {
		viewer, err := s.viewerAt(ctx, call.writer.caller)
		if err != nil {
			return issueWriteResult{}, err
		}
		call.rankVisibility = access.VisibilityArgument(viewer)
	}
	pool, err := s.readyPool()
	if err != nil {
		return issueWriteResult{}, err
	}
	changed := 0
	for {
		written, err := s.writeIssueAttemptOrDeadlockRetry(ctx, call)
		if spent := spentWindowRefusal(err, call.window); spent != nil {
			return issueWriteResult{}, spent
		}
		var contended *boardrank.Contended
		switch {
		case errors.Is(err, errRenumberWindowSpent):
			return issueWriteResult{}, renumberWindowSpent()
		case errors.As(err, &contended) && contended.Renumber:
			delay := s.clock().NewTimer(renumberRetryDelay + rand.N(renumberRetryDelay))
			select {
			case <-delay.C():
			case <-ctx.Done():
				delay.Stop()
				if call.window.spent() {
					return issueWriteResult{}, renumberWindowSpent()
				}
				return issueWriteResult{}, ctx.Err()
			}
		case errors.As(err, &contended):
			if err := boardrank.WaitKey(ctx, pool, contended); err != nil {
				if call.window.spent() {
					return issueWriteResult{}, renumberWindowSpent()
				}
				return issueWriteResult{}, err
			}
		case errors.Is(err, boardrank.ErrPlanChanged):
			if changed++; changed == rankMoveAttempts {
				return issueWriteResult{}, rankPlacementChanged()
			}
		default:
			return written, err
		}
	}
}

var errRenumberWindowSpent = errors.New("the 5 seconds of a move that gives other issues new ranks ended before it committed")

type renumberWindow struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	clock  clock.Clock
	mu     sync.Mutex
	state  renumberWindowState
	by     time.Time
	timer  clock.Timer
}

type renumberWindowState int

const (
	renumberWindowUnplanned renumberWindowState = iota
	renumberWindowPlain
	renumberWindowRenumbering
	renumberWindowCommitting
	renumberWindowEnded
)

func (s *server) newRenumberWindow(ctx context.Context) *renumberWindow {
	bounded, cancel := context.WithCancelCause(ctx)
	return &renumberWindow{ctx: bounded, cancel: cancel, clock: s.clock()}
}

func (w *renumberWindow) planned(renumber bool) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.state == renumberWindowEnded:
		return errRenumberWindowSpent
	case !renumber:
		w.state = renumberWindowPlain
		return nil
	case w.by.IsZero():
		w.by = w.clock.Now().Add(renumberRetryWindow)
		w.timer = w.clock.AfterFunc(renumberRetryWindow, w.end)
	case !w.clock.Now().Before(w.by):
		w.endLocked()
		return errRenumberWindowSpent
	}
	w.state = renumberWindowRenumbering
	return nil
}

func (w *renumberWindow) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state == renumberWindowRenumbering {
		w.endLocked()
	}
}

func (w *renumberWindow) endLocked() {
	w.state = renumberWindowEnded
	w.cancel(errRenumberWindowSpent)
}

func (w *renumberWindow) beforeCommit(read func(context.Context, pgx.Tx) error) func(context.Context, pgx.Tx) error {
	if w == nil {
		return read
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		if read != nil {
			if err := read(ctx, tx); err != nil {
				return err
			}
		}
		return w.commit(ctx, tx)
	}
}

func (w *renumberWindow) commit(ctx context.Context, tx pgx.Tx) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	state, left := w.state, w.by.Sub(w.clock.Now())
	if state == renumberWindowRenumbering && left <= 0 {
		w.endLocked()
		state = renumberWindowEnded
	}
	w.mu.Unlock()
	switch state {
	case renumberWindowEnded:
		return errRenumberWindowSpent
	case renumberWindowRenumbering:
	default:
		return nil
	}
	bound := strconv.FormatInt(max(left.Milliseconds(), 1), 10) + "ms"
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, bound); err != nil {
		return fmt.Errorf("bound the lock waits of the commit of a move that gives other issues new ranks to %s: %w", bound, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.state != renumberWindowRenumbering {
		return errRenumberWindowSpent
	}
	w.state = renumberWindowCommitting
	return nil
}

func (w *renumberWindow) attemptEnded(err error) error {
	if w == nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.state == renumberWindowEnded && err != nil:
		return errRenumberWindowSpent
	case w.state != renumberWindowCommitting || err == nil:
		return err
	case store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable):
		w.endLocked()
		return errRenumberWindowSpent
	case store.ReadSQLState(err).PgError() == nil:
		return err
	}
	w.state = renumberWindowRenumbering
	return err
}

func (w *renumberWindow) spent() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state == renumberWindowEnded
}

func (w *renumberWindow) finish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
	}
}

func (s *server) probeRenumberingMove(ctx context.Context, call issueWriteCall) error {
	move := call.fields.Rank
	if move == nil {
		return nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	plan, err := boardrank.PlanMove(ctx, pool, call.rankVisibility, call.key, move.After, move.Before)
	if err != nil || !plan.Renumber {
		return nil
	}
	return refuseBoardRank(boardrank.ProbeOlderRelease(ctx, pool))
}

func planBoardMove(ctx context.Context, tx pgx.Tx, call issueWriteCall) (boardrank.Plan, error) {
	move := call.fields.Rank
	if move == nil {
		return boardrank.Plan{}, nil
	}
	plan, err := boardrank.PlanMove(ctx, tx, call.rankVisibility, call.key, move.After, move.Before)
	if err == nil && plan.Renumber {
		err = boardrank.ProbeOlderRelease(ctx, tx)
	}
	return plan, refuseBoardRank(err)
}

func (s *server) appendRankRunEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, moved string, rewritten []boardrank.Position, appended []*model.Event,
) ([]*model.Event, error) {
	if len(rewritten) == 0 {
		return appended, nil
	}
	keys := make([]string, len(rewritten))
	for i, issue := range rewritten {
		keys[i] = issue.Key
	}
	payloads, err := loadIssueEventPayloads(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		payload, stored := payloads[key]
		if !stored {
			continue
		}
		payload.Changed = []string{"rank"}
		payload.Cause = &model.IssueEventCause{Kind: model.IssueEventCauseRank, Issue: moved}
		markParkUnchanged(&payload)
		event, err := s.queueEvent(ledger, issueOwner(key).event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}

func spentWindowRefusal(err error, window *renumberWindow) error {
	var refusal *apiError
	if err == nil || !window.spent() || errors.As(err, &refusal) && refusal.code != apicode.RankContended {
		return nil
	}
	return renumberWindowSpent()
}

const boardRenumberIssues = "envoy_dispatch_board_renumber_issues"

func registerBoardRenumberIssues(s *server, deps Deps) {
	if deps.Metrics == nil {
		return
	}
	s.boardRenumberIssues = deps.Metrics.NewHistogram(boardRenumberIssues,
		"Issues that a committed board move gave new ranks beside the issue it moved, one sample for each move that gave any.",
		[]float64{1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 4096, 16384})
}

func (s *server) observeRenumberedRun(rewritten []boardrank.Position) {
	if s.boardRenumberIssues == nil || len(rewritten) == 0 {
		return
	}
	s.boardRenumberIssues.Observe(float64(len(rewritten)))
}
