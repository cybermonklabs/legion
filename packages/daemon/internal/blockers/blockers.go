package blockers

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type Row struct {
	Status   string
	Eligible bool
	Known    bool
	Seq      int64
	Place    int
	Placed   bool
}

func Rows(mirrored []record.DispatchIssueRow) map[string]Row {
	rows := make(map[string]Row, len(mirrored))
	for _, row := range mirrored {
		rows[row.Key] = Row{Status: row.Status, Eligible: row.Eligible != nil && *row.Eligible, Known: row.Eligible != nil, Seq: row.Seq, Place: row.Place, Placed: row.Placed}
	}
	return rows
}

func Load(ctx context.Context, tx pgx.Tx, store record.Store, project string, keys []string) (map[string]Row, error) {
	if len(keys) == 0 {
		return map[string]Row{}, nil
	}
	mirrored, err := store.DispatchIssuesOf(ctx, tx, keys)
	if err != nil {
		return nil, fmt.Errorf("read what the issues of %s wait on: %w", project, err)
	}
	return Rows(mirrored), nil
}

func Judged(issues, waiting []record.Issue) []string {
	keys := make([]string, 0, len(waiting))
	for _, issue := range waiting {
		if !Exempt(issue) {
			keys = append(keys, issue.Key)
		}
	}
	for _, issue := range issues {
		if Holdable(issue) {
			keys = append(keys, issue.Key)
		}
	}
	return keys
}

func Waits(rows map[string]Row, key string) bool {
	row, mirrored := rows[key]
	return mirrored && (!row.Known || !row.Eligible)
}

func LineWaitsOn(rows map[string]Row, entry record.LineEntry) ([]string, bool) {
	switch entry.Kind {
	case record.LineQueuedRoot:
		return WaitsOn(rows, entry.Issue)
	case record.LineFirstPhase:
		if Holdable(entry.Issue) {
			return Holds(rows, entry.Issue)
		}
		return nil, Waits(rows, entry.Issue.Key)
	case record.LineWaitingOnIssue:
		return entry.Waits, entry.Blocked || len(entry.Waits) > 0
	default:
		return nil, false
	}
}

func Blocked(rows map[string]Row, issues []record.Issue, line []record.LineEntry, facts record.LineFacts) []record.BlockedIssue {
	more := ChildRows(issues, facts)
	blocked := make([]record.BlockedIssue, 0, len(line)+len(more))
	at := make(map[string]int, len(line)+len(more))
	add := func(row record.BlockedIssue) {
		index, named := at[row.Issue]
		if !named {
			row.BlockedBy = slices.Clip(row.BlockedBy)
			at[row.Issue] = len(blocked)
			blocked = append(blocked, row)
			return
		}
		for _, wait := range row.BlockedBy {
			if !slices.Contains(blocked[index].BlockedBy, wait) {
				blocked[index].BlockedBy = append(blocked[index].BlockedBy, wait)
			}
		}
	}
	for _, entry := range line {
		if on, waits := LineWaitsOn(rows, entry); waits {
			add(record.BlockedIssue{Issue: entry.Issue.Key, BlockedBy: on})
		}
	}
	for _, issue := range issues {
		if on, waits := Holds(rows, issue); waits {
			add(record.BlockedIssue{Issue: issue.Key, BlockedBy: on})
		}
		if wait, kept := facts.Waits[issue.Key]; kept && (wait.Blocked || len(wait.Issues) > 0) {
			add(record.BlockedIssue{Issue: issue.Key, BlockedBy: wait.Issues})
		}
	}
	for _, row := range more {
		add(row)
	}
	slices.SortFunc(blocked, func(a, b record.BlockedIssue) int { return cmp.Compare(a.Issue, b.Issue) })
	return blocked
}

func ChildRows(issues []record.Issue, facts record.LineFacts) []record.BlockedIssue {
	rows := record.ChildWaitRows(facts.ChildWaits)
	if len(facts.StartedParentWaits) == 0 {
		return rows
	}
	waiting := make(map[string]record.ChildWait)
	for _, issue := range issues {
		if wait, open := facts.StartedParentWaits[issue.Key]; open && issue.WaitsOnChildren() {
			waiting[issue.Key] = wait
		}
	}
	return append(rows, record.ChildWaitRows(waiting)...)
}

func Exempt(issue record.Issue) bool { return issue.CarriesRun() || issue.TakenBack }

func WaitsOn(rows map[string]Row, issue record.Issue) ([]string, bool) {
	if Exempt(issue) {
		return nil, false
	}
	return nil, Waits(rows, issue.Key)
}

func Holdable(issue record.Issue) bool {
	return !claim.IsTreeRoot(issue.Key, issue.Tree) && issue.Phase == phase.Admitted
}

func Holds(rows map[string]Row, issue record.Issue) ([]string, bool) {
	if !Holdable(issue) {
		return nil, false
	}
	return nil, Waits(rows, issue.Key)
}

