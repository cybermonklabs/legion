package activitytimeline

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// ErrSessionNotFound means that the viewer reaches the session neither way inside the window: no
// link of an issue of its scope ties it, and no stage visit of such an issue names it on its host.
// The session may not exist, may belong to another project, or may be tied only to issues the
// viewer does not read; the deployment may set no store that could prove the tie. The route
// answers 404 with the same words for each of them.
var ErrSessionNotFound = errors.New("activitytimeline: no issue of the scope reaches the session in the window")

const (
	// TranscriptLimit is the number of transcript entries a page holds when the request names no
	// limit.
	TranscriptLimit = 50
	// MaxTranscriptLimit is the most transcript entries one page holds.
	MaxTranscriptLimit = 200
)

const (
	// ReasonCallTimeUnknown is the reason of a list of tool calls or skill reads that may miss a
	// call the store holds with no start time, which no window can be said to hold or not.
	ReasonCallTimeUnknown = "call_time_unknown"
	// ReasonNotClassified is the reason of a session's time when the store holds no classifier set
	// of the counted outcome for it at the cut.
	ReasonNotClassified = "not_classified"
	// ReasonRowsLoading is the reason of a part of a session whose rows a batch the cut does not
	// hold is still loading: the part answers the rows the cut holds and may miss others.
	ReasonRowsLoading = "rows_loading"
	// ReasonRowsReplaced is the reason of a part of a session whose rows the cut holds a later
	// batch may have replaced.
	ReasonRowsReplaced = "rows_replaced"
	// ReasonRowsChanged is the reason of a part of a session that the store reset or invalidated
	// after the cut: the part is empty.
	ReasonRowsChanged = "rows_changed"
	// ReasonNoSessionRow is the reason of a session's time when a batch the cut holds names the
	// session and the store holds no row of it.
	ReasonNoSessionRow = "no_session_row"
)

const (
	// CoverageSessionsLoading is the Coverage source of a session with no row the cut holds, or of
	// sessions below it whose rows are still loading.
	CoverageSessionsLoading = "sessions loading"
	// CoverageSessionsReplaced is the Coverage source of a session, or of sessions below it, whose
	// row the cut holds a later batch replaced.
	CoverageSessionsReplaced = "sessions replaced after the cut"
	// CoverageNoSessionRow is the Coverage source of a session that a batch the cut holds names and
	// the store holds no row of.
	CoverageNoSessionRow = "sessions with no session row"
)

// SessionRead is what the route hands a SessionReader: the session the path names, the checked
// window, the parts the query asks for (the Include values), where the transcript page starts and
// how many entries it holds (TranscriptLimit when Limit is 0), the viewer's scope at the start of
// the request and a Recheck of it, the store's session ties, and Now, the cut every figure is read
// through: the request's cut, or else its clock. Store nil is a deployment with no telemetry
// reader: no tie can prove that the viewer reaches the session, so the reader answers
// ErrSessionNotFound.
type SessionRead struct {
	HostRef   string
	SessionID string
	Window    activity.Window
	Include   []string
	After     TranscriptCursor
	Limit     int
	Scope     activity.Scope
	Recheck   func(context.Context) (activity.Scope, error)
	Store     activity.Store
	Now       time.Time
}

// SessionReader answers GET /api/v2/sessions/{host_ref}/{id}/activity. It answers ErrSessionNotFound
// when the viewer reaches the session neither way, activity.ErrOutOfReach when the viewer lost
// the project during the read, and another error when the reach could not be read; a later store
// read that fails leaves its part empty beside an Unknown.
type SessionReader func(ctx context.Context, read SessionRead) (SessionDetail, error)

// Session is the reader of one session's activity over the store's views.
//
// Reach: the reader reads the ties of the scope's issues for the session's one ID on its host
// reference (activity.Store.SessionTies) and keeps those of the scope's issues; a session one of
// them ties has Reach ReachLink. Otherwise it reads the stage visits of the scope's issues inside
// the window (Views.StageVisits), and a session that a visit other than a check names, in Session
// or Sessions, has Reach ReachVisit, the stage of its newest visit as its role, and a committed
// batch on the path's host reference as the proof of its host reference. A session reached
// neither way is ErrSessionNotFound, before any view is read for it. The views give the sessions
// this reader may show, so a visit's session the views do not give is ErrSessionNotFound too, in
// the same words as a session that does not exist. Where a view does not admit a part of a
// session the ties give, that part is empty or null beside activity.ReasonNotGranted. The reader
// calls Recheck before each further store read and before it answers; a scope that no longer
// holds an issue that reaches the session is ErrSessionNotFound.
//
// The cut: every row of a view counts only when the load of its batch ended before Now, above its
// file's reset floor (sessionCut). The session's row is the newest the cut holds; a session with
// no such row, or whose row a later batch replaced, carries a Coverage that says so and its time
// is unknown. A session the store reset or invalidated after the cut answers its compactions,
// tool calls, skills, time and transcript empty or null beside ReasonRowsChanged.
//
// The sessions below it, which Views.Sessions answers one level deep, are tied the same way: a
// child that no issue of the scope ties is named by its host reference and ID alone, and the
// reader reads
// none of its compactions, tool calls or transcript. The header and Subagents are always
// answered, and so are ActiveMs and TimeByPart: the classifier set that the cut holds
// (sessionCut.Set), whose counted intervals of the clock CountedClock are clipped to the set's
// frontier and to the window and named by their state (WorkTimeClassifier); ActiveMs is the Work
// part. Time inside the session's span that no counted interval holds is ResidualGap between the
// set's first and last interval and OutsideClassifier beside them; an open session's span ends at
// the window's end or the cut, whichever is first. A tie whose PeriodsUnknown is set leaves the
// time and the intervals unknown with the store's reason. Compactions, tool calls (with the skill
// reads of the session and of its tied children), intervals and the transcript are answered when
// Include names them, and null when it does not. A tool call's version is its newest committed
// (rev, batch), and its skills are those of the split whose digest its result names. The
// transcript is the only part that holds content; where its view is refused or not granted, the
// detail answers every other part and says why beside the transcript.
//
// A nil views is a deployment with no reader of the store's views: the detail names a linked
// session, its issues, its role and its times from the ties alone, and every other figure is
// unknown with activity.ReasonNotConfigured.
func Session(views SessionViews) SessionReader {
	return func(ctx context.Context, read SessionRead) (SessionDetail, error) {
		if read.Limit <= 0 {
			read.Limit = TranscriptLimit
		}
		run := &sessionRun{read: read, scope: read.Scope, key: SessionKey{HostRef: read.HostRef, SessionID: read.SessionID}}
		if views != nil {
			run.views = recheckedViews{views: views, run: run}
		}
		return run.detail(ctx)
	}
}

