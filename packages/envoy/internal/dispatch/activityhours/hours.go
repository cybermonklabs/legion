// Package activityhours answers GET /api/v2/activity with by=issue and view=hours: for each issue
// of the scope, the agents at once in each whole UTC hour of the window, their peak, the agent
// hours, the agents at work now by role, and the events the chart's strip draws; and the same agent
// figures for the whole scope, each session counted once.
//
// The agent figures come from the store's hour rows of span sessions (activity.HoursStore), read
// for the whole project 24 hours at a time, the newest first, with the scope checked again between
// reads. A part whose answer passes the store's limit on result rows (activity.ErrHoursTooLarge) is
// read again in halves, down to one hour, the later half first, with at most 48 reads in all; an
// hour the store does not give is null in every agents list and listed in missing_hours, and the
// other figures count the hours the store gave. Any other refusal, such as the limit on bytes read
// or a store that lacks the view, makes each agent figure null beside store_refused and lists every
// hour of the chart in missing_hours. While an hour is missing, or while no agent figure is known,
// the total of the rows is null beside total_unknown when the scope holds a done issue that is not
// listed: its agent data may lie only in a missing hour. The store gives only the issues that had agents, and the reader keeps
// those of the scope, counting each part as it comes.
//
// A session counts on an issue through a span tie of the store, or through a claim of the issue
// that the session held in Dispatch (issue.claimed up to the issue's next claim change). The reader
// reads the claims of the scope's issues whose period touches the chart, as they stood at the cut,
// and passes each part the claims that touch it (activity.HoursStore); the store ties each claiming
// session's hour rows inside the claim and says which part of the hour each tie covers. A part
// with more than activity.MaxClaimsPerRead claims is read again in halves before any store read, as
// a part the store refuses for its size, and never with a part of its claims; one hour with more is
// missing. A claim ties a session that the store's visibility lookup lists, and never its subagents:
// the store holds no link from a subagent to its root session.
//
// A private project's chart reads nothing there: the store gives the hours of public projects
// alone, so each agent figure is null beside the reason private_project. Each (session, hour)
// counts once in an issue and once in the scope: each state's time of the hour counts in
// proportion to the part of the hour that the union of the session's ties and claims covers there,
// the whole hour for a span tie. The agents at work at once in an hour are the work time of the
// hour (activity.GroupWork) divided by the hour; the waiting and unknown parts (activity.GroupWaiting,
// activity.GroupUnknown) are divided the same way and never count as work, and a session whose time
// in the last hours is all waiting or of unknown state is not at work now. The hour that holds the
// request's clock is divided by its part before that clock. An issue with no hour row has each agent
// figure null beside the reason no_agent_data, never 0, or hours_missing while hours are missing.
// The issues, their states and the marks come from Dispatch's own PostgreSQL.
package activityhours

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

const hour = time.Hour

const hoursPerRead = 24

const maxReads = 48

// Reader is the reader of view=hours over store. A nil store is a deployment with no telemetry
// reader: every agent figure is then null beside the reason not_configured.
func Reader(store activity.HoursStore) activity.IssueReader {
	return func(ctx context.Context, read activity.Read) (activity.Page[activity.IssueRow], error) {
		return readHours(ctx, read, store)
	}
}

type chart struct {
	first   time.Time
	count   int
	cut     time.Time
	now     time.Time
	missing map[int]bool
}

func chartOf(read activity.Read) chart {
	cut := read.Request.Window.To
	if read.Now.Before(cut) {
		cut = read.Now
	}
	first := read.Request.Window.From.UTC().Truncate(hour)
	count := 0
	if cut.After(first) {
		count = int((cut.Sub(first)-time.Nanosecond)/hour) + 1
	}
	return chart{first: first, count: count, cut: cut, now: read.Now}
}

func (c chart) start(index int) time.Time { return c.first.Add(time.Duration(index) * hour) }

func (c chart) index(at time.Time) (int, bool) {
	if at.Before(c.first) {
		return 0, false
	}
	index := int(at.Sub(c.first) / hour)
	return index, index < c.count
}

func (c chart) spanMs(index int) int64 {
	start := c.start(index)
	if !c.now.Before(start) && c.now.Before(start.Add(hour)) {
		return c.now.Sub(start).Milliseconds()
	}
	return hour.Milliseconds()
}

