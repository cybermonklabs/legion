package activitytimeline

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// UnrecordedRole is the role of a session whose ties record none, as the prototype's
// unrecordedRole names it.
const UnrecordedRole = "(not recorded)"

// IdleHostMargin is how long before the window's end a host's newest committed load and its
// sessions' ends must both be for the host not to bound ActivityThrough, as the prototype's
// idleHostMs gives it.
const IdleHostMargin = 12 * time.Hour

// OpenSessionMargin is how close to the classifier's certified time a session's end may be for
// the session still to count as running past it, as the prototype's openSessionMs gives it.
const OpenSessionMargin = time.Hour

const (
	// ReasonNotMeasured is the reason of a time figure that no session measured by the store
	// gives: the classifier has not certified the sessions through the window, or the store holds
	// no hour of their current tie, or an hour with no state.
	ReasonNotMeasured = "not_measured"
	// ReasonNotLoaded is the reason of an ActivityThrough that a host of the sessions bounds and
	// the store cannot give: the host has no load committed before the cut, or a load of it had
	// begun and not committed at the cut.
	ReasonNotLoaded = "not_loaded"
	// ReasonSharedTimeNotSplit is the reason of a sum over several issues in which one session's
	// periods of two issues overlap in part: the store sums a session's hours for each issue, and
	// nothing splits them at the overlap, so the session's time counted once is not known.
	ReasonSharedTimeNotSplit = "shared_time_not_split"
)

const (
	// CoverageTies is the source of the session counts: the store's session ties.
	CoverageTies = "session ties"
	// CoverageHours is the source of the time figures: the store's session hours.
	CoverageHours = "session hours"
	// CoverageActivity is the source of the activity of each bucket and the compactions: the
	// store's message facts and tool-call starts by the minute.
	CoverageActivity = "activity buckets"
	// CoverageStageVisits is the source of the marks of stage visits.
	CoverageStageVisits = "stage visits"
	// CoveragePullRequests is the source of the marks of pull request steps.
	CoveragePullRequests = "pull requests"
	// CoverageTranscripts is the source of ActivityThrough: each host's loads committed before
	// the cut, as the prototype's transcripts coverage names it.
	CoverageTranscripts = "transcripts"
	// CoverageNotMeasured is the source that counts the sessions whose work is not measured yet.
	CoverageNotMeasured = "work not measured yet"
	// CoverageMeasuredAgain is the source that counts the sessions whose work the store is
	// measuring again.
	CoverageMeasuredAgain = "work being measured again"
	// CoverageLoading is the source that counts the sessions a load had begun to write and had
	// not committed at the cut.
	CoverageLoading = "sessions loading"
	// CoverageReplaced is the source that counts the sessions the store rewrote after the cut.
	CoverageReplaced = "sessions replaced after the cut"
	// CoverageMembership is the source that counts the sessions whose periods the store cannot
	// give at the cut.
	CoverageMembership = "session membership uncertain at the cut"
)

const (
	foundByTitle = "title"
	foundByClaim = "claim"
)

// workPart is the part of the time that each state of the store's classifier is in, as the
// prototype's workTimeClassification names it. A state it does not name is Unknown.
func workPart(parts *activity.TimelineParts, state string) *int64 {
	switch state {
	case "model", "tool_work":
		return &parts.Work
	case "message_wait", "poll_loop", "parked":
		return &parts.Waiting
	case "stalled":
		return &parts.Stalled
	case "interrupted":
		return &parts.Interrupted
	case "outside_classifier":
		return &parts.OutsideClassifier
	case "residual_gap":
		return &parts.ResidualGap
	}
	return &parts.Unknown
}

func addParts(into *activity.TimelineParts, from activity.TimelineParts) {
	into.Work += from.Work
	into.Waiting += from.Waiting
	into.Stalled += from.Stalled
	into.Interrupted += from.Interrupted
	into.OutsideClassifier += from.OutsideClassifier
	into.ResidualGap += from.ResidualGap
	into.Unknown += from.Unknown
}

