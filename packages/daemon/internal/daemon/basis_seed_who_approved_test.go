package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The makers of the reviews the pending-basis seed reads in these tests, beside basisSeedPerson
// (alice): another person, a session and an App.
var (
	basisOtherPerson = dispatch.Actor{Kind: "user", ID: "bob"}
	basisSession     = dispatch.Actor{Kind: "session", ID: "session-architect"}
	basisApp         = dispatch.Actor{Kind: "github_app", ID: "legion-implement"}
)

// basisAt is the time of the n-th review of the ancestor's document, the newest the largest.
func basisAt(n int) time.Time { return basisSeedApprovedAt.Add(time.Duration(n) * time.Hour) }

// seedReview is a review of version of the ancestor's document in state by by, of kind, carrying
// carries (0 for no carry), made at at, as dispatch.Client.Reviews lists it.
func seedReview(version int, state string, by dispatch.Actor, kind string, carries int, at time.Time) dispatch.Review {
	review := dispatch.Review{Version: version, State: state, Actor: by, At: at, Kind: new(kind), CarryKnown: true}
	if carries > 0 {
		review.CarriesVersion = new(carries)
	}
	return review
}

// basisRead is the approval read that shows review, the newest of the document, at latest version
// latest, as dispatch.Client.Approval answers it.
func basisRead(review dispatch.Review, latest int) dispatch.Approval {
	return dispatch.Approval{State: review.State, LatestVersion: latest, Version: new(review.Version), At: review.At, Seq: 60, By: review.Actor,
		Kind: review.Kind, CarriesVersion: review.CarriesVersion, CarryKnown: true}
}

// testPendingBasisSeed is the pending-basis seed of the root's step waiting on version of the
// ancestor's document, of generation, for the registration at registered.
func testPendingBasisSeed(version int, generation uint64, registered time.Time) record.PendingBasisSeed {
	return record.PendingBasisSeed{Step: record.DesignStepSpec, ArtifactID: basisSeedRootDoc, BasisArtifactID: basisSeedDoc, BasisVersion: version,
		Ask: "ask-100", Generation: generation, RegisteredAt: registered}
}

// basisSeedRow is one row of the seed's tests: the step waits on version waits, the seed reads
// approval and reviews, and comes to an outcome.
type basisSeedRow struct {
	name     string
	waits    int
	approval dispatch.Approval
	reviews  []dispatch.Review
	// ancestor is the ancestor's issue as Dispatch shows it, at work where nil.
	ancestor *dispatch.Issue
	// generation, replaced and failIssue make the seed's read one the workflow drops or one that
	// fails after the approval read: the root moved to generation while the read was on the wire,
	// the step's wait replaced by a later registration while it was, and a failed read of the
	// ancestor's issue.
	generation uint64
	replaced   bool
	failIssue  bool
	// retry is the approval read of a second run of the seed, for a row whose first run fails.
	retry *dispatch.Approval
	// fails says the seed's first run returns an error; outcome is the step afterwards: "open",
	// "newer" (the wait ended as a newer version), "leave" (the wait ended by the ancestor's
	// leave), or "pending".
	fails   bool
	outcome string
	// reads is how many times the seed reads the document's reviews, -1 for a row that does not
	// count them.
	reads int
	// lines is each review the rule's line names, "v<version> <actor> <kind>", in any order.
	lines []string
}

