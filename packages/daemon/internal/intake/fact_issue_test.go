package intake

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/pullrequestissue"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestDispatchIssueEventReadsTheCreatorAndImportLink(t *testing.T) {
	t.Parallel()
	const creator = `"created_by":{"kind":"` + pullrequestissue.ActorKind + `","id":"` + pullrequestissue.ActorID + `"},`
	const link = `"external_links":[{"url":"https://github.com/acme/widgets/issues/41"}],`
	for _, tc := range []struct {
		name, fields string
		known        bool
		want         dispatch.OpenedFor
	}{
		{"import", creator + link, true, dispatch.OpenedFor{Repo: "acme/widgets", Number: 41}},
		{"creator absent", link, true, dispatch.OpenedFor{}},
		{"links absent", creator, false, dispatch.OpenedFor{}},
		{"links explicitly empty", creator + `"external_links":[],`, true, dispatch.OpenedFor{}},
		{"unread links", creator + `"external_links":false,`, false, dispatch.OpenedFor{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := fmt.Sprintf(`{"id":100,"issue_key":"ACME-7","seq":3,"actor":{"kind":"user","id":"alice"},
				"type":"issue.updated","notify":true,"payload":{%s"key":"ACME-7","resolved_repo":"ACME/Widgets","status":"todo"}}`, tc.fields)
			decoded, err := decodeDispatchIssueEvent("ACME-7", "ACME", []byte(event))
			if err != nil {
				t.Fatal(err)
			}
			issue, ok := decoded.fact.(DispatchIssue)
			if !ok || issue.OpenedFor != tc.want || issue.LinksKnown != tc.known || len(issue.Links) != 0 {
				t.Fatalf("decoded issue = %+v; want OpenedFor %+v, LinksKnown %t and no ordinary pull request links", decoded.fact, tc.want, tc.known)
			}
		})
	}
}