type sessionRun struct {
	views    SessionViews
	read     SessionRead
	scope    activity.Scope
	key      SessionKey
	reach    string
	ties     []activity.SessionTie
	visits   []StageVisit
	cut      sessionCut
	own      rowAtCut
	ownRead  bool
	timeGone *activity.Unknown
	failed   []string
	notes    []string
	coverage []activity.Coverage
}

type subagent struct {
	row         SessionRow
	ties        []activity.SessionTie
	compactions int
}

type callState struct {
	changed  bool
	loading  bool
	replaced bool
	undated  bool
}

func (r *sessionRun) detail(ctx context.Context) (SessionDetail, error) {
	if r.read.Store == nil {
		return SessionDetail{}, ErrSessionNotFound
	}
	ties, err := r.tiesOf(ctx, []string{r.key.SessionID})
	if err != nil {
		if stopsRead(ctx, err) {
			return SessionDetail{}, err
		}
		return SessionDetail{}, fmt.Errorf("read the ties of session %s: %w", r.key.SessionID, err)
	}
	r.ties = ties[r.key.SessionID]
	if len(r.ties) > 0 {
		r.reach = ReachLink
	} else if r.views == nil {
		return SessionDetail{}, ErrSessionNotFound
	} else if err := r.readVisits(ctx); err != nil {
		return SessionDetail{}, err
	}
	d := r.header()
	if r.views == nil {
		text := "The deployment sets no reader of the transcript store's session views."
		r.unknownParts(&d, activity.NewUnknown(activity.ReasonNotConfigured, text))
		d.Telemetry = activity.Telemetry{State: activity.TelemetryNotConfigured, Note: &text}
		return r.answer(ctx, d, nil)
	}
	if r.cut, err = readSessionCut(ctx, r.views, r.scope, []SessionKey{r.key}, r.read.Now); err != nil {
		if stopsRead(ctx, err) {
			return SessionDetail{}, err
		}
		if r.reach == ReachVisit {
			if errors.Is(err, ErrViewNotGranted) {
				return SessionDetail{}, ErrSessionNotFound
			}
			return SessionDetail{}, fmt.Errorf("read the batches of session %s: %w", r.key.SessionID, err)
		}
		r.unknownParts(&d, r.refused("the batches", err))
		return r.answer(ctx, d, nil)
	}
	if _, named := r.cut.Named(r.key); r.reach == ReachVisit && !named {
		return SessionDetail{}, ErrSessionNotFound
	}
	children, err := r.tree(ctx, &d)
	if err != nil {
		return SessionDetail{}, err
	}
	if err := r.compactions(ctx, &d, children); err != nil {
		return SessionDetail{}, err
	}
	if r.includes(IncludeToolCalls) {
		if err := r.toolCalls(ctx, &d, children); err != nil {
			return SessionDetail{}, err
		}
	}
	if err := r.time(ctx, &d); err != nil {
		return SessionDetail{}, err
	}
	if r.includes(IncludeTranscript) {
		if err := r.transcript(ctx, &d); err != nil {
			return SessionDetail{}, err
		}
	}
	return r.answer(ctx, d, children)
}

func (r *sessionRun) readVisits(ctx context.Context) error {
	visits, err := r.views.StageVisits(ctx, r.scope, r.read.Window)
	if err != nil {
		if stopsRead(ctx, err) {
			return err
		}
		return fmt.Errorf("read the stage visits of the scope: %w", err)
	}
	for _, visit := range visits {
		if strings.HasPrefix(visit.VisitID, "check/") || !visit.StartedAt.Before(r.read.Window.To) ||
			(visit.EndedAt != nil && visit.EndedAt.Before(r.read.Window.From)) {
			continue
		}
		if visit.Session == r.key.SessionID || slices.Contains(visit.Sessions, r.key.SessionID) {
			r.visits = append(r.visits, visit)
		}
	}
	r.reach = ReachVisit
	if len(r.issues()) == 0 {
		return ErrSessionNotFound
	}
	return nil
}