// runBasisSeedRow runs row's seed over the root's pending step and holds it to row's outcome, and
// answers the rule's lines the outbox's logger wrote, each as "v<version> <actor> <kind>".
func runBasisSeedRow(t *testing.T, row basisSeedRow) []string {
	t.Helper()
	rig := newBasisSeedRig(t)
	logs := &logtest.Buffer{}
	rig.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	basis := basisSeedBasis(row.waits)
	putOutboxGate(t, rig.pool, rig.records, record.PendOnBasis(record.DesignGate{Issue: basisSeedRoot, ArtifactID: basisSeedRootDoc, LatestVersion: 4}, basis, "ask-100"))
	rig.client.approvals[basisSeedDoc], rig.client.reviews[basisSeedDoc] = row.approval, row.reviews
	if row.ancestor != nil {
		rig.client.issues[basisSeedAncestor] = *row.ancestor
	}
	client := newCountedBasisDispatch(rig.client)
	if row.failIssue {
		client.failing, client.failure = basisSeedAncestor, errors.New("Dispatch is restarting")
	}
	rig.runner.dispatch = client
	// The seed is of the wait that stands when it runs, since the executor reads nothing for a seed
	// no step waits on (workflow.PendingBasisSeedWaits). A row whose read the workflow drops moves
	// the root's generation, or replaces the step's registration, at the approval read, after that
	// check and before the fact applies.
	seed := testPendingBasisSeed(row.waits, 1, basis.RegisteredAt)
	var staled error
	if row.generation > 0 || row.replaced {
		client.onApproval = func() {
			client.onApproval = nil
			if row.generation > 0 {
				_, staled = rig.pool.Exec(context.Background(), `update issues set generation = $2 where key = $1`, basisSeedRoot, int64(row.generation))
			}
			if row.replaced {
				later := basis
				later.RegisteredAt = later.RegisteredAt.Add(time.Minute)
				putOutboxGate(t, rig.pool, rig.records, record.PendOnBasis(record.DesignGate{Issue: basisSeedRoot, ArtifactID: basisSeedRootDoc, LatestVersion: 4}, later, "ask-100"))
			}
		}
	}
	err := rig.runner.execute(context.Background(), mustOutboxRow(t, basisSeedRoot, seed, time.Now()))
	if staled != nil {
		t.Fatalf("move %s to generation %d while the seed's read was on the wire: %v", basisSeedRoot, row.generation, staled)
	}
	switch {
	case row.fails && err == nil:
		t.Fatalf("the seed's run = no error, want the run failed and retried, applying nothing")
	case !row.fails && err != nil:
		t.Fatalf("the seed's run: %v", err)
	}
	if row.fails {
		if gate := rig.gate(); !gate.PendingOnBasis() || record.GateOpen(gate) {
			t.Fatalf("the spec step after the failed run = %s, want it still pending", gateShown(gate))
		}
	}
	if row.reads >= 0 && client.reviewReads[basisSeedDoc] != row.reads {
		t.Fatalf("the seed read the reviews of %s %d times, want %d", basisSeedDoc, client.reviewReads[basisSeedDoc], row.reads)
	}
	if row.retry != nil {
		rig.client.approvals[basisSeedDoc] = *row.retry
		rig.execute(seed)
	}
	gate := rig.gate()
	ended := noticesOfKind(t, rig.pool, basisSeedRoot, "basis-ended")
	endedBy := func(words string) bool {
		return len(ended) == 1 && strings.Contains(ended[0].Reason, words)
	}
	switch row.outcome {
	case "open":
		if !record.GateOpen(gate) || !gate.OnBasis() {
			t.Fatalf("the spec step = %s, on basis %t, ended %v; want it open on the basis", gateShown(gate), gate.OnBasis(), ended)
		}
	case "newer":
		if record.GateOpen(gate) || gate.PendingOnBasis() || !endedBy("is newer than version") {
			t.Fatalf("the spec step = %s, pending %t, ended %v; want the wait ended as a newer version", gateShown(gate), gate.PendingOnBasis(), ended)
		}
	case "leave":
		if record.GateOpen(gate) || gate.PendingOnBasis() || !endedBy("accepted") {
			t.Fatalf("the spec step = %s, pending %t, ended %v; want the wait ended by the ancestor's leave", gateShown(gate), gate.PendingOnBasis(), ended)
		}
	case "pending":
		if record.GateOpen(gate) || !gate.PendingOnBasis() || len(ended) != 0 {
			t.Fatalf("the spec step = %s, pending %t, ended %v; want it still pending", gateShown(gate), gate.PendingOnBasis(), ended)
		}
	}
	var lines []string
	for _, line := range loggedMessages(t, logs.String(), intake.NotAPersonsApprovalLine) {
		if line["issue"] != basisSeedAncestor || line["artifact"] != basisSeedDoc {
			t.Fatalf("line %q = %v, want it to name the ancestor %s's document %s", intake.NotAPersonsApprovalLine, line, basisSeedAncestor, basisSeedDoc)
		}
		lines = append(lines, fmt.Sprintf("v%v %v %v", line["version"], line["actor"], line["review_kind"]))
	}
	return lines
}

