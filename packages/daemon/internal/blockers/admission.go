package blockers

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

type AdmissionJudgement struct {
	Block  record.AdmissionBlock
	Issues []record.Issue
	Line   []record.LineEntry
	Rows   map[string]Row
	Facts  record.LineFacts
	Live   map[string]struct{}
}

func JudgeAdmission(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	slots []record.Slot, cap int, now time.Time,
) (AdmissionJudgement, error) {
	return JudgeAdmissionUnder(ctx, tx, store, project, steps, record.SlotRule{}, slots, cap, now, nil)
}

// ChildWaits removes from the facts the waits on open children that admission does not judge, as
// admit.Admission.SuppressImplicitChildWaits does. A nil ChildWaits keeps every wait the facts read.
type ChildWaits func(context.Context, *record.LineFacts, []record.Issue)

func JudgeAdmissionUnder(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	rule record.SlotRule, slots []record.Slot, cap int, now time.Time, childWaits ChildWaits,
) (AdmissionJudgement, error) {
	issues, err := store.LiveIssues(ctx, tx, project)
	if err != nil {
		return AdmissionJudgement{}, fmt.Errorf("judge the admission of %s: %w", project, err)
	}
	facts, err := record.ReadLineFactsUnder(ctx, tx, store, project, issues, steps, rule)
	if err != nil {
		return AdmissionJudgement{}, fmt.Errorf("judge the admission of %s: %w", project, err)
	}
	if childWaits != nil {
		childWaits(ctx, &facts, issues)
	}
	own := record.OwnSlots(issues, slots)
	rows, facts, line, dropped, err := judgeLine(ctx, tx, store, project, issues, own, facts, nil, now, nil, true)
	if err != nil {
		return AdmissionJudgement{}, fmt.Errorf("judge the admission of %s: %w", project, err)
	}
	judged := AdmissionOf(issues, own, rows, facts, line, dropped, cap)
	if err := showStoppedQueue(ctx, tx, store, project, &judged); err != nil {
		return AdmissionJudgement{}, err
	}
	return judged, nil
}

// The stopped roots keep their board place and blockers, but are not part of Line.
// Line is the set the daemon can give slots to once its ordinary conditions are met.
func showStoppedQueue(ctx context.Context, tx pgx.Tx, store record.Store, project string, judged *AdmissionJudgement) error {
	var stopped []record.Issue
	for _, issue := range judged.Issues {
		if record.StoppedQueuedRoot(issue, judged.Facts.Lifecycles[issue.Key], judged.Facts.Gates[issue.Key]) &&
			!slices.Contains(judged.Block.Waiting, issue.Key) && !slices.Contains(judged.Block.Active, issue.Key) {
			stopped = append(stopped, issue)
		}
	}
	if len(stopped) == 0 {
		return nil
	}
	slices.SortFunc(stopped, func(a, b record.Issue) int {
		if a.Rank != b.Rank {
			return strings.Compare(a.Rank, b.Rank)
		}
		return strings.Compare(a.Key, b.Key)
	})
	keys := make([]string, 0, len(stopped))
	for _, issue := range stopped {
		keys = append(keys, issue.Key)
	}
	rows, err := loadMissing(ctx, tx, store, project, keys, judged.Rows)
	if err != nil {
		return err
	}
	for _, issue := range stopped {
		judged.Block.Waiting = append(judged.Block.Waiting, issue.Key)
		if waits := shownLinks(rows, issue, judged.Facts); len(waits) > 0 {
			judged.Block.Blocked = append(judged.Block.Blocked, record.BlockedIssue{Issue: issue.Key, BlockedBy: waits})
		}
	}
	slices.SortFunc(judged.Block.Blocked, func(a, b record.BlockedIssue) int { return strings.Compare(a.Issue, b.Issue) })
	return nil
}

func AdmissionOf(issues []record.Issue, slots []record.Slot, rows map[string]Row, facts record.LineFacts,
	line []record.LineEntry, dropped []record.HeldIssue, cap int,
) AdmissionJudgement {
	active := make([]string, len(slots))
	for i, slot := range slots {
		active[i] = slot.Issue
	}
	waiting := make([]string, len(line))
	for i, entry := range line {
		waiting[i] = entry.Issue.Key
	}
	live := record.LiveRoots(issues, facts)
	return AdmissionJudgement{
		Block: record.AdmissionBlock{
			Cap:       cap,
			P0Holders: record.HoldersOf(issues, slots).P0,
			Active:    active,
			Waiting:   waiting,
			Trees:     slices.Sorted(maps.Keys(live)),
			Blocked:   ShownBlocked(rows, issues, slots, line, facts),
			Held:      record.HeldList(issues, slots, line, dropped, facts),
			Rank:      admissionRank(facts, waiting),
		},
		Issues: issues,
		Line:   line,
		Rows:   rows,
		Facts:  facts,
		Live:   live,
	}
}

func admissionRank(facts record.LineFacts, waiting []string) record.AdmissionRank {
	rank := record.AdmissionRank{Order: []string{}, Unread: facts.RankState.Unread}
	decision := facts.RankState.Decision
	if decision != nil {
		rank.Setting = decision.Setting
		if decision.Committed != nil && facts.RankCurrent {
			rank.Revision, rank.Order = decision.Committed.Revision, waiting
			return rank
		}
		if !decision.ReadAt.IsZero() {
			rank.ReadAt = &decision.ReadAt
		}
		rank.NoOrder = decision.NoOrder
		for _, band := range decision.Bands {
			rank.Order = append(rank.Order, band.Returned...)
			rank.Order = append(rank.Order, band.Starting...)
		}
	}
	if !facts.RankCurrent && rank.Unread == nil {
		var since time.Time
		if decision != nil {
			since = decision.ReadAt
			if decision.Expired(facts.Now) {
				since = decision.Deadline()
			}
		}
		rank.Unread = &record.RankUnread{Reason: facts.RankReason, Since: since}
	}
	return rank
}
