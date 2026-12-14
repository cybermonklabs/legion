package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
		{"a root that could not resume", func(v *awaitView) { v.Unresumable = "its Dispatch claim is held by user:alice" }, actStay, "could not resume"},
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
		{"a person's answer of a design document's approval request after it", func(v *awaitView) {
			v.Documents = []string{gateDoc}
			v.Asks = append(v.Asks, record.RootAsk{Issue: "LEGION-208", Ask: "ask-approval", Kind: record.AskApproval, Artifact: gateDoc, Seq: 7,
				WaitingOn: "human", WaitingOnSeq: 4, ClosedBy: record.ClosedByPerson, ClosedSeq: 7, PersonAnswerSeq: 7})
		}, actEnter, "awaiting an answer"},
		{"a person's answer of another document's approval request after it", func(v *awaitView) {
			v.Documents = []string{gateDoc}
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

// The task an answered root's architect resumes with names what answered the wait, and, of a
// person's review, whether it is still their word against the record's approval of the document
// (SupersedingApproval), then what waits on the architect and what is still with the person.
func TestTheResumeTaskNamesEveryItemStillWithThePerson(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	version, later := 3, 4
	asks := []record.RootAsk{
		{Issue: "LEGION-208", Ask: "ask-q", Kind: record.AskQuestion, Open: false, ByTree: true, Seq: 8},
		{Issue: "LEGION-208", Ask: "ask-still", Kind: record.AskQuestion, Open: true, WaitingOn: "human", ByTree: true, Seq: 6},
		{Issue: "LEGION-208", Ask: "ask-yours", Kind: record.AskQuestion, Open: true, WaitingOn: "agent", ByTree: true, Seq: 7},
	}
	for _, tc := range []struct {
		name      string
		waiting   record.Awaiting
		approvals map[record.DesignStep]record.DesignApproval
		want      []string
		not       []string
	}{
		{
			name:      "a person's answer",
			waiting:   record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q"},
			approvals: specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208", ApprovedVersion: &version}),
			want:      []string{"A person answered your ask ask-q", "Waiting on you: ask ask-yours", "Still with the person: ask ask-still"},
		},
		{
			// The answer records the step its review was of, so the task names that step's
			// document, the Verification document, at the version it prints.
			name: "an approval of the Verification document",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval, AnsweredDetail: "version 3",
				AnsweredDocument: &record.AnsweredDocument{Version: 3, Artifact: "artifact-criteria", Step: record.DesignStepCriteria}},
			approvals: map[record.DesignStep]record.DesignApproval{record.DesignStepCriteria: {Issue: "LEGION-208", Step: record.DesignStepCriteria,
				ArtifactID: "artifact-criteria", ApprovedVersion: &version}},
			want: []string{"Your Verification document version 3 on LEGION-208 was approved."},
			not:  []string{"spec", "no longer stands"},
		},
		{
			name:      "an approval that answered the wait",
			waiting:   record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval, AnsweredDetail: "version 3"},
			approvals: specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208", ApprovedVersion: &version}),
			want:      []string{"Your primary document version 3 on LEGION-208 was approved."},
		},
		{
			// INFRA-3136 R2: the approval that answered is the predicate's to judge
			// (SupersedingApproval). The record still holds version 3 approved, so that approval
			// stands.
			name: "an approval that answered the wait and still stands",
			waiting: record.Awaiting{AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 3", AnsweredDocument: &record.AnsweredDocument{Version: 3, Artifact: "artifact-208", Step: record.DesignStepSpec}},
			approvals: specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208", ApprovedVersion: &version}),
			want:      []string{"Your primary document version 3 on LEGION-208 was approved."},
			not:       []string{"no longer stands"},
		},
		{
			name: "an approval that answered the wait, replaced by a later approval",
			waiting: record.Awaiting{AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 3", AnsweredDocument: &record.AnsweredDocument{Version: 3}},
			approvals: specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208", ApprovedVersion: &later}),
			want:      []string{"Your primary document version 3 on LEGION-208 was approved. That approval no longer stands: a later approval, of version 4, replaced it."},
		},
		{
			// INFRA-3136 R29: the root's primary document is another document since the approval
			// that answered, and the person approved that document. No later approval of the
			// document approved replaced it: the step holds another document, which is named.
			name: "an approval that answered the wait, of a document the step no longer holds",
			waiting: record.Awaiting{AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
				AnsweredDetail: "version 3", AnsweredDocument: &record.AnsweredDocument{Version: 3, Artifact: "artifact-208", Step: record.DesignStepSpec}},
			approvals: specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-other", ApprovedVersion: &later}),
			want: []string{"Your primary document version 3 on LEGION-208 was approved. That approval no longer stands: " +
				"another document, artifact-other, is now your primary document."},
			not: []string{"a later approval"},
		},
		{
			name: "a changes request no approval followed",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges, AnsweredDetail: "version 4: \"say more\"",
				AnsweredDocument: &record.AnsweredDocument{Version: 4}},
			approvals: specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208"}),
			want: []string{"A person requested changes to your primary document on LEGION-208 at version 4: \"say more\"",
				"revise the primary document as they ask", "Hand each one back", "starts your next wait"},
			not: []string{"asks for no revision now"},
		},
		{
			// Round 2, adversarial P3-2: the person approved the version after asking for changes,
			// before the resume, so the resume asks for no revision of an approved document. The
			// marks place the approval after the wait the review answered, which is what
			// SupersedingApproval reads (answeredDecision).
			name: "a changes request a later approval superseded",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges, AnsweredDetail: "version 3: \"split it\"",
				AnsweredDocument: &record.AnsweredDocument{Version: 3},
				Since:            record.EventMark{Seq: 5}},
			approvals: specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208", ApprovedVersion: &version,
				ApprovedMark: record.EventMark{Seq: 9}}),
			want: []string{"asks for no revision now"},
			not:  []string{"revise the primary document as they ask"},
		},
		{
			// INFRA-3136 R29: the changes request that answered was of a document the step no longer
			// holds, and the person approved the document that replaced it. An approval of another
			// document than the one reviewed answers no review of it (SupersedingApproval, asked of
			// the document the review was of), so the review stands, and the resume says that the
			// step holds another document now.
			name: "a changes request that answered the wait, of a document the step no longer holds",
			waiting: record.Awaiting{AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges,
				AnsweredDetail: "version 3: \"split it\"", AnsweredDocument: &record.AnsweredDocument{Version: 3, Artifact: "artifact-208", Step: record.DesignStepSpec},
				Since: record.EventMark{Seq: 5}},
			approvals: specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-other", ApprovedVersion: &later,
				ApprovedMark: record.EventMark{Seq: 9}}),
			want: []string{"A person requested changes to your primary document on LEGION-208 at version 3: \"split it\". " +
				"Read the review, and revise the primary document as they ask. The review was of a document since replaced: " +
				"another document, artifact-other, is now your primary document."},
			not: []string{"asks for no revision now"},
		},
		{
			name:    "a question nobody will answer any more",
			waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByClosed, AnsweredDetail: "a session of your tree"},
			want:    []string{"was closed by a session of your tree", "if you still need the decision, ask again"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := resumeTask("LEGION-208", tc.waiting, tc.approvals, asks)
			for _, want := range tc.want {
				if !strings.Contains(task, want) {
					t.Fatalf("resume task %q, want it to name %q", task, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(task, not) {
					t.Fatalf("resume task %q, want no %q", task, not)
				}
			}
		})
	}
}