func (c chart) window(from time.Time, first, count int) activity.Window {
	window := activity.Window{From: c.start(first), To: c.cut}
	if end := c.start(first + count); end.Before(c.cut) {
		window.To = end
	}
	if first == 0 {
		window.From = from
	}
	return window
}

func (c chart) isNow(index int) bool {
	return c.start(index).Add(hour).After(c.cut.Add(-activity.HoursNowSpan))
}

type issueFacts struct {
	key    string
	title  string
	state  string
	parent *string
}

type session struct {
	role     string
	subagent bool
}

type tally struct {
	work     []int64
	waiting  []int64
	unknown  []int64
	held     bool
	hours    map[sessionHour]*sessionTime
	sessions map[string]session
	roles    map[string]int64
}

type sessionTime struct {
	parts  activity.StateParts
	role   string
	agent  string
	covers [][2]int64
}

func newTally(count int) *tally {
	return &tally{work: make([]int64, count), waiting: make([]int64, count), unknown: make([]int64, count),
		hours: map[sessionHour]*sessionTime{}, sessions: map[string]session{}, roles: map[string]int64{}}
}

func (t *tally) add(c chart, index int, row activity.IssueHour) {
	t.held = true
	key := sessionHour{row.SessionID, index}
	spent := t.hours[key]
	if spent == nil {
		spent = &sessionTime{parts: row.Parts(), role: row.WorkerRole, agent: row.AgentName}
		t.hours[key] = spent
	}
	if spent.role == "" && spent.agent == "" {
		spent.role, spent.agent = row.WorkerRole, row.AgentName
	}
	start := c.start(index)
	from := max(row.CoverFrom.Sub(start).Milliseconds(), 0)
	to := min(row.CoverTo.Sub(start).Milliseconds(), c.spanMs(index))
	if from < to {
		spent.covers = append(spent.covers, [2]int64{from, to})
	}
}

func covered(covers [][2]int64) int64 {
	sorted := append([][2]int64(nil), covers...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i][0] < sorted[j][0] })
	var total, end int64
	for _, cover := range sorted {
		if cover[1] <= end {
			continue
		}
		total += cover[1] - max(cover[0], end)
		end = cover[1]
	}
	return total
}

func (t *tally) settle(c chart) {
	keys := make([]sessionHour, 0, len(t.hours))
	for key := range t.hours {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].session != keys[j].session {
			return keys[i].session < keys[j].session
		}
		return keys[i].index < keys[j].index
	})
	for _, key := range keys {
		spent := t.hours[key]
		span := c.spanMs(key.index)
		if span <= 0 {
			continue
		}
		cover := covered(spent.covers)
		share := func(ms int64) int64 { return int64(math.Round(float64(ms) * float64(cover) / float64(span))) }
		work, waiting, unknown := share(spent.parts.Work), share(spent.parts.Waiting), share(spent.parts.Unknown)
		t.work[key.index] += work
		t.waiting[key.index] += waiting
		t.unknown[key.index] += unknown
		t.roles[spent.role] += work
		if work > 0 && c.isNow(key.index) {
			if s, seen := t.sessions[key.session]; !seen || (s.role == "" && !s.subagent) {
				t.sessions[key.session] = session{role: spent.role, subagent: spent.agent != ""}
			}
		}
	}
}

type figures struct {
	agents        []*float64
	waitingAgents []*float64
	unknownAgents []*float64
	peak          *float64
	agentHours    *float64
	waitingHours  *float64
	unknownHours  *float64
	lastWorkAt    *time.Time
	now           *activity.HoursNow
	unknown       *activity.Unknown
}

func round(value float64, places int) float64 {
	scale := math.Pow(10, float64(places))
	return math.Round(value*scale) / scale
}

