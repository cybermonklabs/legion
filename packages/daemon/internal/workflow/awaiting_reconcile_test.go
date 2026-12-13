package workflow

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// awaitRootView is an admitted root holding its admission slot whose architect handed a question
// back at 5, with its architect's claim working and its task taken: the view decideAwait would
// enter on.
func awaitRootView() awaitView {
	root := askRoot()
	root.DeclaredSeq, root.DeclaredAt = 5, time.Date(2026, 9, 22, 23, 0, 0, 0, time.UTC)
	return awaitView{
		Root:    root,
		Slotted: true,
		Run:     record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateWorking}},
		Asks: []record.RootAsk{
			{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true, Seq: 5, WaitingOn: "human", WaitingOnSeq: 5, ByTree: true},
		},
	}
}

// specGates is gate as the one row an issue holds, under the spec step: what a deployment that
// resolves `root-issues` to the single step spec records.
func specGates(gate record.DesignGate) map[record.DesignStep]record.DesignGate {
	gate.Step = record.DesignStepSpec
	return map[record.DesignStep]record.DesignGate{record.DesignStepSpec: gate}
}

// stepGates is gate as the one row an issue holds, under step, and no row for a nil gate: the rows
// a resume reads (resumeTask) of a root whose one registered step is the step in question.
func stepGates(step record.DesignStep, gate *record.DesignGate) map[record.DesignStep]record.DesignGate {
	if gate == nil {
		return nil
	}
	held := *gate
	held.Step = step
	return map[record.DesignStep]record.DesignGate{step: held}
}

// decideAwait is the whole rule for whether a root waits on a person, checked in one order and
// from the record alone. Each row below is one reason it does not, and the last is the wait.
func TestDecideAwaitsTable(t *testing.T) {
	t.Parallel()
	confirmed := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		view func(*awaitView)
		want act
		why  string
	}{
		{"a root in a phase of its own", func(v *awaitView) { v.Root.Phase = phase.Planning }, actStay, "not an admitted root"},
		{"a root that left the workflow", func(v *awaitView) { v.Root.Status = "backlog" }, actStay, "not an admitted root"},
		{"a child", func(v *awaitView) { v.Root.Tree = "LEGION-1" }, actStay, "not an admitted root"},
		{"an architect that handed nothing back", func(v *awaitView) { v.Root.DeclaredSeq = 0 }, actStay, "handed nothing"},
		{"nothing left with the person", func(v *awaitView) { v.Asks[0].WaitingOn = "agent" }, actTakeIn, "still with the person"},
		{"a question the root's tree did not open", func(v *awaitView) { v.Asks[0].ByTree = false }, actTakeIn, "still with the person"},
		{"an approval request rather than a question", func(v *awaitView) { v.Asks[0].Kind = record.AskApproval }, actTakeIn, "still with the person"},
		{"nothing left with the person while a member is in a phase", func(v *awaitView) {
			v.Asks[0].WaitingOn = "agent"
			v.Members = []record.Issue{{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Implementing, Status: "in_progress"}}
		}, actTakeIn, "still with the person"},
		{"a member of its tree in a phase", func(v *awaitView) {
			v.Members = []record.Issue{{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Implementing, Status: "in_progress"}}
		}, actStay, "of its tree is in implementing"},
		{"a member out of the workflow", func(v *awaitView) {
			v.Members = []record.Issue{{Key: "LEGION-209", Tree: "LEGION-208", Phase: phase.Implementing, Status: "done"}}
		}, actEnter, "awaiting an answer"},
		{"a root that could not resume", func(v *awaitView) { v.Unresumable = "claimed by user:alice" }, actStay, "could not resume"},
		{"an architect whose start is still queued", func(v *awaitView) {
			v.Run = record.RoleRun{Queued: []record.QueuedSupervise{{Request: record.SuperviseRequest{Op: "start"}}},
				Claim: &record.RoleClaim{State: supervise.StateWorking}}
		}, actStay, "start still queued"},
		{"an architect with no claim yet", func(v *awaitView) { v.Run = record.RoleRun{} }, actStay, "no claim yet"},
		{"an architect still starting", func(v *awaitView) {
			v.Run = record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateLaunching}}
		}, actStay, "still starting"},
		{"an architect that has not taken its task", func(v *awaitView) {
			v.Run = record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateWorking, Pending: &supervise.Delivery{}}}
		}, actStay, "not taken its task"},
		{"an architect working the task it took", func(v *awaitView) {
			v.Run = record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateWorking, Pending: &supervise.Delivery{ConfirmedAt: confirmed}}}
		}, actEnter, "awaiting an answer"},
		{"a person who already acted after the hand-back", func(v *awaitView) { v.Asks[0].PersonSeq = 7 }, actTellInPlace, "already acted"},
		{"a person who acted before it", func(v *awaitView) { v.Asks[0].PersonSeq = 4 }, actEnter, "awaiting an answer"},
		{"a person's answer of the gate's approval request after it", func(v *awaitView) {
			v.Gates = specGates(record.DesignGate{Issue: "LEGION-208", ArtifactID: gateDoc, LatestVersion: 1})
			v.Asks = append(v.Asks, record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: gateDoc, Seq: 7,
				WaitingOn: "human", WaitingOnSeq: 4, ClosedBy: record.ClosedByPerson, ClosedSeq: 7, PersonAnswerSeq: 7})
		}, actEnter, "awaiting an answer"},
		{"a person's answer of another document's approval request after it", func(v *awaitView) {
			v.Gates = specGates(record.DesignGate{Issue: "LEGION-208", ArtifactID: gateDoc, LatestVersion: 1})
			v.Asks = append(v.Asks, record.RootAsk{Issue: "LEGION-208", Ask: "ask-plan", Kind: record.AskApproval, Artifact: "artifact-plan", Seq: 7,
				WaitingOn: "human", WaitingOnSeq: 4, ClosedBy: record.ClosedByPerson, ClosedSeq: 7, PersonAnswerSeq: 7})
		}, actTellInPlace, "already acted"},
		{"a wait on the oldest question still with the person", func(v *awaitView) {
			v.Asks = append(v.Asks, record.RootAsk{Issue: "LEGION-208", Ask: "ask-older", Kind: record.AskQuestion,
				Open: true, Seq: 3, WaitingOn: "human", WaitingOnSeq: 3, ByTree: true})
		}, actEnter, "question ask-older"},
		{"a wait on the question longest on the person's turn, whatever reopened it since", func(v *awaitView) {
			v.Asks = append(v.Asks, record.RootAsk{Issue: "LEGION-208", Ask: "ask-restored", Kind: record.AskQuestion,
				Open: true, Seq: 9, WaitingOn: "human", WaitingOnSeq: 3, ClosedBy: record.ClosedBySettlement, ClosedSeq: 4, ByTree: true})
		}, actEnter, "question ask-restored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := awaitRootView()
			tc.view(&view)
			got := decideAwait(view)
			if got.Act != tc.want || !strings.Contains(got.Why, tc.why) {
				t.Fatalf("decideAwait = %+v, want act %v because %q", got, tc.want, tc.why)
			}
			if got.Act == actEnter && (got.Waiting.Since.Seq != view.Root.DeclaredSeq || !got.Waiting.Since.At.Equal(view.Root.DeclaredAt)) {
				t.Fatalf("the wait begins at %+v, want the newest hand-back %d at %s", got.Waiting.Since, view.Root.DeclaredSeq, view.Root.DeclaredAt)
			}
		})
	}
}