// assertBasisLines fails the test unless got and want hold the same lines, in any order.
func assertBasisLines(t *testing.T, got, want []string) {
	t.Helper()
	got, want = slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) {
		t.Fatalf("lines %q = %q, want %q", intake.NotAPersonsApprovalLine, got, want)
	}
}

// The pending-basis seed reads the document's reviews (dispatch.Client.Reviews) only for a
// person's standing carry whose `carries_version` is below the version the step waits on, once,
// for dispatch.CarryOpens to find whether Dispatch carried the same approval onto that version.
// A carry of the basis version opens the step with no reviews read; a carry of a version above it
// ends the wait as a newer version with none; a carry of an approval of 4 read for a step that
// waits on 5 opens it where the person's newest approved review of 5 is a carry of 4, and ends the
// wait as a newer version where a restore skipped 5 or the person's own approval of 5 stands above
// the older carry. A list whose newest review is newer than the approval read's carry (here a
// changes request) fails the seed's run, which applies nothing, and its retry gives that changes
// request today's verdict. A stale carry takes no read and ends the wait as a newer version. In
// hash mode a carry stands below the latest version where Dispatch owes no digest, so the seed
// reads the reviews and opens the step; with the digest owed, it reads none and the step stays
// pending.
func TestThePendingBasisSeedReadsTheReviewsOnlyForACarryOfACarry(t *testing.T) {
	t.Parallel()
	carry6of4 := seedReview(6, "approved", basisSeedPerson, "person", 4, basisAt(9))
	carry5of4 := seedReview(5, "approved", basisSeedPerson, "person", 4, basisAt(5))
	approval4 := seedReview(4, "approved", basisSeedPerson, "person", 0, basisAt(3))
	staleCarry := basisRead(carry6of4, 7)
	staleCarry.State = "stale"
	hashCarry := basisRead(carry6of4, 7)
	hashCarry.CurrentSHA256, hashCarry.DigestOwed = new("c0ffee"), new(false)
	owedCarry := hashCarry
	owedCarry.DigestOwed = new(true)
	changes6 := seedReview(6, "changes_requested", basisSeedPerson, "person", 0, basisAt(10))
	changes6.Reason = "name the rollback path"
	changesRead := basisRead(changes6, 6)
	changesRead.Reason = new("name the rollback path")
	for _, row := range []basisSeedRow{
		{name: "a carry of the basis version", waits: 4, approval: basisRead(seedReview(5, "approved", basisSeedPerson, "person", 4, basisAt(9)), 5),
			outcome: "open", reads: 0},
		{name: "a carry of a version above the basis version", waits: 4, approval: basisRead(seedReview(6, "approved", basisSeedPerson, "person", 5, basisAt(9)), 6),
			outcome: "newer", reads: 0},
		{name: "a carry of a version below it, carried twice", waits: 5, approval: basisRead(carry6of4, 6), reviews: []dispatch.Review{carry6of4, carry5of4, approval4},
			outcome: "open", reads: 1},
		{name: "a carry of a version below it, across a restore that skipped the basis version", waits: 5, approval: basisRead(carry6of4, 6),
			reviews: []dispatch.Review{carry6of4, approval4}, outcome: "newer", reads: 1},
		{name: "the reviews moved since the approval read", waits: 5, approval: basisRead(carry6of4, 6),
			reviews: []dispatch.Review{changes6, carry6of4, carry5of4, approval4}, fails: true, reads: 1, retry: &changesRead, outcome: "newer"},
		{name: "a stale carry", waits: 5, approval: staleCarry, reviews: []dispatch.Review{carry6of4, carry5of4, approval4}, outcome: "newer", reads: 0},
		{name: "a carry standing below the latest version in hash mode", waits: 5, approval: hashCarry, reviews: []dispatch.Review{carry6of4, carry5of4, approval4},
			outcome: "open", reads: 1},
		{name: "a carry below the latest version while Dispatch owes the digest", waits: 5, approval: owedCarry,
			reviews: []dispatch.Review{carry6of4, carry5of4, approval4}, outcome: "pending", reads: 0},
		{name: "the person's own approval of the basis version above an older carry", waits: 5, approval: basisRead(carry6of4, 6),
			reviews: []dispatch.Review{carry6of4, seedReview(5, "approved", basisSeedPerson, "person", 0, basisAt(7)), carry5of4, approval4},
			outcome: "newer", reads: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			runBasisSeedRow(t, row)
		})
	}
}