// ReasonNotRead is the reason of a field of the session detail that this part does not read yet:
// its source is named in the contract and no reader of it is wired, so the field is null, or an
// empty list, beside this reason, never 0 and never a list that looks complete.
const ReasonNotRead = "not_read"

func (r *sessionRun) partsNotRead(d *SessionDetail) {
	d.BucketMs, d.Buckets = activity.TimelineBucketMs(r.read.Window), activity.TimelineBucketCount
	d.LastEventAtUnknown = dispatchRecordNotRead()
	d.Now, d.NowUnknown = nil, nowNotKnown()
	d.Events, d.EventsUnknown = []activity.TimelineMark{}, dispatchRecordNotRead()
	d.Activity, d.ActivityUnknown = []activity.TimelineBucket{}, spansNotRead()
	d.TimeByStateUnknown = spansNotRead()
	d.LongestToolCalls, d.LongestToolCallsUnknown = []SessionToolCall{}, spansNotRead()
}

// ReasonNowNotKnown is the reason of what a session does at the cut. A span is written when it
// ends, so a step that runs now is in no span, and this answer never guesses one.
const ReasonNowNotKnown = "now_not_known"

func dispatchRecordNotRead() *activity.Unknown {
	return activity.NewUnknown(ReasonNotRead, "Dispatch's own record of this session is not read yet, so this field has no value.")
}

func spansNotRead() *activity.Unknown {
	return activity.NewUnknown(ReasonNotRead, "The spans of this session are not read yet, so this field has no value.")
}

func nowNotKnown() *activity.Unknown {
	return activity.NewUnknown(ReasonNowNotKnown, "A span is written when it ends, so what this session does now is not known.")
}

func agentPartsNotRead(agent *SessionAgent) {
	agent.NowUnknown = nowNotKnown()
	agent.Activity, agent.ActivityUnknown = []activity.TimelineBucket{}, spansNotRead()
}

func (r *sessionRun) header() SessionDetail {
	d := SessionDetail{
		HostRef:    r.key.HostRef,
		SessionID:  r.key.SessionID,
		Reach:      r.reach,
		ObservedAt: r.read.Now,
		Issues:     r.issues(),
		Window:     r.read.Window,
		Subagents:  []SessionAgent{},
		Telemetry:  activity.Telemetry{State: activity.TelemetryConfigured},
		Coverage:   []activity.Coverage{},
	}
	r.partsNotRead(&d)
	if r.reach == ReachLink {
		first := r.ties[0]
		d.WorkerRole, d.StartedAt, d.EndedAt = first.WorkerRole, new(first.StartedAt), first.EndedAt
		return d
	}
	newest := r.visits[0]
	for _, visit := range r.visits[1:] {
		if c := cmp.Or(visit.StartedAt.Compare(newest.StartedAt), cmp.Compare(visit.VisitID, newest.VisitID)); c > 0 {
			newest = visit
		}
	}
	d.WorkerRole = newest.Stage
	return d
}

func (r *sessionRun) unknownParts(d *SessionDetail, unknown *activity.Unknown) {
	d.ActiveMsUnknown, d.TimeByPartUnknown, d.SubagentsUnknown = unknown, unknown, unknown
	if r.includes(IncludeCompactions) {
		d.Compactions, d.CompactionsUnknown = []SessionEvent{}, unknown
	}
	if r.includes(IncludeToolCalls) {
		d.ToolCalls, d.ToolCallsUnknown = []SessionToolCall{}, unknown
		d.Skills, d.SkillsUnknown = []SessionSkillRead{}, unknown
	}
	if r.includes(IncludeIntervals) {
		d.Intervals, d.IntervalsUnknown = []SessionInterval{}, unknown
	}
	if r.includes(IncludeTranscript) {
		d.Transcript, d.TranscriptUnknown = []SessionEntry{}, unknown
	}
}

