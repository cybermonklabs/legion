//go:build e2e

// The live proof's driver for the rule a head that starts conflicting with its base follows while
// a tester's round runs (dispatch://INFRA-4374): the issue keeps its phase, the daemon takes
// nobody's turn over, and it asks for no merge forward on a strict base. A first read
// that finds the head CONFLICTING acts on nothing, since GitHub computes mergeability in a
// background job and can answer about a base it has not caught up with: the read is logged, its
// second read is queued a minute on, and nothing is sent to any role or to its connection. The
// second read confirms the conflict. The base requires ci and a current head, and ci never ran on
// the head, yet the issue stays in testing and nobody is asked to merge: the daemon records the
// conflict and tells the tester once, on its own Envoy role topic, that the head conflicts and that
// no merge forward request is open (record.ConflictNotice). It asks the implementer nothing, holds
// nobody, sends the architect no checks-red notice, and sends the tester's connection, in the turn
// its own assignment began, nothing at all. The tester then completes at the head it tested, in
// that same turn: the completion is taken and moves the issue to reviewing, and the move asks for
// no merge forward and tells nobody of the conflict again. The conflict stays on the record for a
// later step that needs a head that merges. This proof drives neither the ask a review may need
// nor the merger's ask in merging, which conflict_merger_live_test.go drives.
// scripts/e2e/conflict-no-takeover.sh builds this driver with `-tags e2e`, owns the nats-server it
// runs against, and takes the PostgreSQL from LEGION_TEST_PG_DSN, which it starts none of.
//
// The daemon is the whole daemon: run, the function `legion start` calls, booted as this package's
// other whole-daemon proofs boot it (startDaemonLogging, through conflictLive's bootLogged), so the
// proof exercises the real configuration, the real store and its migrations, the real HTTP API,
// the real claim supervision and its worker stream, the real openWorkflow, the real JetStream
// consumers, the real merge-state reads and the real outbox lanes — the lane that runs the second
// read (record.ConflictConfirm) and the one that publishes a role message (record.RoleMessage)
// among them. Facts enter only as production's do: GitHub envelopes on the ENVOY_NOTIFICATIONS
// stream for the push onto the base; the daemon's own HTTP routes for each role's
// registration, readiness, grants and completions; and the daemon's worker stream for each role's
// turns, which this driver speaks as `legion worker-shim` does (shimwire frames). Every assertion
// is a read of GET /legion/v1/state, of the operator's claim listing, of what the daemon published
// to the Envoy listener stand-in, of what it sent — or did not send — to a role's own connection,
// of what the fake runtime was asked to launch or suspend, or of the lines the daemon logged for
// its decisions (recordingLog). The store is read only for what no route shows: the outbox rows of
// the second read and of the merge forward, and the pull request's record of its conflict and its
// merge forward.
//
// The RPC carries no abort frame, and the daemon has no quiesce of a claim and no abort of a
// connection, so the proof holds the stronger fact that leaves — that the tester's connection is
// sent nothing at all while the daemon reads the conflict and acts on it, and that the tester's
// claim stays `working` on the delivery it confirmed throughout — rather than the absence of one
// frame type.
//
// What the proof stands in for lies outside the rule. The broker is a native nats-server the
// script starts and names in LEGION_E2E_NATS_URL. GitHub is the harness's REST stand-in for the
// issue's pull request (liveGitHub, in live_issue_proof_test.go), which answers the head
// conflicting from the moment the driver says so, with the base's rules, which the daemon reads for
// a conflicting head (conflictRulesFor).
// The minute between the two reads is the daemon's own (workflow's conflictConfirmWait); no seam a
// test may set shortens it, so step 3 waits it out. Dispatch is the board the package's
// whole-daemon live proofs share (liveDispatch, in live_proof_test.go), which holds the handoff
// record each completion names, and Envoy's listener is that harness's noticeListener. The two
// Apps' tokens are workflowTokenRecorder's placeholders. No agent runs: every claim is launched by
// the package's fake runtime, which says it provisions each workspace in the claim's own pod, as
// the Agent Sandbox runtime does, so the daemon clones nothing from GitHub, and each role the proof
// acts as is driven over the daemon's own worker stream and HTTP routes. The issue, its pull
// request, its slot and the implementer's claim are seeded through the store, as every daemon test
// seeds its fixture; what is driven is the change.
package daemon

