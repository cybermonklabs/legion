//go:build e2e

// The live proof's driver for who gets a conflict once the work is past its review
// (cybermonklabs/legion#4979): a pull request that conflicts with its base after the review is the
// merger's to resolve, and nobody hands the issue back to the implementer for it. The issue stands
// in accepting on a head GitHub then answers CONFLICTING: the daemon reads it twice a minute apart,
// records the confirmed conflict and tells the architect but asks for no merge. The architect's
// sign-off moves the issue to retro, which asks nothing either. Retro's
// completion moves it to merging: the merger is started, and asked on its own Envoy role topic to
// merge the base forward and resolve the conflict itself (record.MergeForwardMessage, Role merger,
// Step ask); the implementer's topic takes no such message, and the architect is told once, in a
// checks-red notice naming merging and the merger. The merger's push of its merge lands, as a
// synchronize to a new head made by the implement App, which the merger merges as: the merger is
// told the merge landed, with the landed message the daemon composes for it, and the reviewer is
// asked nothing. A required check that settles red on the new head
// is told to the merger and the architect, and not to the implementer. GitHub's merge of the pull
// request moves the issue to verifying, and the first read of its checks after it closes the
// issue: the project runs no production check and the issue has no check to wait for. Throughout,
// the issue never enters implementing: every move the daemon logs for it goes from accepting to
// retro to merging to verifying to done, no read of GET /legion/v1/state shows implementing, and
// the daemon writes no in_progress status to Dispatch.
// scripts/e2e/conflict-merger.sh builds this driver with
// `-tags e2e`, owns the nats-server it runs against, and takes the PostgreSQL from
// LEGION_TEST_PG_DSN, which it starts none of.
//
// The daemon is the whole daemon: run, the function `legion start` calls, booted as this package's
// other whole-daemon proofs boot it (startDaemonLogging, through conflictLive's bootLogged), so the
// proof exercises the real configuration, the real store and its migrations, the real HTTP API,
// the real claim supervision and its worker stream, the real openWorkflow, the real JetStream
// consumers, the real merge-state reads and the real outbox lanes — the lane that runs the second
// read (record.ConflictConfirm), the one that publishes the merge forward's messages
// (record.MergeForwardMessage) and the one that publishes a CI settlement's role messages
// (record.RoleMessage) among them — and the real prompt bundle, composed at boot, which the
// merger's launch carries. Facts enter only as production's do: GitHub envelopes on the
// ENVOY_NOTIFICATIONS stream for the push onto the base, the merger's push and its synchronize,
// CI's settlement and the merge; the daemon's own HTTP routes for each role's registration,
// readiness, grants, the architect's sign-off and the implementer's completion of retro; and the
// daemon's worker stream for each role's turns, which this driver speaks as `legion worker-shim`
// does (shimwire frames). Every assertion is a read of GET /legion/v1/state, of the operator's
// claim listing, of what the daemon published to the Envoy listener stand-in, of what it sent — or
// did not send — to a role's own connection, of the launch the fake runtime recorded, of the
// writes it made to the Dispatch stand-in, or of the lines the daemon logged for its decisions
// (recordingLog). The store is read only for what no route shows: the pull request's record of the
// conflict and of the merge forward.
//
// What the proof stands in for lies outside the change. The broker is a native nats-server the
// script starts and names in LEGION_E2E_NATS_URL. GitHub is the harness's REST stand-in for the
// issue's pull request (liveGitHub, in live_issue_proof_test.go), which answers the head
// conflicting from the moment the driver says so, with the base's rules (conflictRulesFor), behind
// a front that answers the one read of those rules step 2 asks it to 404 (rulesRefusal). The
// minute between the two reads is the daemon's own (workflow's conflictConfirmWait); no seam a
// test may set shortens it, so step 1 waits it out. Dispatch is the board the package's
// whole-daemon live proofs share (liveDispatch), which keeps every status the daemon writes, and
// Envoy's listener is that harness's noticeListener, which names the session a role registered as
// the holder it stored a message for and refuses a publish to a role no session holds, as the real
// listener does (conflictLive's bootLogged). The two Apps' tokens are workflowTokenRecorder's
// placeholders. No agent runs: every claim is launched by the package's fake runtime, which says it
// provisions each workspace in the claim's own pod, so the daemon clones nothing, and each role the
// proof acts as is driven over the daemon's own worker stream and HTTP routes. The issue, its pull
// request, its slot, its architect's claim and its reviewer's are seeded through the store, as
// every daemon test seeds its fixture; what is driven is the change.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The heads the proof drives: the head the review approved and the architect accepts, which the
// push onto the base leaves conflicting, and the head the merger's merge of the base pushes.
const (
	mergerAcceptedHead = "head-accepted"
	mergerMergeHead    = "head-merged"
)

// conflictMergerLive is one run of the proof: the booted daemon, its log and the baseline of each
// role topic (conflictLive), the three roles the driver acts as over the worker stream - the
// architect, the implementer and the merger - the watch of the issue's phase over the whole run,
// and the front of GitHub's stand-in that answers one read of the base's rules 404 (rulesRefusal),
// which only conflict-merger.sh's run asks for.
type conflictMergerLive struct {
	conflictLive
	arch, imp, merger *liveClaimant
	watch             *phaseWatch
	rules             *rulesRefusal
}

// TestAConflictPastTheReviewIsTheMergersLive drives a confirmed conflict in accepting through
// sign-off, retro and merge. The merger alone handles the conflict. A red check reaches it and
// the architect. GitHub's merge moves the issue to verifying, and the read of its checks after the
// merge closes it, without returning it to implementing.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its steps watch liveSettle's 3 s for what must not happen.
func TestAConflictPastTheReviewIsTheMergersLive(t *testing.T) {
	r := newConflictMergerLive(t)
	r.step("step1-a-conflict-in-accepting-is-recorded-and-asks-nobody", r.acceptingRecordsTheConflict)
	r.step("step2-sign-off-and-retro-ask-nothing-and-merging-asks-the-merger", r.mergingAsksTheMerger)
	r.step("step3-the-mergers-push-lands-and-asks-no-review", r.mergerMergeLands)
	r.step("step4-a-red-check-in-merging-reaches-the-merger-and-not-the-implementer", r.redCheckReachesTheMerger)
	r.step("step5-githubs-merge-moves-the-issue-to-verifying-and-its-checks-close-it-which-never-entered-implementing", r.mergeThenTheChecksCloseTheIssue)
}

