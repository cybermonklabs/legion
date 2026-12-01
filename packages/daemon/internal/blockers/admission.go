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

// AdmissionJudgement is one judgement of a project's admission (JudgeAdmission): the block the
// state route serves under `admission` and a state_admission event carries, beside the parts of the
// judgement the route reads again for each issue's own view — the line each member's
// `waitingLine` is read from, the mirror rows and the facts each issue's `why` is read from, and
// the live trees each member's quiet measure is shown for.
type AdmissionJudgement struct {
	Block record.AdmissionBlock
	Line  []record.LineEntry
	Rows  map[string]Row
	Facts record.LineFacts
	// Live is the roots of the live trees (record.LiveRoots), which Block.Trees lists by key.
	Live map[string]struct{}
}

// JudgeAdmission is project's admission block, judged from one read of tx: the project's live
// records (record.Store.LiveIssues), its own slots among slots, every project's as the caller read
// them in tx (record.Store.Slots, record.OwnSlots), the pass's facts (record.ReadLineFacts) under
// the design-gate steps the deployment gates, and the line those leave (JudgeLine), from which
// AdmissionOf builds the block under cap. now is the caller's clock, the one thing the judgement
// reads beside the records (JudgeLine).
//
// It is the state route's judgement of the block, for the whole state (projection.Project) and for
// the observed view (projection.Observe) alike; AdmissionOf says which judgement each reader of
// the block builds it over. The admission pass reads the live records too (admit's reread), which
// leave out a done record holding no slot, so the route judges the block from that read as well,
// and the two cannot differ for any record of the project. The records a live read leaves out
// still reach the judgement where it needs them: a done parent on a chain (LineFacts.Parents) and
// a done or parked root (LineFacts.Roots), each read by ReadLineFacts.
func JudgeAdmission(ctx context.Context, tx pgx.Tx, store record.Store, project string, steps []record.DesignStep,
	slots []record.Slot, cap int, now time.Time,
) (AdmissionJudgement, error) {
	issues, err := store.LiveIssues(ctx, tx, project)
	if err != nil {
		return AdmissionJudgement{}, fmt.Errorf("judge the admission of %s: %w", project, err)
	}
	facts, err := record.ReadLineFacts(ctx, tx, store, project, issues, steps)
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

// AdmissionOf is the admission judgement of one judgement of the line (JudgeLine), which reads
// nothing more: issues are the project's live records and slots the project's own among them
// (record.OwnSlots), both as the line was judged from them, and rows, facts, line and dropped are
// what JudgeLine answered over them. Under cap: `p0Holders`, the holders of those slots admission
// treats as P0, counted as the cap's readers count them (record.HoldersOf); `active`, the issues
// holding those slots in slot order; `waiting`, the line in its order; `trees`, the live roots by
// key (record.LiveRoots); `blocked`, what waits on another issue (Blocked); and `held`, what the
// daemon holds in the workflow and runs nothing of (record.HeldList). Both readers of the block
// build it with this function. The state route builds it over the JudgeLine of JudgeAdmission. The
// admission pass builds it over its final judgement (admit's finalJudgement), so the block costs
// no judgement of its own where the pass's last judgement still stands.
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
			Rank:      admissionRank(facts),
		},
		Line:  line,
		Rows:  rows,
		Facts: facts,
		Live:  live,
	}
}

// admissionRank reports the last decision even when it cannot order the line now. Where the line
// has no current decision and no unread state is stored, the wait is dated from the stored
// decision, never from the judgement's clock, so two judgements over the same records encode the
// same block: an expired decision's wait began at its deadline (record.RankDecision.Deadline),
// any other's at its read. With no decision either the time is zero: an admission boot writes an
// unread state before any decision is read (admit's bootRankInput), so only records no admission
// boot wrote reach that case, such as a seeded test store's.
func admissionRank(facts record.LineFacts) record.AdmissionRank {
	rank := record.AdmissionRank{Order: []string{}, Unread: facts.RankState.Unread}
	decision := facts.RankState.Decision
	if decision != nil {
		rank.Setting = decision.Setting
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
		switch {
		case decision == nil:
		case decision.Expired(facts.Now):
			since = decision.Deadline()
		default:
			since = decision.ReadAt
		}
		rank.Unread = &record.RankUnread{Reason: facts.RankReason, Since: since}
	}
	return rank
}