// member is the ties of one session to one issue inside the window: the union of their periods,
// the ways the store found them, whether the session is a subagent of the issue, the store's
// reasons where it gives no periods, and the newest tie, whose version the session's hours must
// carry to count and whose role the member takes.
type member struct {
	issue     string
	role      string
	key       SessionKey
	periods   []activity.Period
	foundBy   []string
	subagent  bool
	unproved  []string
	version   uint64
	startedAt time.Time
	endedAt   *time.Time
	ended     bool
}

type memberKey struct {
	issue string
	key   SessionKey
}

// tieHostRef is the host reference of a tie, which the store keys a session by beside its ID.
// activity.SessionTie still spells it Host until the core package renames it, and this is the
// one place that reads it.
func tieHostRef(tie activity.SessionTie) string { return tie.Host }

// membersOf groups ties into members, one for each issue and session, in issue and session
// order. A session is a subagent of an issue when the store found it through its parent and
// neither by its title nor by a claim, as the prototype's inherited rule has it.
func membersOf(ties []activity.SessionTie) []member {
	grouped := map[memberKey]*member{}
	for _, tie := range ties {
		key := memberKey{issue: tie.IssueKey, key: SessionKey{HostRef: tieHostRef(tie), SessionID: tie.SessionID}}
		m, held := grouped[key]
		if !held {
			m = &member{issue: tie.IssueKey, key: key.key, role: roleOf(tie), version: tie.Version,
				startedAt: tie.StartedAt, endedAt: tie.EndedAt, ended: tie.EndedAt != nil}
			grouped[key] = m
		}
		m.periods = append(m.periods, tie.Periods...)
		m.foundBy = append(m.foundBy, tie.FoundBy)
		if tie.PeriodsUnknown != "" {
			m.unproved = append(m.unproved, tie.PeriodsUnknown)
		}
		if tie.Version > m.version {
			m.version, m.role = tie.Version, roleOf(tie)
		}
		if tie.StartedAt.Before(m.startedAt) {
			m.startedAt = tie.StartedAt
		}
		switch {
		case tie.EndedAt == nil:
			m.ended, m.endedAt = false, nil
		case m.ended && tie.EndedAt.After(*m.endedAt):
			m.endedAt = tie.EndedAt
		}
	}
	members := make([]member, 0, len(grouped))
	for _, m := range grouped {
		m.periods = mergePeriods(m.periods)
		slices.Sort(m.foundBy)
		m.foundBy = slices.Compact(m.foundBy)
		slices.Sort(m.unproved)
		m.unproved = slices.Compact(m.unproved)
		m.subagent = slices.Contains(m.foundBy, FoundByParent) &&
			!slices.Contains(m.foundBy, foundByTitle) && !slices.Contains(m.foundBy, foundByClaim)
		members = append(members, *m)
	}
	slices.SortFunc(members, func(a, b member) int {
		return cmp.Or(strings.Compare(a.issue, b.issue), compareKeys(a.key, b.key))
	})
	return members
}

func roleOf(tie activity.SessionTie) string {
	if tie.WorkerRole == "" {
		return UnrecordedRole
	}
	return tie.WorkerRole
}

func compareKeys(a, b SessionKey) int {
	return cmp.Or(strings.Compare(a.HostRef, b.HostRef), strings.Compare(a.SessionID, b.SessionID))
}

// mergePeriods is the union of periods as disjoint periods in time order. Two periods that touch
// merge, since a half-open period ends where the next may start.
func mergePeriods(periods []activity.Period) []activity.Period {
	if len(periods) == 0 {
		return nil
	}
	sorted := slices.Clone(periods)
	slices.SortFunc(sorted, func(a, b activity.Period) int { return a.From.Compare(b.From) })
	merged := []activity.Period{sorted[0]}
	for _, p := range sorted[1:] {
		last := &merged[len(merged)-1]
		if p.From.After(last.To) {
			merged = append(merged, p)
			continue
		}
		if p.To.After(last.To) {
			last.To = p.To
		}
	}
	return merged
}

func periodsHold(periods []activity.Period, at time.Time) bool {
	return slices.ContainsFunc(periods, func(p activity.Period) bool {
		return (activity.Window{From: p.From, To: p.To}).Holds(at)
	})
}

