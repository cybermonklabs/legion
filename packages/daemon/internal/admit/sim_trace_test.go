package admit

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The simulator's admission rule is held to the daemon's own admission code on one fixed trace
// (R13 of the spec). One short trace of arrivals, waits, phase moves and a merge is written
// twice: as the steps that drive admit.Admission on a test Postgres with this package's own
// helpers (traceSteps), and as the window value the simulator reads (traceWindow). Both run
// under the daemon's own rule — the pass itself on one side, `record.MainRule` as the simulator
// reads it on the other — and after each step the two are compared on what each did with the
// cap's slots: which issues took one and whose came back.
//
// The trace holds: three roots that reach todo with the `legion` label, one of them P0; a root
// that moves through planning, implementing, testing and reviewing into accepting with no
// approval bound to its head, where its slot comes back; a root that takes a blocked_by link on
// an unfinished issue while it implements, goes on working through the wait and takes a slot
// again when that issue is done; a parent at admitted whose children are filed under it, which
// waits for them and gives its slot back; a child with no priority of its own under the P0 root,
// which starts outside the cap; two more children that the cap holds, whose order the line's
// priority bands decide; a child the architect files in backlog and releases only later, which
// holds its parent all the while; a root that reaches todo while its own design gate stands
// closed, which is admitted all the same and which the line offers a freed slot after the work
// that came back, though its board rank stands above it; and a merge that closes an issue.
//
// Three more P0 roots then hold the daemon's binding of a slot to the approving review of an
// issue's head (record.MainRule's BindsPastReview): each keeps its slot past its review on its
// approval, the first through a push to its approved head; the second takes a blocked_by link in
// accepting and gives no slot back; the third is held before its merge and its retro for a child
// filed under it and gives its slot back; and a pull request of another number for the first
// ends its binding, so it gives its slot back in accepting.
//
// Differences the trace allows are the list traceAllows, each tied to one assumption of R3 by
// number (sim.Assumptions). Any other difference fails the test, naming the step, the issue and
// what each side did.

// The issues of the trace. Every root reaches todo with the `legion` label; the children are
// filed under their parents and carry no label, which a child needs none of; and traceBlocker
// and tracePastReviewBlocker are the issues the second root and a root past its review wait on,
// which the daemon runs no work of. A merge closes traceBlocker.
const (
	traceRootPhases        = "LEGION-10"
	traceRootLink          = "LEGION-20"
	traceRootP0            = "LEGION-30"
	traceChildP0           = "LEGION-31"
	traceChildP1           = "LEGION-32"
	traceChildP3           = "LEGION-33"
	traceChildLate         = "LEGION-34"
	traceRootGated         = "LEGION-40"
	traceRootApproved      = "LEGION-50"
	traceRootLinked        = "LEGION-60"
	traceRootHeld          = "LEGION-70"
	traceChildOfHeld       = "LEGION-71"
	traceBlocker           = "LEGION-90"
	tracePastReviewBlocker = "LEGION-91"
)

// The pull requests of the roots past their review: the one each approval binds, by the root's
// own number, and the one of another number that the first root opens after its approval.
const (
	traceApprovedPull    = 50
	traceLinkedPull      = 60
	traceHeldPull        = 70
	traceReplacementPull = 51
)

// traceCap is the trace's admission cap, traceRepo the repository its issues stand on, which is
// one of testRepositories, and traceSpec and traceGatedSpec the design artifacts of the two
// gates it holds closed at first, and tracePhasesSpec, traceLinkSpec and the three after them
// those of the roots that stand approved before their first worker phase.
const (
	traceCap          = 2
	traceRepo         = "acme/widgets"
	traceSpec         = "artifact-30"
	traceGatedSpec    = "artifact-40"
	tracePhasesSpec   = "artifact-10"
	traceLinkSpec     = "artifact-20"
	traceApprovedSpec = "artifact-50"
	traceLinkedSpec   = "artifact-60"
	traceHeldSpec     = "artifact-70"
)

// traceAt is the moment hours into the trace. The trace begins at the package's own fixed now,
// so its records stand at the moments every other test of this package writes.
func traceAt(hours int) time.Time { return fixedNow.Add(time.Duration(hours) * time.Hour) }

// traceStep is one step of the trace: the hour it falls at, what it is, what it does to the
// daemon's record and to its pass, and the issues holding one of the cap's slots once that pass
// has run, worked out by hand from the rule's own words. The simulator is given the same facts
// in traceWindow, and the comparison reads the slots after each step.
type traceStep struct {
	name  string
	at    time.Time
	run   func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	holds []string
}

