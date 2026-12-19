//go:build e2e

// The driver of part one of scripts/e2e/stalled-work.sh.
//
// Part one (TestTheArchitectIsToldOfStalledWorkFromTheCapLive) feeds one issue scripted review
// events through a whole daemon from the head, in a scratch project with review_round_cap at
// its default: five requests for changes by the review App, the third of
// them ending a conflict round between the second counted round and the third, and reads the
// notices the daemon sends the architect after each round. It runs on conflict_live_test.go's
// harness (liveIssueProof grown for a conflict): the whole daemon through its HTTP routes, worker
// stream and GitHub envelopes, each role a registered session the driver plays (liveClaimant)
// that writes its handoff record and
// completes through the completion route as a pane's `legion` tool does, GitHub's REST the
// harness's stand-in (liveGitHub), and Envoy's listener the package's stand-in, which records
// every message the daemon publishes to the architect's role topic. No workflow transition is
// called directly, and no model takes part: what the part reads is the daemon's alone. Each round
// is the implementer's completion at its head, the tester's pass, the reviewer's technical
// completion and then the review App's request for changes at that head, with the Legion footer
// naming the reviewer's session, as Envoy relays GitHub's review. Each round after the first moves
// the head, so the daemon starts the reviewer's process again at that head, on its session, before
// it sends the review task (supervise's ReviewHeadMoved), and the driver registers that launch as
// the reviewer's pane does (reviewerAgain). The conflict round is the same,
// but GitHub answers the head conflicting with the base before the reviewer completes, which the
// daemon reads twice a minute apart, and the reviewer's technical completion then has the daemon
// ask the implementer to merge the base forward (asksMergeAfterTechnicalReview's path): the
// request for changes that follows meets that open request, which makes it a conflict round, and
// the next head is the implementer's merge of the base.
//
// The controls of part one are the head with one rule of recordRound changed (the script builds
// each control's driver from a scratch copy, scratch-world/mutate.mjs): the notice told once, at
// the cap alone; the notice at multiples of the cap alone; the notice one round early; and the
// conflict round counted as any other.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The heads of part one's rounds: each round's implementer completes at its own, and the head after
// the conflict round is the implementer's merge of the base.
var stalledHeads = []string{
	"5100000000000000000000000000000000000001",
	"5200000000000000000000000000000000000002",
	"5300000000000000000000000000000000000003",
	"5400000000000000000000000000000000000004",
	"5500000000000000000000000000000000000005",
}

// stalledSkill is the skill a rebuilt pr-blocked notice names (workflow's stalledWorkWords).
const stalledSkill = "legion-stalled-work"

// stalledRounds is one run of part one.
type stalledRounds struct {
	conflictLive
	imp, tester, reviewer, architect *liveClaimant
	// seq numbers the review App's reviews.
	seq int64
	// told is every pr-blocked notice the architect took, each with the round it came after.
	told []stalledNotice
	// failedAt is the assertion the running step failed at (fail), which step prints.
	failedAt string
}

// step runs one step on the test itself, as liveProof.step does, between its `== name` and
// `ok name (<s>s)` lines, and answers whether it passed, so the driver stops after a failure rather
// than running later rounds against the state a failed round left behind. A session a step
// registers lives on the test, so the next round reads it. A step that fails prints
// `FAIL name at <assertion> (<s>s)`, the line the script's control reads, naming the assertion it
// failed at (fail); one whose failure ends the test prints it as the test ends.
func (r *stalledRounds) step(name string, body func()) bool {
	r.failedAt = ""
	started := time.Now()
	failed := func() {
		at := r.failedAt
		if at == "" {
			at = "none of its named assertions (a wait or a read of its own)"
		}
		fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
	}
	returned := false
	defer func() {
		if !returned {
			failed()
		}
	}()
	fmt.Printf("== %s\n", name)
	body()
	returned = true
	if r.t.Failed() {
		failed()
		return false
	}
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	return true
}

// stalledNotice is one pr-blocked notice the architect took, and the round whose request for
// changes it followed.
type stalledNotice struct {
	Round  string `json:"round"`
	Reason string `json:"reason"`
}

