// Package activityopen answers GET /api/v2/activity with by=issue and state=open: every open issue
// of the scope, each in the first group it fits with its state in a few words, and the issues that
// changed to done in the window.
//
// The groups, in order: late (its due date passed), waits for a person (an open ask whose turn is
// a person's), blocked by other work (a blocker that is not done, also outside the scope), moving
// now (an agent session that holds its claim or one of its roles wrote a record within
// activity.MovingWithin of the cut, or, unless it is close to done, a record on it or on a pull
// request credited to it did), close to done (every child issue done, or in testing or review),
// standing still (in progress or claimed), and not started (every other open issue). The cut is the
// earlier of the window's end and the request's clock. Every figure comes from Dispatch's own
// PostgreSQL.
package activityopen

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Move is one record that moved an item: when it happened and what it was, in a few words.
type Move struct {
	At   time.Time
	What string
}

// Read answers the open-issues page of one request. It selects nothing outside read.Scope.Issues,
// reads the scope again with the viewer's access before it answers, answers only what that scope
// still lets the viewer read, and answers activity.ErrOutOfReach when the viewer lost the project
// during the read.
func Read(ctx context.Context, read activity.Read) (activity.Page[activity.IssueRow], error) {
	cut := read.Request.Window.To
	if read.Now.Before(cut) {
		cut = read.Now
	}
	facts := &pageFacts{}
	var found reads
	if len(read.Scope.Issues) > 0 {
		var err error
		if found, err = readAll(ctx, read, cut, facts); err != nil {
			return activity.Page[activity.IssueRow]{}, err
		}
	}
	rechecked, err := read.Recheck(ctx)
	if err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	found = found.within(rechecked)
	board := build(found, read.Scope.Selector.Root, cut, facts)
	total, unknown := facts.total(len(board.rows))
	open := &activity.OpenPage{
		AsOf:       cut,
		Root:       board.root,
		Below:      board.below,
		Counts:     board.counts,
		NotStarted: board.notStarted,
		Notes:      facts.notes(),
	}
	if open.Digest, err = digest(board.rows, total, unknown, open); err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	return activity.Page[activity.IssueRow]{
		Items:        page(board.rows, read.Request.Limit, read.Request.Offset),
		Total:        total,
		TotalUnknown: unknown,
		Limit:        read.Request.Limit,
		Offset:       read.Request.Offset,
		Window:       read.Request.Window,
		Telemetry:    activity.Telemetry{State: activity.TelemetryConfigured},
		Open:         open,
	}, nil
}

func digest(rows []activity.IssueRow, total *int, unknown *activity.Unknown, open *activity.OpenPage) (string, error) {
	held := *open
	held.AsOf = time.Time{}
	whole, err := json.Marshal(struct {
		Rows    []activity.IssueRow
		Total   *int
		Unknown *activity.Unknown
		Open    *activity.OpenPage
	}{rows, total, unknown, &held})
	if err != nil {
		return "", fmt.Errorf("digest the open-issues page: %w", err)
	}
	sum := sha256.Sum256(whole)
	return hex.EncodeToString(sum[:16]), nil
}

type reads struct {
	issues     []issueRow
	pulls      PullReads
	blockers   map[string][]activity.OpenBlocker
	outOfReach map[string]int
	projects   map[string]string
	asks       map[string][]askRow
	finished   map[string]time.Time
}

func readAll(ctx context.Context, read activity.Read, cut time.Time, facts *pageFacts) (reads, error) {
	var found reads
	var err error
	if found.pulls, err = readPulls(ctx, read, cut, facts); err != nil {
		return reads{}, err
	}
	if found.issues, err = readIssueRows(ctx, read, cut); err != nil {
		return reads{}, err
	}
	if found.blockers, found.projects, err = readBlockers(ctx, read, cut); err != nil {
		return reads{}, err
	}
	if found.asks, err = readAsks(ctx, read, cut); err != nil {
		return reads{}, err
	}
	if found.finished, err = readFinished(ctx, read, cut); err != nil {
		return reads{}, err
	}
	return found, nil
}

func (found reads) within(scope activity.Scope) reads {
	named := make(map[string]bool, len(scope.Issues))
	for _, key := range scope.Issues {
		named[key] = true
	}
	kept := make([]issueRow, 0, len(found.issues))
	for _, row := range found.issues {
		if named[row.key] {
			kept = append(kept, row.readBy(scope.Viewer))
		}
	}
	found.issues = kept
	readable := make(map[string][]activity.OpenBlocker, len(found.blockers))
	outOfReach := map[string]int{}
	for issue, blockers := range found.blockers {
		kept := slices.DeleteFunc(slices.Clone(blockers), func(blocker activity.OpenBlocker) bool {
			return !scope.Viewer.Reads(found.projects[blocker.Key])
		})
		if len(kept) > 0 {
			readable[issue] = kept
		}
		if out := len(blockers) - len(kept); out > 0 {
			outOfReach[issue] = out
		}
	}
	found.blockers = readable
	found.outOfReach = outOfReach
	return found
}