// A root waits on its design gate when the gate is registered, armed and closed and the approval
// request it names is with the person: the wait is on the gate at its latest version, on its
// document, ahead of any question, and begins at the newest hand-back. A person's act on the
// request is told in place like any act; a review the gate holds is not an act told here (the
// daemon's own notice told it, a handout), and an open gate, a gate off, or a request on the
// agent's turn asks the person for nothing.
func TestDecideAwaitsOnTheGate(t *testing.T) {
	t.Parallel()
	approved := 4
	gateView := func() awaitView {
		view := awaitRootView()
		view.Asks = []record.RootAsk{{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "human", Seq: 5}}
		view.Gates = specGates(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4})
		view.Steps = []record.DesignStep{record.DesignStepSpec}
		return view
	}
	for _, tc := range []struct {
		name string
		view func(*awaitView)
		want act
		why  string
	}{
		{"the request with the person", func(*awaitView) {}, actEnter, "spec version 4 is awaiting a person's review"},
		{"the request beside an older question", func(v *awaitView) {
			v.Asks = append(v.Asks, record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true, WaitingOn: "human", ByTree: true, Seq: 3})
		}, actEnter, "spec version 4"},
		{"the request on the agent's turn", func(v *awaitView) { v.Asks[0].WaitingOn = "agent" }, actTakeIn, "still with the person"},
		{"the request of a gate already open", func(v *awaitView) {
			gate := v.Gates[record.DesignStepSpec]
			gate.ApprovedVersion = &approved
			v.Gates = specGates(gate)
		}, actTakeIn, "still with the person"},
		{"the request where the deployment gates no step", func(v *awaitView) { v.Steps = nil }, actTakeIn, "still with the person"},
		{"an approval request of another document", func(v *awaitView) { v.Asks[0].Artifact = "artifact-other" }, actTakeIn, "still with the person"},
		{"a person's reply on the request after the hand-back", func(v *awaitView) { v.Asks[0].PersonSeq = 7 }, actTellInPlace, "already acted"},
		{"a changes request the gate already told after the hand-back", func(v *awaitView) {
			reason := "say more"
			gate := v.Gates[record.DesignStepSpec]
			gate.ToldChangesVersion, gate.ToldChangesReason, gate.ToldChangesMark = &approved, reason, record.EventMark{Seq: 7}
			v.Gates = specGates(gate)
		}, actEnter, "spec version 4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := gateView()
			tc.view(&view)
			got := decideAwait(view)
			if got.Act != tc.want || !strings.Contains(got.Why, tc.why) {
				t.Fatalf("decideAwait = %+v, want act %v because %q", got, tc.want, tc.why)
			}
			if got.Act == actEnter && (got.Waiting.GateVersion != 4 || got.Waiting.Artifact != "artifact-208" || got.Waiting.Ask != "" ||
				got.Waiting.Since.Seq != view.Root.DeclaredSeq) {
				t.Fatalf("the wait = %+v, want the gate at version 4 of artifact-208 from the newest hand-back %d", got.Waiting, view.Root.DeclaredSeq)
			}
		})
	}
}