// traceSteps is the trace as the daemon runs it: every fact in its order, each applied with
// this package's own helpers at the trace's own times.
func traceSteps() []traceStep {
	return []traceStep{{
		name: "the first two roots reach todo with the legion label",
		at:   traceAt(0),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			seedWaiting(t, pool, traceRootPhases, "a")
			seedMirror(t, pool, traceRootPhases, "todo")
			seedWaiting(t, pool, traceRootLink, "b")
			seedMirror(t, pool, traceRootLink, "todo")
			tick(t, pool, admission, "the-first-two-roots")
		},
		holds: []string{traceRootPhases, traceRootLink},
	}, {
		name: "the P0 root reaches todo at a full cap",
		at:   traceAt(1),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			p0Queued(t, pool, traceRootP0, "c", record.P0, nil)
			seedMirror(t, pool, traceRootP0, "todo")
			tick(t, pool, admission, "the-p0-root")
		},
		holds: []string{traceRootPhases, traceRootLink, traceRootP0},
	}, {
		name: "a root whose own design gate stands closed reaches todo, and the first two roots plan",
		at:   traceAt(2),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			// Each of the first two roots plans on its design gate, which a person approved:
			// the row its architect registered stands open at its one version.
			traceApprovedGate(t, pool, traceRootPhases, tracePhasesSpec)
			traceApprovedGate(t, pool, traceRootLink, traceLinkSpec)
			traceStandsIn(t, pool, traceRootPhases, phase.Planning)
			traceStandsIn(t, pool, traceRootLink, phase.Planning)
			seedWaiting(t, pool, traceRootGated, "d")
			seedMirror(t, pool, traceRootGated, "todo")
			seedGate(t, pool, record.DesignGate{Issue: traceRootGated, ArtifactID: traceGatedSpec, LatestVersion: 1})
			tick(t, pool, admission, "the-gated-root")
		},
		holds: []string{traceRootPhases, traceRootLink, traceRootP0},
	}, {
		name: "the P0 root's architect registers its design gate and files a child in backlog, and the second root implements",
		at:   traceAt(3),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			seedGate(t, pool, record.DesignGate{Issue: traceRootP0, ArtifactID: traceSpec, LatestVersion: 1})
			// The child the architect has filed and not released: Dispatch shows it in backlog
			// under the root, and the daemon holds no record of it at all.
			seedMirrorChild(t, pool, traceChildLate, "backlog", traceRootP0)
			traceStandsIn(t, pool, traceRootLink, phase.Implementing)
			tick(t, pool, admission, "the-gate-and-the-filed-child")
		},
		holds: []string{traceRootPhases, traceRootLink, traceRootP0},
	}, {
		name: "a person approves the spec, the P0 root's design gate opens and its filed child holds it",
		at:   traceAt(4),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			// A live approval must name its person to open the gate.
			applyFact(t, pool, admission, "the-gate-opens", intake.DispatchArtifact{Key: traceRootP0,
				ArtifactID: traceSpec, Kind: intake.DispatchArtifactApproved, Version: 1, Actor: alice,
				Mark: record.EventMark{Seq: 4, At: traceAt(4)}})
		},
		holds: []string{traceRootPhases, traceRootLink},
	}, {
		name: "the architect releases three more children of the P0 root",
		at:   traceAt(5),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			traceChild(t, pool, traceChildP0, "ca", record.NoPriority,
				record.Resolved{Priority: record.P0, From: traceRootP0, Known: true})
			traceChild(t, pool, traceChildP1, "cc", record.P1, record.Resolved{})
			traceChild(t, pool, traceChildP3, "cb", record.P3, record.Resolved{})
			tick(t, pool, admission, "the-released-children")
		},
		holds: []string{traceRootPhases, traceRootLink, traceChildP0},
	}, {
		name: "the second root takes a blocked_by link on an issue that is not done",
		at:   traceAt(6),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			seedMirror(t, pool, traceBlocker, "in_progress")
			applyMirrored(t, pool, admission, "the-link",
				traceEvent(traceRootLink, "b", "issue.updated", "in_progress", 2, traceBlocker), engineStub{})
		},
		holds: []string{traceRootPhases, traceChildP0, traceChildP1},
	}, {
		name: "the P0 child's work ends and Dispatch closes it",
		at:   traceAt(7),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			moveChild(t, pool, admission, "the-p0-child-closes", traceChildP0, traceRootP0, "done", 2)
		},
		holds: []string{traceRootPhases, traceChildP1},
	}, {
		name: "the P1 child's work ends and Dispatch closes it, and the first root implements",
		at:   traceAt(8),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			traceStandsIn(t, pool, traceRootPhases, phase.Implementing)
			moveChild(t, pool, admission, "the-p1-child-closes", traceChildP1, traceRootP0, "done", 2)
		},
		holds: []string{traceRootPhases, traceChildP3},
	}, {
		name: "the P3 child's work ends, the blocker's pull request merges and Dispatch closes both, and the first root tests",
		at:   traceAt(9),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			traceStandsIn(t, pool, traceRootPhases, phase.Testing)
			dispatchEvent(t, pool, admission, "the-merge", traceBlocker, "done")
			moveChild(t, pool, admission, "the-p3-child-closes", traceChildP3, traceRootP0, "done", 2)
		},
		// One slot comes free and two issues of the one band wait for it: the second root,
		// whose work came back when its blocker closed, and the gated root, which has never
		// started and whose board rank stands above it. The line's returned part comes first.
		holds: []string{traceRootPhases, traceRootLink},
	}, {
		name: "the architect releases the child it filed in backlog, and the first root is reviewed",
		at:   traceAt(10),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			traceStandsIn(t, pool, traceRootPhases, phase.Reviewing)
			releaseChild(t, pool, admission, "the-late-child", traceChildLate, traceRootP0, 2)
		},
		holds: []string{traceRootPhases, traceRootLink},
	}, {
		// No approval binds a slot to the first root's head (record.Issue.LiveSlotBinding), so
		// accepting keeps it none.
		name: "the first root reaches accepting with no approval bound to its head and gives its slot back",
		at:   traceAt(11),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			traceStandsIn(t, pool, traceRootPhases, phase.Accepting)
			tick(t, pool, admission, "the-acceptance")
		},
		holds: []string{traceRootLink, traceChildLate},
	}, {
		name: "the first root's acceptance ends and Dispatch closes it",
		at:   traceAt(12),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			applyMirrored(t, pool, admission, "the-first-root-closes",
				traceEvent(traceRootPhases, "a", "issue.closed", "done", 2), admission.engine)
		},
		holds: []string{traceRootLink, traceChildLate},
	}, {
		name: "the last child's work ends and Dispatch closes it",
		at:   traceAt(13),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			moveChild(t, pool, admission, "the-late-child-closes", traceChildLate, traceRootP0, "done", 3)
		},
		holds: []string{traceRootLink, traceRootP0, traceRootGated},
	}, {
		name: "three more P0 roots reach todo with the legion label and each takes a slot outside the cap",
		at:   traceAt(14),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			for _, root := range tracePastReviewRoots {
				p0Queued(t, pool, root.key, root.rank, record.P0, nil)
				seedMirror(t, pool, root.key, "todo")
			}
			tick(t, pool, admission, "the-roots-past-review")
		},
		holds: []string{traceRootLink, traceRootP0, traceRootGated, traceRootApproved, traceRootLinked, traceRootHeld},
	}, {
		name: "the three roots' designs stand approved and each is reviewed on its pull request",
		at:   traceAt(15),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			for _, root := range tracePastReviewRoots {
				traceApprovedGate(t, pool, root.key, root.spec)
				tracePullRequest(t, pool, root.key, root.pull, traceHead(root.pull))
				traceStandsIn(t, pool, root.key, phase.Reviewing)
			}
			tick(t, pool, admission, "the-reviews")
		},
		holds: []string{traceRootLink, traceRootP0, traceRootGated, traceRootApproved, traceRootLinked, traceRootHeld},
	}, {
		// A guard, which the simulator's `main` also passed before it bound a slot to an
		// approval: an issue approved at its head keeps its slot through accepting.
		name: "each reviewer approves its root's head, the first two move into accepting and the third into its task's last step of a deployment's role, and each keeps its slot",
		at:   traceAt(16),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			for _, root := range tracePastReviewRoots {
				traceApproved(t, pool, root.key, root.past, root.pull)
			}
			tick(t, pool, admission, "the-approvals")
		},
		holds: []string{traceRootLink, traceRootP0, traceRootGated, traceRootApproved, traceRootLinked, traceRootHeld},
	}, {
		// A guard, which the simulator's `main` also passed before it bound a slot to an
		// approval: a push ends no binding (workflow's pullRequestSynchronized), so the first
		// root keeps its slot.
		name: "a push moves the approved head of the first root, which keeps its slot",
		at:   traceAt(17),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			pwApplied(t, pool, admission, "github", "the-push-after-the-approval", intake.PullRequestSynchronized{
				Repo: traceRepo, Number: traceApprovedPull, Branch: claim.IssueBranch(traceRootApproved), Base: "main",
				Before: traceHead(traceApprovedPull), HeadSHA: tracePushedHead, UpdatedAt: traceAt(17)})
		},
		holds: []string{traceRootLink, traceRootP0, traceRootGated, traceRootApproved, traceRootLinked, traceRootHeld},
	}, {
		// No wait on another issue gives a slot back in accepting, retro or merging
		// (blockers.waitsOf).
		name: "the second root takes a blocked_by link on an issue that is not done while it stands in accepting, and keeps its slot",
		at:   traceAt(18),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			seedMirror(t, pool, tracePastReviewBlocker, "in_progress")
			applyMirrored(t, pool, admission, "the-link-past-the-review",
				traceEvent(traceRootLinked, "f", "issue.updated", workflow.PhaseStatus(phase.Accepting), 2, tracePastReviewBlocker), engineStub{})
		},
		holds: []string{traceRootLink, traceRootP0, traceRootGated, traceRootApproved, traceRootLinked, traceRootHeld},
	}, {
		// A parent held before its retro keeps no slot, its live binding notwithstanding
		// (record.SlotRule.KeepsSlotAt). An open child holds no start of a step
		// (record.OpenChildHolds), so the child filed under the third root stands open when
		// its last step passes.
		name: "a child is filed under the third root as its last step passes, which holds it before its merge and its retro, and it gives its slot back",
		at:   traceAt(19),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			seedMirrorChild(t, pool, traceChildOfHeld, "backlog", traceRootHeld)
			traceHeldForChildren(t, pool, traceRootHeld)
			tick(t, pool, admission, "the-hold-before-the-retro")
		},
		holds: []string{traceRootLink, traceRootP0, traceRootGated, traceRootApproved, traceRootLinked},
	}, {
		// A pull request of another number for the issue ends its binding (workflow's
		// putPullRequest), and accepting keeps no slot without one.
		name: "a pull request of another number opens for the first root, which ends its approval's binding, and it gives its slot back in accepting",
		at:   traceAt(20),
		run: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			pwApplied(t, pool, admission, "github", "the-pull-request-of-another-number", intake.PullRequestOpened{
				Repo: traceRepo, Number: traceReplacementPull, Branch: claim.IssueBranch(traceRootApproved), Base: "main",
				HeadSHA: traceHead(traceReplacementPull), UpdatedAt: traceAt(20)})
		},
		holds: []string{traceRootLink, traceRootP0, traceRootGated, traceRootLinked},
	}}
}

// tracePastReviewRoots is the three P0 roots of the trace that move past their review: each with
// its board rank, its design's artifact, the pull request its approval binds and the phase the
// approval moves it into.
var tracePastReviewRoots = []struct {
	key, rank, spec string
	pull            int
	past            phase.Phase
}{
	{key: traceRootApproved, rank: "e", spec: traceApprovedSpec, pull: traceApprovedPull, past: phase.Accepting},
	{key: traceRootLinked, rank: "f", spec: traceLinkedSpec, pull: traceLinkedPull, past: phase.Accepting},
	{key: traceRootHeld, rank: "g", spec: traceHeldSpec, pull: traceHeldPull, past: phase.Step},
}

// traceHead is the head the pull request of number stands on when it opens, and tracePushedHead
// the head the push after the first root's approval moves its pull request to.
func traceHead(number int) string { return fmt.Sprintf("head-%d", number) }

const tracePushedHead = "head-50-pushed"

// tracePullRequest records key's open pull request of number on the issue's own branch at head,
// as the engine records an opened one.
func tracePullRequest(t *testing.T, pool *pgxpool.Pool, key string, number int, head string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		pr := record.PullRequest{Issue: key, Repo: traceRepo, Number: number, Branch: claim.IssueBranch(key), HeadSHA: head,
			Generation: 1, State: record.PullRequestOpen, Base: "main", Failing: []string{}}
		if err := record.NewStore().PutPullRequest(t.Context(), tx, pr); err != nil {
			t.Fatalf("record the pull request of %s: %v", key, err)
		}
	})
}

// traceApproved moves key into past, the phase the approving review of its head moves it into,
// with the binding the engine writes at that approval (workflow's oweSlot): the approval of its
// own tree and generation, of its pull request of number at the head that pull request opened
// at, owing the slot to the pass that accounts for it.
func traceApproved(t *testing.T, pool *pgxpool.Pool, key string, past phase.Phase, number int) {
	t.Helper()
	traceStandsIn(t, pool, key, past)
	inTx(t, pool, func(tx pgx.Tx) {
		binding := record.SlotBinding{Tree: key, Generation: 1, Task: "default", PullRequest: number,
			ReviewEntry: 1, Head: traceHead(number), ApprovedAt: traceAt(16), Owed: true}
		if err := record.NewStore().BindSlot(t.Context(), tx, key, binding); err != nil {
			t.Fatalf("bind the approved slot of %s: %v", key, err)
		}
	})
}