func (t *tally) figures(c chart, unknown *activity.Unknown) figures {
	if unknown != nil {
		return figures{unknown: unknown}
	}
	if t == nil || !t.held {
		if len(c.missing) > 0 {
			missing := fmt.Sprintf("%d hours are missing", len(c.missing))
			if len(c.missing) == 1 {
				missing = "1 hour is missing"
			}
			return figures{unknown: activity.NewUnknown(activity.ReasonHoursMissing, "no agent data in the hours the store gave, and "+missing)}
		}
		return figures{unknown: activity.NewUnknown(activity.ReasonNoAgentData, "no agent data")}
	}
	agents := make([]*float64, c.count)
	var peak float64
	var total int64
	var last *time.Time
	lastIndex, nowMissing := -1, false
	for index, work := range t.work {
		if c.missing[index] {
			nowMissing = nowMissing || c.isNow(index)
			continue
		}
		var value float64
		if span := c.spanMs(index); span > 0 {
			value = round(float64(work)/float64(span), 2)
		}
		agents[index] = &value
		peak = max(peak, value)
		total += work
		if work > 0 {
			end := c.start(index).Add(hour)
			if end.After(c.cut) {
				end = c.cut
			}
			last, lastIndex = &end, index
		}
	}
	for index := range c.missing {
		if index > lastIndex {
			last = nil
		}
	}
	hours := round(float64(total)/float64(hour.Milliseconds()), 3)
	waitingAgents, waitingHours := c.part(t.waiting)
	unknownAgents, unknownHours := c.part(t.unknown)
	out := figures{agents: agents, waitingAgents: waitingAgents, unknownAgents: unknownAgents, peak: &peak, agentHours: &hours,
		waitingHours: waitingHours, unknownHours: unknownHours, lastWorkAt: last}
	if !nowMissing {
		out.now = t.atWorkNow()
	}
	return out
}

func (c chart) part(ms []int64) ([]*float64, *float64) {
	agents := make([]*float64, c.count)
	var total int64
	for index, part := range ms {
		if c.missing[index] {
			continue
		}
		var value float64
		if span := c.spanMs(index); span > 0 {
			value = round(float64(part)/float64(span), 2)
		}
		agents[index] = &value
		total += part
	}
	hours := round(float64(total)/float64(hour.Milliseconds()), 3)
	return agents, &hours
}

func (t *tally) atWorkNow() *activity.HoursNow {
	byRole := map[string]*activity.RoleNow{}
	for _, s := range t.sessions {
		role := byRole[s.role]
		if role == nil {
			role = &activity.RoleNow{Role: s.role}
			byRole[s.role] = role
		}
		if s.subagent {
			role.Subagents++
		} else {
			role.Agents++
		}
	}
	roles := make([]activity.RoleNow, 0, len(byRole))
	for _, role := range byRole {
		roles = append(roles, *role)
	}
	sort.Slice(roles, func(i, j int) bool {
		if a, b := roles[i].Agents+roles[i].Subagents, roles[j].Agents+roles[j].Subagents; a != b {
			return a > b
		}
		return roles[i].Role < roles[j].Role
	})
	return &activity.HoursNow{Agents: len(t.sessions), Roles: roles}
}

func (t *tally) roleHours() []activity.RoleHours {
	roles := make([]activity.RoleHours, 0, len(t.roles))
	for role, work := range t.roles {
		roles = append(roles, activity.RoleHours{Role: role, AgentHours: round(float64(work)/float64(hour.Milliseconds()), 3)})
	}
	sort.Slice(roles, func(i, j int) bool {
		if roles[i].AgentHours != roles[j].AgentHours {
			return roles[i].AgentHours > roles[j].AgentHours
		}
		return roles[i].Role < roles[j].Role
	})
	return roles
}

type sessionHour struct {
	session string
	index   int
}

type tallies struct {
	issues  map[string]*tally
	scope   *tally
	through *time.Time
}

func newTallies(c chart) tallies {
	return tallies{issues: map[string]*tally{}, scope: newTally(c.count)}
}

func (out *tallies) settle(c chart) {
	for _, issue := range out.issues {
		issue.settle(c)
	}
	out.scope.settle(c)
}

func (out *tallies) add(c chart, row activity.IssueHour) {
	index, ok := c.index(row.Hour)
	if !ok {
		return
	}
	issue := out.issues[row.IssueKey]
	if issue == nil {
		issue = newTally(c.count)
		out.issues[row.IssueKey] = issue
	}
	issue.add(c, index, row)
	out.scope.add(c, index, row)
	if at := row.PublishedAt.UTC(); out.through == nil || at.After(*out.through) {
		out.through = &at
	}
}