// Each fact names its issue, or names none: a fact that names one issue answers its key, and a
// fact that names none or several answers false. Every fact type must answer it to be a Fact at
// all, so the compiler, not this test, holds that each type is decided; this test holds what each
// answers.
func TestIssueOfAnswersEachFactThatNamesOneIssue(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	namesOne := map[string]Fact{
		"DispatchIssue":             DispatchIssue{Key: issue},
		"DispatchArtifact":          DispatchArtifact{Key: issue},
		"GateAboveDispatch":         GateAboveDispatch{Read: DispatchArtifact{Key: issue}},
		"DispatchAskOpened":         DispatchAskOpened{Key: issue},
		"DispatchAskRestored":       DispatchAskRestored{Key: issue},
		"DispatchAskClosed":         DispatchAskClosed{Key: issue},
		"DispatchAskReply":          DispatchAskReply{Key: issue},
		"DispatchApprovalMoved":     DispatchApprovalMoved{Key: issue},
		"DispatchClaim":             DispatchClaim{Key: issue},
		"DispatchCheckState":        DispatchCheckState{Key: issue},
		"DispatchResultChanged":     DispatchResultChanged{Key: issue},
		"Handover":                  Handover{Issue: issue},
		"MergeQueueReadDone":        MergeQueueReadDone{Issue: issue},
		"CloseChecksRead":           CloseChecksRead{Issue: issue},
		"MergeSnapshotRead":         MergeSnapshotRead{Issue: issue},
		"MergeRead":                 MergeRead{Issue: issue},
		"MergeUnread":               MergeUnread{Issue: issue},
		"ConflictConfirmDone":       ConflictConfirmDone{Issue: issue},
		"ForwardMergeComputed":      ForwardMergeComputed{Issue: issue},
		"PullRequestLinkReadDone":   PullRequestLinkReadDone{Issue: issue},
		"TaskPullRequestReadDone":   TaskPullRequestReadDone{Issue: issue},
		"PullRequestBranchReadDone": PullRequestBranchReadDone{Issue: issue},
		"StackedCarryReadDone":      StackedCarryReadDone{Issue: issue},
		"PullRequestMissing":        PullRequestMissing{Issue: issue},
		"HandoffComplete":           HandoffComplete{Issue: issue},
		"BackwardMove":              BackwardMove{Issue: issue},
		"RetryOrEscalate":           RetryOrEscalate{Issue: issue},
		"RestartPhase":              RestartPhase{Issue: issue},
		"SignOff":                   SignOff{Issue: issue},
		"GateRegistered":            GateRegistered{Issue: issue},
		"CloseRoot":                 CloseRoot{Issue: issue},
		"ClaimFailed":               ClaimFailed{Issue: issue},
		"SessionLost":               SessionLost{Issue: issue},
		"SessionStoreFault":         SessionStoreFault{Issue: issue},
		"ClaimWriteRefused":         ClaimWriteRefused{Issue: issue},
		"MemoryGuardKill":           MemoryGuardKill{Issue: issue},
		"VolumeNearFull":            VolumeNearFull{Issue: issue},
		"ClaimLaunched":             ClaimLaunched{Issue: issue},
		"ClaimReady":                ClaimReady{Issue: issue},
		"TaskConfirmed":             TaskConfirmed{Issue: issue},
		"GateRequestFound":          GateRequestFound{Issue: issue},
		"CatchUpApplied":            CatchUpApplied{Issue: issue},
		"LingerExpired":             LingerExpired{Issue: issue},
		"CheckReport":               CheckReport{Issue: issue},
		"CheckWakeDue":              CheckWakeDue{Issue: issue},
		"CheckLookEnded":            CheckLookEnded{Issue: issue},
		"CheckBound":                CheckBound{Issue: issue},
		"RetroReport":               RetroReport{Issue: issue},
		"RetroBoundEnded":           RetroBoundEnded{Issue: issue},
		"PodBackstopDue":            PodBackstopDue{Issue: issue},
		"WorkerSilent":              WorkerSilent{Issue: issue},
		"WorkerBackgroundStalled":   WorkerBackgroundStalled{Issue: issue},
		"TaskJoined":                TaskJoined{Issue: issue},
	}
	namesNone := map[string]Fact{
		"ChildAdoption":               ChildAdoption{Tree: issue, Children: []AdoptedChild{{Issue: issue}}},
		"DispatchConsumerPosition":    DispatchConsumerPosition{},
		"ProjectUpdated":              ProjectUpdated{Project: "LEGION"},
		"ForeignIssue":                ForeignIssue{Key: "OTHER-1"},
		"RankDecisionRead":            RankDecisionRead{Ask: RankAsk{Starting: []string{issue}}},
		"RankExpired":                 RankExpired{},
		"ControllerTick":              ControllerTick{},
		"ControllerMemoryGuardKill":   ControllerMemoryGuardKill{},
		"EntrySweep":                  EntrySweep{},
		"OwedPass":                    OwedPass{},
		"ProjectResumed":              ProjectResumed{},
		"SignalDeadline":              SignalDeadline{},
		"P0BoundChanged":              P0BoundChanged{},
		"PullRequestOpened":           PullRequestOpened{Branch: "legion/" + issue},
		"PullRequestSynchronized":     PullRequestSynchronized{Branch: "legion/" + issue},
		"PullRequestReview":           PullRequestReview{},
		"PullRequestChecks":           PullRequestChecks{},
		"PullRequestMergeability":     PullRequestMergeability{},
		"PullRequestMerged":           PullRequestMerged{},
		"PullRequestClosed":           PullRequestClosed{},
		"PullRequestDequeued":         PullRequestDequeued{},
		"PullRequestReviewRequests":   PullRequestReviewRequests{},
		"PullRequestDraft":            PullRequestDraft{},
		"PullRequestMergeStateUnread": PullRequestMergeStateUnread{},
		"PullRequestConflictSeen":     PullRequestConflictSeen{},
		"PullRequestUnwatched":        PullRequestUnwatched{},
		"PullRequestStreamRead":       PullRequestStreamRead{},
		"Push":                        Push{},
		"BasePush":                    BasePush{},
		"DaemonBooted":                DaemonBooted{},
		"CutoverMergerRepair":         CutoverMergerRepair{},
		"OwnersAcceptanceRepair":      OwnersAcceptanceRepair{},
		"ListenerWake":                ListenerWake{},
	}
	for name, fact := range namesOne {
		if got, ok := IssueOf(fact); got != issue || !ok {
			t.Errorf("IssueOf(%s naming %s) = %q, %v; want %q, true", name, issue, got, ok, issue)
		}
	}
	for name, fact := range namesNone {
		if got, ok := IssueOf(fact); got != "" || ok {
			t.Errorf("IssueOf(%s) = %q, %v; want \"\", false: it names no one issue", name, got, ok)
		}
	}
}