// traceHeldForChildren holds key before its merge and its retro for the issues beneath it, as
// the engine's hold does on the line of the retro beside the merge (workflow's holdBeforeRetro):
// the issue stands in held, from merging, for its children, with no status of the hold's own.
func traceHeldForChildren(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	held := issue(t, pool, key)
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Merging, Reason: record.HoldForChildren}
	putIssue(t, pool, held)
}

// traceStandsIn moves key into the phase at with the Dispatch status a worker of that phase shows
// (workflow.PhaseStatus), as the engine's own transition leaves the record. The trace drives
// its phase moves itself, as this package's reading of which phases hold a slot does
// (TestOnlyPhasesUpToReviewHoldASlot): a phase move is a worker's doing, and what this test
// compares is the admission pass behind it.
func traceStandsIn(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase) {
	t.Helper()
	status := workflow.PhaseStatus(at)
	stands := issue(t, pool, key)
	stands.Phase, stands.Status, stands.DispatchStatus = at, status, status
	putIssue(t, pool, stands)
}

// traceApprovedGate records the design gate of root with its architect's registration of
// artifact as the spec and a person's approval of its one version, so the gate stands open and
// has opened (record.TreeGate.Open and EverOpened), as traceWindow's registration of the same
// artifact, open, gives the simulator.
func traceApprovedGate(t *testing.T, pool *pgxpool.Pool, root, artifact string) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 1,
		ApprovedVersion: new(1), EverOpened: true})
}

// traceChild records one released child of the P0 root as the architect's filing leaves it: its
// record at admitted in todo under that root, with its own priority and the priority Dispatch
// resolves for it, and the mirror row Dispatch's listing writes. It is p0Member with a resolved
// priority, which is what makes a child with no priority of its own P0 (R10).
func traceChild(t *testing.T, pool *pgxpool.Pool, key, rank string, priority record.Priority, resolved record.Resolved) {
	t.Helper()
	parent := traceRootP0
	putIssue(t, pool, record.Issue{Key: key, Repo: traceRepo, DefaultBranch: "main", GitHubRepo: traceRepo,
		Project: testProject, Title: key, Tree: traceRootP0, Parent: &parent, Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: rank, LastDispatchSeq: 1, Priority: priority, Resolved: resolved})
	seedMirrorChild(t, pool, key, "todo", traceRootP0)
}

// traceEvent is one Dispatch event of the trace, as dispatchEvent and closeTree write one. It
// takes the event's kind and its sequence, because the trace gives one issue several events and
// the mirror keeps each value at the newest sequence that wrote it
// (record.Store.PutDispatchIssue), and the issue's board rank, because the order of the line is
// one of the things this comparison reads and an event must leave the rank the trace gave.
func traceEvent(key, rank, kind, status string, seq int64, waits ...string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: traceRepo, Seq: seq, Type: kind, Status: status,
		Title: key, Rank: rank, HandedOver: handed, Blockers: waits}
}

// traceWindow is the same trace as the simulator reads it: the Dispatch facts of each issue over
// time, and the work, the slots and the merge queue the daemon's own run of the trace recorded.
// Every moment in it is a moment of traceSteps.
func traceWindow() window.Window {
	return window.Window{
		Format:       window.Format,
		Project:      testProject,
		From:         traceAt(0),
		To:           traceAt(22),
		TickInterval: window.Duration(time.Hour),
		GateSteps:    []string{"spec"},
		Parts: []window.Part{{From: traceAt(0), To: traceAt(22), Release: "fixture",
			Commit: "0000000", Rule: record.MainRule.Name}},
		Caps: []window.CapAt{{At: traceAt(-1), Cap: traceCap}},
		Issues: map[string]*window.Issue{
			// The root that runs every phase up to its acceptance. Its review ends in no
			// approval of its head, the move the daemon binds a slot at, so its slot comes back
			// when it reaches accepting, which keeps it none, and it is done when that work ends.
			// Its architect's design is registered approved at the second hour: the trace moves
			// it into planning itself (traceStandsIn), and the simulator starts that first worker
			// phase only on an open row, as the daemon's own first phase would.
			traceRootPhases: func() *window.Issue {
				in := traceRoot(traceRootPhases, "a", "", 0, window.IssueTimeline{
					Segments: []window.WorkSegment{
						traceWork(phase.Admitted, 0, 2),
						traceWork(phase.Planning, 2, 8),
						traceWork(phase.Implementing, 8, 9),
						traceWork(phase.Testing, 9, 10),
						traceWork(phase.Reviewing, 10, 11),
						traceWork(phase.Accepting, 11, 12),
					},
					Slots:  []window.SlotSpan{{Start: traceAt(0), End: traceAt(11)}},
					Leaves: []window.Leave{{At: traceAt(12), Status: "done"}},
				})
				in.Gates = traceOpenedGate(tracePhasesSpec, 2)
				return in
			}(),
			// The root that waits on another issue while it implements. Its slot comes back at
			// the link, its implementing goes on through the wait, and it takes a slot again
			// when the blocker is done. Its design is registered approved at the second hour,
			// as the first root's is.
			traceRootLink: func() *window.Issue {
				in := traceRoot(traceRootLink, "b", "", 0, window.IssueTimeline{
					Segments: []window.WorkSegment{
						traceWork(phase.Admitted, 0, 2),
						traceWork(phase.Planning, 2, 3),
						traceWork(phase.Implementing, 3, -1),
					},
					Slots: []window.SlotSpan{
						{Start: traceAt(0), End: traceAt(6), Kind: "wait", Reason: "blocked_by", ForWait: true},
						{Start: traceAt(9)},
					},
					Waits: []window.Wait{{Kind: "blockers", Start: traceAt(6), End: traceAt(9),
						EndedBy: "blocker_done", On: []string{traceBlocker}}},
				})
				in.BlockedBy = []window.BlockLink{{Blocker: traceBlocker, From: traceAt(6)}}
				in.Gates = traceOpenedGate(traceLinkSpec, 2)
				return in
			}(),
			// The P0 root. Its architect writes the design, its gate opens with the child it
			// filed in backlog hanging under it, and it waits for that child and the three it
			// releases next, which gives its slot back; it plans when the last of them closes.
			traceRootP0: func() *window.Issue {
				in := traceRoot(traceRootP0, "c", "P0", 1, window.IssueTimeline{
					Segments: []window.WorkSegment{
						traceWork(phase.Admitted, 1, 4),
						traceWork(phase.Planning, 13, -1),
					},
					Slots: []window.SlotSpan{
						{Start: traceAt(1), End: traceAt(4), Kind: "wait", Reason: "children", ForWait: true},
						{Start: traceAt(13)},
					},
					Waits: []window.Wait{{Kind: "children", Start: traceAt(4), End: traceAt(13),
						EndedBy: "children_closed",
						On:      []string{traceChildP0, traceChildP1, traceChildP3, traceChildLate}}},
				})
				in.Gates = []window.GateEvent{
					{At: traceAt(3), Kind: "registered", Artifact: traceSpec, Step: "spec", Version: 1},
					{At: traceAt(4), Kind: "opened", Artifact: traceSpec, Step: "spec", Version: 1, Open: true},
				}
				return in
			}(),
			// The root whose own design gate stands registered and unopened when it reaches the
			// line: the daemon admits a root that never ran whatever its gate says, and its
			// architect writes the design on the slot it takes. Its board rank stands above the
			// second root's, so only the line's two parts can give that root the slot first.
			traceRootGated: func() *window.Issue {
				in := traceRoot(traceRootGated, "aa", "", 2, window.IssueTimeline{
					Segments: []window.WorkSegment{traceWork(phase.Admitted, 13, -1)},
					Slots:    []window.SlotSpan{{Start: traceAt(13)}},
				})
				in.Gates = []window.GateEvent{
					{At: traceAt(2), Kind: "registered", Artifact: traceGatedSpec, Step: "spec", Version: 1},
				}
				return in
			}(),
			// The child with no priority of its own: Dispatch resolves P0 for it, so it starts
			// outside the cap when the architect releases it, while the others wait for a slot.
			traceChildP0: traceMember(traceChildP0, "ca", "", "P0", 5, 7, window.IssueTimeline{
				Segments: []window.WorkSegment{traceWork(phase.Planning, 5, 7)},
				Slots:    []window.SlotSpan{{Start: traceAt(5), End: traceAt(7)}},
				Leaves:   []window.Leave{{At: traceAt(7), Status: "done"}},
			}),
			// The P1 child, which takes the slot the link gives back before the P3 child, whose
			// board rank stands higher: the line bands by priority first.
			traceChildP1: traceMember(traceChildP1, "cc", "P1", "", 5, 8, window.IssueTimeline{
				Segments: []window.WorkSegment{traceWork(phase.Planning, 6, 8)},
				Slots:    []window.SlotSpan{{Start: traceAt(6), End: traceAt(8)}},
				Leaves:   []window.Leave{{At: traceAt(8), Status: "done"}},
			}),
			traceChildP3: traceMember(traceChildP3, "cb", "P3", "", 5, 9, window.IssueTimeline{
				Segments: []window.WorkSegment{traceWork(phase.Planning, 8, 9)},
				Slots:    []window.SlotSpan{{Start: traceAt(8), End: traceAt(9)}},
				Leaves:   []window.Leave{{At: traceAt(9), Status: "done"}},
			}),
			// The child the architect filed in backlog and released only at the tenth hour: it
			// hangs under its parent from the filing, so the parent waits for it all the while,
			// and it reaches the line only at its release.
			traceChildLate: func() *window.Issue {
				in := traceMember(traceChildLate, "cd", "P2", "", 10, 13, window.IssueTimeline{
					Segments: []window.WorkSegment{traceWork(phase.Planning, 11, 13)},
					Slots:    []window.SlotSpan{{Start: traceAt(11), End: traceAt(13)}},
					Leaves:   []window.Leave{{At: traceAt(13), Status: "done"}},
				})
				in.Status = append([]window.StatusAt{{At: traceAt(3), Status: "backlog"}}, in.Status...)
				in.Parents = []window.ParentLink{{Parent: traceRootP0, From: traceAt(3)}}
				return in
			}(),
			// The P0 root whose approval binds its slot through accepting: a push to its approved
			// head at the 17th hour ends nothing, and its pull request of another number at the
			// 20th ends the binding, so its slot comes back there.
			traceRootApproved: func() *window.Issue {
				in := traceRoot(traceRootApproved, "e", "P0", 14, window.IssueTimeline{
					Segments: []window.WorkSegment{
						traceWork(phase.Admitted, 14, 15),
						traceApproval(15, 16),
						traceWork(phase.Accepting, 16, -1),
					},
					Slots: []window.SlotSpan{{Start: traceAt(14), End: traceAt(20)}},
				})
				in.Gates = traceOpenedGate(traceApprovedSpec, 15)
				return in
			}(),
			// The P0 root whose approval binds its slot through accepting, where a blocked_by
			// link on an unfinished issue gives no slot back.
			traceRootLinked: func() *window.Issue {
				in := traceRoot(traceRootLinked, "f", "P0", 14, window.IssueTimeline{
					Segments: []window.WorkSegment{
						traceWork(phase.Admitted, 14, 15),
						traceApproval(15, 16),
						traceWork(phase.Accepting, 16, -1),
					},
					Slots: []window.SlotSpan{{Start: traceAt(14)}},
				})
				in.BlockedBy = []window.BlockLink{{Blocker: tracePastReviewBlocker, From: traceAt(18)}}
				in.Gates = traceOpenedGate(traceLinkedSpec, 15)
				return in
			}(),
			// The P0 root whose approval moves it into the last step of its task, a step of a
			// deployment's role. A child filed under it as that step ends at the 19th hour holds
			// it before its merge and its retro, and keeps it from its slot, until the child
			// closes at the 21st, where its merge starts.
			traceRootHeld: func() *window.Issue {
				in := traceRoot(traceRootHeld, "g", "P0", 14, window.IssueTimeline{
					Segments: []window.WorkSegment{
						traceWork(phase.Admitted, 14, 15),
						traceApproval(15, 16),
						traceWork(phase.Step, 16, 19),
						traceWork(phase.Merging, 21, -1),
					},
					Slots: []window.SlotSpan{{Start: traceAt(14), End: traceAt(19)}, {Start: traceAt(21)}},
				})
				in.Gates = traceOpenedGate(traceHeldSpec, 15)
				return in
			}(),
			// The child the third root's architect files in backlog, which the daemon holds no
			// record of, and which Dispatch closes at the 21st hour.
			traceChildOfHeld: {
				Key: traceChildOfHeld, Project: testProject, Repo: traceRepo,
				Status:  []window.StatusAt{{At: traceAt(19), Status: "backlog"}, {At: traceAt(21), Status: "done"}},
				Rank:    []window.RankAt{{At: traceAt(19), Rank: "ga"}},
				Parents: []window.ParentLink{{Parent: traceRootHeld, From: traceAt(19)}},
			},
			// The issue the second root waits on. The daemon runs no work of it; its pull
			// request merges and Dispatch closes it.
			traceBlocker: {
				Key: traceBlocker, Project: testProject, Repo: traceRepo,
				Status: []window.StatusAt{{At: traceAt(0), Status: "in_progress"}, {At: traceAt(9), Status: "done"}},
				Rank:   []window.RankAt{{At: traceAt(0), Rank: "z"}},
			},
			// The issue the root in accepting waits on, which the daemon runs no work of and which
			// stays open.
			tracePastReviewBlocker: {
				Key: tracePastReviewBlocker, Project: testProject, Repo: traceRepo,
				Status: []window.StatusAt{{At: traceAt(0), Status: "in_progress"}},
				Rank:   []window.RankAt{{At: traceAt(0), Rank: "zz"}},
			},
		},
		Repositories: map[string]*window.Repository{traceRepo: {
			BaseBranch: "main",
			PullRequests: []window.PullRequest{
				{
					Number: 101, Issue: traceBlocker, State: "closed", Base: "main",
					Created: traceAt(7), Merged: traceAt(9),
					QueueStays: []window.QueueStay{{Entered: traceAt(8), Exited: traceAt(9), Merged: true,
						ExitCause: "merged", ExitCauseSource: "classifier"}},
				},
				tracePull(traceApprovedPull, traceRootApproved, 15, window.PRHead{SHA: tracePushedHead, At: traceAt(17), PathSet: -1}),
				tracePull(traceReplacementPull, traceRootApproved, 20),
				tracePull(traceLinkedPull, traceRootLinked, 15),
				tracePull(traceHeldPull, traceRootHeld, 15),
			},
		}},
	}
}