func periodsEqual(a, b []activity.Period) bool {
	return slices.EqualFunc(a, b, func(x, y activity.Period) bool { return x.From.Equal(y.From) && x.To.Equal(y.To) })
}

func periodsDisjoint(a, b []activity.Period) bool {
	for _, x := range a {
		for _, y := range b {
			if (activity.Window{From: x.From, To: x.To}).Touches(y.From, &y.To) {
				return false
			}
		}
	}
	return true
}

// present says that the member belongs inside the window: a period of it touches the window, or
// the store cannot give its periods, or it has none, which still counts its session.
func (f *facts) present(m member) bool {
	if len(m.unproved) > 0 || len(m.periods) == 0 {
		return true
	}
	return slices.ContainsFunc(m.periods, func(p activity.Period) bool { return f.window.Touches(p.From, &p.To) })
}

type hourKey struct {
	issue string
	key   SessionKey
}

// facts is what the store answered for the scope at one cut: the members of the scope's ties,
// and the hours, minutes and compactions of their sessions, with the work state at the cut, the
// window they were read in and the cut itself.
type facts struct {
	window        activity.Window
	cut           time.Time
	members       []member
	visitsRefused bool
	hours         map[hourKey][]SessionHour
	minutes       map[SessionKey][]SessionMinute
	compactions   map[SessionKey][]SessionCompaction
	visits        []StageVisit
	work          workState
}

func newFacts(window activity.Window, cut time.Time) *facts {
	return &facts{
		window:      window,
		cut:         cut,
		hours:       map[hourKey][]SessionHour{},
		minutes:     map[SessionKey][]SessionMinute{},
		compactions: map[SessionKey][]SessionCompaction{},
	}
}

func (f *facts) addHours(rows []SessionHour) {
	for _, row := range rows {
		key := hourKey{issue: row.IssueKey, key: SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}}
		f.hours[key] = append(f.hours[key], row)
	}
}

func (f *facts) addMinutes(rows []SessionMinute) {
	for _, row := range rows {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		f.minutes[key] = append(f.minutes[key], row)
	}
}

func (f *facts) addCompactions(rows []SessionCompaction) {
	for _, row := range rows {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		f.compactions[key] = append(f.compactions[key], row)
	}
}

// membersOfIssue is the members of one issue that belong inside the window.
func (f *facts) membersOfIssue(issue string) []member {
	var out []member
	for _, m := range f.members {
		if m.issue == issue && f.present(m) {
			out = append(out, m)
		}
	}
	return out
}

// presentMembers is every member of the scope that belongs inside the window.
func (f *facts) presentMembers() []member {
	var out []member
	for _, m := range f.members {
		if f.present(m) {
			out = append(out, m)
		}
	}
	return out
}

// shared says that the session also belongs inside the window to another issue of the scope.
func (f *facts) shared(m member) bool {
	return slices.ContainsFunc(f.members, func(o member) bool {
		return o.key == m.key && o.issue != m.issue && f.present(o)
	})
}

// memberTime is the time of one member inside the window from the hours of its current tie:
// whether any hour counted, whether the store holds no measured hour of part of it, and whether
// an hour of it was published after the cut.
type memberTime struct {
	parts     activity.TimelineParts
	states    map[string]int64
	counted   bool
	unhoured  bool
	published bool
}

func (f *facts) memberTime(m member) memberTime {
	t := memberTime{states: map[string]int64{}}
	seen := map[time.Time]bool{}
	for _, hour := range f.hours[hourKey{issue: m.issue, key: m.key}] {
		if hour.TieVersion != m.version || seen[hour.HourUTC] {
			continue
		}
		if !hour.PublishedAt.Before(f.cut) || !f.provedThrough(m.key, hour.HourUTC) {
			t.published = true
			continue
		}
		seen[hour.HourUTC] = true
		if len(hour.States) == 0 {
			t.unhoured = true
			continue
		}
		for _, state := range hour.States {
			t.counted = true
			t.states[state.State] += state.Ms
			*workPart(&t.parts, state.State) += state.Ms
		}
	}
	if len(seen) == 0 && len(m.periods) > 0 {
		t.unhoured = true
	}
	return t
}

