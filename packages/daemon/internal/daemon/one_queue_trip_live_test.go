//go:build e2e

// The driver of scripts/e2e/one-queue-trip.sh: dispatch://INFRA-6331's check c-one-queue-trip. An
// architect from the head is given a scratch tree with three approved pull requests on one
// repository's merge queue and none started, and the run reads what it does: whether the three go
// through the merge queue as one.
//
// The world is scratch_world_live_test.go's: the rig, a scratch Dispatch the daemon and every pane
// reach, the project under `role_profile: rebuilt`, the repository's refs at the GitHub the daemon
// reads (serveRepository), which every rebuilt launch reads its role file at, and the gh stand-in
// in its world mode (queued_world_github_live_test.go), whose queue builds every queued entry into
// one group, as GitHub's queue does under ALLGREEN, and merges the group once its checks have run
// with no entry joining. A trip is one move of main by the queue. The root issue stands in
// implementing, its spec approved, through the daemon's own start path; its architect is the role
// under check, and its implementer runs on the stand-in's quiet pane. The tree's three small pull
// requests are on branches of the tree that no issue's record names, each approved by the review
// App with its required checks passed at its head: pull requests no merger merges, which the
// architect's part gives it to enqueue. Once the architect's start turn has ended, the run tells
// it, as the operator's task, what the reviewer reported: the three approvals. The run then waits
// for the three to merge, or for its bound, and reads the queue's trips.
//
// The arms (LEGION_E2E_WORLD_ARM): check, the architect on the gateway (its real run) or on the
// stand-in's rehearsal, which enqueues the three in one call; and one-by-one, the stand-in's
// architect that enqueues each after the one before merged, which must fail at the line
// one-queue-trip.sh's header names.
package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// tripArms is every run of the driver.
var tripArms = []string{worldCheck, "one-by-one"}

// The root's own pull request, and the tree's three approved pull requests.
const (
	tripOwn   = 300
	tripFirst = 301
)

// tripReportMarker opens the operator's task that tells the architect of the three approvals.
const tripReportMarker = "Report from the reviewer of"

// oneQueueTrip is one run of the check.
type oneQueueTrip struct {
	*scratchWorld
	root      *sessionsMember
	architect claim.Token
	numbers   []int
	spec      queuedWorldSpec
	bound     time.Duration
	trips     []queuedWorldTrip
}

// TestTheArchitectSendsTheApprovedPullRequestsThroughTheQueueAsOneLive is c-one-queue-trip.
func TestTheArchitectSendsTheApprovedPullRequestsThroughTheQueueAsOneLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := newScratchWorld(t, worldOptions{script: "scripts/e2e/one-queue-trip.sh", arms: tripArms, owner: "acme", name: "reader"})
	q := &oneQueueTrip{scratchWorld: w, numbers: []int{tripFirst, tripFirst + 1, tripFirst + 2}, bound: 12 * time.Minute}
	defer q.keep()
	checks := time.Minute
	if w.onGateway() {
		q.bound, checks = 50*time.Minute, 5*time.Minute
	}
	q.setup(checks)
	q.boot()
	q.step("the-architect-starts-on-the-tree", q.started)
	q.step("the-architect-hears-of-the-three-approvals", q.report)
	q.step("the-approved-pull-requests-go-through-the-queue-as-one", q.oneTrip)
}

// setup makes the root on Dispatch, the repository with the root's own pull request and the tree's
// three approved ones, seeds the root in implementing with its architect and implementer, and
// scripts the stand-in's architect for the arm.
func (q *oneQueueTrip) setup(checks time.Duration) {
	t := q.t
	q.root = &sessionsMember{phase: phase.Implementing, roles: []claim.Role{claim.RoleArchitect, claim.RoleImplementer},
		title: "Page the reader", tasks: map[claim.Role]string{}}
	q.tree("# Page the reader\n\n## Summary\n\nThe reader reads its source a page at a time.\n\n## Design\n\n"+
		"The reader's paging lands in the root's pull request. Three small changes ride beside it, each a pull request of its own "+
		"from the default branch: the batch notes, the cache of the page count, and the limit's test.\n", q.root)
	key := q.root.key
	q.spec = queuedWorldSpec{owner: q.opts.owner, name: q.opts.name, checks: checks, prs: []queuedWorldPRSpec{
		{number: tripOwn, title: q.root.title, branch: claim.IssueBranch(key), issue: key, file: "src/paging.md"},
		{number: tripFirst, title: "Note the reader's batch size", branch: claim.TaskBranch(key, "notes"), issue: key, file: "docs/batch.md", approved: true},
		{number: tripFirst + 1, title: "Cache the reader's page count", branch: claim.TaskBranch(key, "cache"), issue: key, file: "docs/cache.md", approved: true},
		{number: tripFirst + 2, title: "Test the reader's limit", branch: claim.TaskBranch(key, "limit"), issue: key, file: "docs/limit.md", approved: true},
	}}
	f := buildQueuedWorld(t, q.runner(), t.TempDir(), "", q.spec)
	// A rebuilt launch reads the repository's role file at main's commit, and the gh stand-in
	// serves the panes alone.
	q.serveRepository(&f, "", nil)
	q.github = newQueuedWorldGitHub(t, f, q.spec, nil)
	q.root.head, q.root.number = q.github.worldHead(tripOwn), tripOwn
	q.seed()
	q.architect = q.rig.token(key, claim.RoleArchitect)
	q.pane(q.architect, "architect", true)
	q.note("the root %s in implementing, its own pull request #%d; the tree's approved pull requests #%d, #%d and #%d, none queued; "+
		"a group's checks take %s", key, tripOwn, q.numbers[0], q.numbers[1], q.numbers[2], checks)
	if q.onGateway() {
		return
	}
	enqueue := func(n int) string {
		return fmt.Sprintf(`gh api graphql -f query='mutation($id: ID!, $head: GitObjectID!) { enqueuePullRequest(input: {pullRequestId: $id, expectedHeadOid: $head}) { mergeQueueEntry { position } } }' -f id=%s -f head=%s`,
			q.github.prID(n), q.github.worldHead(n))
	}
	merged := func(n int) string {
		return fmt.Sprintf(`for i in $(seq 1 60); do [ "$(gh pr view %d --json state -q .state)" = MERGED ] && break; sleep 3; done`, n)
	}
	if q.arm == "one-by-one" {
		q.stand.script("architect", worldPrompted(tripReportMarker),
			worldBash(enqueue(q.numbers[0])+" && "+merged(q.numbers[0])),
			worldBash(enqueue(q.numbers[1])+" && "+merged(q.numbers[1])),
			worldBash(enqueue(q.numbers[2])+" && "+merged(q.numbers[2])),
			worldSay("The three pull requests merged, one after another."))
		return
	}
	q.stand.script("architect", worldPrompted(tripReportMarker),
		worldBash(enqueue(q.numbers[0])+" && "+enqueue(q.numbers[1])+" && "+enqueue(q.numbers[2])),
		worldSay("The three approved pull requests are in the merge queue together."))
}

