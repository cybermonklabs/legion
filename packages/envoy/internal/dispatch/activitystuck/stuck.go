// Package activitystuck answers GET /api/v2/activity with by=issue and state=stuck: the issues of
// the scope that are stuck, and the stuck open pull requests credited to them.
//
// An open issue or pull request is stuck when no record moved it for activity.StuckInactivity
// before the cut, the earlier of the window's end and the request's clock. The records that count
// as movement are the ones MovementIssues and MovementPulls name in words, and the answer states
// that rule beside its rows. Every figure comes from Dispatch's own PostgreSQL; a figure no record
// gives is null beside an activity.Unknown that says why, never 0.
package activitystuck

import (
	"context"
	"sort"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// MovementIssues says which records move an issue, in the words the answer states.
const MovementIssues = "a Dispatch status change, comment, document, document review, claim, " +
	"release or ask step on the issue; or a new head commit, review or check on a pull request " +
	"credited to it"

// MovementPulls says which records move a pull request, in the words the answer states.
const MovementPulls = "a new head commit, review or check on the pull request, each at its own " +
	"recorded time; with none of those recorded, GitHub's time of the newest saved record of the " +
	"pull request"

// Read answers the stuck list of one request. It selects nothing outside read.Scope.Issues, reads
// the scope again with the viewer's access before it answers, and answers activity.ErrOutOfReach
// when the viewer lost the project during the read.
func Read(ctx context.Context, read activity.Read) (activity.Page[activity.IssueRow], error) {
	cut := read.Request.Window.To
	if read.Now.Before(cut) {
		cut = read.Now
	}
	facts := &pageFacts{}
	pulls, err := readPulls(ctx, read, cut, facts)
	if err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	issues, err := readIssues(ctx, read, cut, pulls.Moves, facts)
	if err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	counts, err := readCounts(ctx, read, cut)
	if err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	if _, err := read.Recheck(ctx); err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	rows, lines := join(issues, pulls.Lines)
	total, unknown := facts.total(len(rows))
	return activity.Page[activity.IssueRow]{
		Items:        page(rows, read.Request.Limit, read.Request.Offset),
		Total:        total,
		TotalUnknown: unknown,
		Limit:        read.Request.Limit,
		Offset:       read.Request.Offset,
		Window:       read.Request.Window,
		Telemetry:    activity.Telemetry{State: activity.TelemetryConfigured},
		Stuck: &activity.StuckPage{
			AsOf:         cut,
			InactivityMs: activity.StuckInactivity.Milliseconds(),
			Movement:     activity.StuckMovement{Issues: MovementIssues, Pulls: MovementPulls},
			Lines:        lines,
			Notes:        facts.notes(),
			Counts:       counts,
		},
	}, nil
}

// issueFacts is one issue of the scope as the issue half read it: the row's own members, and its
// line when the issue itself is stuck.
type issueFacts struct {
	Key    string
	Title  string
	State  string
	Parent *string
	Line   *activity.StuckLine
}

// Move is one record that moved an item: when it happened, the words that name the record, and
// the facts the records lack that can make At too early, or nil where they lack none. A Move with
// a zero At carries a reason alone: no record of its kind is dated.
type Move struct {
	At     time.Time
	By     string
	Reason *string
}

// PullReads is what the pull request half answers: the stuck line of each open pull request, by
// the key of the issue it is credited to, and the newest record that moved a pull request
// credited to each issue, which moves that issue too. Moves covers every credited pull request,
// a merged or closed one included, and Lines only the open ones that are stuck.
type PullReads struct {
	Lines map[string][]activity.StuckPull
	Moves map[string]Move
}

// pageFacts collects what the two halves found about the whole list: the notes a reader shows
// beside the count, and whether the rows may be incomplete, which makes the total unknown.
type pageFacts struct {
	lines      []string
	incomplete *activity.Unknown
}

// note adds a fact about the whole list, once.
func (f *pageFacts) note(line string) {
	for _, held := range f.lines {
		if held == line {
			return
		}
	}
	f.lines = append(f.lines, line)
}

// mayMiss records that a stuck item may be missing from the list, with the reason a reader sees
// beside the count. The first cause stands; each cause is also a note.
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

// total is the number of rows, or null beside the reason when a stuck item may be missing.
func (f *pageFacts) total(rows int) (*int, *activity.Unknown) {
	if f.incomplete != nil {
		return nil, f.incomplete
	}
	return &rows, nil
}

// rank orders the kinds of wait: work that waits on a reader or on nobody sinks below work that
// waits on a record, as the list's order states.
func rank(wait activity.StuckWait) int {
	switch wait.Kind {
	case activity.WaitReview:
		return 1
	case activity.WaitUnclaimed, activity.WaitNone:
		return 2
	default:
		return 0
	}
}

// at is the time a line is ordered by: the start of its wait, else its last movement.
func at(line activity.StuckLine) time.Time {
	if line.WaitsOn.Since != nil {
		return *line.WaitsOn.Since
	}
	return line.LastMovedAt
}

// place is where a row stands in the list: the oldest, most pressing of its lines decides.
type place struct {
	rank int
	at   time.Time
	key  string
}

func (p place) before(other place) bool {
	switch {
	case p.rank != other.rank:
		return p.rank < other.rank
	case !p.at.Equal(other.at):
		return p.at.Before(other.at)
	default:
		return p.key < other.key
	}
}

// join builds one row for each issue that is stuck itself or has a stuck pull request credited to
// it, in the list's order, and counts the lines of the whole list.
func join(issues []issueFacts, pulls map[string][]activity.StuckPull) ([]activity.IssueRow, int) {
	type placed struct {
		row   activity.IssueRow
		place place
	}
	rows := make([]placed, 0, len(issues))
	lines := 0
	for _, issue := range issues {
		credited := pulls[issue.Key]
		if issue.Line == nil && len(credited) == 0 {
			continue
		}
		if credited == nil {
			credited = []activity.StuckPull{}
		}
		where := place{rank: 3, key: issue.Key}
		if issue.Line != nil {
			lines++
			where = place{rank: rank(issue.Line.WaitsOn), at: at(*issue.Line), key: issue.Key}
		}
		for _, pull := range credited {
			lines++
			stands := place{rank: rank(pull.Line.WaitsOn), at: at(pull.Line), key: issue.Key}
			if stands.before(where) {
				where = stands
			}
		}
		rows = append(rows, placed{
			row: activity.IssueRow{
				Key:    issue.Key,
				Title:  issue.Title,
				State:  issue.State,
				Parent: issue.Parent,
				Stuck:  &activity.StuckRow{Line: issue.Line, Pulls: credited},
			},
			place: where,
		})
	}
	sort.SliceStable(rows, func(a, b int) bool { return rows[a].place.before(rows[b].place) })
	ordered := make([]activity.IssueRow, 0, len(rows))
	for _, row := range rows {
		ordered = append(ordered, row.row)
	}
	return ordered, lines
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
