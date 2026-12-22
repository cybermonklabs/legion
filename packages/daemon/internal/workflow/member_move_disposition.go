package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type lingerMoveWork string

const (
	lingerMoveNone   lingerMoveWork = "none"
	lingerMoveMerger lingerMoveWork = "merger"
	lingerMoveAll    lingerMoveWork = "all"
)

type lingerMoveDisposition struct {
	work  lingerMoveWork
	pause string
}

// A close writes one disposition for each withheld member, even if it keeps no work.
// The whole fence is the source, the first column of the processed_events primary key.
// A reopen or a new member placement cannot read this close's disposition.
const memberMoveDispositionPrefix = "member-move-disposition:"

func memberMoveDispositionSource(root, member record.Issue) string {
	return fmt.Sprintf("%s%s:%d:%s:%d:%d", memberMoveDispositionPrefix, root.Key, root.Generation,
		member.Key, member.Generation, member.DesignNewsPlacement)
}

func lingerPauseStatus(status string) string {
	if status != record.DoneStatus && record.OutOfWorkflow(status) {
		return status
	}
	return ""
}

type lingerMoveMark struct {
	source, event string
}

func (e *Engine) markLingerMoveDisposition(ctx context.Context, tx pgx.Tx, root, member record.Issue, work lingerMoveWork) error {
	_, err := e.store.MarkProcessed(ctx, tx, memberMoveDispositionSource(root, member), string(work)+":"+lingerPauseStatus(root.Status))
	return err
}

func readLingerMoveDisposition(ctx context.Context, tx pgx.Tx, root, member record.Issue) (lingerMoveDisposition, lingerMoveMark, error) {
	source := memberMoveDispositionSource(root, member)
	events, err := record.ProcessedUnder(ctx, tx, source, "")
	if err != nil || len(events) == 0 {
		return lingerMoveDisposition{}, lingerMoveMark{}, err
	}
	if len(events) != 1 {
		return lingerMoveDisposition{}, lingerMoveMark{}, fmt.Errorf("conflicting close dispositions for %s", source)
	}
	work, pause, ok := strings.Cut(events[0], ":")
	if !ok || pause != lingerPauseStatus(pause) {
		return lingerMoveDisposition{}, lingerMoveMark{}, fmt.Errorf("invalid close disposition %q for %s", events[0], source)
	}
	switch lingerMoveWork(work) {
	case lingerMoveNone, lingerMoveMerger, lingerMoveAll:
		return lingerMoveDisposition{lingerMoveWork(work), pause}, lingerMoveMark{source, events[0]}, nil
	default:
		return lingerMoveDisposition{}, lingerMoveMark{}, fmt.Errorf("invalid close work %q for %s", work, source)
	}
}

type lingerMoveStart struct {
	index      int
	keepClaims bool
}

// carriedLingerWork uses the withheld member's actual close disposition, or the deadline rule
// for a member not withheld by a close. Old runs still hold the move in JoinTree.
func (e *Engine) carriedLingerWork(ctx context.Context, tx pgx.Tx, moving []record.Issue, source record.Issue, closed bool, deadlinePause string) ([]lingerMoveStart, []lingerMoveMark, bool, error) {
	var starts []lingerMoveStart
	var marks []lingerMoveMark
	parked := deadlinePause != ""
	for i := range moving {
		issue := &moving[i]
		var disposition lingerMoveDisposition
		var mark lingerMoveMark
		var mergerOpen bool
		if closed {
			var err error
			disposition, mark, err = readLingerMoveDisposition(ctx, tx, source, *issue)
			if err != nil {
				return nil, nil, false, err
			}
		}
		if mark.source != "" {
			marks = append(marks, mark)
			if i == 0 {
				parked = disposition.pause != ""
			}
		} else {
			disposition.pause = deadlinePause
			if source.Lingers() {
				var err error
				disposition.work, mergerOpen, err = e.lingerWorkOf(ctx, tx, source, *issue)
				if err != nil {
					return nil, nil, false, err
				}
			}
		}
		if record.OutOfWorkflow(issue.Status) {
			continue
		}
		if disposition.work == lingerMoveMerger && mark.source != "" && issue.Phase == phase.Merging {
			// A merged pull request with a link still holding the close can be handed over
			// on cancellation, but it cannot start a merger in the receiving tree.
			pr, err := e.store.MergeRunPullRequestRow(ctx, tx, issue.Key)
			if err != nil {
				return nil, nil, false, err
			}
			mergerOpen = pr != nil && pr.State == record.PullRequestOpen
		}
		switch {
		case disposition.work == lingerMoveAll:
			if issue.Phase != phase.Admitted && issue.Phase != phase.AwaitingChildren {
				starts = append(starts, lingerMoveStart{index: i, keepClaims: true})
			}
		case mergerOpen:
			starts = append(starts, lingerMoveStart{index: i})
		case disposition.pause != "":
			issue.Status = disposition.pause
		}
	}
	return starts, marks, parked, nil
}
