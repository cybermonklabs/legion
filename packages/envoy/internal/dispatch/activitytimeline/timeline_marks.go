package activitytimeline

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// markSelection selects the marks a read draws: every event of the issues, or the marks of one
// session of them, which are its compactions.
type markSelection struct {
	hostRef   string
	sessionID string
}

func (s markSelection) bySession() bool { return s.hostRef != "" || s.sessionID != "" }

// markEventTypes are the events of Dispatch that a Timeline lane draws, as the prototype's
// markers query lists them. An event of issue.updated is drawn only where it changed the issue's
// state. None of them is a child event or a delivery receipt, whose type an issue's event list
// withholds from a reader that may not see what it names, so the list needs no rule of its own
// for those.
var markEventTypes = []string{
	"issue.created", "issue.closed", "issue.claimed", "issue.released", "issue.unclaimed",
	"comment.created", "artifact.created", "ask.opened", "ask.answered", "ask.resolved",
}

const markStateChangeType = "issue.updated"

// pullCreditEventType is the event that moves the credit of a pull request from one issue to
// another: the issue its newest one names is the issue the store's own view credits.
var pullCreditEventType = model.IssuePullRequestAttributionChanged.Type()

// alertMark matches the kinds of mark that the lane draws as an alert, as the prototype's
// markerTone gives it. A kind that starts with pull. is a delivery, which the lane prefers.
var alertMark = regexp.MustCompile(`(?i)compaction|fail|changes[-_ ]requested`)

const pullMarkPrefix = "pull."

// readMarks is every mark of the named issues inside the window, by time and then identity:
// Dispatch's own events, the steps of the pull requests it holds for the issue, the visits of the
// issue's stages that the store gives, and the compactions of its sessions. A selection by
// session answers that session's compactions alone.
func readMarks(ctx context.Context, read activity.Read, f *facts, keys []string, selection markSelection) (map[string][]activity.TimelineMark, error) {
	marks := map[string][]activity.TimelineMark{}
	if len(keys) == 0 {
		return marks, nil
	}
	if !selection.bySession() {
		events, err := readEventMarks(ctx, read, keys)
		if err != nil {
			return nil, err
		}
		pulls, err := readPullMarks(ctx, read, keys)
		if err != nil {
			return nil, err
		}
		for key, rows := range events {
			marks[key] = append(marks[key], rows...)
		}
		for key, rows := range pulls {
			marks[key] = append(marks[key], rows...)
		}
		for key, rows := range visitMarks(read.Request.Window, f, keys) {
			marks[key] = append(marks[key], rows...)
		}
	}
	for key, rows := range compactionMarks(read.Request.Window, f, keys, selection) {
		marks[key] = append(marks[key], rows...)
	}
	for key := range marks {
		slices.SortFunc(marks[key], func(a, b activity.TimelineMark) int {
			if !a.At.Equal(b.At) {
				return a.At.Compare(b.At)
			}
			return strings.Compare(a.ID, b.ID)
		})
	}
	return marks, nil
}