// newConflictMergerLive boots the daemon over the script's broker with the issue already recorded
// in accepting (seed), and its architect's claim as a launch a previous daemon began and never
// recorded, which this boot relaunches, then starts the watch of the issue's phase. The daemon
// reaches GitHub's stand-in through the front that can refuse one read of the base's rules
// (refuseRulesOnce).
func newConflictMergerLive(t *testing.T) *conflictMergerLive {
	t.Helper()
	r := &conflictMergerLive{conflictLive: conflictLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/conflict-merger.sh",
		conflictBase, "the accepted issue whose head starts conflicting with its base")}}
	github := &liveGitHub{sha: mergerAcceptedHead, also: conflictRulesFor(conflictBase, false)}
	r.serveGitHub(github)
	r.rules = refuseRulesOnce(t, github)
	r.seed()
	r.bootLogged()
	r.watch = watchPhase(t, r.d, r.key)
	return r
}

// seed records the issue as the daemon holds it once its review approved its head and before its
// architect signed off: a root handed to Legion, in accepting, holding its tree's admission slot,
// its lifecycle open under the workflow, on an open pull request at the accepted head onto a base
// that requires ci, where ci passed (the record's CheckRuns, stamped with that head) and GitHub
// last answered the head mergeable and clean. Its architect's claim is a launch a previous daemon
// began and never recorded, which the boot relaunches. Its reviewer's claim, launched in reviewing,
// whose review approved the head, stands as the release of its idle pod leaves it
// (supervise.SuspendedByReleased) at launch 1, its session ses_reviewer kept, as production holds
// it once the issue has passed its review: the boot's resume by rule resumes no such claim, and a
// landed merge forward asks it for nothing, so nothing wakes it (step 5 reads that no
// merge-forward message named it). Every other role is started by the
// daemon itself when the issue reaches the phase that needs it: the implementer by retro and the
// merger by merging. The seed supplies prompt overrides for the architect, implementer and reviewer.
func (r *conflictMergerLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	r.board.show(r.key, "needs_review")
	r.write("the issue in accepting, its pull request and its slot", func(tx pgx.Tx) error {
		if err := r.records.PutIssue(ctx, tx, record.Issue{
			Key: r.key, Repo: liveRepo, DefaultBranch: conflictBase, GitHubRepo: liveRepo, Tree: r.key, Project: r.cfg.Project,
			Title: r.title, Phase: phase.Accepting, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
			Rank: "U", LastDispatchSeq: 1, HandedOver: true,
		}); err != nil {
			return err
		}
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: r.key, Repo: liveRepo, Number: r.number, Branch: claim.IssueBranch(r.key),
			HeadSHA: mergerAcceptedHead, Base: conflictBase, Failing: []string{}, CheckedHead: mergerAcceptedHead, Generation: 1,
			CheckRuns:    []record.AttemptRun{{Name: conflictRequiredCheck, ID: 1, Head: mergerAcceptedHead, Conclusion: record.RunSucceeded}},
			Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		}); err != nil {
			return err
		}
		return r.admit(ctx, tx, r.key)
	})
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, r.key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", r.key, err)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: r.token(claim.RoleArchitect), Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	r.admitReleased(r.token(claim.RoleReviewer), r.key, claim.RoleReviewer, "ses_reviewer")
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleReviewer} {
		writePrompt(t, r.cfg, r.token(role))
	}
	r.note("seeded: %s in accepting on pull request #%d at %s, base %s requiring [%s], %s passed there; its architect mid-launch, and its reviewer's claim released at launch 1 with session ses_reviewer kept",
		r.key, r.number, mergerAcceptedHead, conflictBase, conflictRequiredCheck, conflictRequiredCheck)
}

