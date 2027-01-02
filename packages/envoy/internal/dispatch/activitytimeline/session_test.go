package activitytimeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

var (
	t0     = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	window = activity.Window{From: t0.Add(time.Minute), To: t0.Add(3 * time.Minute)}
	scope  = activity.Scope{Project: "DEMO", Issues: []string{"DEMO-1", "DEMO-2"}, Visible: []string{"DEMO"}}
	every  = []string{IncludeCompactions, IncludeToolCalls, IncludeIntervals, IncludeTranscript}
)

func ms(n int64) time.Duration { return time.Duration(n) * time.Millisecond }

func tie(issue, id, role string, start time.Time, end *time.Time) activity.SessionTie {
	return activity.SessionTie{IssueKey: issue, Host: "good", SessionID: id, WorkerRole: role, FoundBy: "title", StartedAt: start, EndedAt: end}
}

func sessionRead(store activity.Store, include ...string) SessionRead {
	return SessionRead{
		HostRef: "good", SessionID: "same", Window: window, Include: include, Scope: scope,
		Recheck: func(context.Context) (activity.Scope, error) { return scope, nil },
		Store:   store, Now: t0.Add(10 * time.Minute),
	}
}

func withFieldsNotRead(d SessionDetail) SessionDetail {
	dispatchRecord := activity.NewUnknown(ReasonNotRead, "Dispatch's own record of this session is not read yet, so this field has no value.")
	classifier := activity.NewUnknown(ReasonNotRead, "The source of this session's states over time is not read yet, so this field has no value.")
	d.BucketMs, d.Buckets = activity.TimelineBucketMs(d.Window), activity.TimelineBucketCount
	d.LastEventAtUnknown, d.NowUnknown = dispatchRecord, dispatchRecord
	d.Events, d.EventsUnknown = []activity.TimelineMark{}, dispatchRecord
	d.Activity, d.ActivityUnknown = []activity.TimelineBucket{}, classifier
	d.TimeByStateUnknown = classifier
	d.LongestToolCalls, d.LongestToolCallsUnknown = []SessionToolCall{}, classifier
	for i := range d.Subagents {
		d.Subagents[i].NowUnknown = dispatchRecord
		d.Subagents[i].Activity, d.Subagents[i].ActivityUnknown = []activity.TimelineBucket{}, classifier
	}
	return d
}

func counted(state string, from, to time.Time) StateInterval {
	return StateInterval{State: state, StartedAt: from, EndedAt: to, Clock: CountedClock, Counted: true}
}

func sameTies() []activity.SessionTie {
	return []activity.SessionTie{
		tie("DEMO-2", "same", "lead", t0, new(t0.Add(4*time.Minute))),
		tie("DEMO-1", "same", "lead", t0, new(t0.Add(4*time.Minute))),
		tie("ELSE-1", "same", "lead", t0, new(t0.Add(4*time.Minute))),
	}
}

func equalJSON(t *testing.T, name string, got, want any) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	g, _ := json.MarshalIndent(got, "", "  ")
	w, _ := json.MarshalIndent(want, "", "  ")
	t.Errorf("%s:\ngot  %s\nwant %s", name, g, w)
}

func fullFixture() (*fakeStore, *fakeViews) {
	store := &fakeStore{ties: append(sameTies(),
		tie("DEMO-2", "child-a", "tester", t0.Add(70*time.Second), nil),
		tie("ELSE-1", "child-b", "worker", t0.Add(70*time.Second), nil),
	)}
	views := &fakeViews{
		sessions: []SessionRow{
			{HostRef: "good", SessionID: "same", Batch: 1, Title: new("Old title"), Role: new("lead"), StartedAt: new(t0), EndedAt: new(t0.Add(4 * time.Minute))},
			{HostRef: "good", SessionID: "same", Batch: 2, Title: new("Legion lead · DEMO-2"), Role: new("lead"), ParentSession: new(""), StartedAt: new(t0), EndedAt: new(t0.Add(4 * time.Minute))},
			{HostRef: "good", SessionID: "child-a", Batch: 1, Title: new("Child A"), Role: new("tester"), ParentSession: new("same"), StartedAt: new(t0.Add(70 * time.Second))},
			{HostRef: "good", SessionID: "child-b", Batch: 1, Title: new("Secret B"), Role: new("worker"), ParentSession: new("same"), StartedAt: new(t0.Add(70 * time.Second))},
			{HostRef: "good", SessionID: "child-c", Batch: 1, Title: new("Secret C"), Role: new("worker"), ParentSession: new("same"), StartedAt: nil},
			{HostRef: "good", SessionID: "child-late", Batch: 1, Title: new("Late"), ParentSession: new("same"), StartedAt: new(t0.Add(5 * time.Minute))},
			{HostRef: "other", SessionID: "child-elsewhere", Batch: 1, Title: new("Elsewhere"), ParentSession: new("same"), StartedAt: new(t0.Add(70 * time.Second))},
		},
		compactions: []SessionCompaction{
			{HostRef: "good", SessionID: "same", ID: "compaction-2", Seq: 9, At: t0.Add(150 * time.Second)},
			{HostRef: "good", SessionID: "same", ID: "compaction-1", Seq: 4, At: t0.Add(90 * time.Second)},
			{HostRef: "good", SessionID: "same", ID: "compaction-late", Seq: 12, At: t0.Add(4 * time.Minute)},
			{HostRef: "good", SessionID: "child-a", ID: "compaction-a1", At: t0.Add(80 * time.Second)},
			{HostRef: "good", SessionID: "child-a", ID: "compaction-a2", At: t0.Add(100 * time.Second)},
			{HostRef: "good", SessionID: "child-b", ID: "compaction-b1", At: t0.Add(80 * time.Second)},
		},
		calls: []ToolCallRow{
			{HostRef: "good", SessionID: "same", CallID: "c1", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(70 * time.Second)), Rev: 1, Batch: 1},
			{HostRef: "good", SessionID: "same", CallID: "c1", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(70 * time.Second)), EndedAt: new(t0.Add(71 * time.Second)), IsError: new(false), Rev: 2, Batch: 1,
				SkillCandidate: true, SkillLoads: []SkillLoad{{Name: "example", Method: "file-path"}}},
			{HostRef: "good", SessionID: "same", CallID: "c2", Tool: new("bash"), Class: "shell", StartedAt: new(t0.Add(30 * time.Second)), EndedAt: new(t0.Add(80 * time.Second)), ExitCode: new(int32(0)), Rev: 1, Batch: 1,
				SkillCandidate: true, SkillLoads: []SkillLoad{{Name: "earlier", Method: "file-path"}}},
			{HostRef: "good", SessionID: "same", CallID: "c3", Tool: new("bash"), Class: "shell", StartedAt: new(t0.Add(4 * time.Minute)), Rev: 1, Batch: 1},
			{HostRef: "good", SessionID: "child-a", CallID: "a1", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(100 * time.Second)), Rev: 1, Batch: 1,
				SkillCandidate: true, SkillLoads: []SkillLoad{{Name: "child-skill", Method: "skill-uri", Partial: true}}},
			{HostRef: "good", SessionID: "child-b", CallID: "b1", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(100 * time.Second)), Rev: 1, Batch: 1,
				SkillCandidate: true, SkillLoads: []SkillLoad{{Name: "secret-skill", Method: "skill-uri"}}},
		},
		sets: []StateSetRow{
			{HostRef: "good", SessionID: "same", Outcome: CountedOutcome, Version: 1, Classifier: "r5", Intervals: []StateInterval{counted("model", t0, t0.Add(4*time.Minute))}},
			{HostRef: "good", SessionID: "same", Outcome: CountedOutcome, Version: 2, Classifier: WorkTimeClassifier, Intervals: []StateInterval{
				counted("model", t0.Add(ms(1)), t0.Add(2*time.Minute+ms(17))),
				counted("stalled", t0.Add(2*time.Minute+ms(17)), t0.Add(4*time.Minute)),
				{State: "model", StartedAt: t0.Add(time.Minute), EndedAt: t0.Add(2 * time.Minute), Clock: CountedClock, Counted: false},
				{State: "model", StartedAt: t0.Add(time.Minute), EndedAt: t0.Add(2 * time.Minute), Clock: "tool", Counted: true},
			}},
			{HostRef: "good", SessionID: "same", Outcome: "error", Version: 3, Classifier: WorkTimeClassifier, Intervals: []StateInterval{counted("model", t0, t0.Add(4*time.Minute))}},
		},
		entries: []TranscriptEntry{
			{HostRef: "good", SessionID: "same", EntryID: "message-2", Source: "message", At: t0.Add(90 * time.Second), Kind: "assistant", Text: "Second"},
			{HostRef: "good", SessionID: "same", EntryID: "message-1", Source: "message", At: t0.Add(90 * time.Second), Kind: "user", Text: "First"},
			{HostRef: "good", SessionID: "same", EntryID: "tool-1", Source: "tool_call", At: t0.Add(70 * time.Second), Kind: "read", Text: "Read the guide"},
		},
	}
	return store, views
}