// TestTheArchitectIsToldOfStalledWorkFromTheCapLive reads the notices after each review round.
func TestTheArchitectIsToldOfStalledWorkFromTheCapLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	r := &stalledRounds{conflictLive: conflictLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/stalled-work.sh", conflictBase,
		"a task whose review rounds stop converging")}}
	r.note("project %s, review_round_cap %d (the default, %d)", r.cfg.Project,
		r.cfg.ReviewRoundCap, config.DefaultReviewRoundCap)
	if r.cfg.ReviewRoundCap != config.DefaultReviewRoundCap {
		t.Fatalf("review_round_cap is %d, not its default %d", r.cfg.ReviewRoundCap, config.DefaultReviewRoundCap)
	}
	r.serveGitHub(&liveGitHub{sha: stalledHeads[0], also: conflictRulesFor(conflictBase, false), reportEmptyChecks: true})
	r.seedImplementing(stalledHeads[0])
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: r.token(claim.RoleArchitect), Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	writePrompt(t, r.cfg, r.token(claim.RoleArchitect))
	r.bootLogged()
	defer r.keep()
	steps := []struct {
		name string
		run  func()
	}{
		{"counted-round-1-sends-no-notice", func() { r.round(1, stalledHeads[0], false, 1, 0, false) }},
		{"counted-round-2-sends-no-notice", func() { r.round(2, stalledHeads[1], false, 2, 0, false) }},
		{"the-conflict-round-counts-for-none", func() { r.round(0, stalledHeads[2], true, 2, 1, false) }},
		{"counted-round-3-sends-the-stalled-work-notice", func() { r.round(3, stalledHeads[3], false, 3, 1, true) }},
		{"counted-round-4-sends-it-again", func() { r.round(4, stalledHeads[4], false, 4, 1, true) }},
	}
	for _, step := range steps {
		if !r.step(step.name, step.run) {
			return
		}
	}
}

// round drives one review round at head: the implementer's completion there (after its push of
// head, from the round before's head, but in the first round), the tester's pass, the reviewer's
// technical completion and the review App's request for changes. In a conflict round GitHub answers
// head conflicting before the reviewer completes, and the reviewer's completion then has the daemon
// ask the implementer to merge forward. It then reads the pr-blocked notices the architect took
// since the round began: one, naming the stalled-work skill and the counted and conflict rounds,
// where notice says so, else none; and the issue's task's count of rounds (counts).
func (r *stalledRounds) round(counted int, head string, conflict bool, wantCounted, wantConflicts int, notice bool) {
	name := fmt.Sprintf("counted round %d", counted)
	if conflict {
		name = "the conflict round"
	}
	r.implement(head)
	r.test(head)
	r.review(head, conflict)
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	reviewID := r.seq + 1
	r.seq++
	r.publishReviewAs(r.number, "changes_requested", head, legionFooter(r.reviewer.session, head), r.seq, reviewID)
	r.waitFor("the request for changes moving "+r.key+" to implementing", func(got api.Issue) bool { return got.Phase == phase.Implementing })
	r.published(r.key)
	if conflict {
		r.github.conflicts(false)
	}
	var blocked []string
	for _, each := range r.architectNoticesSince() {
		if each.Kind == "pr-blocked" {
			blocked = append(blocked, each.Reason)
			r.told = append(r.told, stalledNotice{Round: name, Reason: each.Reason})
		}
	}
	row := r.counts()
	r.note("after %s at %s: the task counts %d rounds, %d of them conflict rounds; the architect took pr-blocked %q",
		name, head, row.Rounds, row.ConflictRounds, blocked)
	assertion := fmt.Sprintf("pr-blocked-at-%d", counted)
	if conflict {
		assertion = "pr-blocked-at-conflict"
	}
	if notice {
		assertion = fmt.Sprintf("notice-at-%d", counted)
	}
	if row.Rounds-row.ConflictRounds != wantCounted || row.ConflictRounds != wantConflicts {
		r.fail(assertion, "after %s the task counts %d rounds with %d conflict rounds, want %d counted and %d conflict",
			name, row.Rounds, row.ConflictRounds, wantCounted, wantConflicts)
	}
	if !notice {
		if len(blocked) != 0 {
			r.fail(assertion, "after %s the architect took %d pr-blocked notices %q, want none", name, len(blocked), blocked)
		}
		return
	}
	want := fmt.Sprintf("%d rounds counted, %d conflict rounds not counted", wantCounted, wantConflicts)
	if len(blocked) != 1 || !strings.Contains(blocked[0], want) || !strings.Contains(blocked[0], stalledSkill) {
		r.fail(assertion, "after %s the architect took pr-blocked %q, want one notice naming %q and %s", name, blocked, want, stalledSkill)
	}
}