// The pending-basis seed logs the approval its read passes over that is no person's
// (intake.NotAPersonsApprovalLine), right after the read that showed it,
// naming that review (the ancestor's issue, its document, its version, its actor and its kind),
// whatever the workflow then does with the read. With the ancestor at work, a session's, an App's
// and a `plan_review` approval of the basis version each leave the step pending. With the ancestor
// done, a session's approval and one naming nobody each end the wait by the leave alone. A
// session's own approval of a newer version, and its stale approval of the basis version below a
// newer version, end the wait as a newer version. A read in state `awaiting` shows no approval and
// logs nothing. A read the workflow drops, of another generation or of a replaced registration, and
// a read that fails after the approval read each log once and change nothing. In the reviews read
// of a person's carry, each approval that is no person's which the scan visits logs once, whatever
// its version, and none below the review the scan takes; a list whose newest review is not the
// read's carry logs that review where it is an approval that is no person's, a `plan_review` that
// agrees with the carry in every other field among them, and the run fails.
func TestThePendingBasisSeedLogsTheNonPersonsApprovalItRefuses(t *testing.T) {
	t.Parallel()
	done := &dispatch.Issue{Key: basisSeedAncestor, Status: "done", Labels: []string{dispatch.LegionLabel}, HandedOver: true}
	sessions4 := seedReview(4, "approved", basisSession, "person", 0, basisAt(4))
	carry6of4 := seedReview(6, "approved", basisSeedPerson, "person", 4, basisAt(9))
	carry5of4 := seedReview(5, "approved", basisSeedPerson, "person", 4, basisAt(5))
	approval4 := seedReview(4, "approved", basisSeedPerson, "person", 0, basisAt(3))
	planCarry5 := seedReview(5, "approved", basisSeedPerson, "plan_review", 4, basisAt(6))
	stale := basisRead(sessions4, 5)
	stale.State = "stale"
	awaiting := dispatch.Approval{State: "awaiting", LatestVersion: 4, AskID: "ask-100", WaitingOn: "human", By: basisSession, Kind: new("person"), CarryKnown: true}
	// visited is the carry's list with a session's, an App's and another session's approvals the
	// scan passes over before the person's carry of 4 onto 5, and a session's below it.
	visited := func(maker6, maker5a, maker5b dispatch.Actor, takes bool) []dispatch.Review {
		list := []dispatch.Review{carry6of4, seedReview(6, "approved", maker6, "person", 0, basisAt(8)), seedReview(5, "approved", maker5a, "person", 0, basisAt(7)),
			seedReview(5, "approved", maker5b, "person", 0, basisAt(6))}
		if takes {
			list = append(list, carry5of4)
		}
		return append(list, sessions4, approval4)
	}
	session6 := seedReview(6, "approved", basisSession, "person", 0, basisAt(10))
	changes6 := seedReview(6, "changes_requested", basisSeedPerson, "person", 0, basisAt(10))
	planHead := carry6of4
	planHead.Kind = new("plan_review")
	for _, row := range []basisSeedRow{
		{name: "a session's approval of the basis version", waits: 4, approval: basisRead(sessions4, 4), outcome: "pending", reads: -1,
			lines: []string{"v4 session:session-architect person"}},
		{name: "an App's approval of the basis version", waits: 4, approval: basisRead(seedReview(4, "approved", basisApp, "person", 0, basisAt(4)), 4),
			outcome: "pending", reads: -1, lines: []string{"v4 github_app:legion-implement person"}},
		{name: "a plan review of the basis version", waits: 4, approval: basisRead(seedReview(4, "approved", basisSeedPerson, "plan_review", 0, basisAt(4)), 4),
			outcome: "pending", reads: -1, lines: []string{"v4 user:alice plan_review"}},
		{name: "a session's approval, with the ancestor done", waits: 4, approval: basisRead(sessions4, 4), ancestor: done, outcome: "leave", reads: -1,
			lines: []string{"v4 session:session-architect person"}},
		{name: "an approval naming nobody, with the ancestor done", waits: 4, approval: basisRead(seedReview(4, "approved", dispatch.Actor{}, "person", 0, basisAt(4)), 4),
			ancestor: done, outcome: "leave", reads: -1, lines: []string{"v4  person"}},
		{name: "a session's own approval of a newer version", waits: 4, approval: basisRead(seedReview(5, "approved", basisSession, "person", 0, basisAt(5)), 5),
			outcome: "newer", reads: -1, lines: []string{"v5 session:session-architect person"}},
		{name: "a session's stale approval of the basis version", waits: 4, approval: stale, outcome: "newer", reads: -1,
			lines: []string{"v4 session:session-architect person"}},
		{name: "a read awaiting a session's turn", waits: 4, approval: awaiting, outcome: "pending", reads: -1},
		{name: "a read of another generation", waits: 4, approval: basisRead(sessions4, 4), generation: 2, outcome: "pending", reads: -1,
			lines: []string{"v4 session:session-architect person"}},
		{name: "a read of a registration the wait was replaced since", waits: 4, approval: basisRead(sessions4, 4), replaced: true, outcome: "pending", reads: -1,
			lines: []string{"v4 session:session-architect person"}},
		{name: "a read that fails after the approval read", waits: 4, approval: basisRead(sessions4, 4), failIssue: true, fails: true, outcome: "pending", reads: -1,
			lines: []string{"v4 session:session-architect person"}},
		{name: "the same user's plan review carry onto the basis version", waits: 5, approval: basisRead(carry6of4, 6),
			reviews: []dispatch.Review{carry6of4, planCarry5, approval4}, outcome: "newer", reads: 1, lines: []string{"v5 user:alice plan_review"}},
		{name: "the same user's plan review carry above the person's carry", waits: 5, approval: basisRead(carry6of4, 6),
			reviews: []dispatch.Review{carry6of4, planCarry5, carry5of4, approval4}, outcome: "open", reads: 1, lines: []string{"v5 user:alice plan_review"}},
		{name: "the scan passes over three approvals that are no person's", waits: 5, approval: basisRead(carry6of4, 6),
			reviews: visited(basisSession, basisSession, basisApp, true), outcome: "open", reads: 1,
			lines: []string{"v6 session:session-architect person", "v5 session:session-architect person", "v5 github_app:legion-implement person"}},
		{name: "the scan passes over a second person's approvals", waits: 5, approval: basisRead(carry6of4, 6),
			reviews: visited(basisOtherPerson, basisOtherPerson, basisOtherPerson, true), outcome: "open", reads: 1},
		{name: "the scan takes no review", waits: 5, approval: basisRead(carry6of4, 6), reviews: visited(basisSession, basisSession, basisApp, false),
			outcome: "newer", reads: 1, lines: []string{"v6 session:session-architect person", "v5 session:session-architect person",
				"v5 github_app:legion-implement person", "v4 session:session-architect person"}},
		{name: "a moved head that is a session's approval", waits: 5, approval: basisRead(carry6of4, 6), reviews: []dispatch.Review{session6, carry6of4, carry5of4, approval4},
			fails: true, outcome: "pending", reads: 1, lines: []string{"v6 session:session-architect person"}},
		{name: "a moved head that is a person's changes request", waits: 5, approval: basisRead(carry6of4, 6), reviews: []dispatch.Review{changes6, carry6of4, carry5of4, approval4},
			fails: true, outcome: "pending", reads: 1},
		{name: "a head that differs from the carry in its kind alone", waits: 5, approval: basisRead(carry6of4, 6), reviews: []dispatch.Review{planHead, carry5of4, approval4},
			fails: true, outcome: "pending", reads: 1, lines: []string{"v6 user:alice plan_review"}},
		{name: "a head that agrees with the carry in all six fields", waits: 5, approval: basisRead(carry6of4, 6), reviews: []dispatch.Review{carry6of4, carry5of4, approval4},
			outcome: "open", reads: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			assertBasisLines(t, runBasisSeedRow(t, row), row.lines)
		})
	}
}
