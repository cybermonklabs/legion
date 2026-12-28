package blockers

import (
	"context"
	"fmt"
	"maps"
	"slices"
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
	return JudgeAdmissionUnder(ctx, tx, store, project, steps, record.SlotRule{}, slots, cap, now)
}

func JudgeAdmissionUnder(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	rule record.SlotRule, slots []record.Slot, cap int, now time.Time,
) (AdmissionJudgement, error) {
	issues, err := store.LiveIssues(ctx, tx, project)
	if err != nil {
		return AdmissionJudgement{}, fmt.Errorf("judge the admission of %s: %w", project, err)
	}
	facts, err := record.ReadLineFactsUnder(ctx, tx, store, project, issues, steps, rule)
	if err != nil {
		return AdmissionJudgement{}, fmt.Errorf("judge the admission of %s: %w", project, err)
	}
	own := record.OwnSlots(issues, slots)
	rows, facts, line, dropped, err := JudgeLine(ctx, tx, store, project, issues, own, facts, nil, now)
	if err != nil {
		return AdmissionJudgement{}, fmt.Errorf("judge the admission of %s: %w", project, err)
	}
	return AdmissionOf(issues, own, rows, facts, line, dropped, cap), nil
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
			Blocked:   Blocked(rows, issues, line, facts),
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