type board struct {
	rows       []activity.IssueRow
	root       *activity.OpenRoot
	below      activity.OpenProgress
	counts     activity.OpenCounts
	notStarted []activity.OpenStatusCount
}

type placed struct {
	row   activity.IssueRow
	group int
	class int
	value int64
}

type children struct{ done, total int }

func build(found reads, root string, cut time.Time, facts *pageFacts) board {
	built := board{notStarted: []activity.OpenStatusCount{}}
	kids := map[string]children{}
	unrecorded := 0
	for _, row := range found.issues {
		switch {
		case !row.recorded && row.presentAt != nil && row.presentAt.After(cut):
			continue
		case !row.recorded:
			unrecorded++
			continue
		}
		if row.key == root {
			built.root = &activity.OpenRoot{Key: row.key, Title: row.title}
		} else {
			built.below.Total++
			if row.done() {
				built.below.Done++
			}
		}
		if row.parent != nil {
			held := kids[*row.parent]
			held.total++
			if row.done() {
				held.done++
			}
			kids[*row.parent] = held
		}
	}
	if unrecorded > 0 {
		facts.mayMiss(activity.ReasonNotRecorded, count(unrecorded, "issue", "issues")+" with no Dispatch record")
	}
	statuses := map[string]int{}
	atWork := map[string]bool{}
	var rows []placed
	for _, row := range found.issues {
		if !row.recorded {
			continue
		}
		if row.done() {
			at, done := found.finished[row.key]
			if !done || row.key == root {
				continue
			}
			built.counts.Finished++
			rows = append(rows, finishedRow(row, at))
			continue
		}
		place := placer{row: row, cut: cut, kids: kids[row.key], asks: found.asks[row.key],
			blockers: found.blockers[row.key], outOfReach: found.outOfReach[row.key],
			pulls: found.pulls.Open[row.key], pullMove: found.pulls.Moves[row.key]}
		held := place.place()
		rows = append(rows, held)
		built.counts.Open++
		if row.agentNow(cut) && row.holderID != nil {
			atWork[*row.holderID] = true
		}
		for _, session := range row.workers {
			atWork[session] = true
		}
		if row.due != nil {
			built.counts.Dated++
		}
		built.counts.Questions += len(place.asks)
		switch held.row.Open.Group {
		case activity.GroupLate:
			built.counts.Late++
		case activity.GroupPerson:
			built.counts.Person++
		case activity.GroupBlocked:
			built.counts.Blocked++
		case activity.GroupMoving:
			built.counts.Moving++
		case activity.GroupClose:
			built.counts.Close++
		case activity.GroupStill:
			built.counts.Still++
		case activity.GroupNotStarted:
			built.counts.NotStarted++
			statuses[row.status]++
		}
	}
	built.counts.Earlier = built.below.Done - built.counts.Finished
	built.counts.AgentsAtWork = len(atWork)
	for _, status := range model.IssueStatuses {
		if statuses[status] > 0 {
			built.notStarted = append(built.notStarted, activity.OpenStatusCount{Status: status, Count: statuses[status]})
			delete(statuses, status)
		}
	}
	for _, status := range slices.Sorted(maps.Keys(statuses)) {
		built.notStarted = append(built.notStarted, activity.OpenStatusCount{Status: status, Count: statuses[status]})
	}
	sort.SliceStable(rows, func(a, b int) bool {
		first, second := rows[a], rows[b]
		switch {
		case first.group != second.group:
			return first.group < second.group
		case first.class != second.class:
			return first.class < second.class
		case first.value != second.value:
			return first.value < second.value
		}
		return first.row.Key < second.row.Key
	})
	built.rows = make([]activity.IssueRow, 0, len(rows))
	for _, held := range rows {
		built.rows = append(built.rows, held.row)
	}
	return built
}

type placer struct {
	row        issueRow
	cut        time.Time
	kids       children
	asks       []askRow
	blockers   []activity.OpenBlocker
	outOfReach int
	pulls      []pullHold
	pullMove   Move
}