func HeldIssues(rows map[string]Row, issues []record.Issue) map[string][]string {
	held := make(map[string][]string)
	for _, issue := range issues {
		if on, waits := Holds(rows, issue); waits {
			held[issue.Key] = on
		}
	}
	return held
}

func startedIssues(issues []record.Issue, slots []record.Slot, facts record.LineFacts) map[string]struct{} {
	slotted := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		slotted[slot.Issue] = struct{}{}
	}
	started := make(map[string]struct{}, len(slots))
	for _, issue := range issues {
		_, holds := slotted[issue.Key]
		_, owes := facts.Owed[issue.Key]
		if holds || owes || issue.ReleasedForWaitAt != nil {
			started[issue.Key] = struct{}{}
		}
	}
	return started
}

func waitsOf(rows map[string]Row, issue record.Issue, facts record.LineFacts) record.StartedWait {
	rule := facts.Rule.OrMain()
	if !facts.KeepsSlot(issue) || (rule.BindsPastReview && record.PastReviewSlotPhase(record.StandsAt(issue))) {
		return record.StartedWait{}
	}
	if issue.AwaitingPerson() {
		return record.StartedWait{}
	}
	if issue.Phase == phase.Admitted && record.AtWork(issue, facts.Gates[issue.Tree]) {
		return record.StartedWait{}
	}
	if record.QueuedRoot(issue, facts.Lifecycles[issue.Tree], facts.Gates[issue.Tree]) {
		return record.StartedWait{}
	}
	var waits record.StartedWait
	waits.Blocked = Waits(rows, issue.Key)
	for _, child := range facts.ChildWaits[issue.Key].Open {
		if !slices.Contains(waits.Issues, child.Key) {
			waits.Issues = append(waits.Issues, child.Key)
		}
	}
	if issue.Phase == phase.AwaitingChildren {
		for _, child := range facts.StartedParentWaits[issue.Key].Open {
			if !slices.Contains(waits.Issues, child.Key) {
				waits.Issues = append(waits.Issues, child.Key)
			}
		}
	}
	if declared, stands := facts.DeclaredWaits[issue.Key]; stands {
		waits.WaitingOn = declared.WaitingOn
	}
	return waits
}

func startedWaits(rows map[string]Row, issues []record.Issue, started map[string]struct{}, facts record.LineFacts) map[string]record.StartedWait {
	waits := make(map[string]record.StartedWait)
	for _, issue := range issues {
		if _, begun := started[issue.Key]; !begun {
			continue
		}
		if what := waitsOf(rows, issue, facts); what.Waits() {
			waits[issue.Key] = what
		}
	}
	return waits
}

func JudgeLine(ctx context.Context, tx pgx.Tx, store record.Store, project string, issues []record.Issue,
	slots []record.Slot, facts record.LineFacts, rows map[string]Row, now time.Time,
) (map[string]Row, record.LineFacts, []record.LineEntry, []record.HeldIssue, error) {
	facts.Now = now
	if rows == nil {
		rows = map[string]Row{}
	}
	started := startedIssues(issues, slots, facts)
	judged := Judged(issues, nil)
	for _, issue := range issues {
		if _, begun := started[issue.Key]; begun {
			judged = append(judged, issue.Key)
		}
	}
	rows, err := loadMissing(ctx, tx, store, project, judged, rows)
	if err != nil {
		return rows, facts, nil, nil, err
	}
	facts.Held = HeldIssues(rows, issues)
	facts.ChildWaits = record.ChildWaitsOf(facts)
	facts.Waits = startedWaits(rows, issues, started, facts)
	line, held := record.Waiting(issues, slots, facts)
	waiting := record.WaitingIssues(line)
	keys := Judged(issues, waiting)
	for _, issue := range waiting {
		keys = append(keys, issue.Key)
	}
	rows, err = loadMissing(ctx, tx, store, project, keys, rows)
	if err != nil {
		return rows, facts, nil, nil, err
	}
	if facts.OrderRevision, err = store.RankOrderRevision(ctx, tx, project); err != nil {
		return rows, facts, nil, nil, err
	}
	return rows, facts, record.LineByOrder(line, Place(rows)), held, nil
}

func Place(rows map[string]Row) record.OrderPlace {
	return func(key string) (int, bool) {
		row := rows[key]
		return row.Place, row.Placed
	}
}

func loadMissing(ctx context.Context, tx pgx.Tx, store record.Store, project string, keys []string,
	rows map[string]Row,
) (map[string]Row, error) {
	var fresh []string
	for _, key := range keys {
		if _, known := rows[key]; !known && !slices.Contains(fresh, key) {
			fresh = append(fresh, key)
		}
	}
	if len(fresh) == 0 {
		return rows, nil
	}
	more, err := Load(ctx, tx, store, project, fresh)
	if err != nil {
		return rows, err
	}
	maps.Copy(rows, more)
	return rows, nil
}