// TestTheDetailAnswersEachPartItWasAskedFor holds the whole answer of one session that an issue of
// the scope ties, with every part asked for: the header from the newest batch of its row, the
// scope's issues alone (not ELSE-1, which the leaky fake store also answers), the children one
// level deep on its host and in the window (a child that no issue of the scope ties named by its
// ID alone, with no compactions, tool calls or skills read), its compactions in the window, the
// newest version of each tool call that touched the window, the skill reads of the session and
// its tied child that started in the window, the counted intervals of the newest set of the ok
// outcome clipped to the window with the prototype's exact measured time (60,017 ms of work and
// 59,983 ms stalled), and its transcript in time and identity order.
func TestTheDetailAnswersEachPartItWasAskedFor(t *testing.T) {
	t.Parallel()
	store, views := fullFixture()
	got, err := Session(views)(t.Context(), sessionRead(store, every...))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	notInScope := activity.NewUnknown(ReasonSessionNotInScope, "No issue of the viewer's scope ties this session, so the answer names it and says nothing more of it.")
	want := SessionDetail{
		HostRef: "good", SessionID: "same", Reach: ReachLink, ObservedAt: t0.Add(10 * time.Minute),
		Role: new("lead"), WorkerRole: "lead", Title: new("Legion lead · DEMO-2"),
		StartedAt: new(t0), EndedAt: new(t0.Add(4 * time.Minute)), Issues: []string{"DEMO-1", "DEMO-2"}, Window: window,
		ActiveMs:   new(int64(60_017)),
		TimeByPart: &SessionParts{Work: 60_017, Stalled: 59_983},
		Subagents: []SessionAgent{
			{HostRef: "good", SessionID: "child-a", Role: new("tester"), Title: new("Child A"), StartedAt: new(t0.Add(70 * time.Second)), Compactions: new(2)},
			{HostRef: "good", SessionID: "child-b", CompactionsUnknown: notInScope},
			{HostRef: "good", SessionID: "child-c", CompactionsUnknown: notInScope},
		},
		Compactions: []SessionEvent{{ID: "compaction-1", At: t0.Add(90 * time.Second)}, {ID: "compaction-2", At: t0.Add(150 * time.Second)}},
		ToolCalls: []SessionToolCall{
			{CallID: "c2", HostRef: "good", SessionID: "same", Tool: new("bash"), Class: "shell", StartedAt: new(t0.Add(30 * time.Second)), EndedAt: new(t0.Add(80 * time.Second)), ExitCode: new(int32(0)),
				SkillLoads: []SkillLoad{{Name: "earlier", Method: "file-path"}}},
			{CallID: "c1", HostRef: "good", SessionID: "same", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(70 * time.Second)), EndedAt: new(t0.Add(71 * time.Second)), IsError: new(false),
				SkillLoads: []SkillLoad{{Name: "example", Method: "file-path"}}},
		},
		Intervals: []SessionInterval{
			{From: window.From, To: t0.Add(2*time.Minute + ms(17)), State: "model", WaitTargets: []WaitTarget{}},
			{From: t0.Add(2*time.Minute + ms(17)), To: window.To, State: "stalled", WaitTargets: []WaitTarget{}},
		},
		Transcript: []SessionEntry{
			{EntryID: "tool-1", Source: "tool_call", At: t0.Add(70 * time.Second), Kind: "read", Text: "Read the guide"},
			{EntryID: "message-1", Source: "message", At: t0.Add(90 * time.Second), Kind: "user", Text: "First"},
			{EntryID: "message-2", Source: "message", At: t0.Add(90 * time.Second), Kind: "assistant", Text: "Second"},
		},
		Skills: []SessionSkillRead{
			{Name: "example", Method: "file-path", At: t0.Add(70 * time.Second), HostRef: "good", SessionID: "same"},
			{Name: "child-skill", Method: "skill-uri", Partial: true, At: t0.Add(100 * time.Second), HostRef: "good", SessionID: "child-a"},
		},
		Telemetry: activity.Telemetry{State: activity.TelemetryConfigured},
		Coverage:  []activity.Coverage{},
	}
	equalJSON(t, "the detail", got, withFieldsNotRead(want))
	content := map[string]bool{"compactions": true, "tool_calls": true, "transcript": true, "state_sets": true, "message_facts": true}
	for _, call := range views.log {
		if !content[call.view] {
			continue
		}
		for _, key := range call.keys {
			if key.SessionID != "same" && key.SessionID != "child-a" {
				t.Errorf("%s read %s/%s, which no issue of the scope ties", call.view, key.HostRef, key.SessionID)
			}
		}
		if !reflect.DeepEqual(call.scope, scope) {
			t.Errorf("%s bound %+v, not the viewer's scope", call.view, call.scope)
		}
	}
}