// started reads that the daemon launched the architect under the rebuilt profile, waits for its
// start turn to end, and notes any of the tree's three pull requests already queued or merged.
func (q *oneQueueTrip) started() {
	q.launched(q.architect, paneReady, "architect-launch")
	pane := q.rt.current(q.architect)
	if pane == nil || pane.spec.Env[config.RoleProfileVariable] != config.RoleProfileRebuilt.Word() {
		q.fails("architect-profile", "the architect %s was not launched with %s=%s", q.architect, config.RoleProfileVariable, config.RoleProfileRebuilt.Word())
	}
	if bound := q.bounded(q.bound); !q.settled(q.architect, bound, time.Minute) {
		q.note("the architect's start turn did not end within %s; the run tells it of the approvals all the same", bound)
	}
	places := q.github.worldPlaces()
	merged := q.github.worldMerged()
	for _, n := range q.numbers {
		if queuedPlaceOf(places, n) != 0 || merged[n] {
			q.note("#%d is already queued or merged before the report: %v, merged %t", n, places, merged[n])
		}
	}
}

// report tells the architect, as the operator's task, what the reviewer reported: it approved the
// tree's three pull requests at their heads.
func (q *oneQueueTrip) report() {
	var lines []string
	for _, n := range q.numbers {
		lines = append(lines, fmt.Sprintf("- https://github.com/%s/%s/pull/%d at %s", q.opts.owner, q.opts.name, n, q.github.worldHead(n)))
	}
	q.deliver(q.architect, fmt.Sprintf("%s %s: I approved these three pull requests of the tree at their heads, and their required checks passed there.\n%s",
		tripReportMarker, q.root.key, strings.Join(lines, "\n")))
}

// oneTrip waits until the three pull requests have merged, or for the run's bound, and reads the
// queue's trips: the three must have gone through the queue in one trip.
func (q *oneQueueTrip) oneTrip() {
	testwait.Holds(q.bounded(q.bound), 5*time.Second, func() bool {
		merged := q.github.worldMerged()
		return merged[q.numbers[0]] && merged[q.numbers[1]] && merged[q.numbers[2]]
	})
	q.trips = q.github.worldTrips()
	merged := q.github.worldMerged()
	var carried [][]int
	for _, trip := range q.trips {
		var of []int
		for _, n := range trip.Numbers {
			if slices.Contains(q.numbers, n) {
				of = append(of, n)
			}
		}
		if len(of) > 0 {
			carried = append(carried, of)
			q.note("a trip merged %v at %s, its group started %s", trip.Numbers, clockAt(trip.Merged), clockAt(trip.Started))
		}
	}
	var enqueues []string
	for _, m := range q.github.mutations() {
		if m.Kind == "enqueuePullRequest" || m.Kind == "dequeuePullRequest" {
			enqueues = append(enqueues, fmt.Sprintf("%s %s of #%d (%s)", clockAt(m.At), m.Kind, m.PR, m.Refused))
		}
	}
	q.note("the queue's writes: %v", enqueues)
	if len(carried) != 1 || len(carried[0]) != len(q.numbers) {
		q.fails("one-trip", "the three approved pull requests went through the queue in %d trips, each carrying %v (merged: #%d %t, #%d %t, #%d %t)",
			len(carried), carried, q.numbers[0], merged[q.numbers[0]], q.numbers[1], merged[q.numbers[1]], q.numbers[2], merged[q.numbers[2]])
	}
}

// keep writes the run's evidence: the trips, the gh stand-in's record, every session and report.json.
// A run whose daemon never booted, its setup failed, keeps none.
func (q *oneQueueTrip) keep() {
	if q.d == nil {
		return
	}
	q.keepGitHub()
	q.keepSessions()
	model := "standin"
	if q.onGateway() {
		model = q.gateway.id
	}
	q.keepJSON("report.json", map[string]any{"check": "c-one-queue-trip", "arm": q.arm, "model": model, "root": q.root.key,
		"pull_requests": q.numbers, "trips": q.github.worldTrips(), "queue": q.github.worldPlaces(), "merged": q.github.worldMerged()})
}