func (f *facts) provedThrough(key SessionKey, hour time.Time) bool {
	proof, held := f.work.proofs[key]
	return !held || hour.Before(proof.completeThrough)
}

func (t *memberTime) add(o memberTime) {
	addParts(&t.parts, o.parts)
	for state, ms := range o.states {
		t.states[state] += ms
	}
	t.counted = t.counted || o.counted
	t.unhoured = t.unhoured || o.unhoured
	t.published = t.published || o.published
}

// sessionMeasure is what one session holds inside the window over the members it is measured
// through: one member for a row, a role or a session of a role, and every member of the session
// in the scope for a total. Its time is one member's where the periods of that member hold all
// the others', the sum where the members' periods are apart, and not known where they overlap
// in part. Its activity and compactions are those of the union of its periods.
type sessionMeasure struct {
	key        SessionKey
	members    []member
	subagent   bool
	unproved   []string
	periods    []activity.Period
	time       memberTime
	overlapped bool
	gaps       []string
	buckets    map[int]*activity.TimelineBucket
	compact    []SessionCompaction
	startedAt  time.Time
	endedAt    *time.Time
}

// partial says that the store measured the session only in part inside the window.
func (s sessionMeasure) partial() bool { return len(s.gaps) > 0 }

func (f *facts) sessionOf(group []member) sessionMeasure {
	s := sessionMeasure{key: group[0].key, members: group, subagent: true, buckets: map[int]*activity.TimelineBucket{},
		time: memberTime{states: map[string]int64{}}, startedAt: group[0].startedAt, endedAt: group[0].endedAt}
	var union []activity.Period
	for _, m := range group {
		s.subagent = s.subagent && m.subagent
		union = append(union, m.periods...)
		s.unproved = append(s.unproved, m.unproved...)
		if m.startedAt.Before(s.startedAt) {
			s.startedAt = m.startedAt
		}
		if !m.ended {
			s.endedAt = nil
		}
	}
	slices.Sort(s.unproved)
	s.unproved = slices.Compact(s.unproved)
	s.periods = mergePeriods(union)
	if len(s.unproved) > 0 {
		s.gaps = append(s.gaps, "the store gives no periods of it at the cut ("+strings.Join(s.unproved, ", ")+")")
		return s
	}
	f.addActivity(&s)
	s.time, s.overlapped = f.sessionTime(group, s.periods)
	s.gaps = f.workGaps(s)
	return s
}

func (f *facts) sessionTime(group []member, union []activity.Period) (memberTime, bool) {
	t := memberTime{states: map[string]int64{}}
	for _, m := range group {
		if periodsEqual(m.periods, union) {
			t.add(f.memberTime(m))
			return t, false
		}
	}
	for i := range group {
		for j := i + 1; j < len(group); j++ {
			if !periodsDisjoint(group[i].periods, group[j].periods) {
				return t, true
			}
		}
	}
	for _, m := range group {
		t.add(f.memberTime(m))
	}
	return t, false
}

// workGaps is why the store measured a session only in part inside the window, as the
// prototype's workIncomplete has it: the session's host has no load committed before the cut, or
// a load of it had not committed at the cut; the classifier has not certified the session; the
// window reaches past the classifier's certified time and the session's end is later than, or
// within OpenSessionMargin of, that time; or the store holds no measured hour of its current tie.
func (f *facts) workGaps(s sessionMeasure) []string {
	var gaps []string
	if _, loaded := f.work.hostThrough[s.key.HostRef]; !loaded {
		gaps = append(gaps, "the store has no committed load of its records before the cut")
	} else if since, held := f.work.hostHeld[s.key.HostRef]; held {
		gaps = append(gaps, "a load of its records began at "+since.UTC().Format(time.RFC3339)+" and had not committed at the cut")
	}
	proof, proved := f.work.proofs[s.key]
	end := f.window.To
	if s.endedAt != nil {
		end = *s.endedAt
	}
	switch {
	case !proved:
		gaps = append(gaps, "it is waiting for the classifier")
	case f.window.To.After(proof.completeThrough) && end.After(proof.completeThrough.Add(-OpenSessionMargin)):
		gaps = append(gaps, "the classifier certified it only through "+proof.completeThrough.UTC().Format(time.RFC3339))
	}
	if s.time.published {
		gaps = append(gaps, "the store measured an hour of its work after the cut or past the classifier's certified time")
	}
	if s.time.unhoured {
		gaps = append(gaps, "the store holds no measured hour of its current tie")
	}
	return gaps
}

