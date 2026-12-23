//go:build e2e

// registration, readiness, grants, completions and backward moves; each task the daemon publishes
// to a role's Envoy topic, which the harness's listener hands the role's session; and the daemon's
// worker stream for each role's turns and its take of each task (the task's card), which this
// driver speaks as `legion worker-shim` does (shimwire frames).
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
	r.imp.startTurn()
	if status, failure := r.imp.complete("implemented it", behindFenceFirstHead, "", r.imp.report("implement")); status != http.StatusOK {
		t.Fatalf("the implementer's completion = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.imp.endTurn()
	r.note("drove POST /legion/v1/handoff/complete for the implementer at %s, then its agent_end: 200", behindFenceFirstHead)
	got := r.waitFor("the issue in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })

	r.test = r.claimant(claim.RoleTester, "ses_tester")
	task := r.test.takeTask("Phase: testing")
	working := r.d.claim(r.test.token)
	if working.State != string(supervise.StateWorking) || working.Pending == nil || working.Pending.ConfirmedAt == nil {
		t.Fatalf("the tester is %s holding %+v, want working on a confirmed delivery of its testing task", working.State, working.Pending)
	}
	r.served, r.entry, r.delivery = got.PhaseEntry, got.PhaseEntry, working.Pending.ID
	r.note("read back: %s is in %s on entry %d at head %s, and the tester is %s on the delivery %s of that entry's task (%s)",
		r.key, got.Phase, r.entry, got.PullRequest.Head, working.State, r.delivery, firstLine(task.Message))
}

// turn it is in, and ends that turn. The implementer takes the task and the tester opens its
// own turn. The listener refuses later tester publications so its claim still serves the entry
// before the implementer's push and completion raise the next one.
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
	r.note("read back: the implementer took its implementing task (%s)", firstLine(fix.Message))
	r.test.startTurn()
	r.note("the tester began a turn of its own while the implementer works")
	r.notices.blockTaskStores(true, r.test.token)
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
	task := r.review.takeTask("Phase: reviewing")
	r.note("the reviewer is registered, ready and working the review task the tester's pass started it with (%s)", firstLine(task.Message))
	r.test.startTurn()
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
	if held.State != string(supervise.StateWorking) || (held.Pending != nil && (held.Pending.ConfirmedAt != nil || held.Pending.DeliveredAt != nil)) {
		t.Fatalf("the tester is %s holding %+v, want it in a turn of its own with no later task delivered: its claim serves entry %d",
			held.State, held.Pending, r.served)
	}
	waiting := "no task"
	if held.Pending != nil {
		waiting = "the task " + held.Pending.ID + ", undelivered,"
	}
	r.note("read back: the tester is %s in a turn of its own holding %s while its row stands on entry %d; the last task it took is %s, of entry %d",
		held.State, waiting, r.entry, r.delivery, r.served)
}