func readHours(ctx context.Context, read activity.Read, store activity.HoursStore) (activity.Page[activity.IssueRow], error) {
	c := chartOf(read)
	telemetry := activity.Telemetry{State: activity.TelemetryConfigured}
	var unknown *activity.Unknown
	counted := newTallies(c)
	missingHours := []time.Time{}
	refusedAll := func(note string) {
		telemetry = activity.Telemetry{State: activity.TelemetryFailed, Note: &note}
		unknown = activity.NewUnknown(activity.ReasonStoreRefused, "the store refused the read of the hour rows")
		for index := range c.count {
			missingHours = append(missingHours, c.start(index))
		}
	}
	switch {
	case store == nil:
		note := "The deployment sets no telemetry reader, so no agent figure is known."
		telemetry = activity.Telemetry{State: activity.TelemetryNotConfigured, Note: &note}
		unknown = activity.NewUnknown(activity.ReasonNotConfigured, "the deployment sets no telemetry reader")
	case c.count > 0 && len(read.Scope.Issues) > 0:
		private, err := projectPrivate(ctx, read)
		if err != nil {
			return activity.Page[activity.IssueRow]{}, err
		}
		if private {
			note := "The chart shows no agent figure, because the project is private."
			telemetry = activity.Telemetry{State: activity.TelemetryNotConfigured, Note: &note}
			unknown = activity.NewUnknown(activity.ReasonPrivateProject, "the store gives no agent figure of a private project")
			break
		}
		claims, err := readClaims(ctx, read, c)
		if err != nil {
			return activity.Page[activity.IssueRow]{}, err
		}
		answer, err := readStore(ctx, read, store, c, claims)
		var refused *storeRefusal
		switch {
		case errors.As(err, &refused):
			refusedAll("The store refused the read of the hour rows: " + refused.err.Error())
		case err != nil:
			return activity.Page[activity.IssueRow]{}, err
		case len(answer.missing) == c.count:
			refusedAll("The store gave no hour of the chart: " + answer.refusal.Error())
		default:
			counted = answer.counted
			if len(answer.missing) > 0 {
				note := fmt.Sprintf("The store gave %d of the chart's %d hours, so each agents list has null in the others "+
					"(hours.missing_hours) and the other figures count only the hours it gave: %s",
					c.count-len(answer.missing), c.count, answer.refusal.Error())
				telemetry.Note = &note
			}
			c.missing = map[int]bool{}
			for _, index := range answer.missing {
				c.missing[index] = true
				missingHours = append(missingHours, c.start(index))
			}
		}
	}
	issues, err := readIssues(ctx, read, c.cut)
	if err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	marks, err := readMarks(ctx, read, c.cut)
	if err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	if _, err := read.Recheck(ctx); err != nil {
		return activity.Page[activity.IssueRow]{}, err
	}
	items := answerRows(c, issues, counted, marks, unknown)
	total := len(items)
	scope := counted.scope.figures(c, unknown)
	totals := activity.HoursTotals{Agents: scope.agents, WaitingAgents: scope.waitingAgents, UnknownAgents: scope.unknownAgents,
		Peak: scope.peak, AgentHours: scope.agentHours, WaitingHours: scope.waitingHours, UnknownHours: scope.unknownHours,
		LastWorkAt: scope.lastWorkAt, Now: scope.now, Unknown: scope.unknown}
	if scope.unknown == nil {
		totals.AgentHoursByRole = counted.scope.roleHours()
	}
	result := activity.Page[activity.IssueRow]{
		Items:     page(items, read.Request.Limit, read.Request.Offset),
		Total:     &total,
		Limit:     read.Request.Limit,
		Offset:    read.Request.Offset,
		Window:    read.Request.Window,
		Telemetry: telemetry,
		Hours: &activity.HoursPage{
			HourMs:       hour.Milliseconds(),
			FirstHour:    c.first,
			Count:        c.count,
			NowFrom:      c.cut.Add(-activity.HoursNowSpan),
			Through:      counted.through,
			MissingHours: missingHours,
			Coverage:     activity.CoverageListedSessions,
			Scope:        totals,
		},
	}
	if c.count > 0 && doneLeftOut(issues, counted) {
		if u := totalUnknown(unknown, len(missingHours)); u != nil {
			result.Total, result.TotalUnknown = nil, u
		}
	}
	return result, nil
}

func doneLeftOut(issues []issueFacts, counted tallies) bool {
	for _, issue := range issues {
		if t := counted.issues[issue.key]; !open(issue.state) && (t == nil || !t.held) {
			return true
		}
	}
	return false
}

