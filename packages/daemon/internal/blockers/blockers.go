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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type Row struct {
	Status            string
	Blockers          []string
	CancelledCloseSeq int64
}

func Rows(mirrored []record.DispatchIssueRow) map[string]Row {
	rows := make(map[string]Row, len(mirrored))
	for _, row := range mirrored {
		rows[row.Key] = Row{Status: row.Status, Blockers: row.Blockers, CancelledCloseSeq: row.CancelledCloseSeq}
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

func Unfinished(rows map[string]Row, key string) []string {
	return UnfinishedOf(rows, rows[key].Blockers)
}

// completedByClose reports whether the blocker's done stands as completion. A close its managing
// parent cancelled ends the issue without finishing the work, so a dependent still waits on it.
func (row Row) completedByClose() bool {
	return row.Status == record.DoneStatus && row.CancelledCloseSeq == 0
}

func UnfinishedOf(rows map[string]Row, blockedBy []string) []string {
	unfinished := []string{}
	for _, blocker := range blockedBy {
		if row, ok := rows[blocker]; !ok || !row.completedByClose() {
			unfinished = append(unfinished, blocker)
		}
	}
	return unfinished
}

// HoldDeclaredWait says whether one of declared, the blockers that a worker's wait on issue recorded, still holds that wait.
// A blocker holds it while it is unfinished and the copy shows that it blocks issue. Dispatch leaves a blocker that it does
// not show project out of the blockers of issue, so for a blocker of another project a missing link is no proof that it
// blocks issue no longer. It is proof only in a fact whose reads, observed in their order, show issue without the link and
// then the blocker itself. In every other fact that blocker holds the wait until the copy shows it finished.
func HoldDeclaredWait(project string, rows map[string]Row, observed []intake.IssueStatus, issue string, declared []string) bool {
	return slices.ContainsFunc(UnfinishedOf(rows, declared), func(blocker string) bool {
		return slices.Contains(rows[issue].Blockers, blocker) || !OwnKey(project, blocker) && !shownUnlinked(observed, issue, blocker)
	})
}

func shownUnlinked(observed []intake.IssueStatus, issue, blocker string) bool {
	at := slices.IndexFunc(observed, func(read intake.IssueStatus) bool { return read.Key == issue })
	return at >= 0 && !slices.Contains(observed[at].Blockers, blocker) &&
		slices.ContainsFunc(observed[at:], func(read intake.IssueStatus) bool { return read.Key == blocker })
}

func LineWaitsOn(rows map[string]Row, entry record.LineEntry) []string {
	switch entry.Kind {
	case record.LineQueuedRoot:
		return WaitsOn(rows, entry.Issue)
	case record.LineFirstPhase:
		return Holds(rows, entry.Issue)
	case record.LineWaitingOnIssue:
		return entry.Waits
	default:
		return nil
	}
}

type blockedRows struct {
	rows []record.BlockedIssue
	at   map[string]int
}

func newBlockedRows(size int) *blockedRows {
	return &blockedRows{rows: make([]record.BlockedIssue, 0, size), at: make(map[string]int, size)}
}

func (b *blockedRows) add(row record.BlockedIssue) {
	index, named := b.at[row.Issue]
	if !named {
		row.BlockedBy = slices.Clip(row.BlockedBy)
		b.at[row.Issue] = len(b.rows)
		b.rows = append(b.rows, row)
		return
	}
	for _, wait := range row.BlockedBy {
		if !slices.Contains(b.rows[index].BlockedBy, wait) {
			b.rows[index].BlockedBy = append(b.rows[index].BlockedBy, wait)
		}
	}
	if row.Cycle != "" {
		b.rows[index].Cycle = row.Cycle
	}
}

func (b *blockedRows) waits(issue string, on []string) {
	if len(on) > 0 {
		b.add(record.BlockedIssue{Issue: issue, BlockedBy: on})
	}
}

func (b *blockedRows) withChildren(issues []record.Issue, facts record.LineFacts) []record.BlockedIssue {
	for _, row := range ChildRows(issues, facts) {
		b.add(row)
	}
	slices.SortFunc(b.rows, func(x, y record.BlockedIssue) int { return cmp.Compare(x.Issue, y.Issue) })
	return b.rows
}

func Blocked(rows map[string]Row, issues []record.Issue, line []record.LineEntry, facts record.LineFacts) []record.BlockedIssue {
	blocked := newBlockedRows(len(line))
	for _, entry := range line {
		blocked.waits(entry.Issue.Key, LineWaitsOn(rows, entry))
	}
	for _, issue := range issues {
		blocked.waits(issue.Key, Holds(rows, issue))
	}
	return blocked.withChildren(issues, facts)
}

// ShownBlocked lists the waits the state names, and so the issues its slots summary leaves out of
// those that wait for a slot. An issue whose slot Dispatch's typed answer decides is named with the
// blockers that answer showed, not with the daemon's own copy of its links. No admission decision
// reads this list: Dispatch can refuse an issue and show none of its blockers.
func ShownBlocked(rows map[string]Row, issues []record.Issue, slots []record.Slot, line []record.LineEntry,
	facts record.LineFacts,
) []record.BlockedIssue {
	slotted := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		slotted[slot.Issue] = struct{}{}
	}
	blocked := newBlockedRows(len(line))
	for _, entry := range line {
		key := entry.Issue.Key
		seen, typed := facts.VisibleBlockersOf(entry.Issue)
		if !typed || entry.Kind == record.LineWaitingOnIssue {
			blocked.waits(key, LineWaitsOn(rows, entry))
		}
		if typed && !entry.Holds && entry.Kind != record.LineReturning {
			blocked.waits(key, seen.Keys)
		}
	}
	for _, issue := range issues {
		_, typed := facts.VisibleBlockersOf(issue)
		if _, holds := slotted[issue.Key]; !typed || !holds {
			blocked.waits(issue.Key, ShownHolds(rows, issue, facts))
		}
	}
	return blocked.withChildren(issues, facts)
}

// ShownHolds names what the state says holds a child's first phase, by the rule of ShownBlocked.
func ShownHolds(rows map[string]Row, issue record.Issue, facts record.LineFacts) []string {
	if _, typed := facts.VisibleBlockersOf(issue); !Holdable(issue) || typed && record.OutOfWorkflow(issue.Status) {
		return nil
	}
	return shownLinks(rows, issue, facts)
}

func shownLinks(rows map[string]Row, issue record.Issue, facts record.LineFacts) []string {
	if seen, typed := facts.VisibleBlockersOf(issue); typed {
		return seen.Keys
	}
	return Unfinished(rows, issue.Key)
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

func WaitsOn(rows map[string]Row, issue record.Issue) []string {
	if Exempt(issue) {
		return nil
	}
	return Unfinished(rows, issue.Key)
}

func Holdable(issue record.Issue) bool {
	return !claim.IsTreeRoot(issue.Key, issue.Tree) && issue.Phase == phase.Admitted
}

func Holds(rows map[string]Row, issue record.Issue) []string {
	if !Holdable(issue) {
		return nil
	}
	return Unfinished(rows, issue.Key)
}

func HeldIssues(rows map[string]Row, issues []record.Issue) map[string][]string {
	held := make(map[string][]string)
	for _, issue := range issues {
		if holds := Holds(rows, issue); len(holds) > 0 {
			held[issue.Key] = holds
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

func startedIssueLinks(rows map[string]Row, issue string, facts record.LineFacts) []string {
	if waits, hasTaskAdmission := facts.TaskIssueWaits[issue]; hasTaskAdmission {
		return waits
	}
	return Unfinished(rows, issue)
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
	if rule.LinkWaitGivesBack {
		waits.Issues = slices.Clone(startedIssueLinks(rows, issue.Key, facts))
	}
	for _, child := range facts.ChildWaits[issue.Key].Open {
		if !slices.Contains(waits.Issues, child.Key) {
			waits.Issues = append(waits.Issues, child.Key)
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
	return JudgeLineForAdmission(ctx, tx, store, project, issues, slots, facts, rows, now, nil)
}

// JudgeLineForAdmission lets task promotion judge the supplied candidates' first-phase holds.
func JudgeLineForAdmission(ctx context.Context, tx pgx.Tx, store record.Store, project string, issues []record.Issue,
	slots []record.Slot, facts record.LineFacts, rows map[string]Row, now time.Time, taskReady func(record.Issue) bool,
) (map[string]Row, record.LineFacts, []record.LineEntry, []record.HeldIssue, error) {
	return judgeLine(ctx, tx, store, project, issues, slots, facts, rows, now, taskReady, false)
}

func judgeLine(ctx context.Context, tx pgx.Tx, store record.Store, project string, issues []record.Issue,
	slots []record.Slot, facts record.LineFacts, rows map[string]Row, now time.Time, taskReady func(record.Issue) bool,
	useObservedTaskWork bool,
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
	facts.VisibleBlockers, err = store.VisibleBlockers(ctx, tx, project)
	if err != nil {
		return rows, facts, nil, nil, err
	}
	if useObservedTaskWork {
		facts.ReadyTaskWork = make(map[string]bool)
		for _, issue := range issues {
			if facts.VisibleBlockers[issue.Key].ShowsReadyTaskWork(issue) {
				facts.ReadyTaskWork[issue.Key] = true
			}
		}
	}
	facts.Held = HeldIssues(rows, issues)
	if taskReady != nil {
		for _, issue := range issues {
			if len(facts.Held[issue.Key]) != 0 && taskReady(issue) {
				delete(facts.Held, issue.Key)
			}
		}
	}
	facts.ChildWaits = record.ChildWaitsOf(facts)
	facts.Waits = startedWaits(rows, issues, started, facts)
	line, held := record.Waiting(issues, slots, facts)
	rows, err = loadMissing(ctx, tx, store, project, Judged(issues, record.WaitingIssues(line)), rows)
	if err != nil {
		return rows, facts, nil, nil, err
	}
	facts.RankState, err = store.RankState(ctx, tx, project)
	if err != nil {
		return rows, facts, nil, nil, err
	}
	facts.RankCurrent, facts.RankFallback, facts.RankRefresh, facts.RankRanked, facts.RankReason = false, false, false, 0, ""
	decision, unread := facts.RankState.Decision, facts.RankState.Unread
	switch {
	case decision != nil && decision.Project == project && decision.Committed != nil && unread == nil:
		waiting := SlotWaiters(line, ShownBlocked(rows, issues, slots, line, facts))
		line = decision.OrderLine(line, waiting, slots)
		facts.RankCurrent, facts.RankRanked = true, len(line)
		return rows, facts, line, held, nil
	case unread != nil && unread.Reason == record.RankReasonNoRoute:
		facts.RankReason = unread.Reason
		line, facts.RankFallback = record.LineBeforeRank(issues, line, facts), true
		return rows, facts, line, held, nil
	case decision == nil:
		facts.RankReason = record.RankReasonNoDecision
	case decision.Project != project:
		facts.RankReason = record.RankReasonLineChanged
	}
	if facts.RankReason != "" {
		if unread != nil {
			facts.RankReason = unread.Reason
		}
		return rows, facts, line, held, nil
	}
	ordered, ranked, ok := record.RankLine(line, *decision)
	switch {
	case unread != nil:
		facts.RankReason = unread.Reason
	case !ok || ranked < len(line):
		facts.RankReason = record.RankReasonLineChanged
	case decision.Expired(facts.Now):
		facts.RankReason = record.RankReasonExpired
	default:
		facts.RankCurrent = true
		facts.RankRefresh = !decision.CoversHolders(slots) || !decision.CoversReturned(ordered) ||
			!decision.CoversWaiting(SlotWaiters(line, Blocked(rows, issues, line, facts)))
	}
	if ok {
		line, facts.RankRanked = ordered, ranked
	}
	return rows, facts, line, held, nil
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