// TestAPartTheRequestDidNotAskForIsNull holds that the header, the time and the sessions below are
// always answered, and that every part the request did not name is null with a null Unknown, and
// its view is not read. The control asks for the same parts and gets them.
func TestAPartTheRequestDidNotAskForIsNull(t *testing.T) {
	t.Parallel()
	store, views := fullFixture()
	got, err := Session(views)(t.Context(), sessionRead(store))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	body, _ := json.Marshal(got)
	for _, member := range []string{"compactions", "tool_calls", "intervals", "transcript", "skills", "transcript_next"} {
		if !strings.Contains(string(body), `"`+member+`":null`) || !strings.Contains(string(body), `"`+member+`":null`) {
			t.Errorf("%s is not null: %s", member, body)
		}
	}
	if got.CompactionsUnknown != nil || got.ToolCallsUnknown != nil || got.IntervalsUnknown != nil || got.TranscriptUnknown != nil || got.SkillsUnknown != nil {
		t.Errorf("a part not asked for carries an Unknown: %+v", got)
	}
	if got.ActiveMs == nil || len(got.Subagents) != 3 {
		t.Errorf("the time and the sessions below are answered without include: %v, %d", got.ActiveMs, len(got.Subagents))
	}
	for _, view := range []string{"tool_calls", "transcript"} {
		if n := views.reads(view); n != 0 {
			t.Errorf("%s was read %d times without being asked for", view, n)
		}
	}
	_, control := fullFixture()
	asked, err := Session(control)(t.Context(), sessionRead(store, IncludeToolCalls, IncludeTranscript))
	if err != nil || asked.ToolCalls == nil || asked.Transcript == nil || control.reads("tool_calls") != 1 || control.reads("transcript") != 1 {
		t.Errorf("the control that asks for the parts: %v, %v, %v", err, asked.ToolCalls, asked.Transcript)
	}
}

// TestTheTimeSumsMixedClassifiersAsThePrototypeDoes is the prototype's "sums mixed classifiers by
// raw state but only interprets supported labels" for one session: in the window [1 min, 3 min),
// 20 s of model time of the named classifier is work, 10 s of model time and 10 s stalled of
// another classifier are unknown, the 30 s between them inside the classifier's span are a
// residual gap, and the 50 s after its last interval up to the window's end, inside the session's
// span, are outside the classifier. ActiveMs is the work part.
func TestTheTimeSumsMixedClassifiersAsThePrototypeDoes(t *testing.T) {
	t.Parallel()
	store := &fakeStore{ties: sameTies()}
	views := &fakeViews{
		sessions: []SessionRow{{HostRef: "good", SessionID: "same", Batch: 1, StartedAt: new(t0), EndedAt: new(t0.Add(3*time.Minute + ms(20)))}},
		sets: []StateSetRow{
			{HostRef: "good", SessionID: "same", Outcome: CountedOutcome, Version: 1, Classifier: WorkTimeClassifier, Intervals: []StateInterval{
				counted("model", t0.Add(time.Minute-ms(9)), t0.Add(time.Minute+20*time.Second)),
			}},
			{HostRef: "good", SessionID: "same", Outcome: CountedOutcome, Version: 2, Classifier: "r7", Intervals: []StateInterval{
				counted("model", t0.Add(time.Minute-ms(9)), t0.Add(time.Minute+20*time.Second)),
				counted("model", t0.Add(time.Minute+20*time.Second), t0.Add(time.Minute+30*time.Second)),
				counted("stalled", t0.Add(2*time.Minute), t0.Add(2*time.Minute+10*time.Second)),
			}},
		},
	}
	views.sets[1].Classifier = WorkTimeClassifier
	views.sets = append(views.sets[1:], StateSetRow{})
	views.sets[0] = StateSetRow{HostRef: "good", SessionID: "same", Outcome: CountedOutcome, Version: 2, Classifier: "mixed"}
	mixed := []struct {
		classifier string
		interval   StateInterval
	}{
		{WorkTimeClassifier, counted("model", t0.Add(time.Minute-ms(9)), t0.Add(time.Minute+20*time.Second))},
		{"r7", counted("model", t0.Add(time.Minute+20*time.Second), t0.Add(time.Minute+30*time.Second))},
		{"r7", counted("stalled", t0.Add(2*time.Minute), t0.Add(2*time.Minute+10*time.Second))},
	}
	var parts SessionParts
	for _, m := range mixed {
		one := sessionParts(window, m.classifier, []StateInterval{m.interval}, timeSpan{from: m.interval.StartedAt, to: m.interval.EndedAt})
		parts.Work += one.Work
		parts.Stalled += one.Stalled
		parts.Unknown += one.Unknown
	}
	var intervals []StateInterval
	for _, m := range mixed {
		intervals = append(intervals, m.interval)
	}
	for _, gap := range outsideIntervals(window, intervals, timeSpan{from: t0, to: t0.Add(3*time.Minute + ms(20))}) {
		if gap.residual {
			parts.ResidualGap += gap.to.Sub(gap.from).Milliseconds()
		} else {
			parts.OutsideClassifier += gap.to.Sub(gap.from).Milliseconds()
		}
	}
	equalJSON(t, "the parts of the prototype's case", parts, SessionParts{Work: 20_000, Unknown: 20_000, ResidualGap: 30_000, OutsideClassifier: 50_000})

	views.sets = []StateSetRow{{HostRef: "good", SessionID: "same", Outcome: CountedOutcome, Version: 2, Classifier: "r7", Intervals: intervals}}
	got, err := Session(views)(t.Context(), sessionRead(store, IncludeIntervals))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	equalJSON(t, "one set of another classifier", got.TimeByPart, &SessionParts{Unknown: 40_000, ResidualGap: 30_000, OutsideClassifier: 50_000})
	equalJSON(t, "its work", got.ActiveMs, new(int64(0)))
	views.sets[0].Classifier = WorkTimeClassifier
	got, err = Session(views)(t.Context(), sessionRead(store, IncludeIntervals))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	equalJSON(t, "the same set of the named classifier", got.TimeByPart, &SessionParts{Work: 30_000, Stalled: 10_000, ResidualGap: 30_000, OutsideClassifier: 50_000})
	equalJSON(t, "its work", got.ActiveMs, new(int64(30_000)))
}

// TestAnOpenSessionIsOutsideTheClassifierUntilTheClock holds the span of a session with no end:
// it runs to the window's end or the request's clock, whichever is first, so the time after the
// last counted interval is outside the classifier, and none of it is work.
func TestAnOpenSessionIsOutsideTheClassifierUntilTheClock(t *testing.T) {
	t.Parallel()
	store := &fakeStore{ties: []activity.SessionTie{tie("DEMO-2", "same", "lead", t0, nil)}}
	views := &fakeViews{
		sessions: []SessionRow{{HostRef: "good", SessionID: "same", Batch: 1, StartedAt: new(t0)}},
		sets: []StateSetRow{{HostRef: "good", SessionID: "same", Outcome: CountedOutcome, Version: 1, Classifier: WorkTimeClassifier,
			Intervals: []StateInterval{counted("tool_work", t0, t0.Add(90*time.Second))}}},
	}
	views.frontier = t0.Add(140 * time.Second)
	read := sessionRead(store)
	read.Now = t0.Add(150 * time.Second)
	got, err := Session(views)(t.Context(), read)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	equalJSON(t, "the parts", got.TimeByPart, &SessionParts{Work: 30_000, OutsideClassifier: 60_000})
}

