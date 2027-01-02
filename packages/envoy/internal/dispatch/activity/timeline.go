package activity

import "time"

// TimelinePage is the part of a Page that the Timeline adds with view=timeline: the facts of the
// whole scope, which are the bucket the window is divided into, in milliseconds, how many buckets
// it holds, the totals over every issue of the scope, and the density, which is the activity of
// the whole scope in each bucket. Every row of the page counts its activity in those buckets. The
// totals and the density are the same on every page of one scope and window. ObservedAt is the
// cut every figure of the answer is read through: a reader of the issue's roles, a role's
// sessions, the issue's marks or a session's detail passes it back as cut, so that what the row
// opens agrees with the row. Coverage holds the claim of each source the answer read; the views give
// the sessions this reader may show, so no claim says that every session is there. Every other
// reader leaves it nil, and the answer leaves it out.
type TimelinePage struct {
	ObservedAt     time.Time        `json:"observed_at"`
	Coverage       []Coverage       `json:"coverage" nullable:"false"`
	BucketMs       int64            `json:"bucket_ms"`
	Buckets        int              `json:"buckets"`
	Totals         TimelineTotals   `json:"totals"`
	Density        []TimelineBucket `json:"density" nullable:"false"`
	DensityUnknown *Unknown         `json:"density_unknown"`
}

// TimelineTotals is the sum over every issue of the scope inside the window: how many issues it
// holds, how many sessions worked on them, the time those sessions spent, how many of them the
// store measured only in part, and the instant through which the store holds their activity. A
// session tied to two issues of the scope counts once. The counts are of the sessions the views
// give this reader to show. Every figure that only the store gives is
// null beside an Unknown that says why.
type TimelineTotals struct {
	Issues                     int              `json:"issues"`
	Sessions                   *int             `json:"sessions"`
	SessionsUnknown            *Unknown         `json:"sessions_unknown"`
	ActiveMs                   *int64           `json:"active_ms"`
	ActiveMsUnknown            *Unknown         `json:"active_ms_unknown"`
	TimeByPart                 *TimelineParts   `json:"time_by_part"`
	TimeByPartUnknown          *Unknown         `json:"time_by_part_unknown"`
	TimeByState                map[string]int64 `json:"time_by_state"`
	TimeByStateUnknown         *Unknown         `json:"time_by_state_unknown"`
	PartialWorkSessions        *int             `json:"partial_work_sessions"`
	PartialWorkSessionsUnknown *Unknown         `json:"partial_work_sessions_unknown"`
	ActivityThrough            *time.Time       `json:"activity_through"`
	ActivityThroughUnknown     *Unknown         `json:"activity_through_unknown"`
}

// TimelineRow is the part of an IssueRow that the Timeline adds with view=timeline: whether the
// issue is finished and when, the agents, subagents and sessions that worked on it inside the
// window, the time they spent by part and by the classifier's state, how many of its sessions the
// store measured only in part, the instant through which the store holds their activity, the
// activity of each bucket of the window, the marks its lane draws, and the claim of each figure.
// Every figure that only the store gives is null beside an Unknown that says why, never 0: a row
// of an issue whose membership the store cannot prove still names the issue, its state and its
// marks, which Dispatch's own data give. Marks holds at most one mark for each bucket, the event
// the lane draws there; the issue's marks route lists every event.
type TimelineRow struct {
	Finished                   bool             `json:"finished"`
	FinishedAt                 *time.Time       `json:"finished_at"`
	LastEventAt                *time.Time       `json:"last_event_at"`
	Agents                     *int             `json:"agents"`
	AgentsUnknown              *Unknown         `json:"agents_unknown"`
	Subagents                  *int             `json:"subagents"`
	SubagentsUnknown           *Unknown         `json:"subagents_unknown"`
	Sessions                   *int             `json:"sessions"`
	SessionsUnknown            *Unknown         `json:"sessions_unknown"`
	Compactions                *int             `json:"compactions"`
	CompactionsUnknown         *Unknown         `json:"compactions_unknown"`
	ActiveMs                   *int64           `json:"active_ms"`
	ActiveMsUnknown            *Unknown         `json:"active_ms_unknown"`
	TimeByPart                 *TimelineParts   `json:"time_by_part"`
	TimeByPartUnknown          *Unknown         `json:"time_by_part_unknown"`
	TimeByState                map[string]int64 `json:"time_by_state"`
	TimeByStateUnknown         *Unknown         `json:"time_by_state_unknown"`
	PartialWorkSessions        *int             `json:"partial_work_sessions"`
	PartialWorkSessionsUnknown *Unknown         `json:"partial_work_sessions_unknown"`
	ActivityThrough            *time.Time       `json:"activity_through"`
	ActivityThroughUnknown     *Unknown         `json:"activity_through_unknown"`
	Activity                   []TimelineBucket `json:"activity" nullable:"false"`
	ActivityUnknown            *Unknown         `json:"activity_unknown"`
	Marks                      []TimelineMark   `json:"marks" nullable:"false"`
	Coverage                   []Coverage       `json:"coverage" nullable:"false"`
}