// traceRoot is one root of the trace as the window holds it: the hour it reached todo with the
// project's label, its board rank, the priority it stands at where it has one, and the work the
// record shows of it.
func traceRoot(key, rank, priority string, from int, timeline window.IssueTimeline) *window.Issue {
	in := &window.Issue{
		Key: key, Project: testProject, Repo: traceRepo,
		Status:   []window.StatusAt{{At: traceAt(from), Status: "todo"}},
		Labels:   []window.LabelsAt{{At: traceAt(from), Labels: []string{"legion"}}},
		Rank:     []window.RankAt{{At: traceAt(from), Rank: rank}},
		Timeline: timeline,
	}
	if priority != "" {
		in.Priority = []window.PriorityAt{{At: traceAt(from), Priority: priority}}
	}
	return in
}

// traceOpenedGate is the design gate of a root of the trace whose architect's document artifact
// stands registered approved at the hour given, where the trace moves that root into its first
// worker phase: the same row traceApprovedGate seeds the daemon with then.
func traceOpenedGate(artifact string, hour int) []window.GateEvent {
	return []window.GateEvent{{At: traceAt(hour), Kind: "registered", Artifact: artifact, Step: "spec", Version: 1, Open: true}}
}

// tracePull is an open pull request of issue as the window holds it: opened at the hour given
// at the head it opens at (traceHead), and moved to each later head given.
func tracePull(number int, issue string, hour int, later ...window.PRHead) window.PullRequest {
	heads := append([]window.PRHead{{SHA: traceHead(number), At: traceAt(hour), PathSet: -1}}, later...)
	return window.PullRequest{Number: number, Issue: issue, State: "open", Base: "main", Created: traceAt(hour), Heads: heads}
}

// traceMember is one child of the P0 root as the window holds it: the hour it reached todo, the
// hour Dispatch closed it, its board rank, its own priority and the priority Dispatch resolves
// for it where it has either, and the work the record shows of it. It hangs under its parent
// from its todo, which the one child the architect filed earlier overrides. A child carries no
// label: its tree's root carries one for it.
func traceMember(key, rank, priority, resolved string, from, done int, timeline window.IssueTimeline) *window.Issue {
	in := &window.Issue{
		Key: key, Project: testProject, Repo: traceRepo,
		Status: []window.StatusAt{{At: traceAt(from), Status: "todo"},
			{At: traceAt(done), Status: "done"}},
		Rank:     []window.RankAt{{At: traceAt(from), Rank: rank}},
		Parents:  []window.ParentLink{{Parent: traceRootP0, From: traceAt(from)}},
		Timeline: timeline,
	}
	if priority != "" {
		in.Priority = []window.PriorityAt{{At: traceAt(from), Priority: priority}}
	}
	if resolved != "" {
		in.ResolvedPriority = []window.ResolvedAt{{At: traceAt(from), Priority: resolved, Recorded: true}}
	}
	return in
}

// traceWork is one recorded work segment of the trace: the phase, the hour its work began and
// the hour it ended, with a negative hour for work the window's span cuts.
func traceWork(at phase.Phase, from, to int) window.WorkSegment {
	segment := window.WorkSegment{Phase: string(at), Role: string(phase.RoleFor(at)),
		Start: traceAt(from), EndedBy: "move"}
	if to >= 0 {
		segment.End = traceAt(to)
	}
	return segment
}

// traceApproval is a recorded review of the trace from the hour from to the hour to that ends in
// the reviewer's approval of the head: the daemon's move out of reviewing that binds the slot
// (workflow.TriggerReviewApproved).
func traceApproval(from, to int) window.WorkSegment {
	segment := traceWork(phase.Reviewing, from, to)
	segment.Outcome = string(workflow.TriggerReviewApproved)
	return segment
}