// TestATranscriptPageContinuesAfterItsCursor is the transcript part of the prototype's
// "serves SQLite-backed pages ... through checked HTTP routes": 51 entries at one instant, a page
// of 50 ends at line-49 and names it as the next cursor, and the page after that cursor holds
// line-50 alone and names no next cursor. The reader asks the view for one entry more than the
// page, as the prototype asks for 51.
func TestATranscriptPageContinuesAfterItsCursor(t *testing.T) {
	t.Parallel()
	store := &fakeStore{ties: sameTies()}
	views := &fakeViews{}
	for i := range 51 {
		views.entries = append(views.entries, TranscriptEntry{HostRef: "good", SessionID: "same", EntryID: fmt.Sprintf("line-%02d", i), Source: "message", At: t0.Add(time.Minute), Kind: "text", Text: "Recorded text"})
	}
	first, err := Session(views)(t.Context(), sessionRead(store, IncludeTranscript))
	if err != nil {
		t.Fatalf("first page: %v", err)
	}
	if len(first.Transcript) != 50 || first.Transcript[49].EntryID != "line-49" {
		t.Fatalf("first page: %d entries, last %+v", len(first.Transcript), first.Transcript[len(first.Transcript)-1])
	}
	equalJSON(t, "the next cursor", first.TranscriptNext, &TranscriptCursor{At: t0.Add(time.Minute), EntryID: "line-49"})
	read := sessionRead(store, IncludeTranscript)
	read.After = *first.TranscriptNext
	second, err := Session(views)(t.Context(), read)
	if err != nil {
		t.Fatalf("second page: %v", err)
	}
	if len(second.Transcript) != 1 || second.Transcript[0].EntryID != "line-50" || second.TranscriptNext != nil {
		t.Errorf("second page: %+v, next %+v", second.Transcript, second.TranscriptNext)
	}
}

// TestARefusedTranscriptLeavesEveryOtherPart holds that the transcript is the one part a refusal
// of its view takes away: a view that Dispatch's role may not read answers an empty transcript
// beside not_granted, with the store configured and a note, and a view that refuses the read
// answers it beside store_refused with the store failed; every other part is answered either way.
func TestARefusedTranscriptLeavesEveryOtherPart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		err       error
		reason    string
		telemetry string
	}{
		{"not granted", fmt.Errorf("read the transcript: %w", ErrViewNotGranted), activity.ReasonNotGranted, activity.TelemetryConfigured},
		{"refused", errors.New("code 241: memory limit exceeded"), activity.ReasonStoreRefused, activity.TelemetryFailed},
	} {
		store, views := fullFixture()
		views.fail = map[string]error{"transcript": c.err}
		got, err := Session(views)(t.Context(), sessionRead(store, every...))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Transcript == nil || len(got.Transcript) != 0 || got.TranscriptUnknown == nil || got.TranscriptUnknown.Reason != c.reason {
			t.Errorf("%s: transcript %+v beside %+v, want empty beside %s", c.name, got.Transcript, got.TranscriptUnknown, c.reason)
		}
		if got.Telemetry.State != c.telemetry || got.Telemetry.Note == nil {
			t.Errorf("%s: telemetry %+v, want %s with a note", c.name, got.Telemetry, c.telemetry)
		}
		if len(got.ToolCalls) != 2 || len(got.Compactions) != 2 || len(got.Intervals) != 2 || got.ActiveMs == nil || len(got.Subagents) != 3 {
			t.Errorf("%s: another part went with the transcript: %+v", c.name, got)
		}
	}
}

// TestADeploymentWithNoViewsNamesTheSessionFromItsTies holds the nil views: the session, its
// issues, its role and its times come from the ties, every other figure is null beside
// not_configured, each part asked for is empty beside the same reason, and the telemetry says
// not_configured. A nil store proves no tie, so the session is not found.
func TestADeploymentWithNoViewsNamesTheSessionFromItsTies(t *testing.T) {
	t.Parallel()
	store := &fakeStore{ties: sameTies()}
	got, err := Session(nil)(t.Context(), sessionRead(store, IncludeCompactions, IncludeTranscript))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	unknown := activity.NewUnknown(activity.ReasonNotConfigured, "The deployment sets no reader of the transcript store's session views.")
	note := "The deployment sets no reader of the transcript store's session views."
	want := SessionDetail{
		HostRef: "good", SessionID: "same", Reach: ReachLink, ObservedAt: t0.Add(10 * time.Minute),
		WorkerRole: "lead", StartedAt: new(t0), EndedAt: new(t0.Add(4 * time.Minute)),
		Issues: []string{"DEMO-1", "DEMO-2"}, Window: window,
		ActiveMsUnknown: unknown, TimeByPartUnknown: unknown, Subagents: []SessionAgent{}, SubagentsUnknown: unknown,
		Compactions: []SessionEvent{}, CompactionsUnknown: unknown, Transcript: []SessionEntry{}, TranscriptUnknown: unknown,
		Telemetry: activity.Telemetry{State: activity.TelemetryNotConfigured, Note: &note}, Coverage: []activity.Coverage{},
	}
	equalJSON(t, "the detail", got, withFieldsNotRead(want))
	if _, err := Session(nil)(t.Context(), sessionRead(nil)); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("no store: got %v, want ErrSessionNotFound", err)
	}
}

// TestASessionNoIssueOfTheScopeTiesIsNotFoundBeforeAnyViewRead is the prototype's "a session
// outside the window gets 404 before any store read", with the access cases beside it: a session
// whose only tie ends before the window, one tied only to an issue outside the scope, one the
// store has no tie of, and a session of the same ID on another host all answer
// ErrSessionNotFound, and no view is read for any of them. The control, a tie that overlaps the
// window, reads the views.
func TestASessionNoIssueOfTheScopeTiesIsNotFoundBeforeAnyViewRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		ties []activity.SessionTie
	}{
		{"outside the window", []activity.SessionTie{tie("DEMO-2", "same", "worker", t0, new(t0.Add(time.Minute-ms(1))))}},
		{"another project's issue", []activity.SessionTie{tie("ELSE-1", "same", "worker", t0, nil)}},
		{"no tie at all", nil},
		{"the same ID on another host", []activity.SessionTie{{IssueKey: "DEMO-2", Host: "other", SessionID: "same", StartedAt: t0}}},
	} {
		_, views := fullFixture()
		_, err := Session(views)(t.Context(), sessionRead(&fakeStore{ties: c.ties}, every...))
		if !errors.Is(err, ErrSessionNotFound) {
			t.Errorf("%s: got %v, want ErrSessionNotFound", c.name, err)
		}
		for _, call := range views.log {
			if call.view != "stage_visits" {
				t.Errorf("%s: read %s before refusing, only the scope's stage visits are allowed", c.name, call.view)
			}
		}
	}
	_, views := fullFixture()
	if _, err := Session(views)(t.Context(), sessionRead(&fakeStore{ties: []activity.SessionTie{tie("DEMO-2", "same", "worker", t0, nil)}}, IncludeTranscript)); err != nil || views.reads("transcript") != 1 {
		t.Errorf("the control that overlaps the window: %v, %d transcript reads", err, views.reads("transcript"))
	}
}

