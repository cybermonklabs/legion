//go:build e2e

// The live proof's driver for the completion route's entry fence on a completion behind its phase
// entry: a completion of an entry the issue has moved past is taken when the commit it names is the
// head the daemon's record holds, because a verdict is a fact about a head and the phase was
// entered again at that same head (intake.BehindEntryClause), and is refused when it
// names any other commit or none, or when the move that entered the phase again moved the issue
// back. Such a move sends the work back at the head that is already there, so the two heads read
// alike and the heads alone would take a verdict over an entry that exists to have the work done
// again. The record says which move it was (record.RunEntry.MovedBack, written on the run the
// transition that raises the entry starts), and the fence reads it. A behind completion sent
// again from a role whose completion at that key was taken is neither taken nor refused that way:
// it is answered as a retry of the completion taken (HANDOFF_ALREADY_RECORDED, or
// HANDOFF_RETRY_CHANGED with another report), rather than tell the worker a task is owed to it
// that the daemon drops unsent, since the issue has left the phase that task was queued for.
//
// So every completion the proof drives is of the tester's first entry, reported from a turn that
// began before any later entry's task reached the tester, and each reading has its control beside
// it. Steps 3, 4 and 5 are the same behind completion behind the same forward entry, naming the
// head the tester tested, which the record has left, then no commit at all, then the head the
// record holds: only the commit differs, and only the last is taken. Steps 5 and 8 are the same
// completion at the same head, which never moves between them: only what raised the entry
// differs, a forward move for step 5 and the registered reviewer's real move back for step 8, and
// only step 5 is taken. Step 6 is what follows a taken one: step 5's completion moved the issue to
// reviewing and left the tester's claim serving the entry it was behind on, so the same completion
// sent again, and one with a corrected report, each meet the fence in a phase the tester no
// longer works. scripts/e2e/behind-entry-fence.sh builds this driver with `-tags e2e`
// and owns the nats-server and the PostgreSQL it runs against.
//
// The forward entry of step 2 is raised on the path the daemon has for it: the tester asks for the
// work back with its own backward move to implementing and ends its turn, and the implementer
// pushes a head of its own and completes, which hands testing out again. The tester's
// completions come from a turn of its own, begun while the implementer works and so before the
// new entry's task could reach it. Neither a CI red nor a conflict with the base serves here,
// since neither moves an
// issue: the daemon judges no check, so the proof publishes no settlement, and for a head that
// conflicts with its base the daemon makes no move at all: the issue keeps its phase, and no merge
// forward is asked during the tester's or the reviewer's round. The move back into testing is the
// reviewer's own request over POST /legion/v1/phase/backward, from reviewing, under a grant its
// registered session minted, because the engine takes a backward move from no role but the one
// running the issue's phase (workflow's Engine.backward, BACKWARD_REFUSED).
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// own whole-daemon harness (startDaemonLogging), so the proof exercises the real configuration, the
// real store and its migrations, the real HTTP API, the real claim supervision and its worker
// stream, the real openWorkflow, the real JetStream consumers and the real outbox lanes. Facts
// enter only as production's do: GitHub envelopes on the ENVOY_NOTIFICATIONS stream for the
// implementer's push and its synchronize; the daemon's own HTTP routes for each role's
// registration, readiness, grants, completions and backward moves; and the daemon's worker stream
// for each role's turns, which this driver speaks as `legion worker-shim` does (shimwire frames).
// Almost every assertion is a read of GET /legion/v1/state or of the operator's claim listing.
// What neither shows is what the proof reads from the daemon's own store: the tester's phases row,
// for the fence's own input, whether the entry the row stands on was raised by a move back, and
// for what a refusal must leave unwritten there, the verdict and the handoff commit of the
// completion it refused, or, once step 5's completion stands on that row, that completion
// unchanged; and in step 6 the tester's completions the daemon recorded as processed
// (processed_events), which a refusal before the fact adds none to.
//
// What the proof stands in for lies outside the rule. The broker is a native nats-server the
// script starts and names in LEGION_E2E_NATS_URL. GitHub is the harness's REST stand-in for the
// one pull request the proof drives (liveGitHub, in live_issue_proof_test.go), at the head the
// implementer last pushed. Dispatch is the board the package's whole-daemon live proofs share
// (liveDispatch, in live_proof_test.go), which takes the handoff record the daemon writes from
// each completion's report, and Envoy's listener is that harness's noticeListener. The two Apps'
// tokens are workflowTokenRecorder's placeholders. No agent runs: every claim is launched by the
// package's fake runtime, which says it provisions each workspace in the claim's own pod, as the
// Agent Sandbox runtime does, so the daemon clones nothing from GitHub, and each role the proof
// acts as is driven over the daemon's own worker stream and HTTP routes. The issue, its pull
// request, its slot and the implementer's claim are seeded through the store, as every daemon test
// seeds its fixture; what is driven is the change.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const behindFenceBase = "main"