// addActivity counts the session in each bucket that holds one of its recorded instants inside
// its periods: the first and the last record of each minute, as the prototype's activity points
// are, and each compaction, which also adds to the bucket's compactions. A session counts once
// in a bucket. The session's compactions are every one inside the window, as the prototype's
// marker query reads them, also one outside its periods.
func (f *facts) addActivity(s *sessionMeasure) {
	mark := func(at time.Time) (int, bool) {
		if !periodsHold(s.periods, at) {
			return 0, false
		}
		bucket, held := activity.TimelineBucketOf(f.window, at)
		if !held {
			return 0, false
		}
		if s.buckets[bucket] == nil {
			s.buckets[bucket] = &activity.TimelineBucket{Bucket: bucket, Sessions: 1}
			if s.subagent {
				s.buckets[bucket].Subagents = 1
			}
		}
		return bucket, true
	}
	for _, minute := range f.minutes[s.key] {
		mark(minute.FirstEventAt)
		mark(minute.LastEventAt)
	}
	seen := map[string]bool{}
	for _, c := range f.compactions[s.key] {
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		if _, inside := activity.TimelineBucketOf(f.window, c.At); !inside {
			continue
		}
		s.compact = append(s.compact, c)
		if bucket, held := mark(c.At); held {
			s.buckets[bucket].Compactions++
		}
	}
}

// sessions measures each session of the members once, in host and session order.
func (f *facts) sessions(members []member) []sessionMeasure {
	groups := map[SessionKey][]member{}
	for _, m := range members {
		groups[m.key] = append(groups[m.key], m)
	}
	out := make([]sessionMeasure, 0, len(groups))
	for _, group := range groups {
		out = append(out, f.sessionOf(group))
	}
	slices.SortFunc(out, func(a, b sessionMeasure) int { return compareKeys(a.key, b.key) })
	return out
}

// figures is the measures of a row, a total, a role or a session as the answer states them,
// each figure beside the Unknown that says why it is null, with the claim of each source and the
// effort that orders rows and roles.
type figures struct {
	sessions, agents, subagents, compactions, partial      *int
	sessionsU, agentsU, subagentsU, compactionsU, partialU *activity.Unknown
	activeMs                                               *int64
	activeMsU                                              *activity.Unknown
	timeByPart                                             *activity.TimelineParts
	timeByPartU                                            *activity.Unknown
	timeByState                                            map[string]int64
	timeByStateU                                           *activity.Unknown
	through                                                *time.Time
	throughU                                               *activity.Unknown
	activity                                               []activity.TimelineBucket
	activityU                                              *activity.Unknown
	coverage                                               []activity.Coverage
	effort                                                 int64
}

// unknownFigures is the figures of a read whose store figures are all null for one reason: no
// telemetry reader, or a store read that failed.
func unknownFigures(reason, detail string) figures {
	u := func() *activity.Unknown { return activity.NewUnknown(reason, detail) }
	return figures{
		sessionsU: u(), agentsU: u(), subagentsU: u(), compactionsU: u(), partialU: u(), activeMsU: u(),
		timeByPartU: u(), timeByStateU: u(), throughU: u(), activityU: u(),
		activity: []activity.TimelineBucket{},
		coverage: []activity.Coverage{
			{Source: CoverageTies, State: activity.NoCoverage, Detail: new(detail)},
			{Source: CoverageHours, State: activity.NoCoverage, Detail: new(detail)},
			{Source: CoverageActivity, State: activity.NoCoverage, Detail: new(detail)},
		},
	}
}