func (r *sessionRun) tree(ctx context.Context, d *SessionDetail) ([]subagent, error) {
	rows, err := r.views.Sessions(ctx, r.scope, []SessionKey{r.key}, true)
	if err != nil {
		if stopsRead(ctx, err) {
			return nil, err
		}
		unknown := r.refused("the sessions", err)
		d.SubagentsUnknown, r.timeGone = unknown, unknown
		return nil, nil
	}
	r.own = r.cut.Row(r.key, rows)
	if r.own.kept {
		d.ParentSession, d.Role, d.Title = nonEmpty(r.own.row.ParentSession), r.own.row.Role, r.own.row.Title
		if r.own.row.StartedAt != nil {
			d.StartedAt, d.EndedAt = r.own.row.StartedAt, r.own.row.EndedAt
		}
	}
	r.ownCutCoverage(d)
	byKey := map[SessionKey][]SessionRow{}
	for _, row := range rows {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		if row.HostRef == r.key.HostRef && key != r.key {
			byKey[key] = append(byKey[key], row)
		}
	}
	var candidates []SessionKey
	for key, list := range byKey {
		if slices.ContainsFunc(list, r.isChild) {
			candidates = append(candidates, key)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	slices.SortFunc(candidates, func(a, b SessionKey) int { return cmp.Compare(a.SessionID, b.SessionID) })
	below, err := readSessionCut(ctx, r.views, r.scope, candidates, r.read.Now)
	if err != nil {
		if stopsRead(ctx, err) {
			return nil, err
		}
		d.SubagentsUnknown = r.refused("the batches of the sessions below this one", err)
		return nil, nil
	}
	r.cut = r.cut.with(below)
	var children []subagent
	var ids []string
	loading, replaced := 0, 0
	for _, key := range candidates {
		at := r.cut.Row(key, byKey[key])
		switch {
		case at.state == ReasonRowsReplaced:
			replaced++
			continue
		case !at.kept || !r.isChild(at.row):
			if slices.ContainsFunc(byKey[key], func(row SessionRow) bool { return r.isChild(row) && !r.cut.Committed(row.HostRef, row.Batch) }) {
				loading++
			}
			continue
		}
		from := r.read.Window.From
		if at.row.StartedAt != nil {
			from = *at.row.StartedAt
		}
		if !r.read.Window.Touches(from, at.row.EndedAt) {
			continue
		}
		children = append(children, subagent{row: at.row})
		ids = append(ids, key.SessionID)
	}
	through := r.read.Now
	if loading > 0 {
		r.coverage = append(r.coverage, activity.Coverage{Source: CoverageSessionsLoading, Through: &through, State: activity.Partial,
			Detail: new(fmt.Sprintf("%s below this session %s no row the cut holds yet, so the list leaves %s out.", sessionCount(loading), pluralWord(loading, "has", "have"), pluralWord(loading, "it", "them")))})
	}
	if replaced > 0 {
		r.coverage = append(r.coverage, activity.Coverage{Source: CoverageSessionsReplaced, Through: &through, State: activity.Partial,
			Detail: new(fmt.Sprintf("The store holds only later rows of %s below this session, so the list leaves %s out.", sessionCount(replaced), pluralWord(replaced, "it", "them")))})
	}
	if len(children) == 0 {
		return nil, nil
	}
	if err := r.recheck(ctx); err != nil {
		return nil, err
	}
	ties, err := r.tiesOf(ctx, ids)
	if err != nil {
		if stopsRead(ctx, err) {
			return nil, err
		}
		d.SubagentsUnknown = r.refused("the ties of the sessions below this one", err)
		return nil, nil
	}
	for i := range children {
		children[i].ties = ties[children[i].row.SessionID]
	}
	return children, nil
}

func (r *sessionRun) isChild(row SessionRow) bool {
	parent := nonEmpty(row.ParentSession)
	return parent != nil && *parent == r.key.SessionID
}

func (r *sessionRun) ownCutCoverage(d *SessionDetail) {
	var source, why string
	switch r.own.state {
	case "":
		return
	case ReasonRowsReplaced:
		source, why = CoverageSessionsReplaced, "the store holds only later session rows"
	case ReasonNoSessionRow:
		source, why = CoverageNoSessionRow, "a committed batch names the session but the store holds no session row"
	default:
		source, why = CoverageSessionsLoading, "the store has no committed session row yet"
	}
	detail := fmt.Sprintf("The session is reached through an issue, but %s. Its activity at the cut is unknown.", why)
	d.CutCoverage = &CutCoverage{State: "unknown", Detail: detail}
	r.coverage = append(r.coverage, activity.Coverage{Source: source, State: activity.NoCoverage, Detail: &detail})
}

func (r *sessionRun) compactions(ctx context.Context, d *SessionDetail, children []subagent) error {
	keys := r.withTied(children)
	if !r.includes(IncludeCompactions) && len(keys) == 1 {
		return nil
	}
	var rows []SessionCompaction
	err := eachChunk(keys, func(chunk []SessionKey) error {
		read, err := r.views.Compactions(ctx, r.scope, chunk, r.read.Window)
		rows = append(rows, read...)
		return err
	})
	if err != nil {
		if stopsRead(ctx, err) {
			return err
		}
		unknown := r.refused("the compactions", err)
		if r.includes(IncludeCompactions) {
			d.Compactions, d.CompactionsUnknown = []SessionEvent{}, unknown
		}
		if len(keys) > 1 && d.SubagentsUnknown == nil {
			d.SubagentsUnknown = unknown
		}
		return nil
	}
	wanted := keySet(keys)
	counts := map[SessionKey]int{}
	own := []SessionEvent{}
	for _, row := range rows {
		key := SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}
		if !wanted[key] || !r.read.Window.Holds(row.At) || !r.cut.Committed(row.HostRef, row.Batch) || row.Batch < r.cut.Floor(key, row.RawFileHash) {
			continue
		}
		counts[key]++
		if key == r.key {
			own = append(own, SessionEvent{ID: row.ID, At: row.At})
		}
	}
	slices.SortFunc(own, func(a, b SessionEvent) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	if r.includes(IncludeCompactions) {
		d.Compactions = own
		if r.cut.Changed(r.key) {
			d.Compactions, d.CompactionsUnknown = []SessionEvent{}, changedUnknown("compactions")
		}
	}
	for i := range children {
		children[i].compactions = counts[SessionKey{HostRef: children[i].row.HostRef, SessionID: children[i].row.SessionID}]
	}
	return nil
}

func (r *sessionRun) toolCalls(ctx context.Context, d *SessionDetail, children []subagent) error {
	keys := r.withTied(children)
	var rows []ToolCallRow
	err := eachChunk(keys, func(chunk []SessionKey) error {
		read, err := r.views.ToolCalls(ctx, r.scope, chunk, r.read.Window)
		rows = append(rows, read...)
		return err
	})
	if err != nil {
		if stopsRead(ctx, err) {
			return err
		}
		unknown := r.refused("the tool calls", err)
		d.ToolCalls, d.ToolCallsUnknown = []SessionToolCall{}, unknown
		d.Skills, d.SkillsUnknown = []SessionSkillRead{}, unknown
		return nil
	}
	kept, states := r.committedCalls(rows, keySet(keys))
	loads, err := r.splitLoads(ctx, kept)
	if err != nil {
		return err
	}
	type skillRead struct {
		read  SessionSkillRead
		call  string
		index int
	}
	calls := []SessionToolCall{}
	var reads []skillRead
	for _, row := range kept {
		callLoads := loads[callKey{SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}, row.CallID}]
		if row.SessionID == r.key.SessionID && r.read.Window.Touches(*row.StartedAt, row.EndedAt) {
			calls = append(calls, SessionToolCall{
				CallID: row.CallID, HostRef: row.HostRef, SessionID: row.SessionID, Tool: row.Tool, Class: row.Class,
				StartedAt: row.StartedAt, EndedAt: row.EndedAt, IsError: row.IsError, ExitCode: row.ExitCode,
				IsAsync: row.IsAsync, SkillLoads: callLoads,
			})
		}
		if !r.read.Window.Holds(*row.StartedAt) {
			continue
		}
		for i, load := range callLoads {
			reads = append(reads, skillRead{read: SessionSkillRead{
				Name: load.Name, Method: load.Method, Partial: load.Partial, At: *row.StartedAt,
				HostRef: row.HostRef, SessionID: row.SessionID,
			}, call: row.CallID, index: i})
		}
	}
	slices.SortFunc(calls, func(a, b SessionToolCall) int {
		return cmp.Or(a.StartedAt.Compare(*b.StartedAt), cmp.Compare(a.CallID, b.CallID))
	})
	slices.SortFunc(reads, func(a, b skillRead) int {
		return cmp.Or(a.read.At.Compare(b.read.At), cmp.Compare(a.read.HostRef, b.read.HostRef),
			cmp.Compare(a.read.SessionID, b.read.SessionID), cmp.Compare(a.call, b.call), cmp.Compare(a.index, b.index))
	})
	skills := make([]SessionSkillRead, 0, len(reads))
	for _, read := range reads {
		skills = append(skills, read.read)
	}
	d.ToolCalls, d.Skills = calls, skills
	var all callState
	for _, state := range states {
		all.changed = all.changed || state.changed
		all.loading = all.loading || state.loading
		all.replaced = all.replaced || state.replaced
		all.undated = all.undated || state.undated
	}
	own := states[r.key]
	if own.changed {
		d.ToolCalls = []SessionToolCall{}
	}
	d.ToolCallsUnknown = own.unknown("tool calls", "a call of this session")
	d.SkillsUnknown = all.unknown("skill reads", "a call of this session or of a session below it")
	return nil
}

type callKey struct {
	session SessionKey
	call    string
}

func (r *sessionRun) committedCalls(rows []ToolCallRow, wanted map[SessionKey]bool) ([]ToolCallRow, map[SessionKey]callState) {
	type versions struct {
		retained       ToolCallRow
		committed      int
		newer          int
		pending        bool
		pendingUndated bool
	}
	byCall := map[callKey]*versions{}
	for _, row := range rows {
		key := callKey{SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}, row.CallID}
		if !wanted[key.session] || row.Batch < r.cut.Floor(key.session, row.RawFileHash) {
			continue
		}
		v := byCall[key]
		if v == nil {
			v = &versions{}
			byCall[key] = v
		}
		if !r.cut.Committed(row.HostRef, row.Batch) {
			v.newer++
			v.pendingUndated = v.pendingUndated || row.StartedAt == nil
			v.pending = v.pending || (row.StartedAt != nil && r.read.Window.Touches(*row.StartedAt, row.EndedAt))
			continue
		}
		if v.committed == 0 || row.Rev > v.retained.Rev || (row.Rev == v.retained.Rev && row.Batch > v.retained.Batch) {
			v.retained = row
		}
		v.committed++
	}
	states := map[SessionKey]callState{}
	for session := range wanted {
		states[session] = callState{changed: r.cut.Changed(session)}
	}
	var kept []ToolCallRow
	for key, v := range byCall {
		state := states[key.session]
		named, isNamed := r.cut.Named(key.session)
		unproved := v.newer > 0 && (v.committed == 0 || !isNamed || v.retained.Batch != named)
		inWindow := v.committed > 0 && (v.retained.StartedAt == nil || r.read.Window.Touches(*v.retained.StartedAt, v.retained.EndedAt))
		state.loading = state.loading || v.pending
		state.undated = state.undated || (!unproved && ((v.committed > 0 && v.retained.StartedAt == nil) || v.pendingUndated))
		state.replaced = state.replaced || (unproved && inWindow)
		states[key.session] = state
		if unproved || v.committed == 0 || v.retained.StartedAt == nil || state.changed {
			continue
		}
		kept = append(kept, v.retained)
	}
	return kept, states
}

