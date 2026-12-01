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
// no merge forward and tells nobody of the conflict again. Each of those two completions names its
// head and a handoff record of its own. The conflict stays on the record for a later step that
// needs a head that merges.
//
// Steps 5 to 10 are the checks of what was the proof TestAConflictPastTheReviewIsTheMergersLive
// (conflict_merger_live_test.go, cybermonklabs/legion#4979), run on a second issue of the same
// booted daemon, in accepting on the same base, whose head the same push onto the base leaves
// conflicting, so the daemon's minute between the two reads is waited once for both: step 5, the
// conflict in accepting recorded, telling the architect one informational message and asking no
// merge; step 6, the sign-off and retro asking nothing and the move into merging asking the merger,
// once, only after its claim has a launch (the check that caught cybermonklabs/legion#5312's
// defect, an ask sent before the launch and again at its ready); step 7, the merger's merge landing
// with no review asked of the reviewer; step 8, a red check in merging told to the merger and not
// the implementer; step 9, GitHub's merge closing the issue, which never entered implementing; and
// step 10, the merger's prompt as its launch carries it. The one completion of those steps, retro's
// in step 6, names its head and no record, since retro ends with none (api/handoff.go,
// recordBacked). Their issue's GitHub, seed and claims are its own.
//
// It is an ordinary test of the package, which CI's daemon-live job runs by name, on the job's
// PostgreSQL and the package's test NATS server (newLiveProof), with the job's git and jj 0.38 or
// later, which the daemon's boot refuses to start without. The daemon's log goes to the test's
// directory under LEGION_TEST_DAEMON_LOG_DIR (liveLogDir). Each step prints `== <step>`, what it
// drove and what it read back, and `ok <step>`, so the job's log is the proof's own record.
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
// What the proof stands in for lies outside the rule. The broker is the NATS server the package's
// other tests take (workflowNATS, through newLiveProof). GitHub is the harness's REST stand-in for
// the issue's pull request (liveGitHub, in live_issue_proof_test.go), which answers the head
// conflicting from the moment the driver says so, with the base's rules, which the daemon reads for
// a conflicting head (conflictRulesFor); it answers the second issue's pull request beside it
// (serveBeside). The minute between the two reads is the daemon's own
// (workflow's conflictConfirmWait); no seam a test may set shortens it, so step 3 waits it out,
// once for both issues. Dispatch is the board the package's whole-daemon live proofs share
// (liveDispatch, in live_proof_test.go), which holds the handoff record each completion names, and
// Envoy's listener is that harness's noticeListener. The two Apps' tokens are
// workflowTokenRecorder's placeholders. No agent runs: every claim is launched by the package's
// fake runtime, which says it provisions each workspace in the claim's own pod, as the Agent
// Sandbox runtime does, so the daemon clones nothing from GitHub, and each role the proof acts as
// is driven over the daemon's own worker stream and HTTP routes. The two issues, their pull
// requests, their slots and their claims are seeded through the store, as every daemon test seeds
// its fixture; what is driven is the change.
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
const conflictTestedHead = "h1"

// conflictNoTakeoverLive is one run of the proof: the booted daemon, its log and the baseline of
// each role topic (conflictLive), the issue it drives, the two roles the driver acts as over the
// worker stream, and the second issue the merger's steps drive on the same daemon.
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
	// merger is the second issue, in accepting, whose steps (conflict_merger_live_test.go) were the
	// proof TestAConflictPastTheReviewIsTheMergersLive.
	merger *conflictMergerLive
}

// TestAConflictKeepsThePhaseAndTakesNoTurnOverLive drives the ten steps of the proof against one
// booted daemon, in the order each step's state follows from the last: the tester working the
// assignment its phase handed it, the first conflicting read that waits for a second and sends
// nothing, the second read a minute on that tells the tester once and asks nobody to merge on a
// base that requires a current head, and the tester's completion at the head it tested moving the
// issue to reviewing with nothing asked. Then the merger's steps on the second issue, whose
// conflict began at step 2's push: the conflict in accepting that is recorded and asks no merge,
// the sign-off and retro that ask nothing until retro's completion asks the merger in merging, the
// merger's merge landing with no review asked of the reviewer, a red check on the new head told to
// the merger and not the implementer, GitHub's merge closing the issue with no move into
// implementing at any point, and the merger's prompt as its launch carries it.
func TestAConflictKeepsThePhaseAndTakesNoTurnOverLive(t *testing.T) {
	// Not parallel: a live proof of the whole daemon, whose steps hold wall-clock bounds (liveSettle's
	// quiet watch and each wait's own) that the parallel tests' load could make it miss.
	r := newConflictNoTakeoverLive(t)
	m := r.merger
	r.step("step1-the-tester-works-the-assignment-its-phase-handed-it", r.testerWorksItsAssignment)
	r.step("step2-the-first-conflicting-read-waits-for-a-second-and-sends-nothing", r.firstReadSendsNothing)
	r.step("step3-the-second-read-tells-the-tester-once-and-asks-nobody-to-merge", r.secondReadTellsTheTesterOnce)
	r.step("step4-the-tester-completes-at-the-head-it-tested-and-reviewing-asks-nothing", r.testerCompletesAtTheTestedHead)
	r.step("step5-a-conflict-in-accepting-is-recorded-and-asks-nobody", m.acceptingRecordsTheConflict)
	r.step("step6-sign-off-and-retro-ask-nothing-and-merging-asks-the-merger", m.mergingAsksTheMerger)
	r.step("step7-the-mergers-push-lands-and-asks-no-review", m.mergerMergeLands)
	r.step("step8-a-red-check-in-merging-reaches-the-merger-and-not-the-implementer", m.redCheckReachesTheMerger)
	r.step("step9-githubs-merge-closes-the-issue-which-never-entered-implementing", m.mergeClosesTheIssue)
	r.step("step10-the-mergers-prompt-as-its-launch-carries-it", m.mergerPromptAsLaunched)
}