import (
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// conflictTestedHead is the head the proof drives: the issue's seeded head, which the tester tests
// and the push onto the base leaves conflicting.
const conflictTestedHead = "1111111111111111111111111111111111111111"

// conflictNoTakeoverLive is one run of the proof: the booted daemon, its log and the baseline of
// each role topic (conflictLive), the issue it drives, and the two roles the driver acts as over
// the worker stream.
type conflictNoTakeoverLive struct {
	conflictLive
	// imp and test are the implementer and the tester as their agents reach the daemon, and
	// delivery the delivery of the tester's testing task, whose turn runs from step 1 to step 4.
	imp, test *liveClaimant
	delivery  string
	// suspends is how many suspensions the fake runtime had been asked for when step 2 began, which
	// sets the role topics' baseline (heard) too, so the steps after it read what the conflict's
	// reads sent apart from anything before them.
	suspends int
}

// TestAConflictKeepsThePhaseAndTakesNoTurnOverLive drives the four steps of the proof against one
// booted daemon, in the order each step's state follows from the last: the tester working the
// assignment its phase handed it, the first conflicting read that waits for a second and sends
// nothing, the second read a minute on that tells the tester once and asks nobody to merge on a
// base that requires a current head, and last the tester's completion at the head it tested moving
// the issue to reviewing with nothing asked.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its steps watch liveSettle's 3 s for what must not happen.
func TestAConflictKeepsThePhaseAndTakesNoTurnOverLive(t *testing.T) {
	r := newConflictNoTakeoverLive(t)
	r.step("step1-the-tester-works-the-assignment-its-phase-handed-it", r.testerWorksItsAssignment)
	r.step("step2-the-first-conflicting-read-waits-for-a-second-and-sends-nothing", r.firstReadSendsNothing)
	r.step("step3-the-second-read-tells-the-tester-once-and-asks-nobody-to-merge", r.secondReadTellsTheTesterOnce)
	r.step("step4-the-tester-completes-at-the-head-it-tested-and-reviewing-asks-nothing", r.testerCompletesAtTheTestedHead)
}

// newConflictNoTakeoverLive boots the daemon over the script's broker with the issue already
// recorded (seed), and its implementer's claim as a launch a previous daemon began and never
// recorded, which this boot relaunches. That last one is how the proof reaches a live implementer
// session, serving run 1, without an operator's spawn.
func newConflictNoTakeoverLive(t *testing.T) *conflictNoTakeoverLive {
	t.Helper()
	r := &conflictNoTakeoverLive{conflictLive: conflictLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/conflict-no-takeover.sh",
		conflictBase, "the issue whose head starts conflicting with its base")}}
	r.serveGitHub(&liveGitHub{sha: conflictTestedHead, also: conflictRulesFor(conflictBase, true)})
	r.seed()
	r.bootLogged()
	return r
}

// seed records the issue as seedImplementing does, on an open pull request at the head the tester
// tests, onto a base that requires ci and a current head, with no CI run recorded for that head.
// The implementer's phases row is left unwritten, as a daemon that minted no assignment for that
// phase would leave it, which is why its completion is not held to one (intake.EntryFence,
// record.EntriesDiffer: either side empty is nothing to compare); the tester's assignment is
// minted live, by the start that completion makes. A session holds the issue's architect role on
// the Envoy stand-in, with no architect claim this daemon supervises, so the stand-in, which
// refuses a publish to a role no session holds (conflictLive's bootLogged), takes the architect's
// notices.
func (r *conflictNoTakeoverLive) seed() {
	r.t.Helper()
	r.seedImplementing(conflictTestedHead)
	// An architect session holds the issue's architect role topic, as one does in production. The
	// daemon supervises no architect claim here, and a notice needs none: its publish compares no
	// holder the listener names to a claim's session, which only a held message does (the daemon's
	// deliverHeld).
	r.notices.holds(string(r.token(claim.RoleArchitect)), "ses_architect")
	r.note("seeded: %s implementing on pull request #%d at %s onto %s, which requires a current head and [%s], with no CI run",
		r.key, r.number, conflictTestedHead, conflictBase, conflictRequiredCheck)
}