func (s callState) unknown(part, whose string) *activity.Unknown {
	switch {
	case s.changed:
		return changedUnknown(part)
	case s.loading:
		return activity.NewUnknown(ReasonRowsLoading, fmt.Sprintf("A batch the cut does not hold is still loading %s, so the list may miss some.", part))
	case s.replaced:
		return activity.NewUnknown(ReasonRowsReplaced, fmt.Sprintf("Later records may have replaced %s the cut holds.", part))
	case s.undated:
		return activity.NewUnknown(ReasonCallTimeUnknown, fmt.Sprintf("The store holds %s with no start time, so the %s may miss one of the window.", whose, part))
	}
	return nil
}

func changedUnknown(part string) *activity.Unknown {
	return activity.NewUnknown(ReasonRowsChanged, fmt.Sprintf("The store reset or invalidated this session after the cut, so its %s at the cut are not known.", part))
}

func (r *sessionRun) splitLoads(ctx context.Context, calls []ToolCallRow) (map[callKey][]SkillLoad, error) {
	loads := make(map[callKey][]SkillLoad, len(calls))
	split := map[SessionKey]bool{}
	var since time.Time
	for _, row := range calls {
		key := callKey{SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}, row.CallID}
		loads[key] = row.SkillLoads
		if loads[key] == nil {
			loads[key] = []SkillLoad{}
		}
		if len(row.SkillSplits) > 0 {
			split[key.session] = true
			if since.IsZero() || row.StartedAt.Before(since) {
				since = *row.StartedAt
			}
		}
	}
	if len(split) == 0 {
		return loads, nil
	}
	keys := make([]SessionKey, 0, len(split))
	for key := range split {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b SessionKey) int {
		return cmp.Or(cmp.Compare(a.HostRef, b.HostRef), cmp.Compare(a.SessionID, b.SessionID))
	})
	var facts []MessageFactRow
	err := eachChunk(keys, func(chunk []SessionKey) error {
		read, err := r.views.MessageFacts(ctx, r.scope, chunk, since)
		facts = append(facts, read...)
		return err
	})
	if err != nil {
		if stopsRead(ctx, err) {
			return nil, err
		}
		r.notes = append(r.notes, "The transcript store refused the read of the tool results, so a read call's skills follow the store's first split of its paths.")
		return loads, nil
	}
	type resultLine struct {
		call callKey
		file uint64
		line int64
	}
	newest := map[resultLine]MessageFactRow{}
	for _, fact := range facts {
		key := SessionKey{HostRef: fact.HostRef, SessionID: fact.SessionID}
		if fact.Kind != "tool_result" || fact.ToolCallID == nil || !r.cut.Committed(fact.HostRef, fact.Batch) || fact.Batch < r.cut.Floor(key, fact.RawFileHash) {
			continue
		}
		line := resultLine{callKey{key, *fact.ToolCallID}, fact.RawFileHash, fact.RawLine}
		if current, seen := newest[line]; !seen || fact.Batch > current.Batch {
			newest[line] = fact
		}
	}
	byCall := map[callKey][]MessageFactRow{}
	for line, fact := range newest {
		byCall[line.call] = append(byCall[line.call], fact)
	}
	for _, row := range calls {
		key := callKey{SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}, row.CallID}
		if len(row.SkillSplits) == 0 {
			continue
		}
		results := byCall[key]
		var digest string
		for _, fact := range results {
			if (row.ResultLine != nil && fact.RawLine == *row.ResultLine) || (row.ResultLine == nil && len(results) == 1) {
				digest = fact.ListDigest
			}
		}
		if digest == "" {
			continue
		}
		for _, split := range row.SkillSplits {
			if split.Digest == digest {
				loads[key] = slices.Clone(split.Loads)
				if loads[key] == nil {
					loads[key] = []SkillLoad{}
				}
				break
			}
		}
	}
	return loads, nil
}

