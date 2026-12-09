package raw

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func TestQueuedDesignTurnsDoNotInventWorkflowWorkOrSlots(t *testing.T) {
	t.Parallel()
	for _, msg := range []string{
		"workflow: a person's decision on a tree waiting for its slot is kept for its architect's start",
		"workflow: a session's decision on a tree waiting for its slot is not kept",
	} {
		t.Run(msg, func(t *testing.T) {
			t.Parallel()
			manifest := shortWindow(t)
			manifest.Parts[0].Rule = "legion-v19.57.3"
			dir := writeRawDir(t, manifest, map[string]string{
				RawLogFile: jsonLines(bootLine,
					fmt.Sprintf(`{"time":"2001-03-05T10:05:00Z","msg":%q,"issue":"ACME-2","root":"ACME-1","ask":"ask-1","decision":"ask-reply","ref":"dispatch://ACME-2/comment/reply-1","actor":"session:actor-1"}`, msg),
					`{"time":"2001-03-05T10:09:00Z","msg":"supervise: launched","claim":"legion-acme-acme-1-architect","generation":1,"incarnation":"00000000-0000-4000-8000-000000000001/1","resumed":false}`,
					`{"time":"2001-03-05T10:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":1}`,
					`{"time":"2001-03-05T10:20:00Z","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-architect","generation":1}`,
					`{"time":"2001-03-05T10:15:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"design","version":1,"open":false}`),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:30:00", "todo", "", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			if len(in.Segments) != 0 || len(in.Slots) != 0 || len(in.Turns) != 1 {
				t.Fatalf("design turn became work/slot or was discarded: %+v", in)
			}
			if len(w.Issues["ACME-1"].Gates) != 1 || len(in.Pods) != 1 {
				t.Fatalf("observed gate or pod was discarded: gates=%+v pods=%+v", w.Issues["ACME-1"].Gates, in.Pods)
			}
			if len(in.QueuedDecisions) != 1 || in.QueuedDecisions[0].Issue != "ACME-2" || in.QueuedDecisions[0].Root != "ACME-1" || in.QueuedDecisions[0].Ref != "dispatch://ACME-2/comment/reply-1" {
				t.Errorf("native decision identities were not retained: %+v", in.QueuedDecisions)
			}
			if len(in.Workflow) != 1 || in.Workflow[0].State != window.WorkflowPreStart {
				t.Errorf("positive queued evidence did not establish pre-workflow history: %+v", in.Workflow)
			}
		})
	}
}

func TestAGateOpeningIsARanTransitionNotAWorkAnchor(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	manifest.Parts[0].Rule = "legion-v19.57.3"
	dir := writeRawDir(t, manifest, map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:05:00Z","msg":"workflow: a person's decision on a tree waiting for its slot is kept for its architect's start","issue":"ACME-1","root":"ACME-1","ask":"ask-1","decision":"ask-reply","ref":"dispatch://ACME-1/comment/reply-1","actor":"user:person-1"}`,
			`{"time":"2001-03-05T10:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":1}`,
			`{"time":"2001-03-05T10:15:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"design","version":1,"open":false}`,
			`{"time":"2001-03-05T10:30:00Z","msg":"workflow: design gate opened","issue":"ACME-1","artifact":"design","version":1,"event":"approved"}`),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:30:00", "todo", "", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	in := w.Issues["ACME-1"].Timeline
	if len(in.Segments) != 0 || len(in.Slots) != 0 || len(in.Workflow) != 2 || in.Workflow[1].State != window.WorkflowUnknown || in.Workflow[1].Field != "lifecycle.OpenUnderWorkflow" || !in.Workflow[1].From.Equal(mustAt(t, "2001-03-05T10:30:00Z")) {
		t.Errorf("gate opening invented work or defaulted lifecycle: %+v", in)
	}
	if !slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
		return input.Kind == "workflow-start" && input.Subject == "ACME-1"
	}) {
		t.Errorf("missing lifecycle interval not reported: %+v", w.Unreadable)
	}
}

