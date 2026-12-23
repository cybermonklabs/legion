package api

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// drawnAt is the instant the composed populated state's LEGION-208 shows for experiment, as the
// RFC 3339 text the wire carries: the memory draw of its tree, which its root and every issue
// under it carry, or the root's own `plan-length` draw, made when the issue was opened rather than
// when its tree was, so the two instants differ as the units do.
func drawnAt(t *testing.T, experiment string) string {
	t.Helper()
	for _, row := range populatedState(t).Issues["LEGION-208"].Assignments {
		if row.Experiment == experiment && row.DrawnAt != nil {
			return row.DrawnAt.UTC().Format(time.RFC3339)
		}
	}
	t.Fatalf("the populated state's LEGION-208 holds no drawn %s answer; this test proves nothing", experiment)
	return ""
}

// The state the fixture composes carries one drawn tree (populatedState): the root LEGION-208 and
// its children LEGION-209 and LEGION-220, each showing the root's draw as internal/projection fills
// them, beside the issues no draw has reached. Its claim views carry the pod's update round, the
// record of what each claim's agent last did, the six keys the decided claim record added and, on
// LEGION-210's failed implementer, the sentence a launch try was refused with because the shared
// public leak check could not be installed, and its issues the three that record added to an issue;
// its admission block names the live trees and the issues the record holds in the workflow that
// neither of its other lists names, its stranded claims hold a retired one, it carries the wakes
// the pacing holds and the count of claims the refresh lane has left, an implementer of it carries
// its issue's counts of the moves back, every root of it carries the deployment's gated step, two
// of them on an ancestor's basis, open and pending, the three issues of its admission line carry
// their place in it with the line's own fields beside that place, every issue of it that is not
// working now carries its answer under `why`, each issue whose current phase names a role carries
// the entry that role stands on and the entry it was given, two of them the times of the task they
// hold of that entry, two roots carry the architect-stalled arm the daemon reads for them, each
// reviewing root of it carries what its round waits on from GitHub, every issue of a live tree
// carries that tree's quiet time, the issues of its drawn tree carry the experiment answers they
// hold, every root carries whether its tree runs, one issue carries the correction of its
// repository and one the change Dispatch has named that the daemon has not applied, its capability
// report holds the repository caches' row with that source's own word, and the body carries the
// daemon's Dispatch credential under dispatch_token_broker. The same record ten seconds into a
// pause is the paused state (pausedState), which carries `paused`; narrowing_test.go's
// narrowingState puts that pause beside this state, so one state proves every band of
// stateNarrowings, that they compose, and the value strip of a capability row's `source` beside
// them. It stands no member of the line of the kind 132 added, whose value strip
// waiting_on_issue_test.go proves, and the pause's other key, `lastPause`, is the last-pause
// fixture's. What the quiet-time band is measured on in finer grain — both halves on each member
// of one tree, and neither on an issue whose tree has left the workflow — is quiet_time_test.go's
// state of its own, and what the gate-basis band is, gate_basis_wire_test.go's.

// issueViews is every issue of a state body, decoded as the plugin's reader sees it, by key.
func issueViews(t *testing.T, body []byte) map[string]map[string]any {
	t.Helper()
	var state struct {
		Issues map[string]map[string]any `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	return state.Issues
}

// recordFieldClaimKeys are the six keys recordFieldsContract added to a claim view and
// recordFieldIssueKeys the three it added to an issue, the decided claim and issue records
// (dispatch://INFRA-3083). recordFieldKeys is the nine together: they arrive and leave as one
// (withoutRecordFields), so one flag of the table below answers for all nine and that list is
// what the flag is read over. The halves are named because the table strips each at its own
// site, and a key written out there instead would be one this test could stop checking without
// saying so.
var (
	recordFieldClaimKeys = []string{
		"servingGeneration", "updateReasons", "providerErrorRun", "pendingTask", "failure", "pendingCause",
	}
	recordFieldIssueKeys = []string{"heldFrom", "lingerUntil", "ancestry"}
	recordFieldKeys      = slices.Concat(recordFieldClaimKeys, recordFieldIssueKeys)
)