func (r *sessionRun) time(ctx context.Context, d *SessionDetail) error {
	unknown, err := r.measure(ctx, d)
	if err != nil {
		return err
	}
	if unknown != nil {
		d.ActiveMsUnknown, d.TimeByPartUnknown = unknown, unknown
		if r.includes(IncludeIntervals) {
			d.Intervals, d.IntervalsUnknown = []SessionInterval{}, unknown
		}
	}
	return nil
}

func (r *sessionRun) measure(ctx context.Context, d *SessionDetail) (*activity.Unknown, error) {
	switch {
	case r.timeGone != nil:
		return r.timeGone, nil
	case r.cut.Changed(r.key):
		return changedUnknown("time and intervals"), nil
	case r.own.state != "":
		return activity.NewUnknown(r.own.state, "The store holds no row of this session at the cut, so its span and its time at the cut are not known."), nil
	}
	for _, tie := range r.ties {
		if tie.PeriodsUnknown != "" {
			return activity.NewUnknown(tie.PeriodsUnknown,
				"The store's newest build of this session does not cover the window, so its time in the window is not known."), nil
		}
	}
	sets, err := r.views.StateSets(ctx, r.scope, []SessionKey{r.key})
	if err != nil {
		if stopsRead(ctx, err) {
			return nil, err
		}
		return r.refused("the classifier's intervals", err), nil
	}
	set, frontier, found := r.cut.Set(r.key, sets)
	if !found {
		return activity.NewUnknown(ReasonNotClassified, "The store holds no classifier set of this session at the cut."), nil
	}
	counted := countedIntervals(set, frontier)
	parts := sessionParts(r.read.Window, set.Classifier, counted, r.span(d, counted))
	d.TimeByPart, d.ActiveMs = &parts, new(parts.Work)
	if r.includes(IncludeIntervals) {
		d.Intervals = windowIntervals(r.read.Window, counted)
	}
	return nil, nil
}