// A person's act the record already holds, recorded after the hand-back, is told to the architect
// where it stands rather than starting a wait nothing would answer: the act on the subject
// question is named as that question's, one on any other ask as a reply in its thread.
func TestAnActAlreadyRecordedTellsTheArchitectInPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ask    record.RootAsk
		answer record.Answer
		detail string
	}{
		{"on the subject question", record.RootAsk{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: true,
			Seq: 5, WaitingOn: "human", WaitingOnSeq: 5, ByTree: true, PersonSeq: 7}, record.AnsweredByAsk, "ask-q"},
		{"on another ask of the root", record.RootAsk{Issue: "LEGION-208", Ask: "ask-other", Kind: record.AskQuestion, Open: false,
			Seq: 6, PersonSeq: 7}, record.AnsweredByReply, "ask-other"},
		{"a person's answer of another ask", record.RootAsk{Issue: "LEGION-208", Ask: "ask-other", Kind: record.AskQuestion, Open: false,
			Seq: 7, ClosedBy: record.ClosedByPerson, ClosedSeq: 7, PersonAnswerSeq: 7}, record.AnsweredByReply, "ask-other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := awaitRootView()
			if tc.ask.Ask == "ask-q" {
				view.Asks[0] = tc.ask
			} else {
				view.Asks = append(view.Asks, tc.ask)
			}
			got := decideAwait(view)
			if got.Act != actTellInPlace || got.Answer != tc.answer || got.Detail != tc.detail {
				t.Fatalf("decideAwait = %+v, want it told in place as %s on %s", got, tc.answer, tc.detail)
			}
		})
	}
}

// resumeHead is the head every resume task of LEGION-208 opens with.
var resumeHead = texts.TaskHead{Kind: texts.RootResume, Issue: "LEGION-208"}

// resumeRecordOf is the resume task of LEGION-208 as RootResume writes it from the one row gate is
// of step (stepGates), failing the test unless it renders, and the text it renders to keeps the
// design-approved wake exactly where the gate is open.
func resumeRecordOf(t *testing.T, waiting record.Awaiting, step record.DesignStep, gate *record.DesignGate,
	asks []record.RootAsk, armed bool,
) texts.RootResumeRecord {
	t.Helper()
	got := RootResume("LEGION-208", waiting, step, stepGates(step, gate), asks, armed)
	text := taskText(got)
	readTaskOf(t, text)
	if open := got.GateOpen != nil && *got.GateOpen; strings.Contains(text, texts.DesignApprovedWake) != open {
		t.Fatalf("the resume task %q carries the design-approved wake %t, want it exactly where the gate is open (%t)",
			text, !open, open)
	}
	return got
}