const (
	behindFenceFirstHead  = "bf10000000000000000000000000000000000000"
	behindFenceSecondHead = "bf20000000000000000000000000000000000000"
)

const behindFenceTakenSummary = "tested it at " + behindFenceSecondHead

type behindEntryFenceLive struct {
	liveIssueProof
	imp, test, review *liveClaimant
	served, entry     int64
	delivery          string
	taken             string
}

// TestABehindCompletionIsDecidedByItsHeadAndTheMoveThatRaisedTheEntryLive drives the eight steps
// of the proof against one booted daemon, in the order each step's state follows from the last: the
// tester working its first entry, the tester's own move back and the implementer's push and
// completion that hand testing out again by a forward move, the behind completion refused at the
// head the record has left, refused naming no commit, and taken at the head the record holds, that
// completion sent again and one with a corrected report, each answered as of a phase the tester no
// longer works, the registered reviewer's own move back into testing, and the same completion at
// the same head refused because a move back raised the entry the phase now stands on.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share.
func TestABehindCompletionIsDecidedByItsHeadAndTheMoveThatRaisedTheEntryLive(t *testing.T) {
	r := newBehindEntryFenceLive(t)
	r.step("the tester works its entry", r.testerWorksItsEntry)
	r.step("testing is entered again by a forward move", r.testingIsEnteredAgain)
	r.step("stale head refused", r.staleHeadRefused)
	r.step("behind with no head", r.behindWithNoHead)
	r.step("behind at the head", r.behindAtTheHead)
	r.step("after a taken behind completion", r.afterATakenBehindCompletion)
	r.step("the reviewer moves the work back", r.reviewerMovesTheWorkBack)
	r.step("behind after a backward move", r.behindAfterABackwardMove)
}

func newBehindEntryFenceLive(t *testing.T) *behindEntryFenceLive {
	t.Helper()
	r := &behindEntryFenceLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/behind-entry-fence.sh",
		behindFenceBase, "the issue whose tester reports behind its entry")}
	r.serveGitHub(&liveGitHub{sha: behindFenceFirstHead})
	r.seed()
	r.boot(nil)
	return r
}

func (r *behindEntryFenceLive) seed() {
	r.t.Helper()
	r.seedImplementing(behindFenceFirstHead)
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, its implementer mid-launch serving run 1",
		r.key, r.number, behindFenceFirstHead, behindFenceBase)
}

func (c *liveSession) moveBack(to phase.Phase, reason string) (int, api.Failure) {
	t := c.p.t
	t.Helper()
	status, body := c.p.d.request(http.MethodPost, "/legion/v1/phase/backward",
		api.PhaseBackwardRequest{GrantID: c.grant(), To: to, Reason: reason}, false)
	if status == http.StatusOK {
		return status, api.Failure{}
	}
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil {
		t.Fatalf("decode the %s's refused backward move %s: %v", c.role, body, err)
	}
	return status, failure
}