// TimelineBucket is one bucket of the window in which something happened on the row: its number
// from the window's start, the sessions that were active in it, how many of those are subagents,
// which is the height the page draws, and the compactions their agents recorded in it. A bucket
// with nothing in it is left out, so a row of a quiet window carries an empty list.
type TimelineBucket struct {
	Bucket      int `json:"bucket"`
	Sessions    int `json:"sessions"`
	Subagents   int `json:"subagents"`
	Compactions int `json:"compactions"`
}

// TimelineMark is one event of an issue in the window: its identity, when it happened, the bucket
// it falls in, its kind, the words beside it and the address a reader opens. Href is null for an
// event that Dispatch draws without a link. Label holds at most TimelineMarkLabelRunes characters,
// and Truncated says that the words were longer and were cut. Author is who did it, read from
// Dispatch's own record under the issue page's access rule: a person's name, or an agent's role;
// never an address. It is null when the record names nobody the viewer may see.
type TimelineMark struct {
	ID        string    `json:"id"`
	At        time.Time `json:"at"`
	Bucket    int       `json:"bucket"`
	Kind      string    `json:"kind"`
	Label     string    `json:"label"`
	Href      *string   `json:"href"`
	Truncated bool      `json:"truncated"`
	Author    *string   `json:"author"`
}

// TimelineMarkLabelRunes is the most characters the label of a mark holds, as the prototype's
// markerLabelCharacters gives it.
const TimelineMarkLabelRunes = 600

// TimelineParts is the time of a row's sessions inside the window by what they were doing, in
// milliseconds, as the store's classifier names it. Work is the model and tool time that orders
// the rows; Unknown is the time whose state the classifier of this answer does not name.
type TimelineParts struct {
	Work              int64 `json:"work"`
	Waiting           int64 `json:"waiting"`
	Stalled           int64 `json:"stalled"`
	Interrupted       int64 `json:"interrupted"`
	OutsideClassifier int64 `json:"outside_classifier"`
	ResidualGap       int64 `json:"residual_gap"`
	Unknown           int64 `json:"unknown"`
}

// TimelineBucketCount is the most buckets a Timeline answer divides its window into.
const TimelineBucketCount = 168

// TimelineBucketStep is the smallest bucket a Timeline answer uses, so that a bucket of every
// window is a whole number of minutes.
const TimelineBucketStep = int64(time.Minute / time.Millisecond)

// TimelineBucketMs is the bucket of a window: the window divided into at most TimelineBucketCount
// buckets, each a whole number of minutes, as the prototype's timelineBucketMs gives it. It is
// taken from the exact duration, so that a window longer than TimelineBucketCount minutes by any
// part of a millisecond gets the next whole minute, never one bucket more than the cap.
func TimelineBucketMs(window Window) int64 {
	span := window.To.Sub(window.From)
	perBucket := (span + TimelineBucketCount - 1) / TimelineBucketCount
	step := time.Duration(TimelineBucketStep) * time.Millisecond
	steps := int64((perBucket + step - 1) / step)
	if steps < 1 {
		steps = 1
	}
	return steps * TimelineBucketStep
}

// TimelineBucketOf is the bucket of the window that holds at, and whether at is in the window at
// all. A row draws nothing for an instant the window does not hold.
func TimelineBucketOf(window Window, at time.Time) (int, bool) {
	if !window.Holds(at) {
		return 0, false
	}
	return int(at.Sub(window.From).Milliseconds() / TimelineBucketMs(window)), true
}

// ReasonNoCoveringBuild is the reason of a figure of a session whose newest published build does
// not cover the window, which the store reports as the tie's PeriodsUnknown.
const ReasonNoCoveringBuild = "no_covering_build"
