package workflow

import (
	"cmp"
	"fmt"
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
//
// Only a person's approval, or Dispatch's carry of one, opens the step: an approval of the basis
// version by a session, by an App (`github_app`) or of kind `plan_review` decides nothing either,
// so with the ancestor at work it neither opens nor ends the step, with a verdict that says why,
// and with the ancestor done the leave alone ends the wait. A person's approval of the basis
// version opens the step, and a person's changes request of it ends the wait as it does today.
//
// A carry (carries_version, the version the person approved however many carries stand between)
// opens a step that waits on version N where Dispatch carried the person's approval onto N: a
// person's carry at a version above N whose carries_version is N opens it with no reviews read;
// one whose carries_version O is below N opens it only where the person's newest approved review
// of N, older than the carry in Dispatch's list (newest first, its head the read's carry itself),
// is a carry of O by the same person and of kind `person`; a carries_version above N, no review of
// N, the person's own approval of N, another person's carry onto N, a plan review onto N and a
// carry of another approval onto N each end the wait as a newer version. A carry that skips a
// version (a restore, carries_version 1 at version 3) opens only the versions it was carried onto.
// A carry of a session's approval or of a plan review is no person's and opens nothing; a carry of
// a person's approval of N opens only where that approval would, so the ancestor's leave ends the
// wait first; and in hash mode a carry that Dispatch reports standing below the latest version
// opens the step, one whose digest Dispatch owes decides nothing, and a session's approval of the
// basis version that Dispatch reports standing at a newer latest version is no person's, so the
// newer version ends the wait.
func TestTheVerdictAsksTheAncestorsLeaveWhereNothingElseDecides(t *testing.T) {
	t.Parallel()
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
	session, app, bob := dispatch.Actor{Kind: "session", ID: "session-other"}, dispatch.Actor{Kind: "github_app", ID: "acme-checks"}, dispatch.Actor{Kind: "user", ID: "bob"}
	// review is a review of version by by, of kind, made hours after the person's first approval
	// of the ancestor's document, Dispatch's carry of the approval of carries where carries is not
	// 0; approvalOf is Dispatch's approval read showing that review as the document's latest
	// review, at the latest version latest. Every review from a Dispatch that records carries
	// holds the carries_version key.
	review := func(by dispatch.Actor, kind string, version, carries int, state string, hours int) dispatch.Review {
		shown := dispatch.Review{Version: version, State: state, Actor: by, At: basisApprovedAt.Add(time.Duration(hours) * time.Hour), Kind: new(kind), CarryKnown: true}
		if carries != 0 {
			shown.CarriesVersion = new(carries)
		}
		return shown
	}
	approvalOf := func(shown dispatch.Review, latest int) dispatch.Approval {
		return dispatch.Approval{IssueKey: basisAncestor, State: shown.State, LatestVersion: latest, Version: new(shown.Version), At: shown.At,
			Seq: 60 + int64(shown.Version), By: shown.Actor, Kind: shown.Kind, CarriesVersion: shown.CarriesVersion, CarryKnown: shown.CarryKnown}
	}
	approvedBy := func(by dispatch.Actor, kind string, version, carries int) dispatch.Approval {
		return approvalOf(review(by, kind, version, carries, "approved", 30), version)
	}
	// opensOn is the verdict that opens the step on approval, at its place in the ancestor's event
	// log and by the person who made it.
	opensOn := func(approval dispatch.Approval) basisVerdict {
		return basisVerdict{kind: basisOpens, approval: record.EventMark{Seq: approval.Seq, At: approval.At}, approver: approval.By.Name()}
	}
	newer := func(latest, waits int) basisVerdict {
		return basisVerdict{kind: basisEnds, act: basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByNewerVersion, NewerVersion: latest},
			text: fmt.Sprintf("Version %d of the primary document of LEGION-100 (dispatch://LEGION-100/spec) is newer than version %d, which the request asks a person to approve.", latest, waits)}}
	}
	leave := basisVerdict{kind: basisEnds, act: basisAct{end: dispatchDone, text: "Dispatch shows LEGION-100 done, so LEGION-100 is accepted."}}
	carriedTwice := review(basisPerson, "person", 6, 4, "approved", 30)
	carryOnto5 := review(basisPerson, "person", 5, 4, "approved", 20)
	approvalOf4 := review(basisPerson, "person", 4, 0, "approved", 10)
	// The person's carry to version 3 of their approval of version 1 across version 2, the approval
	// Dispatch writes when version 3 restores the text version 2 changed.
	restored := review(basisPerson, "person", 3, 1, "approved", 30)
	changes := approvalOf(review(basisPerson, "person", 4, 0, "changes_requested", 30), 4)
	changes.Reason = new("name the rollback path")
	standingBelowLatest := approvedBy(basisPerson, "person", 5, 4)
	standingBelowLatest.LatestVersion, standingBelowLatest.DigestOwed, standingBelowLatest.CurrentSHA256 = 6, new(false), new("6e7d")
	owed := standingBelowLatest
	owed.DigestOwed, owed.CurrentSHA256 = new(true), nil
	// A session's approval of version 4 that Dispatch reports standing at its latest version 5.
	sessionStanding := approvedBy(session, "person", 4, 0)
	sessionStanding.LatestVersion, sessionStanding.DigestOwed, sessionStanding.CurrentSHA256 = 5, new(false), new("6e7d")
	for _, tc := range []struct {
		name     string
		approval dispatch.Approval
		// reviews is the seed's read of the document's reviews (intake.BasisRead.Reviews), newest
		// first, nil where the seed reads none.
		reviews []dispatch.Review
		// waits is the version the step waits on, 4 where it is 0.
		waits    int
		ancestor intake.AncestorRead
		// closed is the seed's read of the request's close, nil for none.
		closed *intake.BasisClose
		// accepted is what the daemon's own store shows of the ancestor's acceptance.
		accepted record.Acceptance
		want     basisVerdict
		// decidesNothing says the verdict neither opens nor ends the step and says why in its own
		// words, which the row does not fix: want is not read.
		decidesNothing bool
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

		// Who approved the basis version.
		{name: "a session's approval of the basis version, the ancestor at work", approval: approvedBy(session, "person", 4, 0), ancestor: ancestorAtWork,
			decidesNothing: true},
		{name: "a github_app's approval of the basis version, the ancestor at work", approval: approvedBy(app, "person", 4, 0), ancestor: ancestorAtWork,
			decidesNothing: true},
		{name: "a person's plan review of the basis version, the ancestor at work", approval: approvedBy(basisPerson, "plan_review", 4, 0), ancestor: ancestorAtWork,
			decidesNothing: true},
		{name: "a person's approval of the basis version, the ancestor at work", approval: approvedBy(basisPerson, "person", 4, 0), ancestor: ancestorAtWork,
			want: opensOn(approvedBy(basisPerson, "person", 4, 0))},
		{name: "a person's changes request of the basis version, the ancestor at work", approval: changes, ancestor: ancestorAtWork,
			want: basisVerdict{kind: basisEnds, act: basisAct{end: texts.BasisEnd{EndedBy: texts.EndedByChangesRequested},
				text:  `user:alice requested changes on version 4 of the primary document of LEGION-100 (dispatch://LEGION-100/spec): "name the rollback path".`,
				actor: "user:alice", reason: "name the rollback path", at: changes.At}}},
		{name: "a session's approval of the basis version, the ancestor done", approval: approvedBy(session, "person", 4, 0), ancestor: done, want: leave},
		{name: "a github_app's approval of the basis version, the ancestor done", approval: approvedBy(app, "person", 4, 0), ancestor: done, want: leave},
		{name: "a person's plan review of the basis version, the ancestor done", approval: approvedBy(basisPerson, "plan_review", 4, 0), ancestor: done, want: leave},

		// Dispatch's carry of an approval, the step waiting on version 4.
		{name: "waiting on version 4, a person's carry to version 5 of their approval of version 4", approval: approvedBy(basisPerson, "person", 5, 4),
			ancestor: ancestorAtWork, want: opensOn(approvedBy(basisPerson, "person", 5, 4))},
		{name: "waiting on version 4, a person's carry to version 6 of their approval of version 5", approval: approvedBy(basisPerson, "person", 6, 5),
			ancestor: ancestorAtWork, want: newer(6, 4)},
		{name: "waiting on version 4, a carry to version 5 of a session's approval of version 4", approval: approvedBy(session, "person", 5, 4),
			ancestor: ancestorAtWork, want: newer(5, 4)},
		{name: "waiting on version 4, a person's own approval of version 5", approval: approvedBy(basisPerson, "person", 5, 0),
			ancestor: ancestorAtWork, want: newer(5, 4)},

		// The person's carry to version 6 of their approval of version 4, the step waiting on
		// version 5: the reviews decide.
		{name: "waiting on version 5, a carry to version 6 of version 4 over the person's carry of it to version 5", waits: 5,
			approval: approvalOf(carriedTwice, 6), reviews: []dispatch.Review{carriedTwice, carryOnto5, approvalOf4}, ancestor: ancestorAtWork,
			want: opensOn(approvalOf(carriedTwice, 6))},
		{name: "waiting on version 5, a carry to version 6 of version 4 with no review of version 5", waits: 5,
			approval: approvalOf(carriedTwice, 6), reviews: []dispatch.Review{carriedTwice, approvalOf4}, ancestor: ancestorAtWork,
			want: newer(6, 5)},
		{name: "waiting on version 5, a carry to version 6 of version 4 over the person's own approval of version 5", waits: 5,
			approval: approvalOf(carriedTwice, 6), reviews: []dispatch.Review{carriedTwice, review(basisPerson, "person", 5, 0, "approved", 20), approvalOf4},
			ancestor: ancestorAtWork, want: newer(6, 5)},
		{name: "waiting on version 5, a carry to version 6 of version 4 over another person's carry to version 5", waits: 5,
			approval: approvalOf(carriedTwice, 6), reviews: []dispatch.Review{carriedTwice, review(bob, "person", 5, 4, "approved", 20),
				review(bob, "person", 4, 0, "approved", 15), approvalOf4}, ancestor: ancestorAtWork, want: newer(6, 5)},
		{name: "waiting on version 5, a carry to version 6 of version 4 over the same user's plan-review carry to version 5", waits: 5,
			approval: approvalOf(carriedTwice, 6), reviews: []dispatch.Review{carriedTwice, review(basisPerson, "plan_review", 5, 4, "approved", 20), approvalOf4},
			ancestor: ancestorAtWork, want: newer(6, 5)},
		{name: "waiting on version 5, a carry to version 6 of version 4 over a plan-review carry and then the person's carry to version 5", waits: 5,
			approval: approvalOf(carriedTwice, 6), reviews: []dispatch.Review{carriedTwice, review(basisPerson, "plan_review", 5, 4, "approved", 25), carryOnto5, approvalOf4},
			ancestor: ancestorAtWork, want: opensOn(approvalOf(carriedTwice, 6))},
		{name: "waiting on version 5, a carry to version 6 of version 4 over the person's changes request and then their carry to version 5", waits: 5,
			approval: approvalOf(carriedTwice, 6), reviews: []dispatch.Review{carriedTwice, review(basisPerson, "person", 5, 0, "changes_requested", 25), carryOnto5, approvalOf4},
			ancestor: ancestorAtWork, want: opensOn(approvalOf(carriedTwice, 6))},
		{name: "waiting on version 5, a carry to version 6 of version 4 over the person's carry to version 5 of version 3", waits: 5,
			approval: approvalOf(carriedTwice, 6), reviews: []dispatch.Review{carriedTwice, review(basisPerson, "person", 5, 3, "approved", 20),
				review(basisPerson, "person", 4, 0, "approved", 15), review(basisPerson, "person", 3, 0, "approved", 10)}, ancestor: ancestorAtWork,
			want: newer(6, 5)},

		// Dispatch's carry onto the version the step waits on.
		{name: "waiting on version 5, a person's carry to version 5 of their approval of version 4", waits: 5,
			approval: approvedBy(basisPerson, "person", 5, 4), ancestor: ancestorAtWork, want: opensOn(approvedBy(basisPerson, "person", 5, 4))},
		{name: "waiting on version 5, a carry to version 5 of a session's approval of version 4", waits: 5,
			approval: approvedBy(session, "person", 5, 4), ancestor: ancestorAtWork, decidesNothing: true},
		{name: "waiting on version 5, a carry to version 5 of a person's plan review of version 4", waits: 5,
			approval: approvedBy(basisPerson, "plan_review", 5, 4), ancestor: ancestorAtWork, decidesNothing: true},

		// A carry that skips a version.
		{name: "waiting on version 1, a person's carry to version 3 of their approval of version 1", waits: 1,
			approval: approvalOf(restored, 3), ancestor: ancestorAtWork, want: opensOn(approvalOf(restored, 3))},
		{name: "waiting on version 2, a person's carry to version 3 of their approval of version 1, with no review of version 2", waits: 2,
			approval: approvalOf(restored, 3), reviews: []dispatch.Review{restored, review(basisPerson, "person", 1, 0, "approved", 10)},
			ancestor: ancestorAtWork, want: newer(3, 2)},

		// The ancestor's leave before the carry.
		{name: "waiting on version 4, the ancestor done, a person's carry to version 5 of their approval of version 4",
			approval: approvedBy(basisPerson, "person", 5, 4), ancestor: done, want: leave},

		// Hash mode: an approval Dispatch reports standing below the latest version.
		{name: "hash mode, waiting on version 4, a person's carry to version 5 of version 4 that Dispatch reports standing at its latest version 6",
			approval: standingBelowLatest, ancestor: ancestorAtWork, want: opensOn(standingBelowLatest)},
		{name: "hash mode, waiting on version 4, the same carry while Dispatch owes the latest version's digest",
			approval: owed, ancestor: ancestorAtWork,
			want: basisVerdict{text: "Dispatch owes the digest of the ancestor's latest version, so its read neither opens nor ends the step waiting on it"}},
		{name: "hash mode, waiting on version 4, a session's approval of version 4 that Dispatch reports standing at its latest version 5",
			approval: sessionStanding, ancestor: ancestorAtWork, want: newer(5, 4)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			basis := *pendingBasis()
			basis.Version = cmp.Or(tc.waits, 4)
			gate := record.PendOnBasis(record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4}, basis, "ask-100")
			got, err := judgeBasisRead(gate, intake.BasisRead{Approval: tc.approval, Ancestor: tc.ancestor, Closed: tc.closed, Reviews: tc.reviews},
				func() (record.Acceptance, error) { return tc.accepted, nil })
			if tc.decidesNothing {
				if err != nil || got.kind != basisUnchanged || got.text == "" || got.act != (basisAct{}) || got.approval != (record.EventMark{}) || got.approver != "" {
					t.Fatalf("the verdict = %+v, %v; want one that neither opens nor ends the step and says why", got, err)
				}
				return
			}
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