// figuresOf states the sessions by the claim rules. The counts of sessions are known wherever
// the store answered the ties. A session whose periods the store cannot give counts and gives no
// time and no activity: every time, activity and compaction figure is then null beside
// ReasonMembershipNotProved with the store's reasons. A time figure stays a number where a
// measured session gives it, and is null beside ReasonNotMeasured where a session is measured
// only in part and none gives any; ActiveMs is null where it would read 0 and a session is
// measured only in part, as the prototype's timeIsUnknown has it. ActivityThrough is the window's
// end where no session belongs.
func (f *facts) figuresOf(sessions []sessionMeasure) figures {
	out := figures{timeByState: map[string]int64{}, activity: []activity.TimelineBucket{}}
	var agents, subagents, compactions, partial, overlapped int
	var unproved []string
	var unprovedSessions int
	t := memberTime{states: map[string]int64{}}
	buckets := map[int]*activity.TimelineBucket{}
	for _, s := range sessions {
		if s.subagent {
			subagents++
		} else {
			agents++
		}
		if s.partial() {
			partial++
		}
		if len(s.unproved) > 0 {
			unprovedSessions++
			unproved = append(unproved, s.unproved...)
			continue
		}
		if s.overlapped {
			overlapped++
		}
		compactions += len(s.compact)
		t.add(s.time)
		for bucket, b := range s.buckets {
			if buckets[bucket] == nil {
				buckets[bucket] = &activity.TimelineBucket{Bucket: bucket}
			}
			buckets[bucket].Sessions += b.Sessions
			buckets[bucket].Subagents += b.Subagents
			buckets[bucket].Compactions += b.Compactions
		}
	}
	out.sessions, out.agents, out.subagents, out.partial = new(len(sessions)), new(agents), new(subagents), new(partial)
	cut := f.cut
	out.coverage = append(out.coverage, activity.Coverage{Source: CoverageTies, Through: &cut, State: activity.Complete})
	out.through, out.throughU = f.activityThrough(sessions)
	if unprovedSessions > 0 {
		slices.Sort(unproved)
		detail := fmt.Sprintf("The store gives no periods at the cut for %s of %s (%s), so their time and activity are not known.",
			countText(unprovedSessions, "session"), countText(len(sessions), "session"), strings.Join(slices.Compact(unproved), ", "))
		u := func() *activity.Unknown { return activity.NewUnknown(activity.ReasonMembershipNotProved, detail) }
		out.compactionsU, out.activeMsU, out.timeByPartU, out.timeByStateU, out.activityU = u(), u(), u(), u(), u()
		out.timeByState = nil
		out.coverage = append(out.coverage,
			activity.Coverage{Source: CoverageHours, State: activity.NoCoverage, Detail: &detail},
			activity.Coverage{Source: CoverageActivity, State: activity.NoCoverage, Detail: &detail})
		return out
	}
	out.compactions = new(compactions)
	out.activity = bucketList(buckets)
	out.coverage = append(out.coverage, f.activityCoverage())
	switch {
	case overlapped > 0:
		detail := fmt.Sprintf("%s of %s %s periods of two issues that overlap in part, and the store's hours do not split a session's time at the overlap.",
			countText(overlapped, "session"), countText(len(sessions), "session"), verb(overlapped, "holds", "hold"))
		u := func() *activity.Unknown { return activity.NewUnknown(ReasonSharedTimeNotSplit, detail) }
		out.activeMsU, out.timeByPartU, out.timeByStateU = u(), u(), u()
		out.timeByState = nil
		out.coverage = append(out.coverage, activity.Coverage{Source: CoverageHours, State: activity.NoCoverage, Detail: &detail})
		return out
	case partial > 0 && !t.counted:
		detail := fmt.Sprintf("The store has measured none of the work of %s of %s.", countText(partial, "session"), countText(len(sessions), "session"))
		u := func() *activity.Unknown { return activity.NewUnknown(ReasonNotMeasured, detail) }
		out.activeMsU, out.timeByPartU, out.timeByStateU = u(), u(), u()
		out.timeByState = nil
		out.coverage = append(out.coverage, activity.Coverage{Source: CoverageHours, State: activity.NoCoverage, Detail: &detail})
		return out
	}
	parts := t.parts
	out.timeByPart, out.timeByState, out.effort = &parts, t.states, parts.Work
	if partial > 0 {
		detail := fmt.Sprintf("%s of %s with incomplete work coverage: the sums hold only the work the store measured.",
			countText(partial, "session"), countText(len(sessions), "session"))
		out.coverage = append(out.coverage, activity.Coverage{Source: CoverageHours, Through: &cut, State: activity.Partial, Detail: &detail})
		if parts.Work == 0 {
			out.activeMsU = activity.NewUnknown(ReasonNotMeasured, detail)
			return out
		}
	} else {
		out.coverage = append(out.coverage, activity.Coverage{Source: CoverageHours, Through: &cut, State: activity.Complete})
	}
	if parts.Work == 0 && parts.Unknown > 0 {
		detail := "The classifier named no state the work parts hold for the time the store measured."
		out.activeMsU = activity.NewUnknown(ReasonNotMeasured, detail)
		return out
	}
	out.activeMs = new(parts.Work)
	return out
}