// Step 1. Another pull request lands on the base and GitHub answers the accepted head conflicting
// with it. The push onto the base asks the daemon to read open pull requests of active issues
// on that base. This read is its first
// conflicting one: the daemon queues its second read a minute on. The second read confirms the
// conflict, and the daemon records it (record.PullRequest.ConflictingHead) and asks nobody
// (classify.ConflictNeedsMerge answers none in accepting), logging a confirmed conflict that needs
// no merge yet. The architect gets one informational message, not a checks-red notice.
// Its connection receives nothing. The record holds no merge forward and stays in accepting.
// The confirming read evaluates the conflict rule once, and the daemon writes one line for it: at
// the merge-state read in accepting, naming the read as its own line names it, the base's rules
// that require ci and no current head, the checked head and the check run as seeded, ci green,
// the head held conflicting, and no reason to merge.
func (r *conflictMergerLive) acceptingRecordsTheConflict() {
	t := r.t
	r.arch = r.claimant(claim.RoleArchitect, "ses_architect")
	r.note("the architect is registered and ready on the launch this boot made for the claim the fixture left mid-launch")
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	r.github.conflicts(true)
	r.publishBasePush()
	r.note("drove a push onto %s, after which GitHub answers %s CONFLICTING", conflictBase, mergerAcceptedHead)
	first := r.awaitLogged(conflictFirstReadLine, r.key, testwait.Bounded(t, time.Minute, time.Second))
	r.note("read back: the daemon logged %q for %s, head %v against base %v", first.Message, r.key, first.Attrs["head"], first.Attrs["base"])
	bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
	second := r.awaitLogged(conflictSecondReadLine, r.key, bound)
	r.note("read back: the second read ran %s after the first was logged: GitHub answered %v for head %v",
		second.at.Sub(first.at).Round(time.Second), second.Attrs["mergeable"], second.Attrs["readHead"])
	recorded := r.awaitLogged(conflictNoMergeLine, r.key, bound)
	if recorded.Attrs["phase"] != string(phase.Accepting) || recorded.Attrs["head"] != mergerAcceptedHead {
		t.Fatalf("the daemon logged %q for %s with %v, want the confirmed conflict of %s in accepting", recorded.Message, r.key, recorded.Attrs, mergerAcceptedHead)
	}
	r.note("read back: the daemon logged %q for %s: head %v, phase %v, required %v, green %v",
		recorded.Message, r.key, recorded.Attrs["head"], recorded.Attrs["phase"], recorded.Attrs["required"], recorded.Attrs["green"])
	if asked := r.loggedFor(conflictAskedLine, r.key); len(asked) != 0 {
		t.Fatalf("the daemon logged %q for %s in accepting with %v, want no merge forward asked before merging", asked[0].Message, r.key, asked[0].Attrs)
	}
	told := r.awaitHeard(claim.RoleArchitect, 1, bound)
	want := record.ConflictNotice(&record.PullRequest{Repo: liveRepo, Number: r.number, HeadSHA: mergerAcceptedHead, Base: conflictBase})
	if len(told) != 1 || told[0].Message != want {
		t.Fatalf("the architect received %+v, want only %q", told, want)
	}

	r.arch.silent(liveSettle)
	r.note("read back over %s: the daemon sent the architect's connection nothing at all", liveSettle)
	r.published(r.key)
	r.heard[claim.RoleArchitect]++
	if heard := r.heardOn(r.key); !maps.Equal(heard, r.heard) {
		t.Fatalf("the role topics of %s took %v messages, want %v after the architect's conflict message", r.key, heard, r.heard)
	}
	if refused := r.refusalsOn(r.key); !maps.Equal(refused, r.refused) {
		t.Fatalf("the role topics of %s refused %v publishes after the conflict, want %v as before", r.key, refused, r.refused)
	}
	r.note("read back: the architect alone received an informational conflict message, and no merge was requested")
	pr := r.pullRequestOf(r.key)
	if pr.ConflictingHead != mergerAcceptedHead || pr.MergeForward != nil {
		t.Fatalf("the record of #%d holds conflicting head %q and merge forward %+v, want the conflict of %s recorded and no merge forward",
			r.number, pr.ConflictingHead, pr.MergeForward, mergerAcceptedHead)
	}
	r.note("read back: the record holds %s conflicting with %s and no merge forward", pr.ConflictingHead, pr.Base)
	if got := r.issue(r.key); got.Phase != phase.Accepting {
		t.Fatalf("%s is in %s after the confirmed conflict, want accepting: a conflict moves no issue", r.key, got.Phase)
	}
	r.note("read back: %s is still in accepting", r.key)
	evaluations, _ := r.oneRuleLinePerEvaluation(0)
	if len(evaluations) != 1 {
		t.Fatalf("the daemon wrote %d conflict rule lines for %s by the confirming read, want one: the confirming read's", len(evaluations), r.key)
	}
	at, _ := r.settledRecord()
	seeded := []record.AttemptRun{{Name: conflictRequiredCheck, ID: 1, Head: mergerAcceptedHead, Conclusion: record.RunSucceeded}}
	if at.pr.CheckedHead != mergerAcceptedHead || !slices.Equal(at.pr.CheckRuns, seeded) {
		t.Fatalf("the record of #%d holds the check runs %+v of %q, want the seed's %+v of %s", r.number, at.pr.CheckRuns, at.pr.CheckedHead, seeded, mergerAcceptedHead)
	}
	r.wantReadRule("the conflict rule at the confirming read in accepting", evaluations[0], at,
		readRuleWant{green: []string{conflictRequiredCheck}, why: "none"})
}

