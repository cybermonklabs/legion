package issuekit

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const rankMoveAttempts = 3

// CreateRankAttempts is how many times an issue create runs before it answers RANK_CONTENDED, where
// each of its transactions met an issue of its project and of the rank it would take made after
// that transaction began (boardrank.ErrMadeLater).
const CreateRankAttempts = 3

// RenumberRetryWindow is how long a board move that gives other issues new ranks may wait for the
// locks and rows it needs, from the first time it read that it must give them new ranks, before it
// answers RANK_CONTENDED having changed nothing.
const RenumberRetryWindow = 5 * time.Second

const renumberRetryDelay = 20 * time.Millisecond

const CloseCheckAttempts = 3

func (s *Server) WriteIssue(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	ctx, ended := core.CountTreesOfIssue(ctx, call.Key)
	defer ended()
	if call.Fields.Rank != nil {
		var window *renumberWindow
		ctx, window = newRenumberWindow(ctx, s.Clock())
		defer window.finish()
	}
	call.FirstRead = &core.FirstIssueRead{}
	var noConnection time.Time
	for changed := 0; changed < CloseCheckAttempts && ctx.Err() == nil; {
		written, err := s.writeIssueWithRank(ctx, call)
		waited := errors.Is(err, store.ErrAcquireWait)
		switch {
		case waited && noConnection.IsZero():
			noConnection = s.Clock().Now()
		case waited:
		case errors.Is(err, core.ErrCloseBranchesOld):
		case errors.Is(err, core.ErrStaleCloseChecks):
			changed++
		default:
			return written, s.RefuseWriteConflict(ctx, err)
		}
		if !waited {
			noConnection = time.Time{}
		} else if s.Clock().Now().Sub(noConnection) >= core.CloseSampleAge {
			break
		} else {
			_ = s.Clock().Sleep(ctx, core.CloseConnectionRetryDelay)
		}
		call.CloseRead = nil
	}
	if renumberWindowOf(ctx).spent() {
		return IssueWriteResult{}, renumberWindowSpent()
	}
	if err := ctx.Err(); err != nil {
		return IssueWriteResult{}, err
	}
	return IssueWriteResult{}, CloseCheckInputsChanged(call.Key)
}

func (s *Server) writeIssueWithRank(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	move := call.Fields.Rank
	if move == nil {
		return s.writeIssueAttempt(ctx, call)
	}
	TrimRankNeighbours(move)
	if move.After != nil || move.Before != nil {
		viewer, err := s.ViewerAt(ctx, call.Writer.Caller)
		if err != nil {
			return IssueWriteResult{}, err
		}
		call.RankVisibility = access.VisibilityArgument(viewer)
	}
	window := renumberWindowOf(ctx)
	for changed := 0; ; {
		written, err := s.writeIssueAttempt(ctx, call)
		if spent := spentWindowRefusal(err, window); spent != nil {
			return IssueWriteResult{}, spent
		}
		switch {
		case errors.Is(err, errRenumberWindowSpent):
			return IssueWriteResult{}, renumberWindowSpent()
		case errors.Is(err, boardrank.ErrRenumberHeld):
			if err := s.Clock().Sleep(ctx, renumberRetryDelay+rand.N(renumberRetryDelay)); err != nil {
				if window.spent() {
					return IssueWriteResult{}, renumberWindowSpent()
				}
				return IssueWriteResult{}, err
			}
		case errors.Is(err, boardrank.ErrPlanChanged):
			if changed++; changed == rankMoveAttempts {
				return IssueWriteResult{}, rankPlacementChanged()
			}
		default:
			return written, err
		}
	}
}

var errRenumberWindowSpent = errors.New("the 5 seconds of a move that gives other issues new ranks ended before it committed")

type renumberWindow struct {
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

type renumberWindowKey struct{}

func newRenumberWindow(ctx context.Context, clock clock.Clock) (context.Context, *renumberWindow) {
	bounded, cancel := context.WithCancelCause(ctx)
	window := &renumberWindow{cancel: cancel, clock: clock}
	return context.WithValue(bounded, renumberWindowKey{}, window), window
}

func renumberWindowOf(ctx context.Context) *renumberWindow {
	window, _ := ctx.Value(renumberWindowKey{}).(*renumberWindow)
	return window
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
		w.by = w.clock.Now().Add(RenumberRetryWindow)
		w.timer = w.clock.AfterFunc(RenumberRetryWindow, w.end)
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

func spentWindowRefusal(err error, window *renumberWindow) error {
	if err == nil || !window.spent() {
		return nil
	}
	if refusal, ok := errors.AsType[*apicode.Refused](err); ok && refusal.Code != apicode.RankContended {
		return nil
	}
	return renumberWindowSpent()
}

func TrimRankNeighbours(move *core.RankInput) {
	for _, neighbour := range []*string{move.After, move.Before} {
		if neighbour != nil {
			*neighbour = strings.TrimSpace(*neighbour)
		}
	}
}

func ProbeRenumberingMove(ctx context.Context, q core.Queryer, call core.IssueWriteCall) error {
	move := call.Fields.Rank
	if move == nil {
		return nil
	}
	plan, err := boardrank.PlanMove(ctx, q, call.RankVisibility, call.Key, move.After, move.Before)
	if err != nil || !plan.Renumber {
		return nil
	}
	return refuseBoardRank(boardrank.ProbeOlderRelease(ctx, q))
}

func PlanBoardMove(ctx context.Context, q core.Queryer, call core.IssueWriteCall) (boardrank.Plan, error) {
	move := call.Fields.Rank
	if move == nil {
		return boardrank.Plan{}, nil
	}
	plan, err := boardrank.PlanMove(ctx, q, call.RankVisibility, call.Key, move.After, move.Before)
	if err == nil && plan.Renumber {
		err = boardrank.ProbeOlderRelease(ctx, q)
	}
	return plan, refuseBoardRank(err)
}

func (s *Server) appendRankRunEvents(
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
		event, err := s.QueueEvent(ledger, model.IssueUpdated.New(core.IssueOwner(key).Event(actor), actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}

// BoardRenumberIssues is the histogram of the issues that each committed board move gave new ranks
// beside the issue it moved (boardrank.Plan.Renumber).
const BoardRenumberIssues = "envoy_dispatch_board_renumber_issues"

func RegisterBoardRenumberIssues(s *core.Server, deps core.Deps) {
	if deps.Metrics == nil {
		return
	}
	s.BoardRenumberIssues = deps.Metrics.NewHistogram(BoardRenumberIssues,
		"Issues that a committed board move gave new ranks beside the issue it moved, one sample for each move that gave any.",
		[]float64{1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 4096, 16384})
}

func (s *Server) observeRenumberedRun(rewritten []boardrank.Position) {
	if s.BoardRenumberIssues == nil || len(rewritten) == 0 {
		return
	}
	s.BoardRenumberIssues.Observe(float64(len(rewritten)))
}