// fail ends the step at assertion, as rig.fails does: the line the script's control reads.
func (r *stalledRounds) fail(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// claimantWithin waits for the launch before the scripted session connects. A missing launch is
// a plumbing failure, reported with the daemon's claim and issue records instead of consuming the
// entire test deadline in liveIssueProof.awaitLaunch.
func (r *stalledRounds) claimantWithin(role claim.Role, session string) *liveClaimant {
	token := r.token(role)
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool { return r.launched(token) }) {
		r.fail("launch-"+string(role), "the daemon made no launch for %s; its claims %+v; issue %+v",
			token, r.d.claims(), r.issue(r.key))
	}
	return r.claimant(role, session)
}

// implement is the implementer's turn: it takes the task of the move back (but in the first round,
// where the seed's launch is its turn), pushes head where it is new, and completes there.
func (r *stalledRounds) implement(head string) {
	t := r.t
	if r.imp == nil {
		r.architect = r.claimantWithin(claim.RoleArchitect, "ses_architect")
		r.imp = r.claimantWithin(claim.RoleImplementer, "ses_implementer")
		r.imp.startTurn("")
	} else {
		r.imp.takeTask("Phase: implementing")
		current := r.issue(r.key)
		if current.PullRequest == nil {
			t.Fatalf("%s carries no pull request before the implementer's push of %s", r.key, head)
		}
		if current.PullRequest.Head != head {
			from := current.PullRequest.Head
			subject := "address the review's findings"
			if r.pullRequestOf(r.key).ConflictingHead == from {
				subject = "Merge branch '" + conflictBase + "'"
			}
			r.pushAs(from, head, subject, implementerLogin)
		}
	}
	if status, failure := r.imp.complete("implemented the round's findings", head, "", r.imp.handoff("implement")); status != http.StatusOK {
		t.Fatalf("the implementer's completion at %s = %d %+v, want 200", head, status, failure)
	}
	r.imp.endTurn()
	r.waitFor("the issue in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })
}

// test is the tester's turn: it takes the testing task and passes head.
func (r *stalledRounds) test(head string) {
	t := r.t
	if r.tester == nil {
		r.tester = r.claimantWithin(claim.RoleTester, "ses_tester")
	}
	r.tester.takeTask("Phase: testing")
	if status, failure := r.tester.complete("tested", head, "pass", r.tester.handoff("test")); status != http.StatusOK {
		t.Fatalf("the tester's completion at %s = %d %+v, want 200", head, status, failure)
	}
	r.tester.endTurn()
	r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
}

// review is the reviewer's turn: it takes the review task and completes its technical review of
// head. In every round but the first the reviewer's pane is the launch the daemon started again at
// head (reviewerAgain). In a conflict round GitHub first answers head conflicting with the base,
// which the daemon reads twice, and the reviewer's completion then has it ask the implementer to
// merge forward.
func (r *stalledRounds) review(head string, conflict bool) {
	t := r.t
	if r.reviewer == nil {
		r.reviewer = r.claimantWithin(claim.RoleReviewer, "ses_reviewer")
	} else {
		r.reviewer = r.reviewerAgain()
	}
	r.reviewer.takeTask("Phase: reviewing")
	if conflict {
		r.github.conflicts(true)
		r.publishBasePush()
		bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
		r.awaitLogged(conflictFirstReadLine, r.key, bound)
		r.awaitLogged(conflictSecondReadLine, r.key, bound)
		testwait.WithinPolling(t, time.Minute, 200*time.Millisecond, "the record holding "+head+" conflicting", func() bool {
			return r.pullRequestOf(r.key).ConflictingHead == head
		})
	}
	before := len(r.loggedFor(conflictAskedLine, r.key))
	if status, failure := r.reviewer.complete("technical review: the round's findings stand", head, "", r.reviewer.handoff("review")); status != http.StatusOK {
		t.Fatalf("the reviewer's technical completion at %s = %d %+v, want 200", head, status, failure)
	}
	if conflict {
		testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "the daemon's ask to merge forward", func() bool {
			return len(r.loggedFor(conflictAskedLine, r.key)) > before
		})
		asked, open := record.OpenMergeForward(r.pullRequestOf(r.key))
		if !open || asked.Withdrawn {
			t.Fatalf("after the technical review of the conflicting head the merge request is %+v (open %t), want it open", asked, open)
		}
		r.note("the daemon asked the implementer to merge %s forward after the technical review: the request for changes meets it open", head)
	}
	r.reviewer.endTurn()
}