func totalUnknown(unknown *activity.Unknown, missing int) *activity.Unknown {
	switch {
	case unknown != nil:
		return activity.NewUnknown(unknown.Reason,
			"no agent figure is known, so a done issue with agent data in the window may be missing from the rows")
	case missing == 1:
		return activity.NewUnknown(activity.ReasonHoursMissing,
			"1 hour is missing, so a done issue whose agent data lies only in it may be missing from the rows")
	case missing > 1:
		return activity.NewUnknown(activity.ReasonHoursMissing, fmt.Sprintf(
			"%d hours are missing, so a done issue whose agent data lies only in them may be missing from the rows", missing))
	}
	return nil
}

func open(state string) bool {
	return state != "done"
}

type storeRefusal struct{ err error }

func (r *storeRefusal) Error() string { return r.err.Error() }

type storeAnswer struct {
	counted tallies
	missing []int
	refusal error
}

func readStore(ctx context.Context, read activity.Read, store activity.HoursStore, c chart,
	claims []activity.HoursClaim) (storeAnswer, error) {
	inScope := make(map[string]bool, len(read.Scope.Issues))
	for _, issue := range read.Scope.Issues {
		inScope[issue] = true
	}
	answer := storeAnswer{counted: newTallies(c)}
	reads := 0
	var readPart func(first, count int) error
	split := func(first, count int) error {
		half := count / 2
		if err := readPart(first+half, count-half); err != nil {
			return err
		}
		return readPart(first, half)
	}
	readPart = func(first, count int) error {
		window := c.window(read.Request.Window.From, first, count)
		held := claimsOf(claims, window)
		if len(held) > activity.MaxClaimsPerRead {
			if count > 1 {
				return split(first, count)
			}
			answer.missing = append(answer.missing, first)
			answer.refusal = fmt.Errorf("%d claims touch the hour that starts at %s, more than the %d one store read carries",
				len(held), c.start(first).Format(time.RFC3339), activity.MaxClaimsPerRead)
			return nil
		}
		if reads == maxReads {
			for index := first; index < first+count; index++ {
				answer.missing = append(answer.missing, index)
			}
			answer.refusal = fmt.Errorf("the chart makes at most %d store reads, so its oldest hours are missing", maxReads)
			return nil
		}
		if reads > 0 {
			if _, err := read.Recheck(ctx); err != nil {
				return err
			}
		}
		reads++
		found, err := store.ProjectHours(ctx, read.Scope, window, held)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return errors.Join(ctx.Err(), err)
		case !errors.Is(err, activity.ErrHoursTooLarge):
			return &storeRefusal{err: err}
		case count > 1:
			return split(first, count)
		default:
			answer.missing = append(answer.missing, first)
			answer.refusal = err
			return nil
		}
		for _, row := range found {
			if inScope[row.IssueKey] {
				answer.counted.add(c, row)
			}
		}
		return nil
	}
	for first := (c.count - 1) / hoursPerRead * hoursPerRead; first >= 0 && c.count > 0; first -= hoursPerRead {
		if err := readPart(first, min(hoursPerRead, c.count-first)); err != nil {
			return storeAnswer{}, err
		}
	}
	sort.Ints(answer.missing)
	answer.counted.settle(c)
	return answer, nil
}

func projectPrivate(ctx context.Context, read activity.Read) (bool, error) {
	rows, err := read.DB.Query(ctx, `select visibility = 'private' from projects where key = $1`, read.Scope.Project)
	if err != nil {
		return false, fmt.Errorf("read the visibility of project %s: %w", read.Scope.Project, err)
	}
	private, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[bool])
	if err != nil {
		return false, fmt.Errorf("read the visibility of project %s: %w", read.Scope.Project, err)
	}
	return private, nil
}

func answerRows(c chart, issues []issueFacts, counted tallies, marks map[string][]activity.HoursMark,
	unknown *activity.Unknown) []activity.IssueRow {
	type placed struct {
		row   activity.IssueRow
		hours *float64
	}
	var rows []placed
	for _, issue := range issues {
		t := counted.issues[issue.key]
		if !open(issue.state) && (t == nil || !t.held) {
			continue
		}
		f := t.figures(c, unknown)
		issueMarks := marks[issue.key]
		if issueMarks == nil {
			issueMarks = []activity.HoursMark{}
		}
		rows = append(rows, placed{hours: f.agentHours, row: activity.IssueRow{
			Key: issue.key, Title: issue.title, State: issue.state, Parent: issue.parent,
			Hours: &activity.HoursRow{Agents: f.agents, WaitingAgents: f.waitingAgents, UnknownAgents: f.unknownAgents, Peak: f.peak,
				AgentHours: f.agentHours, WaitingHours: f.waitingHours, UnknownHours: f.unknownHours, LastWorkAt: f.lastWorkAt,
				Now: f.now, Unknown: f.unknown, Marks: issueMarks},
		}})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].hours, rows[j].hours
		switch {
		case a != nil && b != nil && *a != *b:
			return *a > *b
		case (a == nil) != (b == nil):
			return a != nil
		}
		return rows[i].row.Key < rows[j].row.Key
	})
	out := make([]activity.IssueRow, len(rows))
	for i, r := range rows {
		out[i] = r.row
	}
	return out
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

const issuesStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select i.key, i.title, i.status, i.parent_key
from asked
join issues i on i.key = asked.key
order by i.key`

const marksStatement = `
with asked as (select distinct key from unnest($1::text[]) as asked(key))
select e.issue_key, 'closed', e.created_at from events e
join asked on asked.key = e.issue_key
where e.created_at >= $2 and e.created_at < $3
	and (e.type in ('issue.created', 'issue.closed', 'issue.reopened')
		or (e.type = 'issue.updated' and e.payload->'changed' @> '"status"'))
	and e.payload->>'status' = 'done'
union all
select e.issue_key, 'ask', e.created_at from events e
join asked on asked.key = e.issue_key
where e.created_at >= $2 and e.created_at < $3 and e.type = 'ask.opened'`

const mergedStatement = `
select h.issue_key, 'merged', h.merged_at from pull_request_heads h
where h.issue_key = any($1::text[]) and h.merged_at >= $2 and h.merged_at < $3 and ` + delivery.HeadWinsItsSpellings

func queryAtCut(ctx context.Context, read activity.Read, cut time.Time, statement string, args ...any) (pgx.Rows, error) {
	bound, err := asof.Bind(statement, asof.CutAt(cut))
	if err != nil {
		return nil, fmt.Errorf("bind the chart's read to %s: %w", cut.UTC(), err)
	}
	return read.DB.Query(ctx, bound, args...)
}

func readIssues(ctx context.Context, read activity.Read, cut time.Time) ([]issueFacts, error) {
	rows, err := queryAtCut(ctx, read, cut, issuesStatement, read.Scope.Issues)
	if err != nil {
		return nil, fmt.Errorf("read the issues of the chart: %w", err)
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueFacts, error) {
		var issue issueFacts
		err := row.Scan(&issue.key, &issue.title, &issue.state, &issue.parent)
		return issue, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issues of the chart: %w", err)
	}
	return issues, nil
}

func readMarks(ctx context.Context, read activity.Read, cut time.Time) (map[string][]activity.HoursMark, error) {
	marks := map[string][]activity.HoursMark{}
	if !cut.After(read.Request.Window.From) {
		return marks, nil
	}
	type markRow struct {
		issue string
		mark  activity.HoursMark
	}
	collect := func(rows pgx.Rows, err error) ([]markRow, error) {
		if err != nil {
			return nil, fmt.Errorf("read the marks of the chart: %w", err)
		}
		found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (markRow, error) {
			var m markRow
			err := row.Scan(&m.issue, &m.mark.Kind, &m.mark.At)
			m.mark.At = m.mark.At.UTC()
			return m, err
		})
		if err != nil {
			return nil, fmt.Errorf("read the marks of the chart: %w", err)
		}
		return found, nil
	}
	recorded, err := collect(queryAtCut(ctx, read, cut, marksStatement, read.Scope.Issues, read.Request.Window.From, cut))
	if err != nil {
		return nil, err
	}
	merged, err := collect(read.DB.Query(ctx, mergedStatement, read.Scope.Issues, read.Request.Window.From, cut))
	if err != nil {
		return nil, err
	}
	found := append(recorded, merged...)
	sort.SliceStable(found, func(i, j int) bool {
		a, b := found[i], found[j]
		if !a.mark.At.Equal(b.mark.At) {
			return a.mark.At.Before(b.mark.At)
		}
		if a.mark.Kind != b.mark.Kind {
			return a.mark.Kind < b.mark.Kind
		}
		return a.issue < b.issue
	})
	for _, m := range found {
		marks[m.issue] = append(marks[m.issue], m.mark)
	}
	return marks, nil
}