// The task an answered root's architect resumes with names what answered the wait, how the
// document of the step in question stands now (that document whatever the act, as an earlier release named it in
// each sentence of the gate), what waits on the architect and what is still with the person, each
// as a field.
func TestTheResumeTaskNamesEveryItemStillWithThePerson(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	version, later := 3, 4
	asks := []record.RootAsk{
		{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: false, ByTree: true, Seq: 8},
		{Issue: "LEGION-208", Ask: "ask-still", Kind: record.AskQuestion, Open: true, WaitingOn: "human", ByTree: true, Seq: 6},
		{Issue: "LEGION-208", Ask: "ask-yours", Kind: record.AskQuestion, Open: true, WaitingOn: "agent", ByTree: true, Seq: 7},
	}
	still, yours := []string{"dispatch://LEGION-208/ask/ask-still"}, []string{"dispatch://LEGION-208/ask/ask-yours"}
	for _, tc := range []struct {
		name    string
		waiting record.Awaiting
		step    record.DesignStep
		gate    *record.DesignGate
		want    texts.RootResumeRecord
	}{
		{
			name:    "a person's answer with the primary document approved",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q"},
			step:    record.DesignStepSpec,
			gate:    &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: &version},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActAsk, Ask: "dispatch://LEGION-208/ask/ask-q", Document: "dispatch://LEGION-208/spec",
				DocumentVersion: 3, GateOpen: new(true), GateArmed: new(true), WithPerson: still, WaitingOnYou: yours},
		},
		{
			// A deployment that gates the criteria step first stands on that step, not on the
			// spec: the task names the Verification document, whose version it gives.
			name:    "an approval of the Verification document, the step the work stands on",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval, AnsweredDetail: "version 3"},
			step:    record.DesignStepCriteria,
			gate: &record.DesignGate{Issue: "LEGION-208", Step: record.DesignStepCriteria, ArtifactID: "artifact-criteria",
				LatestVersion: 3, ApprovedVersion: &version},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: "dispatch://LEGION-208/artifact/" + dispatch.VerificationSlug,
				Version: 3, DocumentVersion: 3, GateOpen: new(true), GateArmed: new(true), WithPerson: still, WaitingOnYou: yours},
		},
		{
			// Round 2, adversarial P2-1 and outside-whole P2-1: no design-approved notice reaches
			// a waiting root, so the resume is its design-approved wake.
			name:    "an approval that answered the wait",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval, AnsweredDetail: "version 3"},
			step:    record.DesignStepSpec,
			gate:    &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: &version},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: "dispatch://LEGION-208/spec", Version: 3,
				DocumentVersion: 3, GateOpen: new(true), GateArmed: new(true), WithPerson: still, WaitingOnYou: yours},
		},
		{
			// INFRA-3136 R2, review round 16: the approval that answered is the predicate's to judge
			// (SupersedingApproval), not the gate's. A newer version closed the gate and keeps the
			// approval of version 3 as the one below the latest, so that approval still stands.
			name: "an approval that answered the wait, below a newer version",
			waiting: record.Awaiting{GateVersion: 3, Artifact: "artifact-208", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 3", AnsweredDocument: &record.AnsweredDocument{Version: 3}},
			step: record.DesignStepSpec,
			gate: &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: &version},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: "dispatch://LEGION-208/spec", Version: 3,
				DocumentVersion: 4, GateOpen: new(false), GateArmed: new(true), ApprovalStands: true, WithPerson: still, WaitingOnYou: yours},
		},
		{
			name: "an approval that answered the wait, replaced by a later approval",
			waiting: record.Awaiting{GateVersion: 3, Artifact: "artifact-208", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 3", AnsweredDocument: &record.AnsweredDocument{Version: 3}},
			step: record.DesignStepSpec,
			gate: &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: &later},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: "dispatch://LEGION-208/spec", Version: 3,
				DocumentVersion: 4, GateOpen: new(true), GateArmed: new(true), ApprovalEnded: texts.ApprovalEndedLaterApproval, LaterApproval: 4,
				WithPerson: still, WaitingOnYou: yours},
		},
		{
			name: "an approval that answered the wait, cleared by a later changes request",
			waiting: record.Awaiting{GateVersion: 3, Artifact: "artifact-208", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 3", AnsweredDocument: &record.AnsweredDocument{Version: 3}},
			step: record.DesignStepSpec,
			gate: &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: "dispatch://LEGION-208/spec", Version: 3,
				DocumentVersion: 3, GateOpen: new(false), GateArmed: new(true), ApprovalEnded: texts.ApprovalEndedLaterChanges,
				WithPerson: still, WaitingOnYou: yours},
		},
		{
			// INFRA-3136 R29: the architect registered another document on the step after the
			// approval that answered, which starts a fresh row (gateRegistered), and the person
			// approved that document. No later approval of the document approved replaced it, and
			// no changes request cleared it: the step holds another document, which is named.
			name: "an approval that answered the wait, of a document the step no longer holds",
			waiting: record.Awaiting{GateVersion: 3, Artifact: "artifact-208", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 3", AnsweredDocument: &record.AnsweredDocument{Version: 3, Artifact: "artifact-208", Step: record.DesignStepSpec}},
			step: record.DesignStepSpec,
			gate: &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-other", LatestVersion: 4, ApprovedVersion: &later},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: "dispatch://LEGION-208/spec", Version: 3,
				DocumentVersion: 4, GateOpen: new(true), GateArmed: new(true), ApprovalEnded: texts.ApprovalEndedOtherDocument, OtherDocument: "artifact-other",
				WithPerson: still, WaitingOnYou: yours},
		},
		{
			name: "a changes request with the gate closed",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges, AnsweredDetail: "version 4: \"say more\"",
				AnsweredDocument: &record.AnsweredDocument{Version: 4}},
			step: record.DesignStepSpec,
			gate: &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActChangesRequested, Document: "dispatch://LEGION-208/spec", Version: 4,
				DocumentVersion: 4, GateOpen: new(false), GateArmed: new(true), WithPerson: still, WaitingOnYou: yours, Reason: &texts.Words{Text: "say more"}},
		},
		{
			// Round 2, adversarial P3-2: the person approved the version after asking for changes,
			// before the resume, so the resume names the gate open on that approval, and that the
			// approval followed the review. The marks place the approval after the wait the review
			// answered, which is what SupersedingApproval reads (answeredDecision).
			name: "a changes request a later approval superseded",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges, AnsweredDetail: "version 3: \"split it\"",
				AnsweredDocument: &record.AnsweredDocument{Version: 3},
				Since:            record.EventMark{Seq: 5}},
			step: record.DesignStepSpec,
			gate: &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: &version,
				ApprovedMark: record.EventMark{Seq: 9}},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActChangesRequested, Document: "dispatch://LEGION-208/spec",
				DocumentVersion: 3, GateOpen: new(true), GateArmed: new(true), LaterApproval: 3, WithPerson: still, WaitingOnYou: yours},
		},
		{
			// INFRA-3136 R29: the changes request that answered was of a document the step no longer
			// holds, and the person approved the document registered after it. An approval of
			// another document than the one reviewed answers no review of it (SupersedingApproval,
			// asked of the document the review was of), so the review stands, and the resume says
			// that the step holds another document now.
			name: "a changes request that answered the wait, of a document the step no longer holds",
			waiting: record.Awaiting{GateVersion: 3, Artifact: "artifact-208", AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges,
				AnsweredDetail: "version 3: \"split it\"", AnsweredDocument: &record.AnsweredDocument{Version: 3, Artifact: "artifact-208", Step: record.DesignStepSpec},
				Since: record.EventMark{Seq: 5}},
			step: record.DesignStepSpec,
			gate: &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-other", LatestVersion: 4, ApprovedVersion: &later,
				ApprovedMark: record.EventMark{Seq: 9}},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActChangesRequested, Document: "dispatch://LEGION-208/spec", Version: 3,
				DocumentVersion: 4, GateOpen: new(true), GateArmed: new(true), OtherDocument: "artifact-other", WithPerson: still, WaitingOnYou: yours,
				Reason: &texts.Words{Text: "split it"}},
		},
		{
			// A question asked before any step of the gate was registered has no gate row (the
			// step stepInQuestion names is unregistered), so the task names no gate state, as
			// an earlier release's resume wrote no gate sentence for it.
			name:    "a question nobody will answer any more",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByClosed, AnsweredDetail: "a session of your tree"},
			step:    record.DesignStepSpec,
			gate:    nil,
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActClosed, Ask: "dispatch://LEGION-208/ask/ask-q",
				ClosedBy: "a session of your tree", WithPerson: still, WaitingOnYou: yours},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resumeRecordOf(t, tc.waiting, tc.step, tc.gate, asks, true); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("resume task\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// dispatch://INFRA-3111: the person requested changes to version 13, which answered the wait, and
// approved version 19 before the resume was sent. The resume names the approval that followed
// (LaterApproval, the gate open at version 19) and carries neither the review's version nor its
// reason, so its reader revises and registers nothing; with no approval after it, the changes
// request keeps its version and reason with the gate closed, which is the control.
func TestTheResumeTaskNamesNoReviewAnApprovalFollowed(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 11, 11, 20, 0, 0, 0, time.UTC)
	waiting := record.Awaiting{GateVersion: 13, Artifact: "artifact-208", AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges,
		AnsweredDetail: changesDetail(13, "split it"), AnsweredDocument: &record.AnsweredDocument{Version: 13}, Since: record.EventMark{Seq: 20}}
	approved := 19
	open := &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 19, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 40}}
	got := resumeRecordOf(t, waiting, record.DesignStepSpec, open, nil, true)
	want := texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActChangesRequested, Document: "dispatch://LEGION-208/spec",
		DocumentVersion: 19, GateOpen: new(true), GateArmed: new(true), LaterApproval: 19}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resume task\n%+v\nwant\n%+v: the approval of version 19 followed the changes request of version 13", got, want)
	}
	told := classify.RecordChangesTold(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 13}, 13, "split it", "", record.EventMark{Seq: 22})
	control := resumeRecordOf(t, waiting, record.DesignStepSpec, &told, nil, true)
	wantControl := texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActChangesRequested, Document: "dispatch://LEGION-208/spec", Version: 13,
		DocumentVersion: 13, GateOpen: new(false), GateArmed: new(true), Reason: &texts.Words{Text: "split it"}}
	if !reflect.DeepEqual(control, wantControl) {
		t.Fatalf("control resume task\n%+v\nwant\n%+v: no approval followed, the gate is closed at version 13", control, wantControl)
	}
}