// A turn line's generation is its claim's, the count of the claim's launches, and not the entry's
// run generation: an architect turn of any launch of its claim inside the entry's span is the
// run's one activity, read the same as a turn of the claim's first launch.
func TestAnArchitectTurnAloneLeavesStartednessUnknown(t *testing.T) {
	t.Parallel()
	for _, claimGeneration := range []uint64{1, 5} {
		t.Run(fmt.Sprintf("claim generation %d", claimGeneration), func(t *testing.T) {
			t.Parallel()
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile: jsonLines(bootLine,
					fmt.Sprintf(`{"time":"2001-03-05T10:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":%d}`, claimGeneration)),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:30:00", "todo", "", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			if len(in.Segments) != 0 || len(in.Slots) != 0 || len(in.Workflow) != 1 || in.Workflow[0].State != window.WorkflowUnknown ||
				in.Workflow[0].Generation != 1 {
				t.Errorf("arbitrary architect turn supplied a start or an unstarted default: %+v", in)
			}
		})
	}
}

func TestAnEarlierStartSurvivesSlotReleaseAndLaterArchitectTurns(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T09:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
			`{"time":"2001-03-05T09:50:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
			`{"time":"2001-03-05T10:00:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T10:07:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
			`{"time":"2001-03-05T10:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":1}`),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:30:00", "todo", "", nil) +
			stateEvent("ACME-1", 2, "10:05:00", "in_progress", "", []string{"ACME-6"}),
		RawEventsDir + "/ACME-6.jsonl": stateEvent("ACME-6", 1, "09:00:00", "backlog", "", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	in := w.Issues["ACME-1"].Timeline
	if len(in.Segments) != 3 || !in.Segments[0].Start.Equal(mustAt(t, "2001-03-05T09:40:00Z")) || len(in.Slots) != 1 || !in.Slots[0].End.Equal(mustAt(t, "2001-03-05T09:50:00Z")) || len(in.Workflow) != 0 {
		t.Errorf("release erased the evidenced earlier start or manufactured a fresh grant: %+v", in)
	}
	// No planner or implementer turn exists. The native moves, not an arbitrary
	// later turn, must retain these pieces and their original run's link wait.
	if len(in.Segments) == 3 && (!in.Segments[1].Start.Equal(mustAt(t, "2001-03-05T10:00:00Z")) ||
		!in.Segments[2].Start.Equal(mustAt(t, "2001-03-05T10:07:00Z"))) {
		t.Errorf("native continuations lost their evidenced phase starts: %+v", in.Segments)
	}
	if len(in.Waits) != 1 || in.Waits[0].Kind != window.WaitLink || !in.Waits[0].Start.Equal(mustAt(t, "2001-03-05T10:05:00Z")) {
		t.Errorf("the established flight lost its measured link wait after release: %+v", in.Waits)
	}
}

func TestAQueuedRootsUnmappedGateOpeningLeavesHistoryUnknown(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:05:00Z","msg":"workflow: a session's decision on a tree waiting for its slot is not kept","issue":"ACME-1","root":"ACME-1","ask":"ask-1","decision":"ask-reply","ref":"dispatch://ACME-1/comment/reply-1","actor":"session:actor-1"}`,
			`{"time":"2001-03-05T10:30:00Z","msg":"workflow: design gate opened","issue":"ACME-1","artifact":"unretained-registration","version":1,"event":"approved"}`),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:30:00", "todo", "", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	history := w.Issues["ACME-1"].Timeline.Workflow
	if len(history) != 2 || history[1].State != window.WorkflowUnknown ||
		!history[1].From.Equal(mustAt(t, "2001-03-05T10:30:00Z")) {
		t.Errorf("an opening with missing gate history was silently defaulted pre-workflow: %+v", history)
	}
}