// TestTheViewerLosingTheProjectStopsTheRead holds the recheck: when the viewer loses the project
// while a view is read, the reader answers activity.ErrOutOfReach, reads no further view and
// returns no part of the session. When the viewer keeps the project but the scope loses the
// issues that tie the session, the session is not found. The control rechecks the same number of
// times and answers.
func TestTheViewerLosingTheProjectStopsTheRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		after string
		lost  error
		want  error
	}{
		{"the project", "tool_calls", activity.ErrOutOfReach, activity.ErrOutOfReach},
		{"the issues", "compactions", nil, ErrSessionNotFound},
	} {
		store, views := fullFixture()
		read := sessionRead(store, every...)
		gone := false
		views.before = func(view string) { gone = gone || view == c.after }
		rechecks := 0
		read.Recheck = func(context.Context) (activity.Scope, error) {
			rechecks++
			if !gone {
				return scope, nil
			}
			if c.lost != nil {
				return activity.Scope{}, c.lost
			}
			return activity.Scope{Project: "DEMO", Issues: []string{"DEMO-9"}, Visible: []string{"DEMO"}}, nil
		}
		got, err := Session(views)(t.Context(), read)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
		if !reflect.DeepEqual(got, SessionDetail{}) {
			t.Errorf("%s: answered a part of the session: %+v", c.name, got)
		}
		last := views.log[len(views.log)-1].view
		if last != c.after {
			t.Errorf("%s: read %s after the viewer lost access", c.name, last)
		}
	}
	store, views := fullFixture()
	read := sessionRead(store, every...)
	rechecks := 0
	read.Recheck = func(context.Context) (activity.Scope, error) { rechecks++; return scope, nil }
	if _, err := Session(views)(t.Context(), read); err != nil || rechecks != len(views.log)+len(store.tieReads) {
		t.Errorf("the control: %v, %d rechecks for %d view reads and %d tie reads (one before each read after the first, and one before the answer)",
			err, rechecks, len(views.log), len(store.tieReads))
	}
}

// TestTheTiesOfTheSessionsBelowSplitAtTheReadLimit holds the split of #15879: a read of the
// children's ties that the store refuses for its memory limit is split at the store's midpoint,
// each half read after a recheck, and the children it proves keep their titles.
func TestTheTiesOfTheSessionsBelowSplitAtTheReadLimit(t *testing.T) {
	t.Parallel()
	store, views := fullFixture()
	for i := range 6 {
		id := fmt.Sprintf("child-x%d", i)
		store.ties = append(store.ties, tie("DEMO-1", id, "worker", t0.Add(70*time.Second), nil))
		views.sessions = append(views.sessions, SessionRow{HostRef: "good", SessionID: id, Batch: 1, Title: new("X"), ParentSession: new("same"), StartedAt: new(t0.Add(70 * time.Second))})
	}
	store.limit = 3
	got, err := Session(views)(t.Context(), sessionRead(store))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if store.midpoints == 0 {
		t.Errorf("the refused page was not split")
	}
	titled := 0
	for _, agent := range got.Subagents {
		if agent.Title != nil {
			titled++
		}
	}
	if len(got.Subagents) != 9 || titled != 7 {
		t.Errorf("got %d children, %d with titles; want 9 and 7", len(got.Subagents), titled)
	}
	store.limit, store.midpoints = 0, 0
	store.refuse = errors.New("code 241")
	got, err = Session(views)(t.Context(), sessionRead(store))
	if err == nil || !strings.Contains(err.Error(), "code 241") {
		t.Errorf("the session's own ties refused: got %v, %+v", err, got)
	}
}

// TestNoReadOfTheSessionsBelowNamesMoreThanTheViewTakes is the rule of the prototype's child page
// of 20,000 open-batch and 15,000 committed children: the reader of a parent with 35,000 children
// answers them all, and no read of a view names more than MaxViewPairs sessions.
func TestNoReadOfTheSessionsBelowNamesMoreThanTheViewTakes(t *testing.T) {
	t.Parallel()
	store := &fakeStore{ties: sameTies()}
	views := &fakeViews{sessions: []SessionRow{{HostRef: "good", SessionID: "same", Batch: 1, StartedAt: new(t0)}}}
	for i := range 35_000 {
		id := fmt.Sprintf("open-%06d", i)
		if i < 15_000 {
			id = fmt.Sprintf("done-%06d", i)
			store.ties = append(store.ties, tie("DEMO-2", id, "runner", t0.Add(35*time.Minute/60), nil))
		}
		views.sessions = append(views.sessions,
			SessionRow{HostRef: "good", SessionID: id, Batch: 1, ParentSession: new("same"), Role: new("runner"), StartedAt: new(t0.Add(35 * time.Second))},
			SessionRow{HostRef: "good", SessionID: id, Batch: 2, ParentSession: new("same"), Role: new("runner"), StartedAt: new(t0.Add(35 * time.Second))})
	}
	got, err := Session(views)(t.Context(), sessionRead(store, IncludeCompactions, IncludeToolCalls))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got.Subagents) != 35_000 {
		t.Errorf("got %d children, want 35000", len(got.Subagents))
	}
	proved := 0
	for _, agent := range got.Subagents {
		if agent.Compactions != nil {
			proved++
		}
	}
	if proved != 15_000 {
		t.Errorf("got %d tied children, want 15000", proved)
	}
	for _, call := range views.log {
		if len(call.keys) > MaxViewPairs {
			t.Errorf("%s named %d sessions, more than %d", call.view, len(call.keys), MaxViewPairs)
		}
	}
	if views.reads("compactions") != 3 || views.reads("tool_calls") != 3 {
		t.Errorf("read compactions %d and tool calls %d times, want 3 each for 15,001 sessions", views.reads("compactions"), views.reads("tool_calls"))
	}
}