// The open gate's resume carries the design-approved wake even for a rebuilt architect.
func TestTheDesignApprovedResumeTellsARebuiltArchitectItOwnsTheWork(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 11, 11, 20, 31, 58, 0, time.UTC)
	approved := 13
	waiting := record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q", Since: record.EventMark{Seq: 8}}
	open := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 13, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 23}}
	closed := open
	closed.LatestVersion = 14
	steps := []record.DesignStep{record.DesignStepSpec}
	for _, tc := range []struct {
		name string
		gate record.DesignGate
		wake bool
	}{
		{name: "the gate open", gate: open, wake: true},
		{name: "the gate closed by a newer version", gate: closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gates := specGates(tc.gate)
			task := resumeTaskFor("LEGION-208", waiting, steps, gates, nil)
			if strings.Contains(task, texts.DesignApprovedWake) != tc.wake {
				t.Fatalf("the resume %q carries the design-approved wake %t, want %t", task, !tc.wake, tc.wake)
			}
			if open := readTaskOf(t, task).fields["gate_open"]; open != strconv.FormatBool(tc.wake) {
				t.Fatalf("the resume names gate_open %q, want %t", open, tc.wake)
			}
		})
	}
}

// dispatch://INFRA-2964: two approval requests were made for version 13 and the person approved
// the second; the mirror still holds the first open. The approval answers it, whichever request it
// landed on (requestStands), so neither the resume nor the wait's start names it, while a request
// made after the approval still stands.
func TestAnApprovalOnALaterRequestOfOneVersionAnswersTheEarlierRequest(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 11, 11, 20, 31, 58, 0, time.UTC)
	approved := 13
	stale := record.RootAsk{Issue: "LEGION-208", Ask: "ask-first", Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "human",
		Seq: 10, WaitingOnSeq: 10}
	second := record.RootAsk{Issue: "LEGION-208", Ask: "ask-second", Kind: record.AskApproval, Artifact: "artifact-208", Seq: 22, WaitingOnSeq: 20,
		ClosedBy: record.ClosedByPerson, ClosedSeq: 22, PersonAnswerSeq: 22}
	gate := record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 13, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 23}}
	waiting := record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q", Since: record.EventMark{Seq: 8}}
	got := resumeRecordOf(t, waiting, record.DesignStepSpec, &gate, []record.RootAsk{stale, second}, true)
	want := texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActAsk, Ask: "dispatch://LEGION-208/ask/ask-q", Document: "dispatch://LEGION-208/spec",
		DocumentVersion: 13, GateOpen: new(true), GateArmed: new(true)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resume task\n%+v\nwant\n%+v: no request is still with the person or waits on the architect", got, want)
	}
	// A newer version closes the gate at 14 and keeps the approval of 13: the first request, older
	// than that approval, is still answered, and a request handed to the person after it stands.
	moved := gate
	moved.LatestVersion = 14
	if _, request := withHuman([]record.RootAsk{stale, second}, &moved); request {
		t.Fatalf("the request the approval answered is still with the person at version 14")
	}
	got = resumeRecordOf(t, waiting, record.DesignStepSpec, &moved, []record.RootAsk{stale, second}, true)
	want = texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActAsk, Ask: "dispatch://LEGION-208/ask/ask-q", Document: "dispatch://LEGION-208/spec",
		DocumentVersion: 14, GateOpen: new(false), GateArmed: new(true)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resume task at version 14\n%+v\nwant\n%+v: no word of the request the approval answered", got, want)
	}
	third := record.RootAsk{Issue: "LEGION-208", Ask: "ask-third", Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "human",
		Seq: 30, WaitingOnSeq: 30}
	if _, request := withHuman([]record.RootAsk{stale, second, third}, &moved); !request {
		t.Fatalf("a request the person was handed after the approval is not with the person")
	}
	gates := specGates(moved)
	if subject, ok := waitSubject([]record.RootAsk{stale, second}, []record.DesignStep{record.DesignStepSpec}, gates, record.EventMark{Seq: 31}); ok {
		t.Fatalf("a wait starts on %+v, want none: the one request still open on the mirror is the one the approval answered", subject)
	}
}