// Step 2. The architect, in a turn of its own, signs off the issue through its own route, which
// moves it to retro and starts the implementer there. Still nothing is asked: the daemon logs no
// merge forward, the record holds none, the architect takes no checks-red notice and the
// implementer's role topic takes nothing. The implementer takes its retro task, and before it
// completes it the stand-in names session ses_merger as the holder of the merger's role, though
// the merger has no claim yet: R2's case (dispatch://INFRA-5792), a session holding a role at the
// listener before the role's claim has a launch. The implementer completes retro at the accepted
// head, rating the plan, which moves the issue to merging. That move asks the merger, whose merge
// it is: the daemon logs the merge forward asked in merging for the merge being next
// (record.ConflictMergeNext) and starts the merger, which registers its session; the ask waits for
// that registration (the daemon's deliverHeld), not for the holder the stand-in already names, and
// is then published to the merger's own role topic, once, which says the merge and its conflict
// are the merger's to resolve. The implementer's topic takes nothing, and the architect is told
// once, in a checks-red notice naming merging and the merger; no role topic refuses a publish. The
// merger takes its merging task. Nothing repeats.
// The moves into retro and into merging each write the conflict state at their entry, with the
// implementer's and the merger's entry the move raised: the conflict as the record held it, and
// no merge forward, since the one the merger is asked is written after the write that moved the
// issue. The move into merging evaluates the conflict rule, and the daemon writes its line at the
// phase entry: the record's head and base, its checks as seeded, the head held conflicting, no
// read, rules, green contexts or reviewer, and the reason to merge the ask names.
// The retro's completion is a recorded handoff, which owes a read of the issue's pull request
// (readHandedOff): that read finds the accepted head still conflicting, now in merging, and
// evaluates the rule again. Before the completion the stand-in is set to answer the next read of
// the base's rules 404 (rulesRefusal), which is that read's, so the daemon reads the rules unread
// there. In merging the rule answers merge-next before it reads any rule
// (classify.ConflictNeedsMerge), and the ask stands from the move, so the read asks and tells
// nothing more than with the rules read. Its line names the rules as their unread reason alone,
// the reason the daemon's line of that read of the rules names (wantReadsInMerging).
func (r *conflictMergerLive) mergingAsksTheMerger() {
	t := r.t
	r.arch.startTurn("")
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": r.arch.grant(), "issue": r.key}, false)
	if status != http.StatusOK {
		t.Fatalf("the architect's sign-off of %s = %d %s, want 200", r.key, status, body)
	}
	r.arch.endTurn()
	r.note("drove POST /legion/v1/signoff for %s from the architect's own turn, then its agent_end: 200", r.key)
	retro := r.waitFor("the issue in retro", func(got api.Issue) bool { return got.Phase == phase.Retro })
	r.note("read back: %s is in %s, status %s", r.key, retro.Phase, retro.Status)
	inRetro := r.wantMoveEntry(phase.Accepting, phase.Retro, claim.RoleImplementer)
	if inRetro.pr.ConflictingHead != mergerAcceptedHead || inRetro.pr.MergeForward != nil {
		t.Fatalf("the record of #%d holds conflicting head %q and merge forward %+v in retro, want %s conflicting and no merge forward",
			r.number, inRetro.pr.ConflictingHead, inRetro.pr.MergeForward, mergerAcceptedHead)
	}

	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	prompt := r.imp.takeTask("Phase: retro")
	r.note("read back: the implementer was launched, registered and prompted its retro task (%s)", firstLine(prompt.Message))
	r.published(r.key)
	if asked := r.loggedFor(conflictAskedLine, r.key); len(asked) != 0 {
		t.Fatalf("the daemon logged %q for %s with %v, want no merge forward asked in retro", asked[0].Message, r.key, asked[0].Attrs)
	}
	if pr := r.pullRequestOf(r.key); pr.MergeForward != nil {
		t.Fatalf("the record of #%d holds merge forward %+v in retro, want none: the conflict waits for merging", r.number, pr.MergeForward)
	}
	if notices := r.architectNoticesSince(); len(notices) != 0 {
		t.Fatalf("the architect was told %+v by retro, want nothing: nothing is asked before merging", notices)
	}
	if heard := r.heardOn(r.key); heard[claim.RoleImplementer] != r.heard[claim.RoleImplementer] {
		t.Fatalf("the implementer's role topic took %d messages by retro, want none", heard[claim.RoleImplementer]-r.heard[claim.RoleImplementer])
	}
	if refused := r.refusalsOn(r.key); refused[claim.RoleImplementer] != r.refused[claim.RoleImplementer] {
		t.Fatalf("the listener refused %d publishes on the implementer's role topic by retro, want none", refused[claim.RoleImplementer]-r.refused[claim.RoleImplementer])
	}
	r.note("read back: in retro the daemon asked no merge forward, the record holds none, the architect took no notice and the implementer's role topic took nothing and refused nothing")

	// A publish of the ask before the merger's first launch registers would be stored for this
	// session and credited to no launch, and the ready of launch 1 would ask the merger again.
	r.notices.holds(string(r.token(claim.RoleMerger)), "ses_merger")
	r.note("staged: session ses_merger holds the merger's role on the Envoy stand-in, while the merger has no claim")
	handedOff := r.mark()
	r.rules.refuseNext()
	r.note("staged: GitHub's stand-in answers the next read of %s's rules 404, GitHub's answer for a branch it does not know", conflictBase)

	rating, reason := 4, "The plan fit the work."
	status, failure := r.imp.completeWith(api.HandoffCompleteRequest{Summary: "retro written", Commit: mergerAcceptedHead,
		PlanRating: &rating, PlanReason: &reason})
	if status != http.StatusOK {
		t.Fatalf("the implementer's completion of retro = %d %s %s, want 200", status, failure.Code, failure.Error)
	}
	r.imp.endTurn()
	r.note("drove POST /legion/v1/handoff/complete for the implementer's retro at %s, rating the plan %d, then its agent_end: 200", mergerAcceptedHead, rating)
	merging := r.waitFor("the issue in merging", func(got api.Issue) bool { return got.Phase == phase.Merging })
	r.note("read back: %s is in %s, status %s", r.key, merging.Phase, merging.Status)

	bound := testwait.Bounded(t, time.Minute, time.Second)
	asked := r.awaitLogged(conflictAskedLine, r.key, bound)
	if asked.Attrs["phase"] != string(phase.Merging) || asked.Attrs["why"] != string(record.ConflictMergeNext) || asked.Attrs["head"] != mergerAcceptedHead {
		t.Fatalf("the daemon logged %q for %s with %v, want the merge forward of %s asked in merging for %s",
			asked.Message, r.key, asked.Attrs, mergerAcceptedHead, record.ConflictMergeNext)
	}
	r.note("read back: the daemon logged %q for %s: head %v, phase %v, why %v", asked.Message, r.key, asked.Attrs["head"], asked.Attrs["phase"], asked.Attrs["why"])
	r.readsSince(handedOff, 1, "the read of "+r.key+"'s merge state the retro's handoff owes")
	inMerging, _ := r.settledRecord()
	if m := inMerging.pr.MergeForward; m == nil || m.Asked() != claim.RoleMerger || m.Phase != phase.Merging || m.Head != mergerAcceptedHead {
		t.Fatalf("the record of #%d holds merge forward %+v in merging, want the merger's ask of %s", r.number, inMerging.pr.MergeForward, mergerAcceptedHead)
	}
	// The move's write named the record before the ask its own entry made after the write.
	atMove := inMerging
	atMove.pr.MergeForward = inRetro.pr.MergeForward
	move := r.wantPhaseEntry(phase.Retro, phase.Merging, claim.RoleMerger, atMove)
	evaluations, atEntry := r.oneRuleLinePerEvaluation(1)
	r.wantEntryRule("the conflict rule at the move into merging", atEntry[0], move, atMove, fmt.Sprint(asked.Attrs["why"]))
	r.wantReadsInMerging(evaluations, move, inMerging)
	launch := r.awaitLaunch(r.token(claim.RoleMerger))
	r.note("read back: the merger was launched, generation %d", launch.Generation)
	// The ask waits for the merger's launch to register its session (the daemon's deliverHeld),
	// whatever holder the listener names, so the merger registers before the ask is read.
	r.merger = r.claimant(claim.RoleMerger, "ses_merger")
	r.note("read back: the merger registered its session ses_merger and reported it ready")
	ask := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: mergerAcceptedHead,
		Base: conflictBase, Phase: phase.Merging, PullRequest: r.number, Why: record.ConflictMergeNext}
	told := r.awaitHeard(claim.RoleMerger, 1, bound)
	if told[0].Message != ask.Message(r.key, record.PullRequest{Repo: liveRepo}) || !strings.Contains(told[0].Message, "The merge and its conflict are yours to resolve") {
		t.Fatalf("the merger was told %q, want the merge forward's ask to the merger %q", told[0].Message, ask.Message(r.key, record.PullRequest{Repo: liveRepo}))
	}
	r.note("read back: one message on the merger's role topic — %s", told[0].Message)
	checksRed := func() ([]record.Notice, []record.Notice) {
		var red, other []record.Notice
		for _, notice := range r.architectNoticesSince() {
			if notice.Kind == "checks-red" {
				red = append(red, notice)
			} else {
				other = append(other, notice)
			}
		}
		return red, other
	}
	var red, other []record.Notice
	testwait.WithinPolling(t, bound, testwait.Poll, "the architect's checks-red notice of the merge forward", func() bool {
		red, other = checksRed()
		return len(red) > 0
	})
	if len(red) != 1 || red[0].Phase != phase.Merging || !strings.Contains(red[0].Reason, "the merger is asked to merge "+conflictBase+" forward") {
		t.Fatalf("the architect was told the checks-red notices %+v on the move into merging, want one naming merging and the merger", red)
	}
	r.note("read back: one checks-red notice on the architect's role topic, naming %s — %s", red[0].Phase, red[0].Reason)

	task := r.merger.takeTask("Phase: merging")
	r.note("read back: the merger took its merging task — %s", task.Message)
	r.published(r.key)
	time.Sleep(liveSettle)
	red, other = checksRed()
	if len(red) != 1 {
		t.Fatalf("the architect was told the checks-red notices %+v by merging, want one: nothing repeats", red)
	}
	for _, notice := range other {
		r.note("read back: the architect's role topic also took a %s notice of the %s's %s", notice.Kind, notice.Role, notice.Phase)
	}
	want := maps.Clone(r.heard)
	want[claim.RoleMerger]++
	want[claim.RoleArchitect] += 1 + len(other)
	if heard := r.heardOn(r.key); !maps.Equal(heard, want) {
		t.Fatalf("the role topics of %s took %v messages by merging, want %v: the merger's ask once, the architect's notices, and nothing to the implementer", r.key, heard, want)
	}
	if refused := r.refusalsOn(r.key); !maps.Equal(refused, r.refused) {
		t.Fatalf("the role topics of %s refused %v publishes by merging, want %v as at the baseline: the daemon sent nothing to a role nobody holds", r.key, refused, r.refused)
	}
	r.note("read back over %s: nothing more reached any role topic of %s, and none refused a publish; the merger's took the ask once and the implementer's took nothing", liveSettle, r.key)
	r.noMergeForwardTo(claim.RoleImplementer)
}

