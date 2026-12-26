package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func parentPullNamingNoIssue(number int, head string) string {
	return fmt.Sprintf(`[{"number":%d,"title":"Tidy the popup","body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
		"head":{"ref":"fix","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
		number, parityParentRepo, number, head, parityRepo, parityParentRepo)
}

// TestAParentPullRequestsFailedHistoryBesideAPassingHeadLeavesTheCheckNotKnown: k1 passes at pull
// request 41, open at headCommit and credited to the issue, and at a fork's commit that GitHub names
// as the head of a pull request of the fork's parent, on which the App is installed nowhere. That
// pull request's title and branch name no issue, so its commits decide, and GitHub answers the read
// of its commits 500: the writer stores it under the parent, read through the fork, without its
// attribution, and the read-only caller lays it so on its own read. Its incomplete attribution could
// add a head k1 must pass at, so k1 reads not known for read_failed, and the read writes the cause
// that names the parent's pull request's history, under the parent's repository, for the writer and
// the read-only caller alike.
//
// Control: the recheck after the discovery reads only the rows keyed under the fork, so it misses
// the parent's row, drops its cause, and k1 stands yes at pull request 41 alone.
func TestAParentPullRequestsFailedHistoryBesideAPassingHeadLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 41 at %.7s", headCommit)
	for _, installed := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent-installed=%t", installed), func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, "PRR", nil)
				rig.upload(t, parityBeforeMergeCheck)
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				rig.record(t, passAtHead, "k1", "pass", headCommit)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.stack.github.namesParentPulls(unheadedCommit, parentPullNamingNoIssue(22415, unheadedCommit))
				rig.github.answer(messagesKey(parityParentRepo, 22415), discoveryServerError)
				if installed {
					rig.github.answer(parityInstallation+" of "+parityParentRepo, discoveryAnsweredJSON(map[string]any{
						"id": 78, "app_slug": "dispatch-test", "permissions": map[string]string{"contents": "read", "pull_requests": "read"},
					}))
				}

				read, logID, lines := rig.readLogged(t, caller, "the read whose parent pull request's history GitHub answers 500")
				if caller == discoveryWriter {
					rowRepo := parityParentRepo
					if installed {
						rowRepo = parityRepo
					}
					var readVia *string
					var complete bool
					if err := rig.stack.rig.database.Pool.QueryRow(context.Background(),
						`select read_via, attribution_complete from pull_request_heads where repo = $1 and number = 22415`,
						rowRepo).Scan(&readVia, &complete); err != nil {
						t.Fatalf("premise: read the writer's row of %s#22415: %v", rowRepo, err)
					}
					if complete || installed && readVia != nil || !installed && (readVia == nil || *readVia != parityRepo) {
						t.Fatalf("premise: the writer stored %s#22415 read via %v, complete %v; parent installed %t",
							rowRepo, readVia, complete, installed)
					}
				}
				wantPass(t, read, "k1", notKnownPass, head+": yes")
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				wantCause(t, lines, logID, causeWant{dependencyHistory, map[string]any{"repo": parityParentRepo, "number": float64(22415)}, "500"})
			})
		})
	}
}

func TestAJoinedInstalledParentHistoryNamesItsSourceWithoutChangingItsRow(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newJoinRig(t, appKey, "JIP", 0)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.stack.github.namesParentPulls(unheadedCommit, parentPullNamingNoIssue(22415, unheadedCommit))
		rig.github.answer(parityInstallation+" of "+parityParentRepo, discoveryAnsweredJSON(map[string]any{
			"id": 78, "app_slug": "dispatch-test", "permissions": map[string]string{"contents": "read", "pull_requests": "read"},
		}))
		rig.github.answer(messagesKey(parityParentRepo, 22415), discoveryServerError)
		aClaimed := rig.gates.hold(raceClaimed, raceA)
		aAnswer, _ := rig.startA(t)
		testwait.Receive(t, "A to take the claim of the commit", aClaimed.arrived)
		aID := rig.gates.id(raceA)
		mark, before := rig.logged.Len(), rig.github.snapshot()
		read := rig.finish(t, testwait.Receive(t, "B's joined answer", rig.startB(t, rig.diagnosticsRig, t.Context(), caller, 1)),
			caller, "B's joined parent read")
		lines, bID := logged(t, rig.diagnosticsRig, mark)
		aClaimed.open()
		testwait.Receive(t, "A's answer", aAnswer)
		wantAsked(t, rig.github.since(before), pullsKey(parityRepo, unheadedCommit), 0)
		wantAsked(t, rig.github.since(before), messagesKey(parityParentRepo, 22415), 0)
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		wantEarlier(t, lines, bID, causeWant{dependencyHistory,
			map[string]any{"repo": parityParentRepo, "number": float64(22415)}, "incomplete"},
			earlierAt(aID, rig.clock.now(), "500"))
		var complete bool
		if err := rig.stack.rig.database.Pool.QueryRow(t.Context(),
			`select attribution_complete from pull_request_heads where repo = $1 and number = 22415`,
			parityRepo).Scan(&complete); err != nil || complete {
			t.Fatalf("the joined history's fork-keyed row complete=%t, error=%v; want incomplete", complete, err)
		}
	})
}

// TestAStoredIncompleteParentRowNamesItsOwnRepository runs two Dispatches on one database, as
// TestAStoredIncompleteRowNamesTheReadThatLeftIt does, over a fork's commit that GitHub names as
// the head of a pull request of the fork's parent. The first's read, a writer's, stores that pull
// request under the parent, read through the fork, with its attribution incomplete, its history read
// answered 500. The second's read, held off GitHub by the first's record, finds the stored row
// incomplete and reads the result not known: its line names the stored row under the parent's
// repository and its number, with the first's read as the earlier one, and no line names that
// number under the fork. Control: the stored rows named under the repository the read asked about
// name the parent's pull request under the fork.
func TestAStoredIncompleteParentRowNamesItsOwnRepository(t *testing.T) {
	t.Parallel()
	first := newDiagnosticsRig(t, fixtureAppPEM(t), "PRS", nil)
	first.upload(t, parityBeforeMergeCheck)
	storeParityHead(t, first.stack.rig.database, 41, headCommit, first.issue, first.clock.now().Add(-time.Hour))
	first.record(t, passAtHead, "k1", "pass", headCommit)
	first.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	first.stack.github.namesParentPulls(unheadedCommit, parentPullNamingNoIssue(22415, unheadedCommit))
	first.github.answer(messagesKey(parityParentRepo, 22415), discoveryServerError)
	aAt := first.clock.now()
	_, aID, _ := first.readLogged(t, discoveryWriter, "the first Dispatch's read")
	awaitBackgroundWrites(t, first.served)

	second := first.beside(t)
	first.clock.advance(time.Minute)
	read, bID, bLines := second.readLogged(t, discoveryWriter, "the second Dispatch's read")
	wantNotKnown(t, read, "k1")
	wantEarlier(t, bLines, bID, causeWant{dependencyStoredHeads,
		map[string]any{"repo": parityParentRepo, "commit": unheadedCommit, "number": float64(22415)}, "incomplete"},
		earlierAt(aID, aAt, "PR #22415"))
	for _, dependency := range []string{dependencyHistory, dependencyStoredHeads} {
		if forked := causeLines(bLines, bID, causeWant{dependency, map[string]any{"repo": parityRepo, "number": float64(22415)}, ""}); len(forked) > 0 {
			t.Errorf("the second read names the parent's pull request 22415 under the fork %s: %v", parityRepo, forked)
		}
	}
}
