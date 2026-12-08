package api

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
)

type rankInput struct {
	Before *string `json:"before"`
	After  *string `json:"after"`
}

const rankMoveAttempts = 3

// issuePatchRankText is what the PATCH of an issue says of rank on /api/v1 and /api/v2 alike.
const issuePatchRankText = "rank names before, after, or both: visible issues of any project in board order (rank bytes, " +
	"created_at, key). An existing neighbour in the moved issue's own project counts as seen; only a neighbour of " +
	"another project uses the writer's visibility rule. A missing neighbour or an unseen neighbour of another " +
	"project is 400 RANK_INPUT, rank neighbor does not exist; " +
	"self, empty and unordered neighbours remain 400 RANK_INPUT. A move next to equal ranks rewrites " +
	"only the suffix of that equal-rank run, keeping every other issue's place and appending a quiet " +
	"issue.updated on each rewritten issue with this move as its cause. A move whose placement changes " +
	"at each of three attempts, or a move next to equal ranks while an earlier release still serves, is " +
	"retryable 409 RANK_CONTENDED with nothing applied. "

func rankContended() error {
	return errorf(apicode.RankContended, "the board rank placement is contended or an earlier release still serves, so nothing was applied: read the issue and retry")
}

func refuseBoardRank(err error) error {
	switch {
	case errors.Is(err, rankorder.ErrNeighbourIsSelf):
		return errorf(apicode.RankInput, "rank neighbor must name another issue")
	case errors.Is(err, rankorder.ErrNoNeighbour):
		return errorf(apicode.RankInput, "rank neighbor does not exist")
	case errors.Is(err, rankorder.ErrNotOrdered):
		return errorf(apicode.RankInput, "rank neighbors are not ordered")
	default:
		return err
	}
}

// boardPlacementRead is the unlocked read of a move. A hidden or missing named neighbour never
// joins named, even if a create commits it later. refusal is answered at the PATCH's existing rank
// validation step, so its other refusals keep their precedence.
type boardPlacementRead struct {
	placement rankorder.Placement
	named     []string
	refusal   error
}

func readBoardPlacement(ctx context.Context, tx pgx.Tx, key string, input rankInput, viewer model.Viewer) (boardPlacementRead, error) {
	var read boardPlacementRead
	var project, afterProject, beforeProject string
	if err := tx.QueryRow(ctx, `select
		coalesce((select project_key from issues where key = $1), ''),
		coalesce((select project_key from issues where key = $2), ''),
		coalesce((select project_key from issues where key = $3), '')`,
		key, input.After, input.Before).Scan(&project, &afterProject, &beforeProject); err != nil {
		return read, err
	}
	// A neighbour of the moved issue's own project counts as seen: the write gate has already
	// admitted the writer to that project. The access rule judges only another project's.
	visible := func(neighbourProject string) bool {
		return neighbourProject != "" && (neighbourProject == project || viewer.All || slices.Contains(viewer.Sees, neighbourProject))
	}
	missingAfter := input.After != nil && *input.After != "" && !visible(afterProject)
	missingBefore := input.Before != nil && *input.Before != "" && !visible(beforeProject)
	if input.After != nil && *input.After != "" && !missingAfter {
		read.named = append(read.named, *input.After)
	}
	if input.Before != nil && *input.Before != "" && !missingBefore {
		read.named = append(read.named, *input.Before)
	}
	if missingAfter {
		read.refusal = refuseBoardRank(rankorder.ErrNoNeighbour)
		return read, nil
	}
	place := rankorder.Place(input)
	if missingBefore {
		place.Before = nil
		if err := rankorder.CheckNeighbours(ctx, tx, rankorder.Board(project), key, place); err != nil {
			read.refusal = refuseBoardRank(err)
		} else {
			read.refusal = refuseBoardRank(rankorder.ErrNoNeighbour)
		}
		return read, nil
	}
	placement, err := rankorder.PlaceOnBoard(ctx, tx, project, key, place)
	if err != nil {
		var neighbour *rankorder.NeighbourError
		if errors.As(err, &neighbour) || errors.Is(err, rankorder.ErrNotOrdered) {
			read.refusal = refuseBoardRank(err)
			return read, nil
		}
		return read, err
	}
	read.placement = placement
	if placement.Equal() {
		// This is the early rollout refusal, not a lock-safety guarantee: an older process
		// can register later or keep serving with a lapsed heartbeat.
		earlier, err := processes.EarlierRankLockOrder(ctx, tx)
		if err != nil {
			return read, err
		}
		if earlier {
			return read, rankContended()
		}
	}
	return read, nil
}

// queueRankRunEvents records each rewritten issue alone, with no list of the run's other members.
// These system rewrites keep their places and require no write right on their projects. Their
// full payloads let state readers retain each new rank even though the events are quiet.
func (s *server) queueRankRunEvents(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, moved string, run []rankorder.Rewrite) ([]*model.Event, error) {
	keys := make([]string, len(run))
	for i, rewritten := range run {
		keys[i] = rewritten.Key
	}
	issues, err := s.loadIssues(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	// One batch reads the ancestors of every rewritten issue that has a parent, as issueAncestors
	// would one at a time; a root's ancestors are [] with no query.
	ancestors := make([][]string, len(run))
	var batch store.WriteBatch
	for i, rewritten := range run {
		ancestors[i] = []string{}
		if issues[rewritten.Key].Parent != nil {
			refs.QueueIssueAncestors(&batch, rewritten.Key, &ancestors[i])
		}
	}
	if err := batch.Send(ctx, tx); err != nil {
		return nil, err
	}
	queued := make([]*model.Event, 0, len(run))
	cause := &model.IssueEventCause{Kind: model.IssueEventCauseRank, Issue: moved}
	changed := []string{"rank"}
	for i, rewritten := range run {
		payload := issueEventPayload(issues[rewritten.Key], model.ReferenceChanges{}, changed, ancestors[i])
		payload.Cause = cause
		event, err := s.queueEvent(ledger, issueOwner(rewritten.Key).event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		queued = append(queued, event)
	}
	return queued, nil
}

// newIssueRank keeps creates local to their own project, including placement below a parent.
func (s *server) newIssueRank(ctx context.Context, tx pgx.Tx, held rankorder.Held, boardParent string, queueReads func(*store.WriteBatch)) (string, error) {
	if queueReads == nil && boardParent == "" {
		return rankorder.Allocate(ctx, tx, held, "", rankorder.Place{})
	}
	return rankorder.AllocateNewIssue(ctx, tx, held, boardParent, queueReads)
}