// wantReadsInMerging holds the line of each evaluation at a read of evaluations, every one the run
// has made, that no step has held yet. Each must be a read after move, the move into merging, whose
// transaction recorded the merger's ask (the entry's evaluation); at, the record read back after
// those reads, holds that ask as each of them read it, since a read in merging asks nothing twice
// for one head. Its line names the rules the stand-in serves, but for the read whose rules the
// stand-in refused (rulesRefusal, refusedRulesRead), whose line names their unread reason alone, as
// the daemon's line of that read of the rules names it; the check run the seed recorded green; the
// merger's ask; no reviewer; and merge-next, the answer for an issue that stands in merging,
// whatever the rules (classify.ConflictNeedsMerge). The read whose rules the stand-in refused must
// be one of them.
func (r *conflictMergerLive) wantReadsInMerging(evaluations []readRule, move decisionLine, at issueAt) {
	t := r.t
	t.Helper()
	if refusals := r.rules.refusals(); refusals != 1 {
		t.Fatalf("GitHub's stand-in answered %d reads of %s's rules 404, want the one it was set to", refusals, conflictBase)
	}
	rules, refused := r.refusedRulesRead()
	held, unread := 0, false
	for _, eval := range evaluations {
		if r.rulesHeld[eval.rule.at] {
			continue
		}
		if eval.read.at < move.at {
			t.Fatalf("the read %s evaluated the conflict rule between the confirming read and the move into merging %s, and the run drives no read there",
				eval.read.shown(), move.shown())
		}
		what := "the conflict rule at a read in merging"
		want := readRuleWant{green: []string{conflictRequiredCheck}, mergeForward: at.pr.MergeForward, why: string(record.ConflictMergeNext)}
		if eval.read.at == refused.at {
			what = "the conflict rule at the read in merging whose read of the base's rules GitHub's stand-in answered 404"
			want.unread, unread = rules.text(t, "unread"), true
		}
		r.wantReadRule(what, eval, at, want)
		held++
	}
	if !unread {
		t.Fatalf("the read %s, whose read of %s's rules the stand-in answered 404, evaluated no conflict rule, want the read in merging the retro's handoff owes",
			refused.shown(), conflictBase)
	}
	r.note("read back: %d read(s) in merging evaluated the conflict rule, one of them on the rules GitHub's stand-in refused", held)
}