// allowedDifference is one difference the trace allows between the daemon's pass and the
// simulator's rule: the step and the issue it falls on, the assumption of R3 it rests on by
// number (sim.Assumptions), and why that assumption makes it.
type allowedDifference struct {
	step       string
	issue      string
	assumption int
	why        string
}

// traceAllows is every difference this trace allows, and it allows none: the simulator's
// reading of the daemon's rule decides as the daemon's own pass does at every step of it. A
// difference fails the test, and an entry here that the trace does not show fails it too.
var traceAllows []allowedDifference

// difference is one issue at one step of the trace that the daemon's pass and the simulator's
// rule did not do the same thing with.
type difference struct {
	step      string
	issue     string
	daemon    string
	simulator string
}

// moveOf is what a step did with one issue's slot, read from whether it held one before the step
// and after it: what R13 compares, which is the start and the return of a slot and not the state
// the two sides stand in once they have differed once.
func moveOf(before, after bool) string {
	switch {
	case !before && after:
		return "took one of the cap's slots"
	case before && !after:
		return "gave its slot back"
	}
	return "neither took a slot nor gave one back"
}

// compareTrace is every difference between what the daemon's passes did with the cap's slots
// over the trace and what the simulator's did, step by step and issue by issue.
func compareTrace(steps []traceStep, daemon, simulated []map[string]bool) []difference {
	var out []difference
	for at, step := range steps {
		var keys []string
		for _, holders := range []map[string]bool{daemon[at], simulated[at], held(daemon, at-1), held(simulated, at-1)} {
			for key := range holders {
				if !slices.Contains(keys, key) {
					keys = append(keys, key)
				}
			}
		}
		slices.Sort(keys)
		for _, key := range keys {
			byDaemon := moveOf(held(daemon, at-1)[key], daemon[at][key])
			bySim := moveOf(held(simulated, at-1)[key], simulated[at][key])
			if byDaemon == bySim {
				continue
			}
			out = append(out, difference{step: step.name, issue: key, daemon: byDaemon, simulator: bySim})
		}
	}
	return out
}

// held is the holders after step at, and none before the trace's first step.
func held(holders []map[string]bool, at int) map[string]bool {
	if at < 0 {
		return map[string]bool{}
	}
	return holders[at]
}

// daemonHolders runs the trace against admit.Admission on a test Postgres and answers the issues
// holding one of the cap's slots after each step.
func daemonHolders(t *testing.T, steps []traceStep) []map[string]bool {
	t.Helper()
	pool := migratedPool(t)
	admission := quiet(t, traceCap)
	moveTo := steppingClock(admission)
	holders := make([]map[string]bool, len(steps))
	for at, step := range steps {
		moveTo(step.at)
		step.run(t, pool, admission)
		holders[at] = map[string]bool{}
		var holding []string
		for _, slot := range slots(t, pool) {
			holders[at][slot.Issue] = true
			holding = append(holding, slot.Issue)
		}
		slices.Sort(holding)
		if want := slices.Sorted(slices.Values(step.holds)); !slices.Equal(holding, want) {
			t.Fatalf("after the step %q the daemon's cap holds %v, want %v: the trace does not run as its step says, "+
				"so the comparison behind it reads another trace", step.name, holding, want)
		}
	}
	return holders
}

// simulatedHolders runs the same trace through the simulator under opts and answers the issues
// holding one of the cap's slots at each step's moment, which is the state that moment's passes
// left.
func simulatedHolders(t *testing.T, steps []traceStep, opts sim.Options) []map[string]bool {
	t.Helper()
	result, err := sim.Run(traceWindow(), opts)
	if err != nil {
		t.Fatalf("run the trace through the simulator under %+v: %v", opts, err)
	}
	holders := make([]map[string]bool, len(steps))
	for at, step := range steps {
		holders[at] = map[string]bool{}
		for key, issue := range result.Issues {
			for _, slot := range issue.Slots {
				if !slot.Taken.After(step.at) && (slot.Given.IsZero() || slot.Given.After(step.at)) {
					holders[at][key] = true
				}
			}
		}
	}
	return holders
}

// changedRule is the simulator's `main` rule with one of its choices changed, which the
// comparison must see on the trace: the negative control of the check that holds the rule to the
// daemon's own code.
type changedRule struct {
	sim.AdmissionRule
	change func(sim.Pass, sim.Decision) sim.Decision
}

// Pass is `main`'s decision with the subtest's one change made to it.
func (r changedRule) Pass(p sim.Pass) sim.Decision { return r.change(p, r.AdmissionRule.Pass(p)) }

// reviewingKeepsNoSlot is `main`'s pass with one choice changed: an issue standing in reviewing
// keeps none of the cap's slots, so each holder there gives its slot back and no start there
// takes one.
func reviewingKeepsNoSlot(p sim.Pass, decision sim.Decision) sim.Decision {
	for _, state := range p.Holding {
		if state.Phase == phase.Reviewing && !slices.Contains(decision.Release, state.Key) {
			decision.Release = append(decision.Release, state.Key)
		}
	}
	for at, start := range decision.Start {
		for _, state := range p.Line {
			if state.Key == start.Key && state.Phase == phase.Reviewing {
				decision.Start[at].Slot = false
			}
		}
	}
	return decision
}

// traceRules is a registry holding the rules this trace runs under, with the simulator's `main`
// rule wrapped by change. A run picks all three of its rules from one registry, so a run under a
// changed choice of `main` needs a registry of its own; every other rule in it is the
// simulator's own, picked from sim.Rules.
func traceRules(t *testing.T, change func(sim.Pass, sim.Decision) sim.Decision) *sim.Registry {
	t.Helper()
	rules := sim.NewRegistry()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("register a rule of the trace: %v", err)
		}
	}
	must(sim.Register(rules, sim.Admission, sim.Rule[sim.AdmissionRule]{
		Name: record.MainRule.Name,
		Doc:  "the daemon's own rule with one of its choices changed",
		New: func(sim.Params) (sim.AdmissionRule, error) {
			main, err := sim.Pick[sim.AdmissionRule](sim.Rules, sim.Admission, record.MainRule.Name)
			if err != nil {
				return nil, err
			}
			return changedRule{AdmissionRule: main, change: change}, nil
		},
	}))
	must(sim.Register(rules, sim.Merge, sim.Rule[sim.MergeRule]{
		Name: "recorded",
		Doc:  "the simulator's own rule that leaves each entry where the record leaves it",
		New: func(sim.Params) (sim.MergeRule, error) {
			return sim.Pick[sim.MergeRule](sim.Rules, sim.Merge, "recorded")
		},
	}))
	must(sim.Register(rules, sim.Priority, sim.Rule[sim.PriorityRule]{
		Name: "priority-first",
		Doc:  "the simulator's own line banded by the priority admission reads",
		New: func(sim.Params) (sim.PriorityRule, error) {
			return sim.Pick[sim.PriorityRule](sim.Rules, sim.Priority, "priority-first")
		},
	}))
	return rules
}

// traceRun is the simulator's own reading of the daemon's rule: `main`, the recorded merges of
// the window, and the banded line the daemon's own admission orders by.
var traceRun = sim.Options{Admission: record.MainRule.Name, Merge: "recorded", Priority: "priority-first"}

// On one fixed trace of arrivals, waits, phase moves and a merge, the simulator's admission rule
// starts the same issues and takes back the same slots as the daemon's own admission pass, save
// for the differences traceAllows names, each of which rests on one assumption of R3.
func TestTheSimulatorStartsAndReleasesAsTheDaemonOnAFixedTrace(t *testing.T) {
	t.Parallel()
	steps := traceSteps()
	daemon := daemonHolders(t, steps)
	simulated := simulatedHolders(t, steps, traceRun)

	for _, allowed := range traceAllows {
		if !slices.ContainsFunc(sim.Assumptions, func(a sim.Assumption) bool { return a.Number == allowed.assumption }) {
			t.Fatalf("the allowed difference at %q names assumption %d, which sim.Assumptions does not hold",
				allowed.step, allowed.assumption)
		}
	}
	matched := make([]bool, len(traceAllows))
	for _, found := range compareTrace(steps, daemon, simulated) {
		at := slices.IndexFunc(traceAllows, func(a allowedDifference) bool {
			return a.step == found.step && a.issue == found.issue
		})
		if at < 0 {
			t.Errorf("at the step %q the daemon's pass %s of %s and the simulator's rule %s:\n"+
				"the two must decide alike on this trace, and no entry of traceAllows names this step and issue",
				found.step, found.daemon, found.issue, found.simulator)
			continue
		}
		matched[at] = true
	}
	for at, allowed := range traceAllows {
		if !matched[at] {
			t.Errorf("traceAllows names a difference of %s at the step %q that the trace no longer shows; "+
				"take the entry off: %s", allowed.issue, allowed.step, allowed.why)
		}
	}

	// The comparison above proves nothing unless it can see a difference. Each rule here changes
	// one choice of the simulator's reading of the daemon's rule, and the comparison must report
	// a difference at the step that choice decides.
	t.Run("the comparison sees one changed choice of the simulator's rule", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			opts sim.Options
			step string
		}{{
			name: "reviewing keeps no slot",
			opts: sim.Options{Rules: traceRules(t, reviewingKeepsNoSlot), Admission: record.MainRule.Name,
				Merge: "recorded", Priority: "priority-first"},
			step: "the architect releases the child it filed in backlog, and the first root is reviewed",
		}, {
			name: "a link wait keeps the slot",
			opts: sim.Options{Admission: record.MainRule.Name + "+waits=children", Merge: "recorded",
				Priority: "priority-first"},
			step: "the second root takes a blocked_by link on an issue that is not done",
		}, {
			name: "the line stands in the recorded releases' order",
			opts: sim.Options{Admission: record.MainRule.Name, Merge: "recorded", Priority: "rank"},
			step: "the second root takes a blocked_by link on an issue that is not done",
		}} {
			t.Run(tc.name, func(t *testing.T) {
				var found []difference
				for _, each := range compareTrace(steps, daemon, simulatedHolders(t, steps, tc.opts)) {
					if slices.ContainsFunc(traceAllows, func(a allowedDifference) bool {
						return a.step == each.step && a.issue == each.issue
					}) {
						continue
					}
					found = append(found, each)
				}
				if len(found) == 0 {
					t.Fatalf("the comparison reports no difference under a rule in which %s: it would pass a "+
						"simulator that does not decide as the daemon does", tc.name)
				}
				if found[0].step != tc.step {
					t.Fatalf("the comparison's first difference under a rule in which %s falls at the step %q "+
						"(%s %s, where the daemon %s), want it at %q", tc.name, found[0].step, found[0].issue,
						found[0].simulator, found[0].daemon, tc.step)
				}
			})
		}
	})
}