func (r *sessionRun) span(d *SessionDetail, counted []StateInterval) timeSpan {
	var s timeSpan
	switch {
	case d.StartedAt != nil:
		s.from = *d.StartedAt
	case len(counted) > 0:
		s.from = counted[0].StartedAt
	}
	switch {
	case d.EndedAt != nil:
		s.to = *d.EndedAt
	case r.read.Now.IsZero():
		s.to = r.read.Window.To
	default:
		s.to = earlierOf(r.read.Window.To, r.read.Now)
	}
	return s
}

func (r *sessionRun) transcript(ctx context.Context, d *SessionDetail) error {
	if r.cut.Changed(r.key) {
		d.Transcript, d.TranscriptUnknown = []SessionEntry{}, changedUnknown("transcript entries")
		return nil
	}
	start := r.read.After
	after := start
	entries := []SessionEntry{}
	loading := false
	for len(entries) <= r.read.Limit {
		rows, err := r.transcriptPage(ctx, after, r.read.Limit+1)
		if err != nil {
			if stopsRead(ctx, err) {
				return err
			}
			d.Transcript, d.TranscriptUnknown = []SessionEntry{}, r.refused("the transcript", err)
			return nil
		}
		previous := after
		for _, row := range rows {
			at := TranscriptCursor{At: row.At, EntryID: row.EntryID}
			if compareCursor(at, after) > 0 {
				after = at
			}
			if row.HostRef != r.key.HostRef || row.SessionID != r.key.SessionID || !r.read.Window.Holds(row.At) || !startsAfter(at, start) ||
				row.Batch < r.cut.Floor(r.key, row.RawFileHash) {
				continue
			}
			if !r.cut.Committed(row.HostRef, row.Batch) {
				loading = true
				continue
			}
			entries = append(entries, SessionEntry{EntryID: row.EntryID, Source: row.Source, At: row.At, Kind: row.Kind, Text: row.Text})
		}
		if len(rows) <= r.read.Limit || after == previous {
			break
		}
	}
	slices.SortFunc(entries, func(a, b SessionEntry) int {
		return compareCursor(TranscriptCursor{At: a.At, EntryID: a.EntryID}, TranscriptCursor{At: b.At, EntryID: b.EntryID})
	})
	if len(entries) > r.read.Limit {
		entries = entries[:r.read.Limit]
		last := entries[len(entries)-1]
		d.TranscriptNext = &TranscriptCursor{At: last.At, EntryID: last.EntryID}
	}
	d.Transcript = entries
	if loading {
		d.TranscriptUnknown = activity.NewUnknown(ReasonRowsLoading, "A batch the cut does not hold is still loading entries of this session, so the page may miss some.")
	}
	return nil
}

func (r *sessionRun) transcriptPage(ctx context.Context, after TranscriptCursor, limit int) ([]TranscriptEntry, error) {
	return r.views.TranscriptEntries(ctx, r.scope, []SessionKey{r.key}, r.read.Window, after, limit)
}

func startsAfter(at, cursor TranscriptCursor) bool {
	return cursor == TranscriptCursor{} || compareCursor(at, cursor) > 0
}

func compareCursor(a, b TranscriptCursor) int {
	return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.EntryID, b.EntryID))
}

func (r *sessionRun) answer(ctx context.Context, d SessionDetail, children []subagent) (SessionDetail, error) {
	if err := r.recheck(ctx); err != nil {
		return SessionDetail{}, err
	}
	d.Issues = r.issues()
	d.Coverage = append(d.Coverage, r.coverage...)
	if d.SubagentsUnknown == nil {
		issues := r.scopeIssues()
		for _, c := range children {
			agent := SessionAgent{HostRef: c.row.HostRef, SessionID: c.row.SessionID}
			agentPartsNotRead(&agent)
			if tiedTo(c.ties, issues) {
				agent.Role, agent.Title = c.row.Role, c.row.Title
				agent.StartedAt, agent.EndedAt = c.row.StartedAt, c.row.EndedAt
				agent.Compactions = new(c.compactions)
			} else {
				agent.CompactionsUnknown = activity.NewUnknown(ReasonSessionNotInScope,
					"No issue of the viewer's scope ties this session, so the answer names it and says nothing more of it.")
			}
			d.Subagents = append(d.Subagents, agent)
		}
	}
	if len(r.failed) > 0 {
		note := strings.Join(append([]string{"The transcript store refused the read of " + strings.Join(r.failed, ", ") + "."}, r.notes...), " ")
		d.Telemetry = activity.Telemetry{State: activity.TelemetryFailed, Note: &note}
	} else if len(r.notes) > 0 && d.Telemetry.State == activity.TelemetryConfigured {
		d.Telemetry.Note = new(strings.Join(r.notes, " "))
	}
	return d, nil
}