// Step 3. The merger pushes its merge of the base, a new head, and GitHub's synchronize arrives,
// sent by the implement App the merger pushes as: the merge forward landed (workflow's
// mergeForwardLanded). The merger, the worker of merging, is told so on its role topic with the
// landed message the daemon composes for it (record.MergeForwardMessage), which names both heads.
// The record holds the
// merge forward asked of the merger, landed at the new head. The merger's connection is sent
// nothing, and the issue stays in merging.
func (r *conflictMergerLive) mergerMergeLands() {
	t := r.t
	r.github.conflicts(false)
	r.pushAs(mergerAcceptedHead, mergerMergeHead, "Merge branch '"+conflictBase+"' into "+claim.IssueBranch(r.key), implementerLogin)
	r.note("drove the merger's push of %s, its merge of %s into %s, as %s, and GitHub's synchronize of #%d to it from %s, GitHub answering it mergeable",
		mergerMergeHead, conflictBase, mergerAcceptedHead, implementerLogin, r.number, mergerAcceptedHead)
	bound := testwait.Bounded(t, time.Minute, time.Second)
	landed := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardLanded, Head: mergerAcceptedHead,
		Landed: mergerMergeHead, Base: conflictBase, Phase: phase.Merging, PullRequest: r.number, Why: record.ConflictMergeNext}
	told := r.awaitHeard(claim.RoleMerger, 2, bound)
	if told[1].Message != landed.Message(r.key, record.PullRequest{Repo: liveRepo}) {
		t.Fatalf("the merger was told %q, want the landing %q", told[1].Message, landed.Message(r.key, record.PullRequest{Repo: liveRepo}))
	}
	r.note("read back: the merger's role topic took the landing — %s", told[1].Message)
	logged := r.awaitLogged("workflow: the merge forward landed", r.key, bound)
	r.note("read back: the daemon logged %q for %s: head %v, landed %v, phase %v", logged.Message, r.key, logged.Attrs["head"], logged.Attrs["landed"], logged.Attrs["phase"])
	pr := r.pullRequestOf(r.key)
	if m := pr.MergeForward; m == nil || m.Asked() != claim.RoleMerger || m.Head != mergerAcceptedHead || m.Landed != mergerMergeHead {
		t.Fatalf("the record of #%d holds merge forward %+v, want the merger's merge of %s landed at %s", r.number, pr.MergeForward, mergerAcceptedHead, mergerMergeHead)
	}
	r.note("read back: the record holds the merge forward asked of the %s in %s, of %s, landed at %s", pr.MergeForward.Asked(),
		pr.MergeForward.Phase, pr.MergeForward.Head, pr.MergeForward.Landed)
	r.merger.silent(liveSettle)
	r.note("read back over %s: the daemon sent the merger's connection nothing", liveSettle)
	if got := r.issue(r.key); got.Phase != phase.Merging || got.PullRequest == nil || got.PullRequest.Head != mergerMergeHead {
		t.Fatalf("%s is in %s at %+v after the landing, want merging at %s", r.key, got.Phase, got.PullRequest, mergerMergeHead)
	}
	r.note("read back: %s is still in merging, its pull request at %s", r.key, mergerMergeHead)
}

// Step 4. CI settles a required check red on the merger's head. In merging the CI result is the
// merger's and the architect's (workflow's tellChecks): each is told on its own role topic, and the
// implementer, whose claim is live and would take a message published to it, is told nothing, and
// the daemon logs no role message to it; no role topic refuses a publish. The issue stays in
// merging.
func (r *conflictMergerLive) redCheckReachesTheMerger() {
	t := r.t
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	implementer := r.d.claim(r.imp.token)
	if implementer.State != string(supervise.StateIdle) {
		t.Fatalf("the implementer's claim is %s before the settlement, want idle: a released claim would end a message to it unpublished, and the read would see nothing either way", implementer.State)
	}
	r.note("read back: the implementer's claim is %s, so a message the daemon addressed to it would be published", implementer.State)
	r.publishSettlementOf(r.number, mergerMergeHead, 1, nil, []string{conflictRequiredCheck})
	r.note("drove CI's settlement of #%d at %s: %s failed", r.number, mergerMergeHead, conflictRequiredCheck)
	bound := testwait.Bounded(t, time.Minute, time.Second)
	prefix := fmt.Sprintf("Pull request %s#%d: ", liveRepo, r.number)
	for _, role := range []claim.Role{claim.RoleMerger, claim.RoleArchitect} {
		told := r.awaitHeard(role, 1, bound)
		if !strings.HasPrefix(told[0].Message, prefix) || !strings.Contains(told[0].Message, strconv.Quote(conflictRequiredCheck)) {
			t.Fatalf("the %s was told %q after the settlement, want the settled checks of #%d naming %s", role, told[0].Message, r.number, conflictRequiredCheck)
		}
		r.note("read back: the %s's role topic took — %s", role, told[0].Message)
	}
	r.published(r.key)
	time.Sleep(liveSettle)
	want := maps.Clone(r.heard)
	want[claim.RoleMerger]++
	want[claim.RoleArchitect]++
	if heard := r.heardOn(r.key); !maps.Equal(heard, want) {
		t.Fatalf("the role topics of %s took %v messages after the settlement, want %v: the merger and the architect once each, the implementer nothing", r.key, heard, want)
	}
	if refused := r.refusalsOn(r.key); !maps.Equal(refused, r.refused) {
		t.Fatalf("the role topics of %s refused %v publishes after the settlement, want %v as before it: the daemon sent nothing to a role nobody holds", r.key, refused, r.refused)
	}
	implementerToken := string(r.imp.token)
	if lines := r.logged.matching(func(kept loggedRecord) bool {
		return strings.HasPrefix(kept.Message, "outbox role message") && kept.Attrs["role"] == implementerToken
	}); len(lines) != 0 {
		t.Fatalf("the daemon logged %q for the implementer's role, want no role message to it in merging", lines[0].Message)
	}
	r.note("read back over %s: the implementer's role topic took nothing and the daemon logged no role message to it; nothing else reached any role topic, and none refused a publish", liveSettle)
	if got := r.issue(r.key); got.Phase != phase.Merging {
		t.Fatalf("%s is in %s after the red settlement, want merging: a CI result moves no issue", r.key, got.Phase)
	}
	r.note("read back: %s is still in merging", r.key)
}