// newConflictNoTakeoverLive boots the daemon over the package's test broker with the two issues
// already recorded (seed, and the merger's issue's own seed), and the implementer's claim of the
// first and the architect's of the second as launches a previous daemon began and never recorded,
// which this boot relaunches. That is how the proof reaches a live implementer session, serving
// run 1, without an operator's spawn. The merger's issue then takes the booted daemon (joinBoot).
func newConflictNoTakeoverLive(t *testing.T) *conflictNoTakeoverLive {
	t.Helper()
	r := &conflictNoTakeoverLive{conflictLive: conflictLive{liveIssueProof: newLiveIssueProof(t,
		conflictBase, "the issue whose head starts conflicting with its base")}}
	r.serveGitHub(&liveGitHub{sha: conflictTestedHead, also: conflictRulesFor(conflictBase, true)})
	r.merger = newConflictMergerBeside(&r.liveIssueProof)
	r.seed()
	r.merger.seed()
	r.bootLogged()
	r.merger.joinBoot(&r.conflictLive)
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
// with it, while the tester's turn runs, and the second issue's head too (the merger's
// conflictBegins, whose conflict step 5 reads back). The push onto the base asks the daemon to read
// every open pull request on that base (workflow's basePush, mergeStateOwed: the issue stands in
// testing), and this read of the issue's head is its first conflicting one: the daemon records it,
// queues its second read a minute on (record.ConflictConfirm), logs it and acts on nothing. No
// role of the issue is sent anything on its role topic, the architect's included, taken or
// refused, and neither the tester's connection nor the implementer's is sent anything at all; the
// issue stays in testing, the tester's claim stays working on the delivery it confirmed, and
// nothing is suspended.
func (r *conflictNoTakeoverLive) firstReadSendsNothing() {
	t := r.t
	if before := r.d.claim(r.test.token); before.State != string(supervise.StateWorking) {
		t.Fatalf("the tester is %s before the conflict, want working: the proof turns on a turn that is running", before.State)
	}
	r.merger.conflictBegins()
	r.published(r.key)
	r.heard, r.refused, r.suspends, r.readsBefore = r.heardOn(r.key), r.refusalsOn(r.key), len(r.rt.CallsOf("Suspend")), r.github.reads()
	r.github.conflicts(true)
	r.publishBasePush()
	r.note("drove a push onto %s while the tester's turn runs. GitHub answers %s, and %s of %s, conflicting with %s, which requires a current head",
		conflictBase, conflictTestedHead, mergerAcceptedHead, r.merger.key, conflictBase)
	first := r.awaitLogged(conflictFirstReadLine, r.key, testwait.Remaining(t))
	r.note("read back: the daemon logged %q for %s, head %v against base %v; the push asked GitHub for %d read(s) of #%d by then",
		first.Message, r.key, first.Attrs["head"], first.Attrs["base"], r.github.reads()-r.readsBefore, r.number)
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
func (r *conflictNoTakeoverLive) secondReadTellsTheTesterOnce() {
	t := r.t
	bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
	second := r.awaitLogged(conflictSecondReadLine, r.key, bound)
	first := r.loggedFor(conflictFirstReadLine, r.key)[0]
	r.note("read back: the second read ran %s after the first was logged: the daemon logged %q for %s, GitHub answering %v for head %v; GitHub answered %d read(s) of #%d since the push",
		second.at.Sub(first.at).Round(time.Second), second.Message, r.key, second.Attrs["mergeable"], second.Attrs["readHead"],
		r.github.reads()-r.readsBefore, r.number)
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
}

// Step 4. The tester completes at the head it tested, in the turn its step 1 assignment began,
// naming a handoff record of its own, while that head still conflicts with its base. The
// completion is taken and moves the issue to reviewing, which starts the reviewer. That move asks
// for no merge forward either, since a merge the daemon asks for would stop the reviewer's round:
// nothing is asked of the implementer, the reviewer is not held, and the architect takes no
// checks-red notice. Nobody is told of the conflict again: the tester's notice was the one of its
// head, and the reviewer's role topic, which no session holds, takes no publish and refuses none.
// The conflict stays on the record at the head, with no merge forward, for a later step that needs
// a head that merges; the ask a review may need is not driven here, and the merger's ask in merging
// is driven on the second issue in steps 5 to 10.
func (r *conflictNoTakeoverLive) testerCompletesAtTheTestedHead() {
	t := r.t
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	if status, failure := r.test.complete("tested it", conflictTestedHead, "pass", r.test.handoff("test")); status != http.StatusOK {
		t.Fatalf("the tester's completion at %s = %d %s %s, want 200: a conflict refuses no tester's verdict", conflictTestedHead, status, failure.Code, failure.Error)
	}
	r.test.endTurn()
	r.note("drove POST /legion/v1/handoff/complete for the tester at %s from its step 1 turn, naming its test record, then its agent_end: 200", conflictTestedHead)
	moved := r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
	r.note("read back: %s is in %s, status %s", r.key, moved.Phase, moved.Status)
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