// laneMarks is the one mark of each bucket that a row's lane draws: the first delivery of the
// bucket, else its first alert. A bucket whose marks the lane draws neither of is left out.
func laneMarks(window activity.Window, marks []activity.TimelineMark) []activity.TimelineMark {
	drawn := map[int]activity.TimelineMark{}
	for _, mark := range marks {
		delivery := strings.HasPrefix(mark.Kind, pullMarkPrefix)
		if !delivery && !alertMark.MatchString(mark.Kind) {
			continue
		}
		held, taken := drawn[mark.Bucket]
		if taken && (!delivery || strings.HasPrefix(held.Kind, pullMarkPrefix)) {
			continue
		}
		drawn[mark.Bucket] = mark
	}
	out := make([]activity.TimelineMark, 0, len(drawn))
	for _, mark := range drawn {
		out = append(out, mark)
	}
	slices.SortFunc(out, func(a, b activity.TimelineMark) int {
		if !a.At.Equal(b.At) {
			return a.At.Compare(b.At)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// marksCoverage is the claim of the sources of a row's marks that are not Dispatch's own: the
// stage visits, which only the store gives, and the pull requests, whose credit to an issue
// Dispatch holds as one issue key for each pull request.
func marksCoverage(f *facts, cut time.Time) []activity.Coverage {
	pulls := "Dispatch holds one issue for each pull request, so a step of a pull request that the store credits to another issue of the scope is not drawn on it."
	out := []activity.Coverage{{Source: CoveragePullRequests, Through: &cut, State: activity.Partial, Detail: &pulls}}
	switch {
	case f == nil:
		missing := "The marks of the issue's stage visits are not read."
		out = append(out, activity.Coverage{Source: CoverageStageVisits, State: activity.NoCoverage, Detail: &missing})
	case f.visitsRefused:
		refused := "The store refused the stage visits, so their marks are not drawn."
		out = append(out, activity.Coverage{Source: CoverageStageVisits, State: activity.NoCoverage, Detail: &refused})
	default:
		out = append(out, activity.Coverage{Source: CoverageStageVisits, Through: &cut, State: activity.Complete})
	}
	return out
}

type eventMark struct {
	issue     string
	id        int64
	kind      string
	at        time.Time
	label     string
	body      *string
	question  *string
	status    *string
	commentID *string
	askID     *string
	slug      *string
}

// readEventMarks reads the events of the issues that a lane draws, with the words beside each:
// the current body of a comment the viewer may read, the question of an ask the viewer may read,
// the state an update set, else nothing, in which case the label is the event's own type.
func readEventMarks(ctx context.Context, read activity.Read, keys []string) (map[string][]activity.TimelineMark, error) {
	from, to := microBounds(read.Request.Window)
	viewer := viewerArgument(read.Scope)
	rows, err := read.DB.Query(ctx, `
		select e.issue_key, e.id, e.type, e.created_at,
			c.body, k.question, e.payload ->> 'status',
			nullif(e.payload ->> 'id', ''), nullif(e.payload ->> 'ask_id', ''),
			coalesce(nullif(e.payload ->> 'slug', ''), nullif(e.payload -> 'artifact' ->> 'slug', ''))
		from events e
		left join comments c on e.type = 'comment.created'
			and c.id = nullif(e.payload ->> 'id', '')::uuid and c.deleted_at is null
			and c.direct_session_id is null and `+access.ItemClause("c", "$4")+`
		left join asks k on e.type like 'ask.%'
			and k.id = coalesce(nullif(e.payload ->> 'ask_id', ''), nullif(e.payload ->> 'id', ''))::uuid
			and `+access.ItemClause("k", "$4")+`
		where e.issue_key = any($1) and e.created_at >= $2 and e.created_at < $3
			and (e.type = any($5) or (e.type = $6 and e.payload -> 'changed' ? 'status'))
		order by e.created_at, e.id`,
		keys, from, to, viewer, markEventTypes, markStateChangeType)
	if err != nil {
		return nil, err
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (eventMark, error) {
		var out eventMark
		err := row.Scan(&out.issue, &out.id, &out.kind, &out.at, &out.body, &out.question, &out.status,
			&out.commentID, &out.askID, &out.slug)
		return out, err
	})
	if err != nil {
		return nil, err
	}
	origins := originsOf(read)
	marks := map[string][]activity.TimelineMark{}
	for _, event := range events {
		mark := newMark(read.Request.Window, "dispatch-"+strconv.FormatInt(event.id, 10), event.at, event.kind,
			firstWords(event.body, event.question, event.status, &event.kind), origins)
		if mark == nil {
			continue
		}
		mark.Href = eventHref(event)
		marks[event.issue] = append(marks[event.issue], *mark)
	}
	return marks, nil
}

func firstWords(values ...*string) string {
	for _, value := range values {
		if value != nil && *value != "" {
			return *value
		}
	}
	return ""
}

// eventHref is the address a reader opens from the mark: the issue, and the comment, the ask or
// the artifact the event names.
func eventHref(event eventMark) *string {
	href := "dispatch://" + event.issue
	switch {
	case event.kind == "comment.created" && event.commentID != nil:
		href += "/comment/" + *event.commentID
	case strings.HasPrefix(event.kind, "ask.") && event.askID != nil:
		href += "/ask/" + *event.askID
	case strings.HasPrefix(event.kind, "ask.") && event.commentID != nil:
		href += "/ask/" + *event.commentID
	case event.kind == "artifact.created" && event.slug != nil:
		href += "/artifact/" + *event.slug
	}
	return &href
}

type pullStep struct {
	issue  string
	repo   string
	number int
	step   string
	at     time.Time
	url    *string
}

// readPullMarks reads the steps of the pull requests Dispatch credits to the issues: when each
// was opened, merged and closed. Each pull request is credited to one issue: the one the newest
// attribution event names, as the store's own view has it, else the issue its head names, else
// the issue its recorded pull request names. Each step keeps its earliest time, and a merged pull
// request draws no close. The steps are Dispatch's own bounds of the pull request, not the
// webhook deliveries the store reads. A repository whose name is spelled two ways keeps one row,
// as an issue's own page reads it.
func readPullMarks(ctx context.Context, read activity.Read, keys []string) (map[string][]activity.TimelineMark, error) {
	from, to := microBounds(read.Request.Window)
	rows, err := read.DB.Query(ctx, `
		with credits as (
			select lower(e.payload ->> 'repo') as repo, (e.payload ->> 'number')::int as number,
				(array_agg(e.payload ->> 'to' order by e.created_at desc, e.id desc))[1] as issue_key
			from events e
			where e.type = $4 and (e.issue_key = any($1) or e.payload ->> 'to' = any($1))
			group by 1, 2
		), named as (
			select issue_key, repo, number, 0 as source from credits
			union all
			select h.issue_key, lower(h.repo), h.number, 1 from pull_request_heads h
			where h.issue_key = any($1)
			union all
			select d.issue_key, lower(d.repo), d.number, 2 from delivery_pull_requests d
			where d.issue_key = any($1)
		), links as (
			select issue_key, repo, number from (
				select distinct on (repo, number) issue_key, repo, number
				from named
				order by repo, number, source, issue_key collate "C"
			) credited
			where issue_key = any($1)
		), raw_steps as (
			select lower(h.repo) as repo, h.number, step.name as step, step.at as at, h.url
			from pull_request_heads h
			cross join lateral (values ('opened', h.opened_at), ('merged', h.merged_at), ('closed', h.closed_at)) as step(name, at)
			where `+delivery.HeadWinsItsSpellings+`
			union all
			select lower(d.repo), d.number, step.name, step.at, d.url
			from delivery_pull_requests d
			cross join lateral (values ('opened', d.created_at), ('merged', d.merged_at)) as step(name, at)
		), steps as (
			select repo, number, step, min(at) as at, max(url) as url
			from raw_steps
			where at is not null
			group by repo, number, step
		)
		select l.issue_key, s.repo, s.number, s.step, s.at, s.url
		from links l join steps s on s.repo = l.repo and s.number = l.number
		where s.at >= $2 and s.at < $3
			and not (s.step = 'closed' and exists (select 1 from steps m
				where m.repo = s.repo and m.number = s.number and m.step = 'merged'))
		order by s.at, l.issue_key, s.repo, s.number, s.step`,
		keys, from, to, pullCreditEventType)
	if err != nil {
		return nil, err
	}
	steps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pullStep, error) {
		var out pullStep
		err := row.Scan(&out.issue, &out.repo, &out.number, &out.step, &out.at, &out.url)
		return out, err
	})
	if err != nil {
		return nil, err
	}
	origins := originsOf(read)
	marks := map[string][]activity.TimelineMark{}
	for _, step := range steps {
		number := strconv.Itoa(step.number)
		id := "pull-" + step.repo + "-" + number + "-" + step.step
		mark := newMark(read.Request.Window, id, step.at, pullMarkPrefix+step.step, "#"+number+" "+step.step, origins)
		if mark == nil {
			continue
		}
		href := "https://github.com/" + step.repo + "/pull/" + number
		if step.url != nil && *step.url != "" {
			href = *step.url
		}
		mark.Href = &href
		marks[step.issue] = append(marks[step.issue], *mark)
	}
	return marks, nil
}

// visitMarks is the marks of the stage visits of each issue: one for each visit, kept by its
// identity, with the result of the visit beside it where it ended in one.
func visitMarks(window activity.Window, f *facts, keys []string) map[string][]activity.TimelineMark {
	marks := map[string][]activity.TimelineMark{}
	if f == nil {
		return marks
	}
	newest := map[string]StageVisit{}
	for _, visit := range f.visits {
		if !slices.Contains(keys, visit.IssueKey) {
			continue
		}
		held, taken := newest[visit.VisitID]
		if taken && !visit.StartedAt.After(held.StartedAt) {
			continue
		}
		newest[visit.VisitID] = visit
	}
	for id, visit := range newest {
		label := visit.Stage
		if visit.Result != nil && *visit.Result != "" {
			label = *visit.Result
		}
		mark := newMark(window, "stage-"+id, visit.StartedAt, "stage."+visit.Stage, label, text.Origins{})
		if mark == nil {
			continue
		}
		marks[visit.IssueKey] = append(marks[visit.IssueKey], *mark)
	}
	return marks
}

// compactionMarks is the marks of the compactions of each issue's sessions: those of one session
// where the selection names it, and of every session tied to the issue otherwise. A compaction
// counts for an issue only where a period of the session's tie to it holds the compaction.
func compactionMarks(window activity.Window, f *facts, keys []string, selection markSelection) map[string][]activity.TimelineMark {
	marks := map[string][]activity.TimelineMark{}
	if f == nil {
		return marks
	}
	for _, m := range f.members {
		if !slices.Contains(keys, m.issue) {
			continue
		}
		if selection.bySession() && (m.key.HostRef != selection.hostRef || m.key.SessionID != selection.sessionID) {
			continue
		}
		for _, c := range f.compactions[m.key] {
			if !periodsHold(m.periods, c.At) {
				continue
			}
			mark := newMark(window, c.ID, c.At, "compaction", "Context compacted", text.Origins{})
			if mark == nil {
				continue
			}
			marks[m.issue] = append(marks[m.issue], *mark)
		}
	}
	for key := range marks {
		marks[key] = slices.CompactFunc(marks[key], func(a, b activity.TimelineMark) bool { return a.ID == b.ID })
	}
	return marks
}

// newMark is the mark of one event of the window, with its words cut to
// activity.TimelineMarkLabelRunes characters at a cut that never breaks an issue key, and
// Truncated set where they were cut. An instant the window does not hold draws nothing.
func newMark(window activity.Window, id string, at time.Time, kind, label string, origins text.Origins) *activity.TimelineMark {
	bucket, held := activity.TimelineBucketOf(window, at)
	if !held {
		return nil
	}
	if label == "" {
		label = kind
	}
	cut := mentions.HeadRefs(label, activity.TimelineMarkLabelRunes, "…", origins)
	return &activity.TimelineMark{ID: id, At: at, Bucket: bucket, Kind: kind, Label: cut, Truncated: cut != label}
}

// originsOf is where the references in the words of a mark point, which the cut of a label keeps
// whole. The zero value reads dispatch:// references alone, until the core package gives a
// reader the deployment's own origins.
func originsOf(read activity.Read) text.Origins {
	_ = read
	return text.Origins{}
}