// The issues of the accepted-ancestor comparison: the root of a live tree whose design gate stands
// open, the member of that tree whose stand each case sets, and that member's child, released at
// admitted, whose first phase is what the two sides decide. The child reaches todo at the hour
// ancestorArrives, while the member stands where its case puts it.
const (
	ancestorRoot   = "LEGION-80"
	ancestorParent = "LEGION-81"
	ancestorChild  = "LEGION-82"
	ancestorSpec   = "artifact-80"
)

const ancestorArrives = 2

// ancestorStand is one place the member above the child stands in while the child waits for its
// first phase, as the daemon's record holds it: a phase, or held from a phase for a reason.
type ancestorStand struct {
	name string
	at   phase.Phase
	hold *record.Hold
}

// ancestorStands is every stand the comparison reads: each phase the daemon writes; held from
// each of them but held itself, for a reason that is not the children's; and held before the
// retro for the issues beneath it (record.HoldForChildren) from retro and from merging, the two
// phases the daemon holds a parent in for that reason.
func ancestorStands() []ancestorStand {
	var stands []ancestorStand
	for _, at := range phase.All {
		stands = append(stands, ancestorStand{name: "in " + string(at), at: at})
	}
	for _, from := range phase.All {
		if from == phase.Held {
			continue
		}
		stands = append(stands, ancestorStand{name: "held from " + string(from), at: phase.Held,
			hold: &record.Hold{From: from, Reason: record.HoldEscalated}})
	}
	for _, from := range []phase.Phase{phase.Retro, phase.Merging} {
		stands = append(stands, ancestorStand{name: "held from " + string(from) + " for its children", at: phase.Held,
			hold: &record.Hold{From: from, Reason: record.HoldForChildren}})
	}
	return stands
}

// ancestorLineOffers says whether the daemon's own waiting line (record.Waiting) offers the child
// its first phase while the member above it stands at stand. The tree runs under the workflow and
// its gate stands open, so the one hold of the line's starting part that can leave the child out
// is the member's or the root's acceptance (record.HeldUnderAccepted).
func ancestorLineOffers(stand ancestorStand) bool {
	root := lineIssue(ancestorRoot, ancestorRoot, "in_progress", phase.Admitted, "A")
	above := lineIssue(ancestorParent, ancestorRoot, "in_progress", stand.at, "B")
	above.Parent, above.Hold = new(ancestorRoot), stand.hold
	child := lineIssue(ancestorChild, ancestorRoot, "todo", phase.Admitted, "C")
	child.Parent = new(ancestorParent)
	facts := record.LineFacts{
		Lifecycles: map[string]treelifecycle.Lifecycle{ancestorRoot: {Tree: ancestorRoot, Authority: treelifecycle.AuthorityWorkflow}},
		Gates: map[string]record.TreeGate{ancestorRoot: {Rows: map[record.DesignStep]record.DesignGate{
			record.DesignStepSpec: {Issue: ancestorRoot, Step: record.DesignStepSpec, LatestVersion: 1,
				ApprovedVersion: new(1), EverOpened: true},
		}}},
	}
	line, _ := record.Waiting([]record.Issue{root, above, child}, nil, facts)
	return slices.ContainsFunc(line, func(entry record.LineEntry) bool { return entry.Issue.Key == ancestorChild })
}

// ancestorWindow is the same stand as the simulator reads it: the root, its gate registered open
// from hour 0; the member, in the root's tree from hour 0, moved into its stand at hour 1 and out
// of it into done at hour 5, its hold, where it has one, standing over the same hours with the
// reason the daemon writes for it; and the child, which reaches todo in the root's tree at hour
// ancestorArrives and plans for an hour. The cap leaves a slot for each issue, so nothing but the
// member's stand can keep the child from starting at its arrival.
func ancestorWindow(stand ancestorStand) window.Window {
	todo := func(key string, hour int) *window.Issue {
		return &window.Issue{
			Key: key, Project: testProject,
			Status: []window.StatusAt{{At: traceAt(hour), Status: "todo"}},
			Labels: []window.LabelsAt{{At: traceAt(hour), Labels: []string{"legion"}}},
		}
	}
	root := todo(ancestorRoot, 0)
	root.Gates = traceOpenedGate(ancestorSpec, 0)
	above := todo(ancestorParent, 0)
	above.Parents = []window.ParentLink{{Parent: ancestorRoot, From: traceAt(0)}}
	above.Timeline = window.IssueTimeline{
		Entries: []window.Entry{{At: traceAt(0), Tree: ancestorRoot, Generation: 1}},
		Moves: []window.PhaseMove{
			{At: traceAt(1), To: string(stand.at)},
			{At: traceAt(5), From: string(stand.at), To: string(phase.Done)},
		},
	}
	if stand.hold != nil {
		above.Holds = []window.HoldSpan{{Start: traceAt(1), End: traceAt(5), From: string(stand.hold.From),
			Reason: string(stand.hold.Reason), EndedBy: "released"}}
	}
	child := todo(ancestorChild, ancestorArrives)
	child.Parents = []window.ParentLink{{Parent: ancestorParent, From: traceAt(0)}}
	child.Timeline = window.IssueTimeline{
		Entries:  []window.Entry{{At: traceAt(ancestorArrives), Tree: ancestorRoot, Generation: 1}},
		Segments: []window.WorkSegment{traceWork(phase.Planning, ancestorArrives, ancestorArrives+1)},
		Leaves:   []window.Leave{{At: traceAt(ancestorArrives + 1), Status: "done"}},
	}
	issues := map[string]*window.Issue{ancestorRoot: root, ancestorParent: above, ancestorChild: child}
	return window.Window{
		Format:       window.Format,
		Project:      testProject,
		From:         traceAt(0),
		To:           traceAt(8),
		TickInterval: window.Duration(time.Hour),
		GateSteps:    []string{"spec"},
		Caps:         []window.CapAt{{At: traceAt(-1), Cap: len(issues)}},
		Issues:       issues,
	}
}

// R13 holds the simulator's accepted-ancestor rule to the daemon's own waiting line as well, so
// that the choices the simulator keeps for itself there — the phases it counts as accepted and
// the reason of a hold before the retro for the issues beneath — cannot drift unseen from the
// daemon's present ones (record.AcceptedPhase, record.HoldForChildren, read through
// record.Accepted): for every stand of the member above a released child, the daemon's line
// offers the child its first phase exactly where the simulator's run under the daemon's own rule
// starts it at its arrival.
func TestTheSimulatorHoldsAChildUnderAnAncestorWhereTheDaemonsLineDoes(t *testing.T) {
	t.Parallel()
	stands := ancestorStands()
	held := 0
	for _, stand := range stands {
		t.Run(stand.name, func(t *testing.T) {
			offers := ancestorLineOffers(stand)
			if !offers {
				held++
			}
			result, err := sim.Run(ancestorWindow(stand), traceRun)
			if err != nil {
				t.Fatalf("run the stand through the simulator under %+v: %v", traceRun, err)
			}
			starts := result.Issues[ancestorChild].FirstStart.Equal(traceAt(ancestorArrives))
			if offers == starts {
				return
			}
			daemon, simulated := "leaves the child out", "holds the child past its arrival"
			if offers {
				daemon = "offers the child its first phase"
			}
			if starts {
				simulated = "starts the child at its arrival"
			}
			t.Errorf("with %s %s, the daemon's waiting line %s and the simulator's run under %s %s: "+
				"the two must decide alike, so the simulator's accepted phases or its reason of a hold "+
				"before the retro no longer read as the daemon's do", ancestorParent, stand.name, daemon,
				record.MainRule.Name, simulated)
		})
	}
	// The comparison above proves nothing unless the daemon's line holds the child under some of
	// these stands and not under others: a simulator that never held the child, or always did,
	// would pass it.
	if held == 0 || held == len(stands) {
		t.Fatalf("the daemon's waiting line leaves the child out under %d of the %d stands; the comparison "+
			"needs a stand it holds the child under and one it does not", held, len(stands))
	}
}

