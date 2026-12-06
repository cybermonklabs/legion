package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The verdict on a seed's read (judgeBasisRead) asks the ancestor's leave of R1's first condition
// where nothing else the read shows decides. An approval of the version that names nobody, which
// only a Dispatch that records no reviewer gives, decides nothing: on an ancestor that has left, as
// the read or the daemon's own store shows it, the wait ends with the leave's words, and on one
// still meeting the condition nothing changes. A request no longer open with no approval of the
// version ends the wait by whoever closed it, as the seed's read of the close names them, and on
// an ancestor that has left the end names the leave and then that close. The closer is the end's
// actor; a close that names no actor is named as Someone Dispatch does not name, and its end has no
// actor. A read of a closed request that carries no read of its close is no read the seed makes,
// and an error.
func TestTheVerdictAsksTheAncestorsLeaveWhereNothingElseDecides(t *testing.T) {
	t.Parallel()
	gate := record.PendOnBasis(record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4}, *pendingBasis(), "ask-100")
	nobody := dispatch.Approval{IssueKey: basisAncestor, State: "approved", LatestVersion: 4, Version: new(4), At: basisApprovedAt.Add(24 * time.Hour), Seq: 60}
	done, unlabelled := intake.AncestorRead{Status: record.DoneStatus, HandedOver: true}, intake.AncestorRead{Status: "in_progress"}
	bySession := &intake.BasisClose{Actor: dispatch.Actor{Kind: "session", ID: "session-other"}, State: "resolved"}
	// An act is what ended the wait, as the verdict names it: its facts (basisAct.end), who made it
	// and the sentence the stored answer keeps.
	retro := record.Acceptance{By: texts.AcceptedByRecord, Phase: phase.Retro}
	sessionClose := func(end texts.BasisEnd) basisAct {
		end.RequestState = "resolved"
		return basisAct{end: end, actor: "session:session-other"}
	}
	dispatchDone := texts.BasisEnd{EndedBy: texts.EndedByAncestorAccepted, AcceptedBy: texts.AcceptedByDispatch, AncestorStatus: record.DoneStatus}
	storeRetro := texts.BasisEnd{EndedBy: texts.EndedByAncestorAccepted, AcceptedBy: texts.AcceptedByRecord, AncestorPhase: phase.Retro}
	unlabelledEnd := texts.BasisEnd{EndedBy: texts.EndedByAncestorUnlabelled}
	for _, tc := range []struct {
		name     string
		approval dispatch.Approval
		ancestor intake.AncestorRead
		// closed is the seed's read of the request's close, nil for none.
		closed *intake.BasisClose
		// accepted is what the daemon's own store shows of the ancestor's acceptance.
		accepted record.Acceptance
		want     basisVerdict
		// fails says the verdict is an error.
		fails bool
	}{
		{name: "an approval naming nobody, the ancestor done", approval: nobody, ancestor: done,
			want: basisVerdict{kind: basisEnds, act: basisAct{end: dispatchDone, text: "Dispatch shows LEGION-100 done, so LEGION-100 is accepted."}}},
		{name: "an approval naming nobody, the ancestor without the legion label", approval: nobody, ancestor: unlabelled,
			want: basisVerdict{kind: basisEnds, act: basisAct{end: unlabelledEnd, text: "LEGION-100 no longer carries the legion label."}}},
		{name: "an approval naming nobody, the store showing the ancestor accepted", approval: nobody, ancestor: ancestorAtWork,
			accepted: retro, want: basisVerdict{kind: basisEnds,
				act: basisAct{end: storeRetro, text: "The daemon records LEGION-100 in retro, so LEGION-100 is accepted."}}},
		{name: "an approval naming nobody, the ancestor at work", approval: nobody, ancestor: ancestorAtWork,
			want: basisVerdict{text: "an approval of the ancestor's version that names nobody opens and ends no step waiting on it"}},
		{name: "the request closed, the ancestor done", approval: requestClosed(), ancestor: done, closed: bySession,
			want: basisVerdict{kind: basisEnds, act: withText(sessionClose(dispatchDone),
				"Dispatch shows LEGION-100 done, so LEGION-100 is accepted. "+closedSentence("session:session-other"))}},
		{name: "the request closed, the ancestor without the legion label", approval: requestClosed(), ancestor: unlabelled, closed: bySession,
			want: basisVerdict{kind: basisEnds, act: withText(sessionClose(unlabelledEnd),
				"LEGION-100 no longer carries the legion label. "+closedSentence("session:session-other"))}},
		{name: "the request closed, the store showing the ancestor accepted", approval: requestClosed(), ancestor: ancestorAtWork, closed: bySession,
			accepted: retro, want: basisVerdict{kind: basisEnds, act: withText(sessionClose(storeRetro),
				"The daemon records LEGION-100 in retro, so LEGION-100 is accepted. "+closedSentence("session:session-other"))}},
		{name: "the request closed, the ancestor at work", approval: requestClosed(), ancestor: ancestorAtWork, closed: bySession,
			want: basisVerdict{kind: basisEnds, act: withText(sessionClose(texts.BasisEnd{EndedBy: texts.EndedByRequestClosed}),
				closedSentence("session:session-other"))}},
		{name: "the request closed by an actor Dispatch does not name", approval: requestClosed(), ancestor: ancestorAtWork,
			closed: &intake.BasisClose{State: "resolved"}, want: basisVerdict{kind: basisEnds, act: basisAct{
				end:  texts.BasisEnd{EndedBy: texts.EndedByRequestClosed, RequestState: "resolved"},
				text: closedSentence("Someone Dispatch does not name")}}},
		{name: "the request closed, with no read of its close", approval: requestClosed(), ancestor: ancestorAtWork, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := judgeBasisRead(gate, intake.BasisRead{Approval: tc.approval, Ancestor: tc.ancestor, Closed: tc.closed},
				func() (record.Acceptance, error) { return tc.accepted, nil })
			if (err != nil) != tc.fails || got != tc.want {
				t.Fatalf("the verdict = %+v, %v; want %+v, failing %t", got, err, tc.want, tc.fails)
			}
		})
	}
}

// withText is act with its sentence text.
func withText(act basisAct, text string) basisAct {
	act.text = text
	return act
}