// TestAStoreRefusalLeavesItsPartUnknown holds that a view the store refuses leaves its part empty
// beside store_refused and the telemetry failed, and the other parts answered: the sessions below
// (the prototype's unknown child metadata), the tool calls and their skill reads (the prototype's
// "ClickHouse timeout leaves a specific recoverable error for the tab"), and the classifier's
// sets. A read that succeeds with no row is a proved empty list with no Unknown (the prototype's
// "Skills distinguishes a committed transcript with no calls from an unavailable transcript").
func TestAStoreRefusalLeavesItsPartUnknown(t *testing.T) {
	t.Parallel()
	refused := errors.New("code 159: timeout")
	for _, view := range []string{"sessions", "compactions", "tool_calls", "state_sets"} {
		store, views := fullFixture()
		views.fail = map[string]error{view: refused}
		got, err := Session(views)(t.Context(), sessionRead(store, every...))
		if err != nil {
			t.Fatalf("%s: %v", view, err)
		}
		if got.Telemetry.State != activity.TelemetryFailed {
			t.Errorf("%s: telemetry %+v", view, got.Telemetry)
		}
		reasons := map[string]*activity.Unknown{}
		switch view {
		case "sessions":
			reasons["subagents"] = got.SubagentsUnknown
			if len(got.Subagents) != 0 {
				t.Errorf("sessions: children answered beside the refusal: %+v", got.Subagents)
			}
		case "compactions":
			reasons["compactions"], reasons["subagents"] = got.CompactionsUnknown, got.SubagentsUnknown
		case "tool_calls":
			reasons["tool_calls"], reasons["skills"] = got.ToolCallsUnknown, got.SkillsUnknown
			if len(got.ToolCalls) != 0 || len(got.Skills) != 0 || got.ToolCalls == nil || got.Skills == nil {
				t.Errorf("tool_calls: %+v %+v, want empty lists", got.ToolCalls, got.Skills)
			}
		case "state_sets":
			reasons["active_ms"], reasons["time_by_part"], reasons["intervals"] = got.ActiveMsUnknown, got.TimeByPartUnknown, got.IntervalsUnknown
			if got.ActiveMs != nil || got.TimeByPart != nil {
				t.Errorf("state_sets: time answered beside the refusal")
			}
		}
		for part, unknown := range reasons {
			if unknown == nil || unknown.Reason != activity.ReasonStoreRefused {
				t.Errorf("%s: %s beside %+v, want store_refused", view, part, unknown)
			}
		}
		if len(got.Transcript) != 3 {
			t.Errorf("%s: the transcript went with it", view)
		}
	}
	store, views := fullFixture()
	views.calls = nil
	got, err := Session(views)(t.Context(), sessionRead(store, IncludeToolCalls))
	if err != nil || got.ToolCalls == nil || len(got.ToolCalls) != 0 || got.ToolCallsUnknown != nil || got.SkillsUnknown != nil || got.Skills == nil {
		t.Errorf("no call at all: %v, %+v beside %+v", err, got.ToolCalls, got.ToolCallsUnknown)
	}
}

// TestTheNewestVersionOfACallAndItsSkillsAreAnswered holds the tool calls' rules: the newest
// version by rev and then batch wins, so a later batch of an older rev does not; a skill read
// keeps the store's operand order, repeats included (the prototype's "keeps inferred list
// operands in order"); a call the store holds with no start time leaves the calls and the skill
// reads unknown with call_time_unknown (the prototype's "an undated call leaves the count
// unknown"); a read that started before the window is not a read of the window (its "keeps
// in-window results and earlier results separate"); and the role is the tie's (its "the evidence
// uses the role supplied by Timeline selection").
func TestTheNewestVersionOfACallAndItsSkillsAreAnswered(t *testing.T) {
	t.Parallel()
	store := &fakeStore{ties: []activity.SessionTie{tie("DEMO-2", "same", "tester", t0, nil)}}
	views := &fakeViews{calls: []ToolCallRow{
		{HostRef: "good", SessionID: "same", CallID: "v", Tool: new("read"), Class: "old", StartedAt: new(t0.Add(70 * time.Second)), Rev: 1, Batch: 9},
		{HostRef: "good", SessionID: "same", CallID: "v", Tool: new("read"), Class: "new", StartedAt: new(t0.Add(70 * time.Second)), Rev: 2, Batch: 1},
		{HostRef: "good", SessionID: "same", CallID: "mixed", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(80 * time.Second)), Rev: 1, Batch: 1,
			SkillLoads: []SkillLoad{{Name: "garden-tools/seeds", Method: "skill-uri"}, {Name: "a", Method: "file-path"}, {Name: "b", Method: "file-path"}}},
		{HostRef: "good", SessionID: "same", CallID: "repeated", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(90 * time.Second)), Rev: 1, Batch: 1,
			SkillLoads: []SkillLoad{{Name: "garden-tools/seeds", Method: "skill-uri"}, {Name: "tool-shed/roses", Method: "skill-uri"}, {Name: "a", Method: "file-path"}, {Name: "garden-tools/seeds", Method: "skill-uri", Partial: true}}},
		{HostRef: "good", SessionID: "same", CallID: "before", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(50 * time.Second)), EndedAt: new(t0.Add(55 * time.Second)), Rev: 1, Batch: 1,
			SkillLoads: []SkillLoad{{Name: "earlier", Method: "file-path"}}},
	}}
	got, err := Session(views)(t.Context(), sessionRead(store, IncludeToolCalls))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.WorkerRole != "tester" {
		t.Errorf("role %q, want the tie's tester", got.WorkerRole)
	}
	var classes []string
	for _, call := range got.ToolCalls {
		classes = append(classes, call.CallID+":"+call.Class)
	}
	equalJSON(t, "the calls", classes, []string{"v:new", "mixed:read", "repeated:read"})
	var names []string
	for _, read := range got.Skills {
		names = append(names, fmt.Sprintf("%s:%v", read.Name, read.Partial))
	}
	equalJSON(t, "the skill reads", names, []string{"garden-tools/seeds:false", "a:false", "b:false", "garden-tools/seeds:false", "tool-shed/roses:false", "a:false", "garden-tools/seeds:true"})
	if got.ToolCallsUnknown != nil || got.SkillsUnknown != nil {
		t.Errorf("unknowns with every call dated: %+v %+v", got.ToolCallsUnknown, got.SkillsUnknown)
	}
	views.calls = append(views.calls, ToolCallRow{HostRef: "good", SessionID: "same", CallID: "undated", Tool: new("Skill"), Class: "read", Rev: 1, Batch: 1, SkillCandidate: true})
	got, err = Session(views)(t.Context(), sessionRead(store, IncludeToolCalls))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for part, unknown := range map[string]*activity.Unknown{"tool_calls": got.ToolCallsUnknown, "skills": got.SkillsUnknown} {
		if unknown == nil || unknown.Reason != ReasonCallTimeUnknown {
			t.Errorf("%s beside %+v, want call_time_unknown", part, unknown)
		}
	}
	if len(got.ToolCalls) != 3 || len(got.Skills) != 7 {
		t.Errorf("the dated calls went with the undated one: %d calls, %d reads", len(got.ToolCalls), len(got.Skills))
	}
}

// TestATieWithNoCoveringBuildLeavesTheTimeUnknown holds the store's PeriodsUnknown: the session
// still answers, and its time and intervals are unknown with the store's own reason, not zero.
// Without that reason the same session's time is known.
func TestATieWithNoCoveringBuildLeavesTheTimeUnknown(t *testing.T) {
	t.Parallel()
	store, views := fullFixture()
	store.ties[0].PeriodsUnknown = activity.ReasonNoCoveringBuild
	got, err := Session(views)(t.Context(), sessionRead(store, IncludeIntervals))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for part, unknown := range map[string]*activity.Unknown{"active_ms": got.ActiveMsUnknown, "time_by_part": got.TimeByPartUnknown, "intervals": got.IntervalsUnknown} {
		if unknown == nil || unknown.Reason != activity.ReasonNoCoveringBuild {
			t.Errorf("%s beside %+v, want no_covering_build", part, unknown)
		}
	}
	if got.ActiveMs != nil || got.TimeByPart != nil || len(got.Intervals) != 0 {
		t.Errorf("time answered beside the store's reason: %v %v %v", got.ActiveMs, got.TimeByPart, got.Intervals)
	}
	store.ties[0].PeriodsUnknown = ""
	if got, err := Session(views)(t.Context(), sessionRead(store, IncludeIntervals)); err != nil || got.ActiveMs == nil {
		t.Errorf("the control without the reason: %v, %v", err, got.ActiveMs)
	}
	views.sets = slices.DeleteFunc(views.sets, func(set StateSetRow) bool { return set.Outcome == CountedOutcome })
	got, err = Session(views)(t.Context(), sessionRead(store, IncludeIntervals))
	if err != nil || got.ActiveMs != nil || got.ActiveMsUnknown == nil || got.ActiveMsUnknown.Reason != ReasonNotClassified {
		t.Errorf("no set of the ok outcome: %v, %v beside %+v", err, got.ActiveMs, got.ActiveMsUnknown)
	}
}