// The issues of the started-parent comparison: a tree root whose phases have started, and a child
// its architect files under it in backlog, which the daemon holds no record of.
const (
	startedRoot      = "LEGION-85"
	startedOpenChild = "LEGION-86"
	startedSpec      = "artifact-85"
)

// startedPhases is every worker phase a started parent's next start can stand at and that only
// an open child can hold there. The rest are left out because another rule than the one compared
// decides them: at admitted and awaiting_person a parent's first worker phase waits on the
// children-first rule (run.firstPhaseHold, record.ChildrenFirstCandidates); retro and merging
// start once the daemon has accepted the issue, where its hold before the retro and the accepted
// phases decide (run.retroHold); held stands on its own hold and awaiting_children on the very
// wait; and done and verifying start nothing more.
var startedPhases = []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing,
	phase.Accepting, phase.Step}

// startedDaemonHolds says whether the daemon's judgement of the started parents
// (record.StartedParents) names a parent standing at at, in the workflow at the Dispatch status
// a worker of that phase shows: whether an open child of it holds that start, which the admission
// pass then stops it for (admit's childrenWaits).
func startedDaemonHolds(at phase.Phase) bool {
	parent := lineIssue(startedRoot, startedRoot, workflow.PhaseStatus(at), at, "A")
	return slices.Contains(record.StartedParents([]record.Issue{parent}, nil), startedRoot)
}

// startedWindow is the same parent as the simulator reads it: the root reaches todo with its gate
// registered open and enters its tree at hour 0, works one phase before at from hour 0 to hour 1
// and at from hour 2 to hour 3, where the record shows it done; its architect files the child in
// backlog at hour 1, Dispatch closes the child at hour 4, and the run runs no work of the child.
// The phase before at is implementing, or planning where at is implementing, so the record walks
// two different phases. The cap leaves a slot for each issue.
func startedWindow(at phase.Phase) window.Window {
	before := phase.Implementing
	if at == phase.Implementing {
		before = phase.Planning
	}
	root := &window.Issue{
		Key: startedRoot, Project: testProject,
		Status: []window.StatusAt{{At: traceAt(0), Status: "todo"}},
		Labels: []window.LabelsAt{{At: traceAt(0), Labels: []string{"legion"}}},
		Gates:  traceOpenedGate(startedSpec, 0),
		Timeline: window.IssueTimeline{
			Entries:  []window.Entry{{At: traceAt(0), Tree: startedRoot, Generation: 1}},
			Segments: []window.WorkSegment{traceWork(before, 0, 1), traceWork(at, 2, 3)},
			Leaves:   []window.Leave{{At: traceAt(3), Status: "done"}},
		},
	}
	child := &window.Issue{
		Key: startedOpenChild, Project: testProject,
		Status:  []window.StatusAt{{At: traceAt(1), Status: "backlog"}, {At: traceAt(4), Status: "done"}},
		Parents: []window.ParentLink{{Parent: startedRoot, From: traceAt(1)}},
	}
	issues := map[string]*window.Issue{startedRoot: root, startedOpenChild: child}
	return window.Window{
		Format:       window.Format,
		Project:      testProject,
		From:         traceAt(0),
		To:           traceAt(8),
		TickInterval: window.Duration(time.Hour),
		GateSteps:    []string{"spec"},
		Caps:         []window.CapAt{{At: traceAt(-1), Cap: len(issues)}},
		Issues:       issues,
	}
}

// R13 holds the phases in which an open child holds a started parent, which the simulator keeps
// for itself (sim's openChildHolds), to the daemon's present ones (record.OpenChildHolds, read
// through record.StartedParents): for every worker phase of startedPhases, the daemon names a
// parent standing there among the started parents an open child holds exactly where the
// simulator's run under the daemon's own rule holds the parent's start in that phase for its
// child.
// The daemon must also name no parent in every other phase but awaiting_children, where the
// parent already stands stopped for the very wait. Those excluded phases get no simulator run:
// other rules decide their starts, as startedPhases says, and would hide a widened native set.
//
// The run's times, from the window: the root's first piece starts at hour 0, when no child stands
// under it, and runs out at hour 1, as the child's link begins, so the child cuts nothing of it
// (run.cutPiece); the piece in the phase compared falls due at hour 2, its recorded offset. Where
// an open child holds that start (run.startedHold), it waits until the child closes at hour 4,
// runs to hour 5, and the root is done at hour 5; where none does, it runs from hour 2 to hour 3,
// and the root is done at hour 3, where the record shows it done.
func TestTheSimulatorHoldsAStartedParentForAnOpenChildWhereTheDaemonDoes(t *testing.T) {
	t.Parallel()
	held := 0
	for _, at := range startedPhases {
		t.Run(string(at), func(t *testing.T) {
			daemon := startedDaemonHolds(at)
			if daemon {
				held++
			}
			result, err := sim.Run(startedWindow(at), traceRun)
			if err != nil {
				t.Fatalf("run the started parent through the simulator under %+v: %v", traceRun, err)
			}
			done := result.Issues[startedRoot].Done
			if !done.Equal(traceAt(5)) && !done.Equal(traceAt(3)) {
				t.Fatalf("the simulator's run under %s has %s done at %v, neither at %v, where its held start "+
					"ends, nor at %v, where its unheld one ends: the window no longer runs as it says, so the "+
					"comparison behind it reads another run", record.MainRule.Name, startedRoot, done, traceAt(5), traceAt(3))
			}
			simulated := done.Equal(traceAt(5))
			if daemon == simulated {
				return
			}
			daemonSays, simulatorSays := "leaves the parent out", "starts the parent's "+string(at)+" while the child is open"
			if daemon {
				daemonSays = "names the parent among the started parents an open child holds"
			}
			if simulated {
				simulatorSays = "holds the parent's " + string(at) + " until the child closes"
			}
			t.Errorf("with %s standing at %s, the daemon's judgement of the started parents %s and the simulator's "+
				"run under %s %s: the two must decide alike, so the simulator's phases in which an open child "+
				"holds a started parent no longer read as the daemon's do", startedRoot, at, daemonSays,
				record.MainRule.Name, simulatorSays)
		})
	}
	for _, at := range phase.All {
		if at == phase.AwaitingChildren || slices.Contains(startedPhases, at) {
			continue
		}
		t.Run(string(at), func(t *testing.T) {
			if startedDaemonHolds(at) {
				t.Errorf("the daemon names a parent standing at %s among the started parents an open child "+
					"holds, outside the simulator's fixed phases: the native set has widened", at)
			}
		})
	}
	// The comparison above proves nothing unless the daemon holds the parent in some of these
	// phases and not in others (today step is the one it does not): a simulator that never held
	// it, or always did, would pass it.
	if held == 0 || held == len(startedPhases) {
		t.Fatalf("the daemon names the parent among the started parents an open child holds in %d of the %d "+
			"phases; the comparison needs a phase it holds the parent in and one it does not", held, len(startedPhases))
	}
}

// R13 holds the past-review phases in which a slot needs a live binding, which the simulator
// keeps for itself (sim's pastReviewSlotPhase), to the daemon's present ones
// (record.PastReviewSlotPhase, read through record.MainRule.KeepsSlotAt): for every phase of
// record.MainRule.KeepsSlotIn, an issue with no live binding keeps its slot exactly where the
// simulator's pass under the daemon's own rule leaves an unbound holder its slot. With no wait,
// stopped tree or ready mark, only the phase and its binding requirement can give the slot back.
func TestTheSimulatorKeepsAnUnboundSlotWhereTheDaemonDoes(t *testing.T) {
	t.Parallel()
	main, err := sim.Pick[sim.AdmissionRule](sim.Rules, sim.Admission, record.MainRule.Name)
	if err != nil {
		t.Fatalf("pick the simulator's reading of the daemon's own admission rule: %v", err)
	}
	const key = "ACME-1"
	kept := 0
	for _, at := range record.MainRule.KeepsSlotIn {
		t.Run(string(at), func(t *testing.T) {
			holder := lineIssue(key, key, workflow.PhaseStatus(at), at, "A")
			if holder.LiveSlotBinding() != nil {
				t.Fatalf("the comparison needs an issue with no live slot binding; got %+v", holder)
			}
			daemon := record.MainRule.KeepsSlotAt(holder, at)
			if daemon {
				kept++
			}
			decision := main.Pass(sim.Pass{
				At:      fixedNow,
				Cap:     1,
				Holding: []sim.IssueState{{Key: key, Phase: at, Slot: true}},
			})
			simulated := !slices.Contains(decision.Release, key)
			if daemon == simulated {
				return
			}
			daemonSays, simulatorSays := "gives the slot back", "gives the slot back"
			if daemon {
				daemonSays = "keeps the slot"
			}
			if simulated {
				simulatorSays = "keeps the slot"
			}
			t.Errorf("with an unbound holder standing at %s, the daemon %s and the simulator's pass under %s %s: "+
				"the two must decide alike, so the simulator's past-review binding phases no longer read as "+
				"the daemon's do", at, daemonSays, record.MainRule.Name, simulatorSays)
		})
	}
	// The comparison above proves nothing unless the daemon keeps the slot in some of these
	// phases and not in others: a simulator that never kept it, or always did, would pass it.
	if kept == 0 || kept == len(record.MainRule.KeepsSlotIn) {
		t.Fatalf("the daemon keeps an unbound holder's slot in %d of the %d phases; the comparison needs "+
			"a phase it keeps the slot in and one it does not", kept, len(record.MainRule.KeepsSlotIn))
	}
}