// dispatch://INFRA-3111: the person requested changes to version 13, which answered the wait, and
// approved version 19 before the resume was sent. The resume names the approval and asks for no
// revision of version 13; with no approval in the record, the changes request is still named,
// which is the control.
func TestTheResumeTaskNamesNoReviewAnApprovalFollowed(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 11, 11, 20, 0, 0, 0, time.UTC)
	waiting := record.Awaiting{AnsweredAt: &answered, AnsweredBy: record.AnsweredByChanges,
		AnsweredDetail: changesDetail(13, "split it"), AnsweredDocument: &record.AnsweredDocument{Version: 13}, Since: record.EventMark{Seq: 20}}
	approved := 19
	task := resumeTask("LEGION-208", waiting, specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208",
		ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 40}}), nil)
	for _, want := range []string{"approved at version 19 after it", "asks for no revision now"} {
		if !strings.Contains(task, want) {
			t.Fatalf("resume task %q, want it to name %q", task, want)
		}
	}
	for _, not := range []string{"version 13", "revise"} {
		if strings.Contains(task, not) {
			t.Fatalf("resume task %q, want no %q", task, not)
		}
	}
	control := resumeTask("LEGION-208", waiting, specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208"}), nil)
	for _, want := range []string{"requested changes to your primary document on LEGION-208 at version 13", "revise the primary document as they ask"} {
		if !strings.Contains(control, want) {
			t.Fatalf("control resume task %q, want it to name %q", control, want)
		}
	}
}

// A resume a person's approval answered stands for the design-approved notice that approval sends
// no root it answers, so it tells the architect it now owns the work (resumeTaskFor). A resume a
// person's answer of a question answered adds no ownership message.
func TestAResumeAnApprovalAnsweredTellsTheArchitectItOwnsTheWork(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 11, 11, 20, 31, 58, 0, time.UTC)
	approved := 13
	approvals := specApprovals(record.DesignApproval{Issue: "LEGION-208", ArtifactID: "artifact-208", ApprovedVersion: &approved,
		ApprovedMark: record.EventMark{Seq: 23}})
	for _, tc := range []struct {
		name    string
		waiting record.Awaiting
		owns    bool
	}{
		{name: "an approval", waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByApproval,
			AnsweredDetail: "version 13", Since: record.EventMark{Seq: 8}}, owns: true},
		{name: "a person's answer of a question", waiting: record.Awaiting{Ask: "ask-q", AnsweredAt: &answered, AnsweredBy: record.AnsweredByAsk,
			AnsweredDetail: "ask-q", Since: record.EventMark{Seq: 8}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := resumeTask("LEGION-208", tc.waiting, approvals, nil)
			if tc.owns {
				want += " " + ownsTheWork
			}
			if got := resumeTaskFor("LEGION-208", tc.waiting, approvals, nil); got != want {
				t.Fatalf("the resume task = %q, want %q", got, want)
			}
		})
	}
}