func (p placer) place() placed {
	move, dated := p.row.move(p.pullMove)
	open := &activity.OpenRow{Questions: []string{}, Blockers: []activity.OpenBlocker{}, Due: p.row.due}
	if dated {
		open.MovedAt = new(move.At)
	}
	for _, ask := range p.asks {
		open.Questions = append(open.Questions, ask.question)
	}
	if p.blockers != nil {
		open.Blockers = p.blockers
	}
	held := placed{row: activity.IssueRow{Key: p.row.key, Title: p.row.title, State: p.row.status,
		Parent: p.row.parent, Open: open}}
	pull, bad := p.pullWords()
	due, dueKnown := p.dueEnd()
	allKids := p.kids.total > 0 && p.kids.done == p.kids.total
	closeClass, isClose := p.closeClass(allKids)
	agentAt := p.row.holderAt
	agentNow := p.row.agentNow(p.cut)
	working := agentNow || len(p.row.roles) > 0
	moving := working || !isClose && dated && p.cut.Sub(move.At) < activity.MovingWithin
	switch {
	case dueKnown && !p.cut.Before(due):
		open.Group, open.Tone = activity.GroupLate, activity.ToneBad
		open.Words = "late " + duration(p.cut.Sub(due)) + " · due " + day(due.AddDate(0, 0, -1))
		held.value = due.UnixNano()
	case len(p.asks) > 0:
		oldest := p.asks[0]
		open.Group, open.Tone = activity.GroupPerson, activity.ToneBad
		open.Words = count(len(p.asks), "question", "questions")
		if oldest.person != nil {
			open.Words += " for " + person(*oldest.person)
		}
		open.Words += " · " + duration(p.cut.Sub(oldest.at))
		held.value = oldest.at.UnixNano()
	case len(p.blockers)+p.outOfReach > 0:
		held.class = -(len(p.blockers) + p.outOfReach)
		open.Group, open.Tone = activity.GroupBlocked, activity.TonePlain
		if len(p.blockers) == 0 {
			open.Words = "waits for " + count(p.outOfReach, "issue", "issues")
			break
		}
		first := p.blockers[0]
		open.Words = "waits for " + first.Key + " (" + statusWords(first.Status) + ")"
		if more := len(p.blockers) + p.outOfReach - 1; more > 0 {
			open.Words += fmt.Sprintf(" +%d", more)
		}
	case moving:
		what, at := move.What, move.At
		if agentNow && (!dated || agentAt.After(move.At)) {
			what, at = agentWords, *agentAt
		}
		open.Group, open.Tone = activity.GroupMoving, activity.ToneWork
		open.Words = what + " " + duration(p.cut.Sub(at)) + " ago"
		if len(p.row.roles) > 0 {
			open.Words = strings.Join(p.row.roles[:min(2, len(p.row.roles))], ", ")
			if p.row.workedAt.After(at) {
				at = p.row.workedAt
			}
		}
		switch {
		case pull != "":
			open.Words += " · " + pull
		case !working:
			open.Words += " · no agent"
		}
		held.value = -at.UnixNano()
	case isClose:
		open.Group, open.Tone = activity.GroupClose, activity.TonePlain
		open.Words = p.closeWords(allKids)
		switch {
		case pull != "":
			open.Words = pull
		case len(p.pulls) > 0:
			open.Words += " · " + count(len(p.pulls), "PR", "PRs")
		}
		open.Words += p.quiet(move, dated)
		held.class = closeClass
		held.value = -unixOrZero(move, dated)
	case p.row.status == "in_progress" || p.row.claimed():
		open.Group, open.Tone = activity.GroupStill, activity.ToneStill
		switch {
		case pull != "":
			open.Words = pull
		case agentAt != nil && p.cut.Sub(*agentAt) >= activity.StoppedAfter:
			open.Words = "agent stopped · " + duration(p.cut.Sub(*agentAt))
		default:
			open.Words = "still"
			if dated {
				open.Words += " " + duration(p.cut.Sub(move.At))
			}
			if !p.row.claimed() {
				open.Words += " · no one on it"
			}
		}
		held.value = unixOrZero(move, dated)
	default:
		open.Group, open.Tone = activity.GroupNotStarted, activity.TonePlain
		open.Words = statusWords(p.row.status) + p.quiet(move, dated)
		held.value = -unixOrZero(move, dated)
	}
	if bad && strings.HasPrefix(open.Words, pull) {
		open.Tone = activity.ToneBad
	}
	if dueKnown && open.Group != activity.GroupLate {
		open.Words += " · due " + day(due.AddDate(0, 0, -1))
	}
	held.group = slices.Index(activity.Groups, open.Group)
	return held
}

func (p placer) dueEnd() (time.Time, bool) {
	if p.row.due == nil {
		return time.Time{}, false
	}
	date, err := time.Parse(time.DateOnly, *p.row.due)
	if err != nil {
		return time.Time{}, false
	}
	return date.AddDate(0, 0, 1), true
}