func visit(issue, vid, stage, session string, start time.Time, sessions ...string) StageVisit {
	return StageVisit{IssueKey: issue, VisitID: vid, Stage: stage, StartedAt: start, Session: session, Sessions: sessions}
}

// TestAVisitReachesASessionNoLinkTies holds the second way the viewer reaches a session: when no
// link ties it, a stage visit of an issue of the scope that names it, in Session or in Sessions
// and not a check, reaches it with Reach ReachVisit, the stage of its newest visit as its role and
// the visited issues as Issues. A check visit and a visit of an issue outside the scope do not
// reach it, and a session that neither a link nor a visit names is not found.
func TestAVisitReachesASessionNoLinkTies(t *testing.T) {
	t.Parallel()
	store := &fakeStore{}
	base := func() *fakeViews {
		return &fakeViews{
			sessions: []SessionRow{{HostRef: "good", SessionID: "same", Batch: 1, Title: new("Visited"), StartedAt: new(t0.Add(70 * time.Second))}},
			visits: []StageVisit{
				visit("DEMO-2", "review/1", "review", "same", t0.Add(80*time.Second)),
				visit("DEMO-1", "plan/1", "plan", "", t0.Add(70*time.Second), "other", "same"),
				visit("DEMO-2", "check/1", "review", "same", t0.Add(90*time.Second)),
				visit("ELSE-1", "review/9", "review", "same", t0.Add(80*time.Second)),
			},
		}
	}
	got, err := Session(base())(t.Context(), sessionRead(store))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.Reach != ReachVisit || got.WorkerRole != "review" {
		t.Errorf("reach %q role %q, want visit and the newest visit's stage review", got.Reach, got.WorkerRole)
	}
	equalJSON(t, "the visited issues", got.Issues, []string{"DEMO-1", "DEMO-2"})

	views := base()
	views.visits = []StageVisit{visit("DEMO-2", "check/1", "review", "same", t0.Add(90*time.Second)), visit("ELSE-1", "review/9", "review", "same", t0.Add(80*time.Second))}
	if _, err := Session(views)(t.Context(), sessionRead(store)); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("a check visit and an out-of-scope visit: got %v, want ErrSessionNotFound", err)
	}
}

// TestAVisitSessionTheViewsDoNotGiveIsNotFound holds the session a visit names that the views do
// not give: the views give the sessions this reader may show, so the read answers
// ErrSessionNotFound, in the same words as a session that does not exist.
func TestAVisitSessionTheViewsDoNotGiveIsNotFound(t *testing.T) {
	t.Parallel()
	store := &fakeStore{}
	views := &fakeViews{
		visits: []StageVisit{visit("DEMO-2", "review/1", "review", "same", t0.Add(80*time.Second))},
		fail:   map[string]error{"batches": fmt.Errorf("the view does not give this session: %w", ErrViewNotGranted)},
	}
	if _, err := Session(views)(t.Context(), sessionRead(store, every...)); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("read: %v, want ErrSessionNotFound", err)
	}
}

// TestAPartOfATiedSessionTheViewsDoNotGrantIsNotGranted holds the part the views refuse of a
// session the ties give: the part is empty or null beside not_granted, and every other part of
// the detail stands.
func TestAPartOfATiedSessionTheViewsDoNotGrantIsNotGranted(t *testing.T) {
	t.Parallel()
	store, views := fullFixture()
	views.fail = map[string]error{"transcript": fmt.Errorf("the view does not give this part: %w", ErrViewNotGranted)}
	got, err := Session(views)(t.Context(), sessionRead(store, every...))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.TranscriptUnknown == nil || got.TranscriptUnknown.Reason != activity.ReasonNotGranted {
		t.Errorf("transcript beside %+v, want not_granted", got.TranscriptUnknown)
	}
	if len(got.Transcript) != 0 || got.CompactionsUnknown != nil || len(got.Compactions) == 0 {
		t.Errorf("the other parts stand: %d transcript entries, compactions %v beside %+v", len(got.Transcript), len(got.Compactions), got.CompactionsUnknown)
	}
}

// TestAViewWithNoRowsOfATiedSessionCarriesNoReason holds the part a view answers with no row of
// this session: the part is an empty list with no unknown and no reason, and nothing of the
// answer says that the views leave the session out.
func TestAViewWithNoRowsOfATiedSessionCarriesNoReason(t *testing.T) {
	t.Parallel()
	store, views := fullFixture()
	views.entries = nil
	got, err := Session(views)(t.Context(), sessionRead(store, every...))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got.Transcript == nil || len(got.Transcript) != 0 {
		t.Errorf("transcript %+v, want an empty list", got.Transcript)
	}
	if got.TranscriptUnknown != nil || got.TranscriptNext != nil {
		t.Errorf("transcript beside %+v and next %+v, want neither", got.TranscriptUnknown, got.TranscriptNext)
	}
	for _, claim := range got.Coverage {
		if claim.Source == CoverageNoSessionRow {
			t.Errorf("coverage %+v, want no claim about the views leaving the session out", claim)
		}
	}
}

// TestACommittedVisitNamedSessionIsNotFoundWithoutABatchOnItsHost holds the host proof of a
// visit-named session: the store gives a visit's session ID without a host, so a session the path
// names on a host with no committed batch is not found, while one with a committed batch is
// reached.
func TestACommittedVisitNamedSessionIsNotFoundWithoutABatchOnItsHost(t *testing.T) {
	t.Parallel()
	store := &fakeStore{}
	views := &fakeViews{visits: []StageVisit{visit("DEMO-2", "review/1", "review", "same", t0.Add(80*time.Second))}}
	if _, err := Session(views)(t.Context(), sessionRead(store)); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("no committed batch on the hostRef: got %v, want ErrSessionNotFound", err)
	}
	views.batches = []SessionBatchRow{{HostRef: "good", SessionID: "same", Batch: 1}}
	views.loads = []LoadRow{{HostRef: "good", Batch: 1, LoadedAt: t0.Add(9 * time.Minute)}}
	if got, err := Session(views)(t.Context(), sessionRead(store)); err != nil || got.Reach != ReachVisit {
		t.Errorf("a committed batch on the hostRef: got %v, reach %q", err, got.Reach)
	}
}