func (r *behindEntryFenceLive) testerWorksItsEntry() {
	t := r.t
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.note("the implementer is registered and ready on the launch this boot made for the claim the fixture left mid-launch")
	r.imp.startTurn("")
	if status, failure := r.imp.complete("implemented it", behindFenceFirstHead, "", r.imp.report("implement")); status != http.StatusOK {
		t.Fatalf("the implementer's completion = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.imp.endTurn()
	r.note("drove POST /legion/v1/handoff/complete for the implementer at %s, then its agent_end: 200", behindFenceFirstHead)
	got := r.waitFor("the issue in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })

	r.test = r.claimant(claim.RoleTester, "ses_tester")
	prompt := r.test.takeTask("Phase: testing")
	working := r.d.claim(r.test.token)
	if !claimHeldIn(working, supervise.StateWorking, nil) || working.Pending == nil || working.Pending.ConfirmedAt == nil {
		t.Fatalf("the tester is %s (inTurn %t) holding %+v, want working on a confirmed delivery of its testing task", working.State, working.InTurn, working.Pending)
	}
	r.served, r.entry, r.delivery = got.PhaseEntry, got.PhaseEntry, working.Pending.ID
	r.note("read back: %s is in %s on entry %d at head %s, and the tester is %s on the delivery %s of that entry's task (%s)",
		r.key, got.Phase, r.entry, got.PullRequest.Head, working.State, r.delivery, firstLine(prompt.Message))
}

func (r *behindEntryFenceLive) testingIsEnteredAgain() {
	t := r.t
	const reason = "the tests show a fault in the code; back to implementing"
	if status, failure := r.test.moveBack(phase.Implementing, reason); status != http.StatusOK {
		t.Fatalf("the tester's backward move to implementing = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.note("drove POST /legion/v1/phase/backward for the tester, to implementing, from the turn it is in: 200")
	r.test.endTurn()
	r.note("the tester's turn on entry %d's task ended", r.served)
	fix := r.imp.takeTask("Phase: implementing")
	r.note("read back: the implementer was prompted its implementing task (%s)", firstLine(fix.Message))
	r.test.startTurn("")
	r.note("the tester began a turn of its own while the implementer works")
	r.push(behindFenceFirstHead, behindFenceSecondHead, "fix the fault the tests showed")
	r.note("drove the implementer's push of %s onto %s and GitHub's synchronize of #%d to it", behindFenceSecondHead, behindFenceFirstHead, r.number)
	if status, failure := r.imp.complete("fixed the fault the tests showed", behindFenceSecondHead, "", r.imp.report("implement")); status != http.StatusOK {
		t.Fatalf("the implementer's second completion = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.imp.endTurn()
	r.note("drove POST /legion/v1/handoff/complete for the implementer at %s, then its agent_end: 200", behindFenceSecondHead)

	got := r.waitFor("the tester's row on a second entry", func(got api.Issue) bool {
		return got.Phase == phase.Testing && got.PhaseEntry > r.entry
	})
	if got.PullRequest == nil || got.PullRequest.Head != behindFenceSecondHead {
		t.Fatalf("the record holds %+v for %s, want the pull request at %s, the head the implementer pushed", got.PullRequest, r.key, behindFenceSecondHead)
	}
	if run := roleEntryRun(t, r.st.Pool(), r.key, claim.RoleTester); run.Entry.Entry != got.PhaseEntry || run.Entry.MovedBack {
		t.Fatalf("the tester's run = entry %d, moved back %t; want entry %d raised by no move back: implementing moves forward into testing",
			run.Entry.Entry, run.Entry.MovedBack, got.PhaseEntry)
	}
	r.entry = got.PhaseEntry
	r.heldOn()
	r.note("read back: %s is in testing on entry %d, raised by no move back (step_starts.entry_moved_back false), with the record at head %s",
		r.key, r.entry, got.PullRequest.Head)
}

func (r *behindEntryFenceLive) staleHeadRefused() {
	r.refused(behindFenceFirstHead,
		"this completion is at commit "+behindFenceFirstHead+" while the pull request the record holds is at head "+behindFenceSecondHead)
}

func (r *behindEntryFenceLive) behindWithNoHead() {
	r.refused("", "this completion names no commit while the pull request the record holds is at head "+behindFenceSecondHead)
}

func (r *behindEntryFenceLive) behindAtTheHead() {
	t := r.t
	r.taken = r.test.report("test")
	if status, failure := r.test.complete(behindFenceTakenSummary, behindFenceSecondHead, "pass", r.taken); status != http.StatusOK {
		t.Fatalf("the behind completion at the head the record holds = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	moved := r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
	r.note("read back: the completion of entry %d at %s, the head the record holds, carrying its test report and reported while the row stands on entry %d, was taken 200: %s is in %s",
		r.served, behindFenceSecondHead, r.entry, r.key, moved.Phase)
	r.heldOn()
}

func (r *behindEntryFenceLive) afterATakenBehindCompletion() {
	t := r.t
	row, entry := rolePhaseRow(t, r.st.Pool(), r.key, claim.RoleTester), roleEntryRun(t, r.st.Pool(), r.key, claim.RoleTester).Entry.Entry
	if row.HandoffReport != r.taken || row.Verdict != "pass" || row.HandoffCommit != behindFenceSecondHead || row.Summary != behindFenceTakenSummary {
		t.Fatalf("the tester's phases row holds report %q, verdict %q at commit %q (%q), want step 5's completion: report %q, pass at %s (%q)",
			row.HandoffReport, row.Verdict, row.HandoffCommit, row.Summary, r.taken, behindFenceSecondHead, behindFenceTakenSummary)
	}
	r.note("read back: the tester's phases row holds step 5's completion, record %s carrying its report, %s at %s, while it stands on entry %d and the claim serves entry %d",
		row.HandoffRecord, row.Verdict, row.HandoffCommit, entry, r.served)
	r.answeredAfterTaken(row, entry, "step 5's completion sent again", behindFenceTakenSummary, r.taken,
		"HANDOFF_ALREADY_RECORDED", "already received; this call changed nothing")
	corrected := fmt.Sprintf(`{"schemaVersion": 1, "phase": "test", "issue": %q, "summary": "corrected by %s"}`, r.key, r.test.session)
	r.answeredAfterTaken(row, entry, "a completion with a corrected test report", behindFenceTakenSummary+", report corrected", corrected,
		"HANDOFF_RETRY_CHANGED", "with another report")
	r.heldOn()
}

func (r *behindEntryFenceLive) reviewerMovesTheWorkBack() {
	t := r.t
	r.test.endTurn()
	r.note("the tester's own turn ended")
	r.review = r.claimant(claim.RoleReviewer, "ses_reviewer")
	prompt := r.review.takeTask("Phase: reviewing")
	r.note("the reviewer is registered, ready and working the review task the tester's pass started it with (%s)", firstLine(prompt.Message))
	r.test.startTurn("")
	r.note("the tester began another turn of its own while the reviewer reviews")
	const reason = "the fix needs a test of its own; back to testing"
	if status, failure := r.review.moveBack(phase.Testing, reason); status != http.StatusOK {
		t.Fatalf("the reviewer's backward move to testing = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.note("drove POST /legion/v1/phase/backward for the reviewer, to testing: 200")

	got := r.waitFor("the issue back in testing on a third entry", func(got api.Issue) bool {
		return got.Phase == phase.Testing && got.PhaseEntry > r.entry
	})
	if got.PullRequest == nil || got.PullRequest.Head != behindFenceSecondHead {
		t.Fatalf("the record holds %+v for %s, want the pull request still at %s: nothing was pushed with the move back", got.PullRequest, r.key, behindFenceSecondHead)
	}
	run := roleEntryRun(t, r.st.Pool(), r.key, claim.RoleTester)
	if run.Entry.Entry != got.PhaseEntry || !run.Entry.MovedBack {
		t.Fatalf("the tester's run = entry %d, moved back %t; want entry %d raised by a move back: reviewing came back to testing",
			run.Entry.Entry, run.Entry.MovedBack, got.PhaseEntry)
	}
	r.entry = got.PhaseEntry
	r.heldOn()
	r.note("read back: %s is in testing on entry %d, raised by a move back (step_starts.entry_moved_back true), with the record still at head %s — the head the completion step 5 took was of",
		r.key, run.Entry.Entry, got.PullRequest.Head)
}

func (r *behindEntryFenceLive) behindAfterABackwardMove() {
	r.refused(behindFenceSecondHead,
		"this completion is at commit "+behindFenceSecondHead+" while the pull request the record holds is at head "+behindFenceSecondHead,
		"the move that handed the phase out again moved the issue back, which asks for this phase's work to be done again, so no verdict on either head answers for it")
}

func (r *behindEntryFenceLive) refused(commit string, says ...string) {
	t := r.t
	t.Helper()
	status, failure := r.test.complete("tested it", commit, "pass", r.test.report("test"))
	if status != http.StatusConflict || failure.Code != "HANDOFF_STALE_ENTRY" {
		t.Fatalf("the behind completion at commit %q = %d %s %s, want 409 HANDOFF_STALE_ENTRY", commit, status, failure.Code, failure.Error)
	}
	behind := fmt.Sprintf("handed the tester phase testing again: this completion is of entry %d, which is %d behind the entry %d the phase is on",
		r.served, r.entry-r.served, r.entry)
	for _, want := range append([]string{behind, "nothing was recorded"}, says...) {
		if !strings.Contains(failure.Error, want) {
			t.Fatalf("the refusal = %q, want it to say %q", failure.Error, want)
		}
	}
	r.note("read back: the behind completion at commit %q = 409 %s — %s", commit, failure.Code, failure.Error)
	after := r.issue(r.key)
	if after.Phase != phase.Testing || after.PhaseEntry != r.entry {
		t.Fatalf("%s is in %s on entry %d after the refused completion, want testing on entry %d: a refusal records nothing",
			r.key, after.Phase, after.PhaseEntry, r.entry)
	}
	row := rolePhaseRow(t, r.st.Pool(), r.key, claim.RoleTester)
	if row.Verdict != "" || row.HandoffCommit != "" {
		t.Fatalf("the tester's phases row holds verdict %q at commit %q after the refusal, want neither: the refusal is before the fact and records nothing",
			row.Verdict, row.HandoffCommit)
	}
	r.note("read back: %s is still in testing on entry %d, and the tester's phases row holds no verdict and no commit of this completion — nothing was recorded",
		r.key, after.PhaseEntry)
}

func (r *behindEntryFenceLive) answeredAfterTaken(taken record.PhaseRow, takenEntry int64, what, summary, report, code, words string) {
	t := r.t
	t.Helper()
	processed := r.testerCompletionsProcessed()
	status, failure := r.test.complete(summary, behindFenceSecondHead, "pass", report)
	if status != http.StatusConflict || failure.Code != code {
		t.Fatalf("%s = %d %s %s, want 409 %s: step 5's completion at that key was taken and moved %s to reviewing",
			what, status, failure.Code, failure.Error, code, r.key)
	}
	if !strings.Contains(failure.Error, words) {
		t.Fatalf("the answer = %q, want it to say %q, the words of %s", failure.Error, words, code)
	}
	if strings.Contains(failure.Error, "owed to this claim") {
		t.Fatalf("the answer = %q, want no task named as owed: the testing entry's task was dropped when the issue left testing", failure.Error)
	}
	r.note("read back: %s at %s = 409 %s — %s", what, behindFenceSecondHead, failure.Code, failure.Error)
	if after := r.issue(r.key); after.Phase != phase.Reviewing {
		t.Fatalf("%s is in %s after the answer, want reviewing: an answer before the fact moves nothing", r.key, after.Phase)
	}
	row, entry := rolePhaseRow(t, r.st.Pool(), r.key, claim.RoleTester), roleEntryRun(t, r.st.Pool(), r.key, claim.RoleTester).Entry.Entry
	if row.HandoffRecord != taken.HandoffRecord || row.HandoffVersion != taken.HandoffVersion || row.HandoffReport != taken.HandoffReport || row.HandoffCommit != taken.HandoffCommit ||
		row.Verdict != taken.Verdict || row.Summary != taken.Summary || !row.CompletedAt.Equal(taken.CompletedAt) || entry != takenEntry {
		t.Fatalf("the tester's phases row after the answer = record %s v%d, %q at %q (%q), completed %s, entry %d; want step 5's completion unchanged: record %s v%d, %q at %q (%q), completed %s, entry %d",
			row.HandoffRecord, row.HandoffVersion, row.Verdict, row.HandoffCommit, row.Summary, row.CompletedAt, entry,
			taken.HandoffRecord, taken.HandoffVersion, taken.Verdict, taken.HandoffCommit, taken.Summary, taken.CompletedAt, takenEntry)
	}
	if got := r.testerCompletionsProcessed(); got != processed {
		t.Fatalf("the daemon holds %d of the tester's completions processed after the answer, want the %d before it: an answer before the fact records nothing", got, processed)
	}
	r.note("read back: %s is still in reviewing, the tester's phases row still holds step 5's completion (record %s, %s at %s), and the daemon holds %d tester completions processed, as before it — nothing was recorded",
		r.key, row.HandoffRecord, row.Verdict, row.HandoffCommit, processed)
}

func (r *behindEntryFenceLive) testerCompletionsProcessed() int {
	r.t.Helper()
	var processed int
	if err := r.st.Pool().QueryRow(context.Background(),
		"select count(*) from processed_events where source = 'api' and event_id like $1", "handoff:"+r.key+":%:tester:%").Scan(&processed); err != nil {
		r.t.Fatalf("count the tester's completions of %s the daemon processed: %v", r.key, err)
	}
	return processed
}

func (r *behindEntryFenceLive) heldOn() {
	t := r.t
	t.Helper()
	held := r.d.claim(r.test.token)
	if !claimHeldIn(held, supervise.StateWorking, nil) || (held.Pending != nil && (held.Pending.ConfirmedAt != nil || held.Pending.DeliveredAt != nil)) {
		t.Fatalf("the tester is %s (inTurn %t) holding %+v, want it in a turn of its own with no later task delivered: its claim serves entry %d",
			held.State, held.InTurn, held.Pending, r.served)
	}
	waiting := "no task"
	if held.Pending != nil {
		waiting = "the task " + held.Pending.ID + ", undelivered,"
	}
	r.note("read back: the tester is %s in a turn of its own holding %s while its row stands on entry %d; the last task it took is %s, of entry %d",
		held.State, waiting, r.entry, r.delivery, r.served)
}