func (p placer) closeClass(allKids bool) (int, bool) {
	review := p.row.status == "testing" || p.row.status == "needs_review"
	switch {
	case allKids && review:
		return 0, true
	case allKids:
		return 1, true
	case p.row.status == "testing":
		return 2, true
	case p.row.status == "needs_review":
		return 3, true
	}
	return 0, false
}

func (p placer) closeWords(allKids bool) string {
	done := fmt.Sprintf("%d/%d", p.kids.total, p.kids.total)
	switch {
	case p.row.status == "testing":
		return "in testing"
	case p.row.status == "needs_review" && allKids:
		return "waits for review · " + done + " done"
	case p.row.status == "needs_review":
		return "waits for review"
	}
	return done + " child issues done"
}

func (p placer) quiet(move Move, dated bool) string {
	if !dated || p.cut.Sub(move.At) < activity.QuietAfter {
		return ""
	}
	return " · quiet " + duration(p.cut.Sub(move.At))
}

func (p placer) pullWords() (string, bool) {
	for _, kind := range []string{holdCheck, holdChanges, holdMerge, holdQueue} {
		var held []pullHold
		for _, pull := range p.pulls {
			if pull.Hold.Kind == kind {
				held = append(held, pull)
			}
		}
		if len(held) == 0 {
			continue
		}
		oldest := held[0]
		var words string
		switch kind {
		case holdCheck:
			words = fmt.Sprintf("check failed on #%d", oldest.Number)
			if len(held) > 1 {
				words += fmt.Sprintf(" +%d", len(held)-1)
			}
		case holdChanges:
			words = fmt.Sprintf("changes requested on #%d", oldest.Number)
		case holdMerge:
			words = "approved, not merged"
		case holdQueue:
			words = fmt.Sprintf("#%d in merge queue", oldest.Number)
		}
		if at := oldest.Hold.At; at != nil && !at.After(p.cut) {
			words += " · " + duration(p.cut.Sub(*at))
		}
		return words, kind == holdCheck
	}
	return "", false
}

func finishedRow(row issueRow, at time.Time) placed {
	return placed{
		row: activity.IssueRow{Key: row.key, Title: row.title, State: row.status, Parent: row.parent,
			Open: &activity.OpenRow{Group: activity.GroupFinished, Tone: activity.TonePlain,
				Words: "done " + day(at) + " " + at.Format("15:04"), Due: row.due, ClosedAt: new(at),
				Questions: []string{}, Blockers: []activity.OpenBlocker{}}},
		group: slices.Index(activity.Groups, activity.GroupFinished),
		value: -at.UnixNano(),
	}
}

func unixOrZero(move Move, dated bool) int64 {
	if !dated {
		return 0
	}
	return move.At.UnixNano()
}

func duration(span time.Duration) string {
	switch {
	case span < time.Hour:
		return fmt.Sprintf("%d min", max(1, int((span+30*time.Second)/time.Minute)))
	case span < 48*time.Hour:
		return fmt.Sprintf("%d h", int((span+30*time.Minute)/time.Hour))
	}
	return fmt.Sprintf("%d d", int((span+12*time.Hour)/(24*time.Hour)))
}

func day(at time.Time) string {
	return at.UTC().Format("2 Jan")
}

func person(who string) string {
	if at := strings.IndexByte(who, '@'); at > 0 {
		return who[:at]
	}
	return who
}

func statusWords(status string) string {
	return strings.ReplaceAll(status, "_", " ")
}

func count(number int, one, many string) string {
	if number == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", number, many)
}

type pageFacts struct {
	lines      []string
	incomplete *activity.Unknown
}

func (f *pageFacts) note(line string) {
	if !slices.Contains(f.lines, line) {
		f.lines = append(f.lines, line)
	}
}

func (f *pageFacts) mayMiss(reason, detail string) {
	f.note(detail)
	if f.incomplete == nil {
		f.incomplete = activity.NewUnknown(reason, detail)
	}
}

func (f *pageFacts) notes() []string {
	if f.lines == nil {
		return []string{}
	}
	return f.lines
}

func (f *pageFacts) total(rows int) (*int, *activity.Unknown) {
	if f.incomplete != nil {
		return nil, f.incomplete
	}
	return &rows, nil
}

func page(rows []activity.IssueRow, limit, offset int) []activity.IssueRow {
	if offset >= len(rows) {
		return []activity.IssueRow{}
	}
	rows = rows[offset:]
	if limit > 0 && limit < len(rows) {
		rows = rows[:limit]
	}
	return rows
}