// R13 holds the recorded word criteria, which the simulator keeps for itself
// (sim's gateStepCriteria), to the daemon's gate behavior (record.TreeGate.Open): a closed row
// registered under that word holds a member's first start where the native gate stays closed.
// The row's step is saved input, not record.DesignStepCriteria, so changing the daemon's word
// changes neither side's input. An open row and a closed row of another step also compare.
func TestTheSimulatorReadsARecordedCriteriaRowAsTheDaemonsGateDoes(t *testing.T) {
	t.Parallel()
	const rootKey, memberKey = "LEGION-87", "LEGION-88"
	open := 0
	cases := []struct {
		name string
		step string
		open bool
	}{
		{"criteria registered closed", "criteria", false},
		{"criteria registered open", "criteria", true},
		{"another step registered closed", "notes", false},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			root := traceRoot(rootKey, "A", "", 0, window.IssueTimeline{
				Entries: []window.Entry{{At: traceAt(0), Tree: rootKey, Generation: 1}},
			})
			root.Gates = []window.GateEvent{
				{At: traceAt(0), Kind: "registered", Artifact: "criteria-word-document", Step: row.step, Version: 1, Open: row.open},
				{At: traceAt(0), Kind: "registered", Artifact: "criteria-word-spec", Step: "spec", Version: 1, Open: true},
			}
			gate := record.TreeGate{Steps: []record.DesignStep{"spec"}, Rows: map[record.DesignStep]record.DesignGate{}}
			for _, event := range root.Gates {
				step := record.DesignStep(event.Step)
				native := record.DesignGate{Issue: rootKey, Step: step, ArtifactID: event.Artifact, LatestVersion: event.Version}
				if event.Open {
					native.ApprovedVersion = new(event.Version)
				}
				gate.Rows[step] = native
			}
			daemon := gate.Open()
			if daemon {
				open++
			}
			root.Gates = append(root.Gates, window.GateEvent{
				At: traceAt(3), Kind: "opened", Artifact: "criteria-word-document", Version: 1,
			})
			member := &window.Issue{
				Key: memberKey, Project: testProject,
				Status:  []window.StatusAt{{At: traceAt(1), Status: "todo"}},
				Parents: []window.ParentLink{{Parent: rootKey, From: traceAt(0)}},
				Timeline: window.IssueTimeline{
					Entries:  []window.Entry{{At: traceAt(1), Tree: rootKey, Generation: 1}},
					Segments: []window.WorkSegment{traceWork(phase.Planning, 1, 2)},
					Leaves:   []window.Leave{{At: traceAt(2), Status: "done"}},
				},
			}
			w := window.Window{
				Format: window.Format, Project: testProject, From: traceAt(0), To: traceAt(8),
				GateSteps: []string{"spec"},
				Caps:      []window.CapAt{{At: traceAt(-1), Cap: 2}},
				Issues:    map[string]*window.Issue{rootKey: root, memberKey: member},
			}
			result, err := sim.Run(w, traceRun)
			if err != nil {
				t.Fatalf("run the recorded gate rows through the simulator under %+v: %v", traceRun, err)
			}
			start := result.Issues[memberKey].FirstStart
			if !start.Equal(traceAt(1)) && !start.Equal(traceAt(3)) {
				t.Fatalf("the member starts at %v, neither its arrival %v nor the row's opening %v: "+
					"the comparison reads another hold", start, traceAt(1), traceAt(3))
			}
			simulated := start.Equal(traceAt(1))
			if daemon != simulated {
				t.Errorf("with %s, the daemon's gate is open: %t; the simulator starts the member at its arrival: %t; "+
					"the recorded criteria word no longer reads as the daemon's does", row.name, daemon, simulated)
			}
		})
	}
	if open == 0 || open == len(cases) {
		t.Fatalf("the daemon opens %d of the %d gates; the comparison needs one open and one closed", open, len(cases))
	}
}

// approvalWordLengths gives the answer comparison its fixed draws: an hour for the architect,
// planning and the answer, six hours for an unbound person piece, and no rework. Its window
// holds no pull request, so the queue distributions are empty.
type approvalWordLengths struct{}

func (approvalWordLengths) Segment(at phase.Phase, _ *rand.Rand) sim.Work {
	if at == phase.AwaitingPerson {
		return sim.Work{Length: 6 * time.Hour}
	}
	return sim.Work{Length: time.Hour}
}

func (approvalWordLengths) SendBack(phase.Phase, *rand.Rand) (string, phase.Phase) {
	return "", ""
}

func (approvalWordLengths) Stay(string, bool, *rand.Rand) (time.Duration, bool) {
	return 0, false
}

func (approvalWordLengths) GroupRun(string, *rand.Rand) (time.Duration, bool) {
	return 0, false
}

func (approvalWordLengths) Removal(string, *rand.Rand) string { return "" }

func (approvalWordLengths) ReEnter(string, *rand.Rand) time.Duration { return 0 }

func (approvalWordLengths) Answer(*rand.Rand) time.Duration { return time.Hour }

func (approvalWordLengths) From(sim.Drawn) string {
	return "the approval-word comparison's fixed draws"
}

// R13 holds the recorded approval word, which the simulator keeps for itself (sim's
// askApproval), to the daemon's classification of a document's approval request
// (record.RootAsk.GateRequestOf): the simulator binds an otherwise unambiguous person piece
// naming that document to its ask's sampled answer exactly where the daemon names an approval
// request of the document. Both sides read the same literal saved kind and artifact, not a
// kind drawn from record.AskApproval, so a renamed native word changes no input.
//
// The architect runs from hour 0 to hour 1; the recorded wait begins then, as the ask opens.
// Its sampled answer is hour 2, and planning takes one hour, ending at hour 3. A piece that
// binds no answer takes the six-hour person draw instead and ends planning at hour 8. The spec
// opens at hour 1.5, before either planning start, so it adds no other hold.
func TestTheSimulatorReadsARecordedApprovalAsTheDaemonDoes(t *testing.T) {
	t.Parallel()
	const key, artifact = "LEGION-89", "approval-word-document"
	approvals := 0
	cases := []struct {
		name     string
		kind     string
		artifact string
	}{
		{"approval of the waited document", "approval", artifact},
		{"question", "question", ""},
		{"approval of another document", "approval", "another-document"},
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			ask := window.Ask{ID: "approval-word-ask", Kind: row.kind, Artifact: row.artifact,
				Opened: traceAt(1), Answered: traceAt(10), State: "answered"}
			daemon := (record.RootAsk{Kind: ask.Kind, Artifact: ask.Artifact}).GateRequestOf(artifact)
			if daemon {
				approvals++
			}
			root := traceRoot(key, "A", "", 0, window.IssueTimeline{
				Entries: []window.Entry{{At: traceAt(0), Tree: key, Generation: 1}},
				Segments: []window.WorkSegment{
					traceWork(phase.Admitted, 0, 1),
					traceWork(phase.AwaitingPerson, 1, 2),
					traceWork(phase.Planning, 2, 3),
				},
				Waits:  []window.Wait{{Kind: window.WaitPerson, Start: traceAt(1), End: traceAt(2), Artifact: artifact, Version: 1}},
				Leaves: []window.Leave{{At: traceAt(3), Status: "done"}},
			})
			root.Asks = []window.Ask{ask}
			root.Gates = []window.GateEvent{{
				At: traceAt(1).Add(30 * time.Minute), Kind: "registered", Artifact: artifact, Step: "spec", Version: 1, Open: true,
			}}
			w := window.Window{
				Format: window.Format, Project: testProject, From: traceAt(0), To: traceAt(12),
				GateSteps: []string{"spec"},
				Caps:      []window.CapAt{{At: traceAt(-1), Cap: 1}},
				Issues:    map[string]*window.Issue{key: root},
			}
			opts := traceRun
			opts.Lengths = approvalWordLengths{}
			result, err := sim.Run(w, opts)
			if err != nil {
				t.Fatalf("run the recorded ask through the simulator under %+v: %v", opts, err)
			}
			done := result.Issues[key].Done
			if !done.Equal(traceAt(3)) && !done.Equal(traceAt(8)) {
				t.Fatalf("planning ends at %v, neither %v after the sampled answer nor %v after the person draw: "+
					"the comparison reads another wait", done, traceAt(3), traceAt(8))
			}
			simulated := done.Equal(traceAt(3))
			if daemon != simulated {
				t.Errorf("with %s, the daemon names an approval request of the document: %t; the simulator binds "+
					"the wait to the sampled answer: %t; the recorded approval word no longer reads as the daemon's does",
					row.name, daemon, simulated)
			}
		})
	}
	if approvals == 0 || approvals == len(cases) {
		t.Fatalf("the daemon names %d of the %d asks as approval requests of the document; "+
			"the comparison needs one it names and one it does not", approvals, len(cases))
	}
}