// With the design gate off, no approval is asked for: the resume task says the gate is not armed,
// which is what keeps its reader from advising a registration of an approval.
func TestTheResumeTaskUnderNoDesignGateAdvisesNoApproval(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	waiting := record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q"}
	gate := &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 2}
	got := resumeRecordOf(t, waiting, record.DesignStepSpec, gate, nil, false)
	want := texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActAsk, Ask: "dispatch://LEGION-208/ask/ask-q", Document: "dispatch://LEGION-208/spec", DocumentVersion: 2,
		GateOpen: new(false), GateArmed: new(false)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("resume task\n%+v\nwant\n%+v: the gate is neither open nor armed", got, want)
	}
}

// The task resuming a root that waited on its gate names a newer version that answered it, the
// closed gate's approval request with the person or on the architect's turn, and whether the
// request's own thread is open.
func TestTheResumeTaskOfAGateWait(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	gate := &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 5}
	for _, tc := range []struct {
		name    string
		waiting record.Awaiting
		asks    []record.RootAsk
		want    texts.RootResumeRecord
	}{
		{
			name:    "a newer version, the request on the architect's turn",
			waiting: record.Awaiting{GateVersion: 5, Artifact: "artifact-208", AnsweredAt: &answered, AnsweredBy: record.AnsweredByVersion, AnsweredDetail: "version 5"},
			asks:    []record.RootAsk{{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "agent", Seq: 9}},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActVersion, Document: "dispatch://LEGION-208/spec", Version: 5,
				DocumentVersion: 5, GateOpen: new(false), GateArmed: new(true), WaitingOnYou: []string{"dispatch://LEGION-208/ask/ask-approval"}, RequestOpen: true},
		},
		{
			name:    "a person's answer of a question, the request still with the person",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q"},
			asks: []record.RootAsk{{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "human", Seq: 9},
				{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, ByTree: true, Seq: 10}},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActAsk, Ask: "dispatch://LEGION-208/ask/ask-q", Document: "dispatch://LEGION-208/spec",
				DocumentVersion: 5, GateOpen: new(false), GateArmed: new(true), ApprovalRequest: 5, RequestOpen: true},
		},
		{
			name: "a changes request that closed the request",
			waiting: record.Awaiting{Ask: "ask-approval", AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges, AnsweredDetail: "version 5: \"say more\"",
				AnsweredDocument: &record.AnsweredDocument{Version: 5}},
			asks: []record.RootAsk{{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: "artifact-208", Seq: 11, ClosedSeq: 11, ClosedBy: record.ClosedByPerson}},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActChangesRequested, Document: "dispatch://LEGION-208/spec", Version: 5,
				DocumentVersion: 5, GateOpen: new(false), GateArmed: new(true), Reason: &texts.Words{Text: "say more"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resumeRecordOf(t, tc.waiting, record.DesignStepSpec, gate, tc.asks, true); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("resume task\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// The resume of a root whose step stands on, or waits on, an ancestor's approval never says a
// person approved the root's own document (dispatch://INFRA-3320, R1 and R2). An opening on an
// ancestor's approval names that approval: the ancestor's document and the version its approval
// stands for (basis, with the document and the version), whether the step stands open on it now
// (the gate open) or has closed again since. The detail of such an opening that a release before
// dispatch://INFRA-6065 stored, in its words, still names the approval the step stands open on
// (namesBasisApproval). A step that stands open on such an approval is the design-approved wake,
// whatever answered the wait. A step that still waits on the ancestor's request names that request
// and asks for no approval request of the root's own. A wait the end of such a wait answered is the
// act basis_ended, with the sentences of its end carried as the daemon's basis texts write them
// (BasisEnded), not a person's changes request on the root's document; and an end that came after
// the act that answered the wait is named beside that act.
func TestTheResumeTaskOfAStepOnAnAncestorsApproval(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	basis := record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 3, Approval: record.EventMark{Seq: 40, At: answered},
		Approver: "user:alice", RegisteredAt: answered}
	open := record.OpenOnBasis(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4}, basis)
	pendingOn := basis
	pendingOn.Version = 4
	pending := record.PendOnBasis(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4}, pendingOn, "ask-100")
	approvedByPerson := 4
	// storedApproval is the approval as a release before dispatch://INFRA-6065 stored it in a
	// wait's answered detail.
	const storedApproval = "a person approved version 3 of the primary document of LEGION-100 (dispatch://LEGION-100/spec)"
	const ended = "user:alice requested changes on version 4 of the primary document of LEGION-100 (dispatch://LEGION-100/spec): \"name the rollback path\". " +
		"The spec step of LEGION-208 no longer waits on approval request ask-100 of version 4 of the primary document of LEGION-100 (dispatch://LEGION-100/spec). " +
		"The step stays closed, registered on the primary document of LEGION-208 (dispatch://LEGION-208/spec) with no basis."
	const ownApproval = "user:alice approved version 4 of the primary document of LEGION-208 (dispatch://LEGION-208/spec), the root's own document. " +
		"That approval opened the spec step of LEGION-208 and ended its wait on the ancestor's request."
	ownRequest := []record.RootAsk{{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: "artifact-208", Open: true, WaitingOn: "human", Seq: 9}}
	asked := record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q"}
	const spec, ancestor = "dispatch://LEGION-208/spec", "dispatch://LEGION-100/spec"
	later, other := basis, basis
	later.Version = 5
	other.Issue, other.ArtifactID = "LEGION-90", "artifact-90"
	reopened := record.OpenOnBasis(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4}, later)
	moved := record.OpenOnBasis(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4}, other)
	for _, tc := range []struct {
		name    string
		waiting record.Awaiting
		gate    *record.DesignGate
		asks    []record.RootAsk
		want    texts.RootResumeRecord
	}{
		{
			name:    "an opening on an ancestor's approval that answered the wait",
			waiting: record.Awaiting{Artifact: "artifact-208", GateVersion: 4, AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval, AnsweredDetail: approvalDetail(4, &open)},
			gate:    &open,
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: spec, Version: 4, DocumentVersion: 4,
				GateOpen: new(true), GateArmed: new(true), Basis: texts.BasisOpened, BasisDocument: ancestor, BasisVersion: 3},
		},
		{
			name: "an opening on an ancestor's approval whose detail a release before stored in its own words",
			waiting: record.Awaiting{Artifact: "artifact-208", GateVersion: 4, AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 4" + basisOpenedAnswer + storedApproval},
			gate: &open,
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: spec, Version: 4, DocumentVersion: 4,
				GateOpen: new(true), GateArmed: new(true), Basis: texts.BasisOpened, BasisDocument: ancestor, BasisVersion: 3},
		},
		{
			name:    "an opening on an ancestor's approval that a new version closed since",
			waiting: record.Awaiting{Artifact: "artifact-208", GateVersion: 4, AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval, AnsweredDetail: approvalDetail(4, &open)},
			gate:    &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 5},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: spec, Version: 4, DocumentVersion: 5,
				GateOpen: new(false), GateArmed: new(true), Basis: texts.BasisOpened, BasisDocument: ancestor, BasisVersion: 3},
		},
		{
			// The ancestor's approval opened the step and answered the wait; a registration on a later
			// version of the ancestor's document came before the send, so the step stands on that
			// approval now. The act is still the opening (Basis opened, with the approval the answer
			// names, which no person gave of the root's version), and the basis it stands on now is in
			// fields of its own.
			name:    "an opening on an ancestor's approval that a registration on a later version of it replaced since",
			waiting: record.Awaiting{Artifact: "artifact-208", GateVersion: 4, AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval, AnsweredDetail: approvalDetail(4, &open)},
			gate:    &reopened,
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: spec, Version: 4, DocumentVersion: 4,
				GateOpen: new(true), GateArmed: new(true), Basis: texts.BasisOpened, BasisDocument: ancestor, BasisVersion: 3,
				StandingDocument: ancestor, StandingVersion: 5},
		},
		{
			name:    "an opening on an ancestor's approval that a registration on another ancestor's replaced since",
			waiting: record.Awaiting{Artifact: "artifact-208", GateVersion: 4, AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval, AnsweredDetail: approvalDetail(4, &open)},
			gate:    &moved,
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: spec, Version: 4, DocumentVersion: 4,
				GateOpen: new(true), GateArmed: new(true), Basis: texts.BasisOpened, BasisDocument: ancestor, BasisVersion: 3,
				StandingDocument: "dispatch://LEGION-90/spec", StandingVersion: 3},
		},
		{
			name:    "a person's answer of a question with the step open on an ancestor's approval",
			waiting: asked,
			gate:    &open,
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActAsk, Ask: "dispatch://LEGION-208/ask/ask-q", Document: spec, DocumentVersion: 4,
				GateOpen: new(true), GateArmed: new(true), Basis: texts.BasisStanding, BasisDocument: ancestor, BasisVersion: 3},
		},
		{
			name:    "a person's answer of a question with the step pending on the ancestor's request",
			waiting: asked,
			gate:    &pending,
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActAsk, Ask: "dispatch://LEGION-208/ask/ask-q", Document: spec, DocumentVersion: 4,
				GateOpen: new(false), GateArmed: new(true), Basis: texts.BasisPending, BasisDocument: ancestor, BasisVersion: 4,
				BasisAsk: "dispatch://LEGION-100/ask/ask-100"},
		},
		{
			name:    "a step pending on the ancestor's request while the root's own request is with the person",
			waiting: asked,
			gate:    &pending,
			asks:    ownRequest,
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActAsk, Ask: "dispatch://LEGION-208/ask/ask-q", Document: spec, DocumentVersion: 4,
				GateOpen: new(false), GateArmed: new(true), Basis: texts.BasisPending, BasisDocument: ancestor, BasisVersion: 4,
				BasisAsk: "dispatch://LEGION-100/ask/ask-100", ApprovalRequest: 4, RequestOpen: true},
		},
		{
			name:    "the end of the step's wait on the ancestor's request that answered the wait",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges, AnsweredDetail: basisEndedAnswer + ended},
			gate:    &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActBasisEnded, Document: spec, DocumentVersion: 4,
				GateOpen: new(false), GateArmed: new(true), BasisEnded: []string{ended}},
		},
		{
			name: "a person's approval of the root's own document that answered the wait and ended the step's wait",
			waiting: record.Awaiting{Artifact: "artifact-208", GateVersion: 4, AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 4" + basisEndedAfter + ownApproval},
			gate: &record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: &approvedByPerson},
			want: texts.RootResumeRecord{TaskHead: resumeHead, Act: texts.ActApproved, Document: spec, Version: 4, DocumentVersion: 4,
				GateOpen: new(true), GateArmed: new(true), BasisEnded: []string{ownApproval}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resumeRecordOf(t, tc.waiting, record.DesignStepSpec, tc.gate, tc.asks, true); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("resume task\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}