func (r *sessionRun) refused(part string, err error) *activity.Unknown {
	if errors.Is(err, ErrViewNotGranted) {
		text := "Dispatch's reader of the transcript store may not read " + part + " of this session."
		if !slices.Contains(r.notes, text) {
			r.notes = append(r.notes, text)
		}
		return activity.NewUnknown(activity.ReasonNotGranted, text)
	}
	r.failed = append(r.failed, part)
	return activity.NewUnknown(activity.ReasonStoreRefused, "The transcript store refused the read of "+part+".")
}

func (r *sessionRun) recheck(ctx context.Context) error {
	if r.read.Recheck == nil {
		return nil
	}
	scope, err := r.read.Recheck(ctx)
	if err != nil {
		return err
	}
	r.scope = scope
	if r.reach != "" && len(r.issues()) == 0 {
		return ErrSessionNotFound
	}
	return nil
}

func (r *sessionRun) scopeIssues() map[string]bool {
	issues := make(map[string]bool, len(r.scope.Issues))
	for _, key := range r.scope.Issues {
		issues[key] = true
	}
	return issues
}

func (r *sessionRun) issues() []string {
	scope := r.scopeIssues()
	keys := []string{}
	add := func(key string) {
		if scope[key] && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	if r.reach == ReachVisit {
		for _, visit := range r.visits {
			add(visit.IssueKey)
		}
	} else {
		for _, tie := range r.ties {
			add(tie.IssueKey)
		}
	}
	slices.Sort(keys)
	return keys
}

func (r *sessionRun) includes(part string) bool { return slices.Contains(r.read.Include, part) }

func (r *sessionRun) withTied(children []subagent) []SessionKey {
	keys := []SessionKey{r.key}
	issues := r.scopeIssues()
	for _, c := range children {
		if tiedTo(c.ties, issues) {
			keys = append(keys, SessionKey{HostRef: c.row.HostRef, SessionID: c.row.SessionID})
		}
	}
	return keys
}

func eachChunk(keys []SessionKey, read func([]SessionKey) error) error {
	for start := 0; start < len(keys); start += MaxViewPairs {
		if err := read(keys[start:min(start+MaxViewPairs, len(keys))]); err != nil {
			return err
		}
	}
	return nil
}

func (r *sessionRun) tiesOf(ctx context.Context, ids []string) (map[string][]activity.SessionTie, error) {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	wanted := make(map[string]bool, len(ids))
	for _, id := range ids {
		wanted[id] = true
	}
	ties := map[string][]activity.SessionTie{}
	page := activity.SessionPage{FirstID: ids[0], EndID: ids[len(ids)-1] + "\x00"}
	if err := r.readTies(ctx, page, wanted, ties); err != nil {
		return nil, err
	}
	for id := range ties {
		slices.SortFunc(ties[id], func(a, b activity.SessionTie) int { return cmp.Compare(a.IssueKey, b.IssueKey) })
	}
	return ties, nil
}

func (r *sessionRun) readTies(ctx context.Context, page activity.SessionPage, wanted map[string]bool, into map[string][]activity.SessionTie) error {
	store := r.read.Store
	ties, err := store.SessionTies(ctx, r.scope, r.read.Window, page, r.key.HostRef)
	if err != nil {
		if !store.IsReadLimit(err) {
			return err
		}
		mid, splitErr := store.SessionMidpoint(ctx, r.scope, r.read.Window, page, r.key.HostRef)
		if splitErr != nil {
			return splitErr
		}
		if mid <= page.FirstID || (page.EndID != "" && mid >= page.EndID) {
			return err
		}
		for _, half := range []activity.SessionPage{{FirstID: page.FirstID, EndID: mid}, {FirstID: mid, EndID: page.EndID}} {
			if err := r.recheck(ctx); err != nil {
				return err
			}
			if err := r.readTies(ctx, half, wanted, into); err != nil {
				return err
			}
		}
		return nil
	}
	issues := r.scopeIssues()
	for _, tie := range ties {
		if tie.Host == r.key.HostRef && wanted[tie.SessionID] && issues[tie.IssueKey] {
			into[tie.SessionID] = append(into[tie.SessionID], tie)
		}
	}
	return nil
}

func tiedTo(ties []activity.SessionTie, issues map[string]bool) bool {
	return slices.ContainsFunc(ties, func(tie activity.SessionTie) bool { return issues[tie.IssueKey] })
}

func stopsRead(ctx context.Context, err error) bool {
	return errors.Is(err, activity.ErrOutOfReach) || errors.Is(err, ErrSessionNotFound) || ctx.Err() != nil
}

func nonEmpty(value *string) *string {
	if value == nil || *value == "" {
		return nil
	}
	return value
}

func keySet(keys []SessionKey) map[SessionKey]bool {
	set := make(map[SessionKey]bool, len(keys))
	for _, key := range keys {
		set[key] = true
	}
	return set
}

func sessionCount(n int) string {
	if n == 1 {
		return "1 session"
	}
	return fmt.Sprintf("%d sessions", n)
}

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