// Step 1. The seeded implementer completes implementing, naming a handoff record of its own,
// which hands the testing phase to the tester with an assignment of its own and starts it. The
// tester registers, takes that task and works it: a claim working a delivery it confirmed, which is
// the turn the conflict of the steps after it must leave alone.
// The move into testing writes the conflict state at its entry: one line stamped with the move
// line's time, naming the tester's entry the move raised and the pull request as the record holds
// it after the move, with no conflict yet.
func (r *conflictNoTakeoverLive) testerWorksItsAssignment() {
	t := r.t
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.note("the implementer is registered and ready on the launch this boot made for the claim the fixture left mid-launch")
	r.imp.startTurn("")
	if status, failure := r.imp.complete("implemented it", conflictTestedHead, "", r.imp.handoff("implement")); status != http.StatusOK {
		t.Fatalf("the implementer's completion = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.imp.endTurn()
	r.note("drove POST /legion/v1/handoff/complete for the implementer at %s, naming its implement record, then its agent_end: 200", conflictTestedHead)
	got := r.waitFor("the issue in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })
	r.note("read back: %s is in %s, status %s", r.key, got.Phase, got.Status)
	entered := r.wantMoveEntry(phase.Implementing, phase.Testing, claim.RoleTester)
	if entered.pr.ConflictingHead != "" || entered.pr.ConflictRead != nil || entered.pr.MergeForward != nil {
		t.Fatalf("the record of #%d holds conflicting head %q, first read %+v and merge forward %+v at the move into testing, want no conflict before the push onto the base",
			r.number, entered.pr.ConflictingHead, entered.pr.ConflictRead, entered.pr.MergeForward)
	}

	r.test = r.claimant(claim.RoleTester, "ses_tester")
	prompt := r.test.takeTask("Phase: testing")
	r.note("read back: the tester was launched, registered and prompted its testing task (%s)", firstLine(prompt.Message))
	working := r.d.claim(r.test.token)
	if working.State != string(supervise.StateWorking) || working.Pending == nil || working.Pending.ConfirmedAt == nil {
		t.Fatalf("the tester is %s holding %+v, want working on a confirmed delivery of its testing task", working.State, working.Pending)
	}
	r.delivery = working.Pending.ID
	r.note("read back: the tester's claim is %s on delivery %s, phase %s, confirmed at %s",
		working.State, working.Pending.ID, working.Pending.Phase, working.Pending.ConfirmedAt.UTC().Format(time.RFC3339Nano))
}

// Step 2. Another pull request lands on the base and GitHub answers the issue's head conflicting
// with it, while the tester's turn runs. The push onto the base asks the daemon to read every open
// pull request on that base (workflow's basePush, mergeStateOwed: the issue stands in testing),
// and this read of the issue's head is its first conflicting one: the daemon records it, queues its
// second read a minute on (record.ConflictConfirm), logs it and acts on nothing. No role of the
// issue is sent anything on its role topic, the architect's included, taken or refused, and
// neither the tester's connection nor the implementer's is sent anything at all; the issue stays
// in testing, the tester's claim stays working on the delivery it confirmed, and nothing is
// suspended.
func (r *conflictNoTakeoverLive) firstReadSendsNothing() {
	t := r.t
	if before := r.d.claim(r.test.token); before.State != string(supervise.StateWorking) {
		t.Fatalf("the tester is %s before the conflict, want working: the proof turns on a turn that is running", before.State)
	}
	r.published(r.key)
	r.heard, r.refused, r.suspends = r.heardOn(r.key), r.refusalsOn(r.key), len(r.rt.CallsOf("Suspend"))
	r.github.conflicts(true)
	r.publishBasePush()
	r.note("drove a push onto %s while the tester's turn runs. GitHub answers %s conflicting with %s, which requires a current head",
		conflictBase, conflictTestedHead, conflictBase)
	first := r.awaitLogged(conflictFirstReadLine, r.key, testwait.Remaining(t))
	r.note("read back: the daemon logged %q for %s, head %v against base %v", first.Message, r.key, first.Attrs["head"], first.Attrs["base"])
	if rows := outboxRowsOfKind(t, r.st.Pool(), r.key, record.OutboxKindConflictConfirm); rows != 1 {
		t.Fatalf("the outbox holds %d second reads of %s, want the one the first read queued", rows, r.key)
	}
	r.note("read back: the outbox holds one second read of %s's head (conflict_confirm)", r.key)

	r.test.silent(liveSettle)
	r.imp.silent(liveSettle)
	r.note("read back over %s each: the daemon sent the tester's connection and the implementer's nothing at all", liveSettle)
	if heard := r.heardOn(r.key); !maps.Equal(heard, r.heard) {
		t.Fatalf("the role topics of %s took %v messages after the first read, want %v as before it: a first read sends nothing", r.key, heard, r.heard)
	}
	if refused := r.refusalsOn(r.key); !maps.Equal(refused, r.refused) {
		t.Fatalf("the role topics of %s refused %v publishes after the first read, want %v as before it: a first read sends nothing", r.key, refused, r.refused)
	}
	if rows := outboxRowsOfKind(t, r.st.Pool(), r.key, record.OutboxKindMergeForward); rows != 0 {
		t.Fatalf("the outbox holds %d merge-forward messages of %s after the first read, want none", rows, r.key)
	}
	r.note("read back: no role topic of %s took a message or refused one, the architect's included, and the outbox holds no merge-forward message of it", r.key)
	r.heldOn("the first read")
}

// Step 3. The second read, the row the first one queued, runs a minute on, and GitHub still
// answers the head conflicting with the same base: the conflict is confirmed. The base requires ci
// and a current head, and ci is not green on the head, but the issue stands in testing, and a
// merge the daemon asks for would stop the tester's round, so it asks none whatever the base's
// rules say (classify.ConflictNeedsMerge). The daemon logs a confirmed conflict that needs no merge
// yet, naming ci required and nothing green. It tells the tester once, on its own role topic, that
// the head conflicts and that no merge forward request is open (record.ConflictNotice), and that is
// the one message any role topic of the issue takes: the implementer's takes no ask, the tester's
// no hold and the architect's no checks-red notice, and no role topic refuses a publish. The
// record holds the conflict at the head and no merge forward. The tester's connection is sent
// nothing at all — no abort, no prompt — its claim stays working on the delivery it confirmed in
// step 1, nothing is suspended, and the issue stays in testing.
// The confirming read is the run's one evaluation of the conflict rule, and the daemon writes one
// line for it: at the merge-state read in testing, naming the read's head, base and time as the
// read's own line names them, the base's rules as GitHub's stand-in serves them, no check run, no
// status and nothing green, the head held conflicting with no first read and no merge forward, the
// record's read time and head checks, today's line, no reviewer, and no reason to merge.
func (r *conflictNoTakeoverLive) secondReadTellsTheTesterOnce() {
	t := r.t
	bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
	second := r.awaitLogged(conflictSecondReadLine, r.key, bound)
	first := r.loggedFor(conflictFirstReadLine, r.key)[0]
	r.note("read back: the second read ran %s after the first was logged: the daemon logged %q for %s, GitHub answering %v for head %v",
		second.at.Sub(first.at).Round(time.Second), second.Message, r.key, second.Attrs["mergeable"], second.Attrs["readHead"])
	confirmed := r.awaitLogged(conflictNoMergeLine, r.key, bound)
	if confirmed.Attrs["phase"] != string(phase.Testing) || confirmed.Attrs["head"] != conflictTestedHead ||
		confirmed.Attrs["required"] != "["+conflictRequiredCheck+"]" || confirmed.Attrs["green"] != "[]" {
		t.Fatalf("the daemon logged %q for %s with %v, want the confirmed conflict of %s in testing, [%s] required and nothing green",
			confirmed.Message, r.key, confirmed.Attrs, conflictTestedHead, conflictRequiredCheck)
	}
	r.note("read back: the daemon logged %q for %s: head %v, phase %v, required %v, green %v",
		confirmed.Message, r.key, confirmed.Attrs["head"], confirmed.Attrs["phase"], confirmed.Attrs["required"], confirmed.Attrs["green"])

	notice := record.ConflictNotice(&record.PullRequest{Repo: liveRepo, Number: r.number, HeadSHA: conflictTestedHead, Base: conflictBase})
	if told := r.awaitHeard(claim.RoleTester, 1, bound); told[0].Message != notice {
		t.Fatalf("the tester was told %q, want the conflict notice %q", told[0].Message, notice)
	}
	r.note("read back: one message on the tester's role topic — %s", notice)

	r.test.silent(liveSettle)
	r.note("read back over %s: the daemon sent the tester's connection nothing at all — no abort (the frame is gone), no shutdown, no prompt", liveSettle)
	r.published(r.key)
	want := maps.Clone(r.heard)
	want[claim.RoleTester]++
	if heard := r.heardOn(r.key); !maps.Equal(heard, want) {
		t.Fatalf("the role topics of %s took %v messages, want %v: the tester's notice once, and no ask, hold or notice to any other role", r.key, heard, want)
	}
	if refused := r.refusalsOn(r.key); !maps.Equal(refused, r.refused) {
		t.Fatalf("the role topics of %s refused %v publishes, want %v as before the first read: the daemon sent nothing to a role nobody holds", r.key, refused, r.refused)
	}
	r.note("read back: no other role topic of %s took a message, the architect's included, and none refused a publish", r.key)
	r.nothingAsked(r.key, conflictTestedHead)
	if got := r.issue(r.key); got.Phase != phase.Testing {
		t.Fatalf("%s is in %s after the confirmed conflict, want testing: a conflict moves no issue", r.key, got.Phase)
	}
	r.heldOn("the second read")
	evaluations, _ := r.oneRuleLinePerEvaluation(0)
	if len(evaluations) != 1 {
		t.Fatalf("the daemon wrote %d conflict rule lines for %s by the confirming read, want one: the confirming read's", len(evaluations), r.key)
	}
	at, _ := r.settledRecord()
	if len(at.pr.CheckRuns) != 0 || len(at.pr.Statuses) != 0 || at.pr.CheckedHead != "" {
		t.Fatalf("the record of #%d holds the check runs %+v and the statuses %+v of %q, want none: the seed recorded no CI run", r.number,
			at.pr.CheckRuns, at.pr.Statuses, at.pr.CheckedHead)
	}
	r.wantReadRule("the conflict rule at the confirming read in testing", evaluations[0], at, readRuleWant{strict: true, why: "none"})
	if readAt := evaluations[0].read.instant(t, "readAt"); !at.pr.StateReadAt.Equal(readAt.Truncate(time.Microsecond)) {
		t.Fatalf("the record of #%d holds the read time %s, want the confirming read's %s", r.number, at.pr.StateReadAt, readAt)
	}
}

// Step 4. The tester completes at the head it tested, in the turn its step 1 assignment began,
// naming a handoff record of its own, while that head still conflicts with its base. The
// completion is taken and moves the issue to reviewing, which starts the reviewer. That move asks
// for no merge forward either, since a merge the daemon asks for would stop the reviewer's round:
// nothing is asked of the implementer, the reviewer is not held, and the architect takes no
// checks-red notice. Nobody is told of the conflict again: the tester's notice was the one of its
// head, and the reviewer's role topic, which no session holds, takes no publish and refuses none.
// The conflict stays on the record at the head, with no merge forward, for a later step that needs
// a head that merges; the ask a review may need and the merger's ask in merging are not driven
// here.
// The move into reviewing writes the conflict state at its entry, the conflict now on the record,
// with the reviewer's entry the move raised, and evaluates the rule at no phase entry. The
// completion is a recorded handoff, which owes a read of the issue's pull request (readHandedOff):
// that read, made after the move, finds the head still conflicting and evaluates the rule again in
// reviewing, with the reviewer's row as the store holds it, which holds no handoff yet, and no
// reason to merge; the daemon writes one line for each such read, and each line, as every conflict
// rule line of the run, is held to its keys.
func (r *conflictNoTakeoverLive) testerCompletesAtTheTestedHead() {
	t := r.t
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	handedOff := r.mark()
	if status, failure := r.test.complete("tested it", conflictTestedHead, "pass", r.test.handoff("test")); status != http.StatusOK {
		t.Fatalf("the tester's completion at %s = %d %s %s, want 200: a conflict refuses no tester's verdict", conflictTestedHead, status, failure.Code, failure.Error)
	}
	r.test.endTurn()
	r.note("drove POST /legion/v1/handoff/complete for the tester at %s from its step 1 turn, naming its test record, then its agent_end: 200", conflictTestedHead)
	moved := r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
	r.note("read back: %s is in %s, status %s", r.key, moved.Phase, moved.Status)
	if entered := r.wantMoveEntry(phase.Testing, phase.Reviewing, claim.RoleReviewer); entered.pr.ConflictingHead != conflictTestedHead {
		t.Fatalf("the record of #%d holds conflicting head %q at the move into reviewing, want %s", r.number, entered.pr.ConflictingHead, conflictTestedHead)
	}
	launch := r.awaitLaunch(r.token(claim.RoleReviewer))
	r.note("read back: the move started the reviewer, launch %d", launch.Generation)

	time.Sleep(liveSettle)
	r.nothingAsked(r.key, conflictTestedHead)
	r.published(r.key)
	var red []record.Notice
	for _, notice := range r.architectNoticesSince() {
		if notice.Kind == "checks-red" {
			red = append(red, notice)
			continue
		}
		r.note("read back: the architect's role topic also took a %s notice of the %s's %s", notice.Kind, notice.Role, notice.Phase)
	}
	if len(red) != 0 {
		t.Fatalf("the architect was told the checks-red notices %+v on the move into reviewing, want none: no merge forward is asked there", red)
	}
	heard := r.heardOn(r.key)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		if heard[role] != r.heard[role] {
			t.Fatalf("the %s's role topic of %s took %d messages on the move into reviewing, want none: no ask, no hold and no second notice",
				role, r.key, heard[role]-r.heard[role])
		}
	}
	if refused := r.refusalsOn(r.key); !maps.Equal(refused, r.refused) {
		t.Fatalf("the role topics of %s refused %v publishes on the move into reviewing, want %v as before it: nothing was sent to the reviewer", r.key, refused, r.refused)
	}
	r.note("read back over %s: the implementer's, the tester's and the reviewer's role topics took nothing on the move into reviewing, none refused a publish, and the architect took no checks-red notice", liveSettle)
	r.readsSince(handedOff, 1, "the read of "+r.key+"'s merge state the tester's handoff owes")
	reviewing, _ := r.settledRecord()
	evaluations, _ := r.oneRuleLinePerEvaluation(0)
	move, _ := r.moved(phase.Testing, phase.Reviewing)
	for _, eval := range evaluations {
		if r.rulesHeld[eval.rule.at] {
			continue
		}
		if eval.read.at < move.at {
			t.Fatalf("the read %s evaluated the conflict rule between the confirming read and the move into reviewing, want none", eval.read.shown())
		}
		r.wantReadRule("the conflict rule at a read in reviewing", eval, reviewing,
			readRuleWant{strict: true, reviewer: reviewerRow(reviewing.phases), why: "none"})
	}
	r.everyRuleLineHeld()
	r.wantOneEntryPerMove()
}

// nothingAsked holds that the daemon asked no merge forward of issue over the whole run: it logged
// no merge forward asked of it and no merge-forward message to any role (mergeForwardsLogged), the
// outbox holds no merge-forward row of it, and its pull request's record holds the conflict at head
// and no merge forward. The record is what shows no ask was made, since a published row is deleted.
func (r *conflictNoTakeoverLive) nothingAsked(issue, head string) {
	t := r.t
	t.Helper()
	if asked := r.loggedFor(conflictAskedLine, issue); len(asked) != 0 {
		t.Fatalf("the daemon logged %q for %s with %v, want no merge forward asked", asked[0].Message, issue, asked[0].Attrs)
	}
	if sent := r.mergeForwardsLogged(issue); len(sent) != 0 {
		t.Fatalf("the daemon logged %q for %s naming the %v, want no merge-forward message to any role", sent[0].Message, issue, sent[0].Attrs["role"])
	}
	if rows := outboxRowsOfKind(t, r.st.Pool(), issue, record.OutboxKindMergeForward); rows != 0 {
		t.Fatalf("the outbox holds %d merge-forward messages of %s, want none", rows, issue)
	}
	pr := r.pullRequestOf(issue)
	if pr.ConflictingHead != head || pr.MergeForward != nil {
		t.Fatalf("the record of #%d holds conflicting head %q and merge forward %+v, want the conflict of %s recorded and no merge forward",
			pr.Number, pr.ConflictingHead, pr.MergeForward, head)
	}
	r.note("read back: the daemon logged no merge forward asked of %s and no merge-forward message, the outbox holds no merge-forward row of it, and its record holds %s conflicting with %s and no merge forward",
		issue, pr.ConflictingHead, pr.Base)
}

// heldOn holds that the tester's turn of step 1 runs on after what: its claim is still working on
// the delivery it confirmed then, and the fake runtime was asked to suspend nothing since the
// conflict began.
func (r *conflictNoTakeoverLive) heldOn(what string) {
	t := r.t
	t.Helper()
	held := r.d.claim(r.test.token)
	if held.State != string(supervise.StateWorking) || held.Pending == nil || held.Pending.ID != r.delivery {
		t.Fatalf("the tester is %s holding %+v after %s, want it still working its delivery %s", held.State, held.Pending, what, r.delivery)
	}
	if suspends := len(r.rt.CallsOf("Suspend")); suspends != r.suspends {
		t.Fatalf("the fake runtime was asked for %d suspensions after %s, want none: no role is stopped by a conflict", suspends-r.suspends, what)
	}
	r.note("read back: after %s the tester's claim is still %s on delivery %s, and the fake runtime was asked to suspend nothing", what, held.State, held.Pending.ID)
}