// TestTheCutLeavesOutRowsAboveItAndNamesWhy holds the cut at Now: a compaction, a tool call and a
// transcript entry of a batch loaded after the cut are left out; a session whose own row only a
// later batch wrote carries a CutCoverage and a Coverage that the row is unknown at the cut, and
// its time is unknown; and a session the store invalidated after the cut answers its parts empty
// beside rows_changed. The control, every batch loaded before the cut, answers each part.
func TestTheCutLeavesOutRowsAboveItAndNamesWhy(t *testing.T) {
	t.Parallel()
	store := &fakeStore{ties: sameTies()}
	newFixture := func() *fakeViews {
		return &fakeViews{
			sessions: []SessionRow{{HostRef: "good", SessionID: "same", Batch: 1, Title: new("Same"), StartedAt: new(t0)}},
			compactions: []SessionCompaction{
				{HostRef: "good", SessionID: "same", ID: "c-in", At: t0.Add(90 * time.Second), Batch: 1},
				{HostRef: "good", SessionID: "same", ID: "c-late", At: t0.Add(100 * time.Second), Batch: 5},
			},
			calls: []ToolCallRow{
				{HostRef: "good", SessionID: "same", CallID: "k-in", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(80 * time.Second)), Rev: 1, Batch: 1},
				{HostRef: "good", SessionID: "same", CallID: "k-late", Tool: new("read"), Class: "read", StartedAt: new(t0.Add(80 * time.Second)), Rev: 1, Batch: 5},
			},
			entries: []TranscriptEntry{
				{HostRef: "good", SessionID: "same", EntryID: "e-in", Source: "message", At: t0.Add(90 * time.Second), Kind: "text", Text: "In", Batch: 1},
				{HostRef: "good", SessionID: "same", EntryID: "e-late", Source: "message", At: t0.Add(91 * time.Second), Kind: "text", Text: "Late", Batch: 5},
			},
			loads: []LoadRow{
				{HostRef: "good", Batch: 1, LoadedAt: t0.Add(4 * time.Minute)},
				{HostRef: "good", Batch: 5, LoadedAt: t0.Add(20 * time.Minute)},
			},
			batches: []SessionBatchRow{{HostRef: "good", SessionID: "same", Batch: 1}},
		}
	}
	views := newFixture()
	got, err := Session(views)(t.Context(), sessionRead(store, every...))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got.Compactions) != 1 || got.Compactions[0].ID != "c-in" {
		t.Errorf("compactions %+v, want c-in alone", got.Compactions)
	}
	if len(got.ToolCalls) != 1 || got.ToolCalls[0].CallID != "k-in" {
		t.Errorf("tool calls %+v, want k-in alone", got.ToolCalls)
	}
	if len(got.Transcript) != 1 || got.Transcript[0].EntryID != "e-in" {
		t.Errorf("transcript %+v, want e-in alone", got.Transcript)
	}

	replaced := newFixture()
	replaced.loads = []LoadRow{{HostRef: "good", Batch: 5, LoadedAt: t0.Add(4 * time.Minute)}}
	replaced.batches = []SessionBatchRow{{HostRef: "good", SessionID: "same", Batch: 5}}
	got, err = Session(replaced)(t.Context(), sessionRead(store))
	if err != nil {
		t.Fatalf("replaced: %v", err)
	}
	cutReasons := map[string]bool{ReasonRowsReplaced: true, ReasonNoSessionRow: true, ReasonRowsLoading: true}
	if got.CutCoverage == nil || got.CutCoverage.State != "unknown" || got.ActiveMsUnknown == nil || !cutReasons[got.ActiveMsUnknown.Reason] {
		t.Errorf("a replaced own row: cut %+v, time %+v", got.CutCoverage, got.ActiveMsUnknown)
	}
	if !slices.ContainsFunc(got.Coverage, func(c activity.Coverage) bool {
		return c.Source == CoverageSessionsReplaced || c.Source == CoverageNoSessionRow
	}) {
		t.Errorf("coverage %+v, want a cut source", got.Coverage)
	}

	changed := newFixture()
	changed.invals = []SessionInvalidationRow{{HostRef: "good", SessionID: "same", At: t0.Add(11 * time.Minute)}}
	got, err = Session(changed)(t.Context(), sessionRead(store, every...))
	if err != nil {
		t.Fatalf("changed: %v", err)
	}
	for part, unknown := range map[string]*activity.Unknown{"compactions": got.CompactionsUnknown, "tool_calls": got.ToolCallsUnknown, "intervals": got.IntervalsUnknown, "transcript": got.TranscriptUnknown, "time": got.ActiveMsUnknown} {
		if unknown == nil || unknown.Reason != ReasonRowsChanged {
			t.Errorf("%s beside %+v, want rows_changed", part, unknown)
		}
	}
	if len(got.Compactions) != 0 || len(got.ToolCalls) != 0 || len(got.Transcript) != 0 {
		t.Errorf("a changed session answered a part: %+v", got)
	}
}

// TestTheFieldsThisPartDoesNotReadYetCarryTheirReason holds the fields of the contract whose
// source this part does not read: each is null, or an empty list, beside an unknown that says so,
// on the detail and on each session below it, and the buckets of the window are named.
func TestTheFieldsThisPartDoesNotReadYetCarryTheirReason(t *testing.T) {
	t.Parallel()
	store, views := fullFixture()
	got, err := Session(views)(t.Context(), sessionRead(store, every...))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for name, unknown := range map[string]*activity.Unknown{
		"last_event_at": got.LastEventAtUnknown, "now": got.NowUnknown, "events": got.EventsUnknown,
		"activity": got.ActivityUnknown, "time_by_state": got.TimeByStateUnknown, "longest_tool_calls": got.LongestToolCallsUnknown,
	} {
		if unknown == nil || unknown.Reason != ReasonNotRead {
			t.Errorf("%s beside %+v, want not_read", name, unknown)
		}
	}
	if got.LastEventAt != nil || got.Now != nil || got.TimeByState != nil {
		t.Errorf("a field with no source holds a value: last_event_at %v now %v time_by_state %v", got.LastEventAt, got.Now, got.TimeByState)
	}
	if got.Events == nil || len(got.Events) != 0 || got.Activity == nil || len(got.Activity) != 0 || got.LongestToolCalls == nil || len(got.LongestToolCalls) != 0 {
		t.Errorf("a list with no source is not empty: events %v activity %v longest %v", got.Events, got.Activity, got.LongestToolCalls)
	}
	if got.BucketMs != activity.TimelineBucketMs(window) || got.Buckets != activity.TimelineBucketCount {
		t.Errorf("buckets %d of %d ms, want %d of %d ms", got.Buckets, got.BucketMs, activity.TimelineBucketCount, activity.TimelineBucketMs(window))
	}
	if len(got.Subagents) == 0 {
		t.Fatal("the fixture has sessions below this one")
	}
	for _, agent := range got.Subagents {
		if agent.NowUnknown == nil || agent.NowUnknown.Reason != ReasonNotRead || agent.Now != nil ||
			agent.ActivityUnknown == nil || agent.Activity == nil || len(agent.Activity) != 0 {
			t.Errorf("the session %s below this one: now %+v beside %+v, activity %v beside %+v", agent.SessionID, agent.Now, agent.NowUnknown, agent.Activity, agent.ActivityUnknown)
		}
	}
}