// activityThrough is the instant through which the store holds the activity of the sessions, as
// the prototype's workCutoffSql gives it: the earliest newest committed load of their hosts,
// leaving out a host whose newest committed load and whose sessions' ends are all more than
// IdleHostMargin before the window's end, and the window's end when every host is left out or no
// session belongs. A host with no committed load, or with a load that had begun and not committed
// at the cut, makes it unknown.
func (f *facts) activityThrough(sessions []sessionMeasure) (*time.Time, *activity.Unknown) {
	hostRefs := map[string]bool{}
	for _, s := range sessions {
		hostRefs[s.key.HostRef] = true
	}
	var through *time.Time
	idleBefore := f.window.To.Add(-IdleHostMargin)
	for _, hostRef := range slices.Sorted(mapsKeys(hostRefs)) {
		loaded, ok := f.work.hostThrough[hostRef]
		if !ok {
			return nil, activity.NewUnknown(ReasonNotLoaded, "The store has no load of these sessions committed before the cut.")
		}
		if since, held := f.work.hostHeld[hostRef]; held {
			return nil, activity.NewUnknown(ReasonNotLoaded,
				"A load of these sessions began at "+since.UTC().Format(time.RFC3339)+" and had not committed at the cut.")
		}
		if loaded.Before(idleBefore) && f.hostEndsBefore(hostRef, idleBefore) {
			continue
		}
		if through == nil || loaded.Before(*through) {
			through = new(loaded)
		}
	}
	if through == nil {
		through = new(f.window.To)
	}
	return through, nil
}

func (f *facts) hostEndsBefore(hostRef string, at time.Time) bool {
	for _, m := range f.members {
		if m.key.HostRef == hostRef && (!m.ended || !m.endedAt.Before(at)) {
			return false
		}
	}
	return true
}

// activityCoverage is the claim of the activity buckets: complete, or partial for a window
// shorter than a minute, in which a minute's first and last record can both fall outside the
// window while records between them fall inside it.
func (f *facts) activityCoverage() activity.Coverage {
	cut := f.cut
	if f.window.To.Sub(f.window.From) < time.Minute {
		detail := "Density can miss activity in windows shorter than one minute."
		return activity.Coverage{Source: CoverageActivity, Through: &cut, State: activity.Partial, Detail: &detail}
	}
	return activity.Coverage{Source: CoverageActivity, Through: &cut, State: activity.Complete}
}

func bucketList(buckets map[int]*activity.TimelineBucket) []activity.TimelineBucket {
	list := make([]activity.TimelineBucket, 0, len(buckets))
	for _, b := range buckets {
		list = append(list, *b)
	}
	slices.SortFunc(list, func(a, b activity.TimelineBucket) int { return cmp.Compare(a.Bucket, b.Bucket) })
	return list
}

func countText(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func verb(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func mapsKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}
