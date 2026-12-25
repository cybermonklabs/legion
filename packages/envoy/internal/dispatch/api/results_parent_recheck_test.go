package api

import (
	"context"
	"fmt"
	"testing"
	"time"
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
// that names the parent's pull request's history, for the writer and the read-only caller alike.
//
// Control: the recheck after the discovery reads only the rows keyed under the fork, so it misses
// the parent's row, drops its cause, and k1 stands yes at pull request 41 alone.
func TestAParentPullRequestsFailedHistoryBesideAPassingHeadLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 41 at %.7s", headCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "PRR", nil)
		rig.upload(t, parityBeforeMergeCheck)
		storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		rig.record(t, passAtHead, "k1", "pass", headCommit)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.stack.github.namesParentPulls(unheadedCommit, parentPullNamingNoIssue(22415, unheadedCommit))
		rig.github.answer(messagesKey(parityParentRepo, 22415), discoveryServerError)

		read, logID, lines := rig.readLogged(t, caller, "the read whose parent pull request's history GitHub answers 500")
		if caller == discoveryWriter {
			var readVia *string
			var complete bool
			if err := rig.stack.rig.database.Pool.QueryRow(context.Background(),
				`select read_via, attribution_complete from pull_request_heads where repo = $1 and number = 22415`,
				parityParentRepo).Scan(&readVia, &complete); err != nil {
				t.Fatalf("premise: read the writer's row of %s#22415: %v", parityParentRepo, err)
			}
			if readVia == nil || *readVia != parityRepo || complete {
				t.Fatalf("premise: the writer stored %s#22415 read via %v, complete %v; want it read via %s and incomplete",
					parityParentRepo, readVia, complete, parityRepo)
			}
		}
		wantPass(t, read, "k1", notKnownPass, head+": yes")
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		wantCause(t, lines, logID, causeWant{dependencyHistory, map[string]any{"number": float64(22415)}, ""})
	})
}