// Step 5. GitHub merges the pull request at the merger's head, which moves the issue to verifying,
// and the first read of its checks after the merge closes it: done, since the project runs no
// production check (its configuration names none) and the issue has no check to wait for. Then
// what held over the whole run: the moves the daemon logged for the issue went from accepting to
// retro, to merging, to verifying and to done, and no other; every read of GET /legion/v1/state the
// watch made showed the issue in those phases, in that order, and never in implementing; the daemon
// wrote no in_progress status to Dispatch; and every merge-forward message it delivered or ended
// went to the merger, none to the implementer and none to the reviewer.
//
// The order of the phases is read from the daemon's log, not from the watch. The daemon logs each
// move its transition table makes once the move commits (phaseChangedLine). The watch reads the
// state ten times a second, and the driver completes retro at once, so retro can fall between two
// of its reads (phaseWatch), and so can verifying, which the read after the merge ends. The watch
// still holds what the route showed.
// GitHub's merge and the read of the checks after it each move the issue, and each move writes
// the conflict state at its entry, with no entry raised, the conflict the record still holds of
// the accepted head, and a tree that does not linger yet: at the move into verifying the merger's
// merge forward, landed at the merged head and not withdrawn, and at the move into done none, since
// the merge's entry into verifying drops it after the write that moved the issue. Over the whole
// run the daemon wrote one conflict rule line for each evaluation: the move into merging, the
// confirming read in accepting, and each later read that found the accepted head conflicting, the
// read in merging the retro's handoff owes among them; and step 1 or step 2 held each of those
// lines to its keys, so no line of the run is only counted.
func (r *conflictMergerLive) mergeThenTheChecksCloseTheIssue() {
	t := r.t
	beforeMerge, _ := r.settledRecord()
	r.waitProcessed(r.publishMergeOf(r.number, r.key, mergerMergeHead, conflictBase))
	r.note("drove GitHub's merge of #%d at %s onto %s", r.number, mergerMergeHead, conflictBase)
	done := r.waitFor("the issue done", func(got api.Issue) bool { return got.Phase == phase.Done })
	r.note("read back: %s is %s, status %s", r.key, done.Phase, done.Status)

	var moves []string
	testwait.WithinPolling(t, testwait.Bounded(t, time.Minute, time.Second), 100*time.Millisecond, "the daemon's line for "+r.key+"'s move to done", func() bool {
		moves = r.phaseMoves()
		return len(moves) > 0 && strings.HasSuffix(moves[len(moves)-1], " to "+string(phase.Done))
	})
	if want := []string{"accepting to retro", "retro to merging", "merging to verifying", "verifying to done"}; !slices.Equal(moves, want) {
		t.Fatalf("the daemon logged the moves %v of %s, want exactly %v: never implementing", moves, r.key, want)
	}
	reads, failed, seen := r.watch.stop()
	if reads == 0 {
		t.Fatalf("the watch of %s's phase read GET /legion/v1/state no time (%d reads failed): it saw nothing, so it says nothing", r.key, failed)
	}
	order := []phase.Phase{phase.Accepting, phase.Retro, phase.Merging, phase.Verifying, phase.Done}
	if seen[0] != phase.Accepting || seen[len(seen)-1] != phase.Done || !inOrder(seen, order) {
		t.Fatalf("the watch of %s read the phases %v over %d reads, want accepting first, done last and each in the order %v: never implementing",
			r.key, seen, reads, order)
	}
	r.note("read back over the whole run: the daemon logged the moves %v of %s, and %d reads of GET /legion/v1/state (%d failed) showed it in %v, in that order and never in implementing",
		moves, r.key, reads, failed, seen)
	var statuses []string
	for _, write := range r.board.writes() {
		if write.Issue == r.key && write.Status != "" {
			statuses = append(statuses, write.Status)
		}
	}
	if len(statuses) == 0 || slices.Contains(statuses, "in_progress") {
		t.Fatalf("the daemon wrote the statuses %v of %s to Dispatch, want some and no in_progress", statuses, r.key)
	}
	r.note("read back: the daemon wrote the statuses %v of %s to Dispatch, none of them in_progress", statuses, r.key)
	r.noMergeForwardTo(claim.RoleImplementer)
	r.noMergeForwardTo(claim.RoleReviewer)
	if m := beforeMerge.pr.MergeForward; m == nil || m.Asked() != claim.RoleMerger || m.Landed != mergerMergeHead || m.Withdrawn {
		t.Fatalf("the record of #%d holds merge forward %+v before the merge, want the merger's, landed at %s and not withdrawn", r.number, beforeMerge.pr.MergeForward, mergerMergeHead)
	}
	closed, _ := r.settledRecord()
	if closed.pr.MergeForward != nil {
		t.Fatalf("the record of #%d holds merge forward %+v once done, want none: the merge's entry into verifying drops it", r.number, closed.pr.MergeForward)
	}
	// The root's leave arms its tree's linger after its move to done (beginLinger), so neither
	// move of this step found the tree lingering: each reads the root as it stood before the merge.
	closed.issue.LingerUntil = beforeMerge.issue.LingerUntil
	// The merge's entry into verifying drops the merge forward after the write that moved the
	// issue (clearMergeForward), so that write named the one the record held before the merge.
	verifying := closed
	verifying.pr.MergeForward = beforeMerge.pr.MergeForward
	r.wantPhaseEntry(phase.Merging, phase.Verifying, "", verifying)
	r.wantPhaseEntry(phase.Verifying, phase.Done, "", closed)
	r.oneRuleLinePerEvaluation(1)
	r.everyRuleLineHeld()
	r.wantOneEntryPerMove()
}