func TestAnEstablishedStartAndLinkWaitNeedNoLaterTurn(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T09:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
			`{"time":"2001-03-05T09:50:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:30:00", "todo", "", nil) +
			stateEvent("ACME-1", 2, "10:05:00", "in_progress", "", []string{"ACME-6"}),
		RawEventsDir + "/ACME-6.jsonl": stateEvent("ACME-6", 1, "09:00:00", "backlog", "", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	in := w.Issues["ACME-1"].Timeline
	if len(in.Turns) != 0 || len(in.Segments) != 1 ||
		!in.Segments[0].Start.Equal(mustAt(t, "2001-03-05T09:40:00Z")) ||
		len(in.Slots) != 1 || !in.Slots[0].End.Equal(mustAt(t, "2001-03-05T09:50:00Z")) {
		t.Errorf("an evidenced earlier start needed a new turn or grant: %+v", in)
	}
	if len(in.Waits) != 1 || in.Waits[0].Kind != window.WaitLink ||
		!in.Waits[0].Start.Equal(mustAt(t, "2001-03-05T10:05:00Z")) {
		t.Errorf("the earlier flight lost its link wait: %+v", in.Waits)
	}
}

func TestLaterNativeWorkDoesNotInventTheEarlierRunAnchor(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T09:30:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":1}`,
			`{"time":"2001-03-05T10:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:10:00", "todo", "", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	in := w.Issues["ACME-1"].Timeline
	if len(in.Segments) != 1 || in.Segments[0].Phase != "planning" ||
		!in.Segments[0].Start.Equal(mustAt(t, "2001-03-05T10:30:00Z")) {
		t.Errorf("later native work was dropped or the earlier turn became admitted work: %+v", in.Segments)
	}
	if !slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
		return span.State == window.WorkflowAnchorUnknown && span.Field == "first workflow-run start anchor"
	}) {
		t.Errorf("a retained phase silently supplied the unestablished earlier anchor: %+v", in.Workflow)
	}
}

func TestSelfReadmissionQueuedHistoryRequiresTheEarlierHandoverToBeCleared(t *testing.T) {
	t.Parallel()
	for _, cleared := range []bool{false, true} {
		t.Run(fmt.Sprintf("earlier queued-root grant=%v", cleared), func(t *testing.T) {
			t.Parallel()
			manifest := shortWindow(t)
			manifest.Parts[0].Rule = "legion-v22.14.1"
			lines := []string{
				bootLine,
				`{"time":"2001-03-05T09:10:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
				`{"time":"2001-03-05T09:14:00Z","msg":"workflow: rejected stale hand-over event","issue":"ACME-1","tree":"ACME-9","linger":1}`,
				`{"time":"2001-03-05T09:15:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`,
			}
			if cleared {
				lines = append(lines,
					`{"time":"2001-03-05T09:20:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":null,"passed":null}`)
			}
			lines = append(lines,
				`{"time":"2001-03-05T09:30:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
				`{"time":"2001-03-05T09:30:01Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
				`{"time":"2001-03-05T09:45:00Z","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`,
				`{"time":"2001-03-05T09:46:00Z","msg":"workflow: a person's decision on a tree waiting for its slot is kept for its architect's start","issue":"ACME-1","root":"ACME-1","ask":"ask-1","decision":"ask-reply","ref":"dispatch://ACME-1/comment/reply-1","actor":"user:person-1"}`,
				`{"time":"2001-03-05T09:47:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":2}`,
				`{"time":"2001-03-05T09:48:00Z","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-architect","generation":2}`,
				`{"time":"2001-03-05T10:30:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)
			dir := writeRawDir(t, manifest, map[string]string{
				RawLogFile: jsonLines(lines...),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:05:00", "todo", "ACME-9", nil) +
					stateEvent("ACME-1", 2, "09:30:00", "backlog", "ACME-9", nil) +
					stateEvent("ACME-1", 3, "09:40:00", "todo", "ACME-9", nil),
				RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			// Accepted hand-over calls readmit, raising 1 to 2 (v22.14.1
			// admit/admit.go:1171-1172,1336-1358). The native leave and
			// later todo raise it again to 3. The rejected line raises none.
			if len(in.Entries) != 2 || in.Entries[1].Generation != 3 ||
				len(in.Handovers) != 1 || !in.Handovers[0].RunningBy.IsZero() || len(in.QueuedDecisions) != 1 {
				t.Fatalf("fixture lost its self-readmission, zero running bound or queued decision: %+v", in)
			}
			if len(in.Entries[0].Trees) != 1 || in.Entries[0].Trees[0].Generation != 2 {
				t.Errorf("accepted/stale hand-over generation facts = %+v; want only the accepted move at generation 2", in.Entries[0].Trees)
			}
			want := window.WorkflowUnknown
			if cleared {
				want = window.WorkflowPreStart
			}
			if !slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
				return span.Generation == 3 && span.State == want && span.From.Equal(in.Entries[1].At) &&
					span.To.Equal(mustAt(t, "2001-03-05T10:30:00Z"))
			}) {
				t.Errorf("second generation lacks %s before its first work: %+v", want, in.Workflow)
			}
			unknownAnchor := slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
				return span.Generation == 3 && span.State == window.WorkflowAnchorUnknown
			})
			if unknownAnchor == cleared {
				t.Errorf("unknown first-run anchor = %v after earlier clear=%v: %+v", unknownAnchor, cleared, in.Workflow)
			}
			if cleared && slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
				return input.Subject == "ACME-1" && (input.Kind == "workflow-start" || input.Kind == "filing-anchor")
			}) {
				t.Errorf("proved pre-start history was reported unreadable: %+v", w.Unreadable)
			}
		})
	}
}

func TestAWithinGenerationHandoverStillSuppressesQueuedStartEvidence(t *testing.T) {
	t.Parallel()
	start := mustAt(t, "2001-03-05T10:00:00Z")
	handover := mustAt(t, "2001-03-05T10:15:00Z")
	first := mustAt(t, "2001-03-05T10:30:00Z")
	iss := issueTrace{
		key: "ACME-1",
		entries: []window.Entry{{At: start, Tree: "ACME-9", Generation: 1,
			Trees: []window.TreeAt{{At: handover, Tree: "ACME-1"}}}},
		handovers: []window.RootHandover{{At: handover, From: "ACME-9"}},
		slots:     []window.SlotSpan{{Start: first, Kind: "queued_root"}},
		queued:    []time.Time{mustAt(t, "2001-03-05T10:05:00Z")},
		turns:     []window.Turn{{Start: mustAt(t, "2001-03-05T10:10:00Z"), Generation: 1}},
		visits:    []visit{{workerStart: first}},
	}
	b := traceBuilder{t: &traceResult{from: start, start: start}}
	b.workflowHistory(&iss)
	if len(iss.workflow) != 2 || iss.workflow[0].State != window.WorkflowUnknown ||
		iss.workflow[1].State != window.WorkflowAnchorUnknown {
		t.Errorf("a later handover's grant was treated as a clear by the earlier entry: %+v", iss.workflow)
	}
}

func TestWorkflowHistoryKeepsEstablishedInitialWorkWithZeroLookback(t *testing.T) {
	t.Parallel()
	start := mustAt(t, "2001-03-05T10:00:00Z")
	iss := issueTrace{
		key:     "ACME-1",
		entries: []window.Entry{{At: mustAt(t, "2001-03-05T08:00:00Z"), Tree: "ACME-1", Generation: 1}},
		turns:   []window.Turn{{Start: mustAt(t, "2001-03-05T09:30:00Z"), Generation: 1}},
		visits:  []visit{{workerStart: start, before: true}},
	}
	b := traceBuilder{t: &traceResult{from: start, start: start}}
	b.workflowHistory(&iss)
	if len(iss.workflow) != 0 || len(b.t.unplaced) != 0 {
		t.Errorf("zero lookback turned established carried work into an unknown start: history=%+v unreadable=%+v",
			iss.workflow, b.t.unplaced)
	}
}
