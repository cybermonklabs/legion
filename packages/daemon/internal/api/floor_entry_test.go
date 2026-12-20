package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// mainEntriesBelowTheFloor are the ids of the merged entries that sort below the floor's entry,
// repository-cache-tls (20261219121232): every entry main held below it at main 495b150b, among
// them one-call-completion (20261218082828), the floor's entry before it, and stable-delivery-id
// (20261215201949), the floor's entry before that. Every new entry takes the UTC second its script
// ran (scripts/daemon-contract-entry.sh), so a new entry sorts above every merged one; this
// change's entries sort above every entry of main 495b150b, so its floor's entry sorts above
// one-call-completion in a build with no stamp too. A change that raises the floor (version.go's
// rule) adds here each merged entry that then sorts below the new floor's entry, since a merged
// entry is never renamed (CONTRIBUTING.md).
var mainEntriesBelowTheFloor = []int{
	20261125161152, // gate-basis
	20261125161436, // role-identities
	20261125170509, // replaces
	20261125170906, // drop-unserved-state-keys
	20261125174131, // state-seq
	20261125174555, // running-step
	20261125174608, // cyber-policy
	20261125180842, // launcher-workspace-read
	20261125181047, // p-0-bound
	20261125181104, // repository-correction
	20261125181543, // look-names-its-check
	20261125182642, // agent-actions
	20261125211005, // wake-due-earliest-moment
	20261126014218, // retro-after-close
	20261126071719, // workspace-init-direct-clone
	20261127094305, // claim-start
	20261127185859, // report-gives-its-look-id
	20261127193422, // watched-workflows
	20261127202231, // claim-left
	20261128003114, // hash-gate-verdict
	20261128211104, // adoption-branch
	20261129150644, // pod-held-by-pause-after-resume
	20261129180443, // test-postgres-disk
	20261129202346, // status-writes-name-their-reading
	20261130013039, // reviewer-own-clone
	20261130025255, // state-read-credential (main's, merged at 8e607bde)
	20261130060630, // controller-notice-read
	20261130065724, // architect-escalation
	20261130090804, // stall-stopped
	20261130093045, // owner-acts-task
	20261130223940, // tmux-pane-environment
	20261130235917, // verifying
	20261201103851, // review-shared-workspace
	20261201105125, // retro-beside-merge
	20261201150105, // start-waits-for-pod
	20261202015637, // task-branch-adoption
	20261202110122, // agent-door-claim
	20261202111020, // deployment-roles
	20261202200044, // branch-refused
	20261202213731, // decisions-step-gone
	20261202220541, // slots-reading
	20261203014205, // guard-agent-kills
	20261203034101, // deployment-role-steps
	20261203053525, // defect-calls
	20261203053527, // defect-request-of-a-person
	20261203092931, // start-wait-token
	20261204042728, // delivery-rank
	20261204065549, // task-join-failed
	20261204104720, // claim-by-plan-task
	20261204144550, // task-pull-request-base
	20261204155717, // tasks
	20261204221307, // pull-requests
	20261204223640, // several-tasks
	20261205030037, // gh-session-rest-budget
	20261205113131, // operator-claims-page
	20261205154217, // plan-roles
	20261205161145, // production-checks
	20261205194654, // role-profile
	20261205210926, // merged-new-work-requests
	20261205222410, // repository-role
	20261205232616, // launch-profile
	20261206024004, // workspace-merged-heads
	20261206033633, // working-holder-times
	20261206051627, // launch-due-and-failure-hour
	20261206090929, // joined-step-reports
	20261206215122, // task-attestations
	20261207043452, // workspace-release-confirmation
	20261207092854, // plan-stored-file
	20261207105549, // completion-phase
	20261207143754, // reviewer-no-auto-maintenance
	20261208050656, // unread-merger-completion
	20261208114946, // check-report-result-prefix
	20261209015059, // step-run-waits
	20261209115026, // watched-workflows-alert-route
	20261209150614, // retired-merger-retries
	20261211051455, // shown-claims-list (main's, merged at 0096ac27)
	20261211120656, // retired-activity
	20261211144214, // retired-owed-bridge
	20261213110235, // review-assignment
	20261214022113, // gone-review-give-ups
	20261214065839, // completion-run-phase
	20261214073354, // phase-entry-role
	20261214162916, // open-steps-task-required
	20261214231304, // repository-visibility
	20261215031312, // gh-session-rest-budget-removed
	20261215201949, // stable-delivery-id (main's #9914, merged at 91611d77)
	20261216100342, // narrowed-github-credentials
	20261217042417, // failed-inputs-on-main (main's #9982, with one-call-completion's text folded in)
	20261218082828, // one-call-completion (main's #10082, merged at 7e7470c1; the floor before this one)
	20261218082829, // declared-wait-line
	20261218082830, // review-submission
	20261218082831, // wait-id-without-slash
	20261218082832, // completion-core-answers
	20261218082835, // no-round-count
	20261218203636, // parked-tree-adoption
	20261219051005, // run-superseded
}

// floorEntry is the id of the entry this build numbers DaemonAPIFloor(), the floor's entry.
func floorEntry(t *testing.T) int {
	t.Helper()
	for _, entry := range NumberedEntries() {
		if entry.Number == DaemonAPIFloor() {
			return entry.ID
		}
	}
	t.Fatalf("no entry of this build is numbered the floor, %d", DaemonAPIFloor())
	return 0
}

// refusedBelowTheFloor is a refusal for each of entries whose id sorts below floor, the floor's
// entry's id, and that mainEntriesBelowTheFloor does not name. Each refusal names the entry's
// file and both ways out: an entry of this change takes a new id, and a merged one joins the list.
func refusedBelowTheFloor(entries []contractEntry, floor int) []string {
	var refusals []string
	for _, entry := range entries {
		if entry.id >= floor || slices.Contains(mainEntriesBelowTheFloor, entry.id) {
			continue
		}
		refusals = append(refusals, fmt.Sprintf("%s sorts below %d, the floor's entry: a build with no stamp ranks its entries by id, so it moves DaemonAPIFloor() and every number above it. If this change adds the entry, run `scripts/daemon-contract-entry.sh %s` again for an id above main's newest entry; if main has merged it, as after a change that raises the floor, add its id to mainEntriesBelowTheFloor, since a merged entry is never renamed",
			entry.fileName(), floor, entry.slug))
	}
	return refusals
}

// No entry sorts below the floor's entry but the merged ones the list names. A build with no stamp,
// such as every `go test`, ranks its entries by id (entryOrder), so an entry whose id sorts below
// the floor's entry moves DaemonAPIFloor() and every number above it by one. A test that makes a
// pod at a fixed contract then finds that pod below the floor. A stamped build numbers its entries
// in main's merge order, so no release meets this. The control adds an entry below the floor to
// the registered ones, and it is refused by name.
func TestNoEntrySortsBelowTheFloorsEntry(t *testing.T) {
	floor := floorEntry(t)
	for _, refusal := range refusedBelowTheFloor(registeredEntries, floor) {
		t.Error(refusal)
	}

	t.Run("an entry made below the floor's entry is refused", func(t *testing.T) {
		below := contractEntry{id: 20261129000000, slug: "below-the-floor"}
		refusals := refusedBelowTheFloor(slices.Concat(registeredEntries, []contractEntry{below}), floor)
		if !slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(refusal, below.fileName()) }) {
			t.Errorf("the refusals %q name no %s, want it refused", refusals, below.fileName())
		}
	})
}
