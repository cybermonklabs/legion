// Package activityopen answers GET /api/v2/activity with by=issue and state=open: every open issue
// of the scope, each in the first group it fits with its state in a few words, and the issues that
// changed to done in the window.
//
// The groups, in order: late (its due date passed), waits for a person (an open ask whose turn is
// a person's), blocked by other work (a blocker that is not done, also outside the scope), moving
// now (a record on it, on a pull request credited to it, or of the agent session that holds its
// claim, within activity.MovingWithin of the cut, unless it is close to done), close to done (every
// child issue done, or in testing, review or retro), standing still (in progress or claimed), and
// not started (every other open issue). The cut is the earlier of the window's end and the
// request's clock. Every figure comes from Dispatch's own PostgreSQL.
package activityopen

import (
	"context"
	"fmt"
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
// reads the scope again with the viewer's access before it answers, and answers
// activity.ErrOutOfReach when the viewer lost the project during the read.
func Read(ctx context.Context, read activity.Read) (activity.Page[activity.IssueRow], error) {
	cut := read.Request.Window.To
	if read.Now.Before(cut) {
		cut = read.Now
	}
	facts := &pageFacts{}
	found := reads{finished: map[string]time.Time{}}
	if len(read.Scope.Issues) > 0 {
		var err error
		if found, err = readAll(ctx, read, cut, facts); err != nil {
			return activity.Page[activity.IssueRow]{}, err
		}
	}
	if _, err := read.Recheck(ctx); err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	board := build(found, read.Scope.Selector.Root, cut, facts)
	total, unknown := facts.total(len(board.rows))
	return activity.Page[activity.IssueRow]{
		Items:        page(board.rows, read.Request.Limit, read.Request.Offset),
		Total:        total,
		TotalUnknown: unknown,
		Limit:        read.Request.Limit,
		Offset:       read.Request.Offset,
		Window:       read.Request.Window,
		Telemetry:    activity.Telemetry{State: activity.TelemetryConfigured},
		Open: &activity.OpenPage{
			AsOf:       cut,
			Root:       board.root,
			Below:      board.below,
			Counts:     board.counts,
			NotStarted: board.notStarted,
			Notes:      facts.notes(),
		},
	}, nil
}

// reads is every read of the scope at the cut.
type reads struct {
	issues   []issueRow
	pulls    PullReads
	blockers map[string][]activity.OpenBlocker
	asks     map[string][]askRow
	finished map[string]time.Time
	agents   int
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
	if found.blockers, err = readBlockers(ctx, read, cut); err != nil {
		return reads{}, err
	}
	if found.asks, err = readAsks(ctx, read, cut); err != nil {
		return reads{}, err
	}
	if found.finished, err = readFinished(ctx, read, cut); err != nil {
		return reads{}, err
	}
	if found.agents, err = readAgentsAtWork(ctx, read, cut); err != nil {
		return reads{}, err
	}
	return found, nil
}

// board is the page the reads make: its rows in the page's order and its figures.
type board struct {
	rows       []activity.IssueRow
	root       *activity.OpenRoot
	below      activity.OpenProgress
	counts     activity.OpenCounts
	notStarted []activity.OpenStatusCount
}

// placed is one row with the key it is ordered by: its group's place in the page, a class within
// the group, a value within the class, and its key.
type placed struct {
	row   activity.IssueRow
	group int
	class int
	value int64
}

// children counts the child issues of an issue and those of them that are done.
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
	var rows []placed
	for _, row := range found.issues {
		if !row.recorded {
			continue
		}
		if row.done() {
			at, done := found.finished[row.key]
			if !done {
				continue
			}
			if row.key != root {
				built.counts.Finished++
			}
			rows = append(rows, finishedRow(row, at))
			continue
		}
		place := placer{row: row, cut: cut, kids: kids[row.key], asks: found.asks[row.key],
			blockers: found.blockers[row.key], pulls: found.pulls.Open[row.key], pullMove: found.pulls.Moves[row.key]}
		held := place.place()
		rows = append(rows, held)
		built.counts.Open++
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
	built.counts.AgentsAtWork = found.agents
	for _, status := range model.IssueStatuses {
		if statuses[status] > 0 {
			built.notStarted = append(built.notStarted, activity.OpenStatusCount{Status: status, Count: statuses[status]})
			delete(statuses, status)
		}
	}
	for _, status := range sortedKeys(statuses) {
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

func sortedKeys(values map[string]int) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// placer places one open issue: the first group it fits, its words and its place in the group.
type placer struct {
	row      issueRow
	cut      time.Time
	kids     children
	asks     []askRow
	blockers []activity.OpenBlocker
	pulls    []pullHold
	pullMove Move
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
	agentAt := p.agentAt()
	moving := !isClose && (dated && p.cut.Sub(move.At) < activity.MovingWithin ||
		agentAt != nil && p.cut.Sub(*agentAt) < activity.MovingWithin)
	switch {
	case dueKnown && !p.cut.Before(due):
		open.Group, open.Tone = activity.GroupLate, activity.ToneBad
		open.Words = "late " + duration(p.cut.Sub(due)) + " · due " + day(due.AddDate(0, 0, -1))
		held.value = due.UnixNano()
	case len(p.asks) > 0:
		oldest := p.asks[0]
		open.Group, open.Tone = activity.GroupPerson, activity.ToneBad
		open.Words = count(len(p.asks), "question", "questions") + " for " + person(oldest.person) + " · " +
			duration(p.cut.Sub(oldest.at))
		held.value = oldest.at.UnixNano()
	case len(p.blockers) > 0:
		first := p.blockers[0]
		open.Group, open.Tone = activity.GroupBlocked, activity.TonePlain
		open.Words = "waits for " + first.Key + " (" + statusWords(first.Status) + ")"
		if len(p.blockers) > 1 {
			open.Words += fmt.Sprintf(" +%d", len(p.blockers)-1)
		}
		held.class = -len(p.blockers)
	case moving:
		what, at := move.What, move.At
		if agentAt != nil && (!dated || agentAt.After(move.At)) {
			what, at = agentWords, *agentAt
		}
		open.Group, open.Tone = activity.GroupMoving, activity.ToneWork
		open.Words = what + " " + duration(p.cut.Sub(at)) + " ago"
		if pull != "" {
			open.Words += " · " + pull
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

// agentAt is the newest Dispatch record of the agent session that holds the issue's claim, or nil
// where no session holds it or the session wrote no record the viewer may read.
func (p placer) agentAt() *time.Time {
	if !p.row.claimedBySession() {
		return nil
	}
	return p.row.holderAt
}

// dueEnd is the end of the issue's due date, the moment it is late, and whether it has one.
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

// closeClass is where a close-to-done issue stands among them, closest first: every child issue
// done and in testing or review, every child issue done, in testing, then in review or retro. It
// reports false for an issue that is not close to done.
func (p placer) closeClass(allKids bool) (int, bool) {
	review := p.row.status == "testing" || p.row.status == "needs_review"
	switch {
	case allKids && review:
		return 0, true
	case allKids:
		return 1, true
	case p.row.status == "testing":
		return 2, true
	case p.row.status == "needs_review" || p.row.status == "retro":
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
	case p.row.status == "retro":
		return "in retro"
	}
	return done + " child issues done"
}

// quiet is how long no record moved the issue, where that is at least activity.QuietAfter.
func (p placer) quiet(move Move, dated bool) string {
	if !dated || p.cut.Sub(move.At) < activity.QuietAfter {
		return ""
	}
	return " · quiet " + duration(p.cut.Sub(move.At))
}

// pullWords is what the open pull requests of the issue wait for, in a few words, and whether that
// is a failed check: the oldest failed check and how many more, else the oldest change request,
// else the oldest approval that waits on a merge, else the oldest merge queue, each with how long
// it has held.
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

// duration is a span in the page's words: minutes under an hour, at least one; hours under two
// days; days after that.
func duration(span time.Duration) string {
	switch {
	case span < time.Hour:
		return fmt.Sprintf("%d min", max(1, int((span+30*time.Second)/time.Minute)))
	case span < 48*time.Hour:
		return fmt.Sprintf("%d h", int((span+30*time.Minute)/time.Hour))
	}
	return fmt.Sprintf("%d d", int((span+12*time.Hour)/(24*time.Hour)))
}

// day is a date in the page's words, such as "30 Dec".
func day(at time.Time) string {
	return at.UTC().Format("2 Jan")
}

// person is who an ask waits for, in the page's words: a login, or an address without its domain.
func person(who string) string {
	if at := strings.IndexByte(who, '@'); at > 0 {
		return who[:at]
	}
	return who
}

func statusWords(status string) string {
	return strings.ReplaceAll(status, "_", " ")
}

// count is a number with the noun that suits it.
func count(number int, one, many string) string {
	if number == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", number, many)
}

// pageFacts collects what the reads found about the whole page: the notes a reader shows beside
// the figures, and whether the rows may be incomplete, which makes the total unknown.
type pageFacts struct {
	lines      []string
	incomplete *activity.Unknown
}

// note adds a fact about the whole page, once.
func (f *pageFacts) note(line string) {
	if !slices.Contains(f.lines, line) {
		f.lines = append(f.lines, line)
	}
}

// mayMiss records that an issue may be missing from the page, with the reason a reader sees. The
// first cause stands; each cause is also a note.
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

// total is the number of rows, or null beside the reason when an issue may be missing.
func (f *pageFacts) total(rows int) (*int, *activity.Unknown) {
	if f.incomplete != nil {
		return nil, f.incomplete
	}
	return &rows, nil
}

// page takes the requested page of the ordered rows. An offset past the end answers no row, not
// the last page.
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