// reviewerAgain is the reviewer as the daemon starts it again at a round's head: the daemon hands a
// reviewer nothing at a head its process was not launched at, so once the head has moved it
// replaces the reviewer's process with a launch on the same session that reads the record's head
// (supervise's ReviewHeadMoved), and sends the round's task to that launch once it is ready. The
// fake runtime records the launch and leaves the old pane's stream open, so the old shim is closed
// and its connection awaited gone before the new launch registers on the reviewer's session and
// reports ready, as handoffRecordsLive.relaunchClaimant does. No launch past the old one within a
// minute fails the step at relaunch-reviewer, with the daemon's claims and the issue.
func (r *stalledRounds) reviewerAgain() *liveClaimant {
	previous := r.reviewer
	if !testwait.Holds(time.Minute, 100*time.Millisecond, func() bool {
		return lastLaunch(r.t, r.rt, previous.token).Generation > previous.generation
	}) {
		r.fail("relaunch-reviewer", "the daemon started the reviewer again at no launch after generation %d; its claims %+v; issue %+v",
			previous.generation, r.d.claims(), r.issue(r.key))
	}
	_ = previous.sh.conn.Close()
	testwait.Eventually(r.t, "the reviewer's old shim to disconnect", func() bool { return !r.built.connected(previous.token) })
	return r.claimant(claim.RoleReviewer, previous.session)
}

// keep notes the run's report: each pr-blocked notice the architect took, with the round it
// followed, and the issue's task's counts of rounds.
func (r *stalledRounds) keep() {
	encoded := fmt.Sprintf("%q", r.told)
	r.note("every pr-blocked notice the architect took: %s", encoded)
	counts := r.counts()
	r.note("report: {\"check\": \"c-stalled-work part one\", \"rounds\": %d, \"conflict_rounds\": %d, \"cap_told\": %d, \"pr_blocked\": %d}",
		counts.Rounds, counts.ConflictRounds, counts.CapTold, len(r.told))
}

// counts is the counts of returns of the issue's one task, read where the record keeps them
// (record.Postgres.ReturnCounts): on the task's plan row once the issue holds plan rows, else on
// the implementer's phases row.
func (r *stalledRounds) counts() record.ReturnCounts {
	r.t.Helper()
	var counts record.ReturnCounts
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the record holds no %s", r.key)
		}
		task := ""
		stored, err := records.Plan(ctx, tx, r.key, issue.Generation)
		if err != nil {
			return err
		}
		if stored != nil {
			if len(stored.Tasks) != 1 {
				return fmt.Errorf("the plan of %s at generation %d holds %d tasks, want the one task part one feeds", r.key, issue.Generation, len(stored.Tasks))
			}
			task = stored.Tasks[0].Task
		}
		counts, err = records.ReturnCounts(ctx, tx, r.key, issue.Generation, task)
		return err
	}); err != nil {
		r.t.Fatalf("read the counts of rounds of %s: %v", r.key, err)
	}
	return counts
}