// noMergeForwardTo holds that no merge-forward message of the issue was addressed to role: the
// daemon logs every such message it delivers or ends undelivered with the role it names
// (mergeForwardsLogged), and no line of the whole run names role. The control is the merger's own
// delivery, which must be logged.
func (r *conflictMergerLive) noMergeForwardTo(role claim.Role) {
	t := r.t
	t.Helper()
	lines := r.mergeForwardsLogged(r.key)
	var roles []string
	for _, line := range lines {
		named := fmt.Sprint(line.Attrs["role"])
		if named == string(role) {
			t.Fatalf("the daemon logged %q naming the %s for %s, want no merge-forward message to it", line.Message, role, r.key)
		}
		roles = append(roles, named+" "+fmt.Sprint(line.Attrs["step"]))
	}
	if !slices.Contains(roles, string(claim.RoleMerger)+" "+string(record.MergeForwardAsk)) {
		t.Fatalf("the daemon logged the merge-forward messages %v for %s, want the merger's ask among them: a log that names none proves nothing", roles, r.key)
	}
	r.note("read back: the daemon logged merge-forward messages of %s to %v, none to the %s", r.key, roles, role)
}

// phaseChangedLine is the line the daemon logs for each move of an issue its transition table
// makes, once the move commits (workflow's arrive), naming the phase it left (`from`) and the
// phase it entered (`to`). A parent held before its retro (holdBeforeRetro) is logged with its
// retro as `to` while it stands held. No other write of an issue's phase logs the line: a failed
// claim's hold (claimFailed) and its release (retryPhase); a stopped task's hold (stopTask), its
// restart at its first step (startAtFirstStep) and its wait for that step again (waitForFirstStep); a
// held parent's start of its retro (StartHeldRetro); a lingering tree's member closed at its merge
// (closeMerged); a leave that writes done (endTaskWithLeave) and a member an adoption parks at done
// (moveIntoTree); a root's move into awaiting_person (enterAwaiting) and admission's move of it
// back to admitted once its wait is answered; a parent's move into awaiting_children
// (awaitChildren) and its return once no child is open (ReturnFromChildren); and the record of an
// issue at admitted: a new root's, a re-admitted root's and the record of a child that enters its
// tree (enterChild).
//
// The run moves no phase through any of them. Its root is seeded in accepting with no child, and
// the driver sends no stop, plan, retry, adoption or Dispatch event. GitHub's merge moves the root to
// verifying through the table, and the read of its checks after the merge closes it through the
// table, because its tree lingers only once the root has left. The root's leave that follows does
// reach one of them: beginLinger runs endTaskWithLeave, which writes done over the done the move
// wrote and so changes no phase. The driver scripts no failure of the fake runtime either. A claim
// that failed anyway holds the issue only where its role works the issue's phase and is not an
// architect (claimFailed): here the implementer's in retro and the merger's in merging. A failed
// claim of any other role holds nothing. A hold in retro fails the driver before retro ends, since
// the daemon refuses the retro completion of a held issue, and a hold from merging before step 4's
// last read of the issue fails a read that wants merging. The one release of a hold in the run is
// GitHub's merge of an issue held from merging, which the daemon logs as merging to verifying. So a
// hold from merging after step 4's last read leaves the four moves in the log, and step 5's check of
// the watch refuses it only where one of the watch's reads fell inside it.
const phaseChangedLine = "workflow: phase changed"

// phaseMoves is each move of the issue the daemon logged (phaseChangedLine), oldest first, as
// "<from> to <to>".
func (r *conflictMergerLive) phaseMoves() []string {
	var moves []string
	for _, line := range r.loggedFor(phaseChangedLine, r.key) {
		moves = append(moves, fmt.Sprintf("%v to %v", line.Attrs["from"], line.Attrs["to"]))
	}
	return moves
}

// inOrder says whether each phase of seen stands in order after the phase seen before it.
func inOrder(seen, order []phase.Phase) bool {
	rest := order
	for _, p := range seen {
		at := slices.Index(rest, p)
		if at < 0 {
			return false
		}
		rest = rest[at+1:]
	}
	return true
}

// phaseWatch reads GET /legion/v1/state ten times a second, on a goroutine of its own, from the
// boot until stop, and once more after stop, so the phase the caller saw before it stopped the
// watch is the last one kept. It keeps each phase the issue showed, in the order it showed them, a
// phase shown again in a row kept once. Its reads are samples: a phase shorter than a tenth of a
// second can fall between two of them, so it says what the route showed, not every phase the
// issue entered; the order of the moves comes from the daemon's log (phaseMoves). It reads through
// a client of its own and fails no test itself: a read that fails is counted, and stop answers how
// many reads were made and failed, so a watch that read nothing says so rather than passing.
type phaseWatch struct {
	stopping chan struct{}
	stopped  chan struct{}
	mu       sync.Mutex
	reads    int
	failed   int
	seen     []phase.Phase
}

// watchPhase starts the watch of issue's phase on d, stopped by stop or, at the latest, as the test
// ends, before the daemon stops.
func watchPhase(t *testing.T, d *daemon, issue string) *phaseWatch {
	w := &phaseWatch{stopping: make(chan struct{}), stopped: make(chan struct{})}
	client := &http.Client{Timeout: 2 * time.Second}
	go func() {
		defer close(w.stopped)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			w.read(client, d.base, issue)
			select {
			case <-w.stopping:
				w.read(client, d.base, issue)
				return
			case <-tick.C:
			}
		}
	}()
	t.Cleanup(func() { w.stop() })
	return w
}

// read is one read of the state, which keeps the issue's phase when it differs from the last kept.
func (w *phaseWatch) read(client *http.Client, base, issue string) {
	var state api.State
	response, err := client.Get(base + "/legion/v1/state")
	if err == nil {
		err = json.NewDecoder(response.Body).Decode(&state)
		response.Body.Close()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	got, ok := state.Issues[issue]
	if err != nil || !ok {
		w.failed++
		return
	}
	w.reads++
	if n := len(w.seen); n == 0 || w.seen[n-1] != got.Phase {
		w.seen = append(w.seen, got.Phase)
	}
}

// stop ends the watch, once, and answers how many reads it made, how many failed, and each phase
// it saw.
func (w *phaseWatch) stop() (int, int, []phase.Phase) {
	select {
	case <-w.stopping:
	default:
		close(w.stopping)
	}
	<-w.stopped
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reads, w.failed, slices.Clone(w.seen)
}
