//go:build e2e

package daemon

// approved_version_news_part_one_steps_live_test.go holds part one's steps of the
// approved-version-news live proof, which TestAnApprovedVersionReachesItsHolderLive
// (approved_version_news_live_test.go) runs in the order its constants give, and the reads of an
// issue's phase, of a claim's queued task and of a task's text that the steps check with. Part
// two's steps are approved_version_news_steps_live_test.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// awaitPhase waits for key to stand in want.
func (r *versionNewsLive) awaitPhase(key string, want phase.Phase) {
	r.t.Helper()
	r.await(fmt.Sprintf("%s in %s", key, want), versionNewsWait, func() (bool, string) {
		got := r.stateIssue(key).Phase
		return got == want, "phase " + string(got)
	})
}

// holdPhase holds that key stays in want for liveSettle.
func (r *versionNewsLive) holdPhase(key string, want phase.Phase) {
	r.t.Helper()
	deadline := time.Now().Add(liveSettle)
	for time.Now().Before(deadline) {
		if got := r.stateIssue(key).Phase; got != want {
			r.fail("%s moved to %s, want it to stay in %s", key, got, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// awaitQueued waits for a task the daemon queued for c after mark that it has not sent, which is a
// task waiting behind the turn c is in, and returns it. A task it sent into that turn fails the
// run. In A2 its failure is the one-approval check's: `waited <bound> for a task queued for the
// reviewer of <key> behind its open turn; last seen: …`. The script's negative control bites on
// those words alone (control_failure in approved-version-news.sh), so change both together.
func (r *versionNewsLive) awaitQueued(c *versionNewsClaimant, mark time.Time) api.DeliveryView {
	r.t.Helper()
	var queued api.DeliveryView
	r.await("a task queued for "+c.name()+" behind its open turn", versionNewsWait, func() (bool, string) {
		pending := r.d.claim(c.token).Pending
		switch {
		case pending == nil:
			return false, "its claim holds no task"
		case !pending.QueuedAt.After(mark):
			return false, fmt.Sprintf("its claim holds task %s, queued %s, before the approval", pending.ID, pending.QueuedAt.UTC().Format(time.RFC3339Nano))
		case pending.DeliveredAt != nil:
			r.fail("the daemon sent task %s into %s's open turn", pending.ID, c.name())
		}
		queued = *pending
		return true, ""
	})
	return queued
}

// quiet holds that none of claimants was sent a prompt after mark until until, waiting until then:
// until is a moment a delivery the same run makes was seen after mark, and liveSettle past it, so
// the window these claimants were quiet in is one that sees a delivery.
func (r *versionNewsLive) quiet(claimants []*versionNewsClaimant, mark, until time.Time) {
	r.t.Helper()
	time.Sleep(time.Until(until))
	for _, c := range claimants {
		if prompts := c.since(mark); len(prompts) > 0 {
			r.fail("%s was sent %d prompts in the window, the first %q", c.name(), len(prompts), versionNewsFirstLine(prompts[0].message))
		}
	}
}

// versionNewsNames lists claimants as a check names them.
func versionNewsNames(claimants []*versionNewsClaimant) string {
	said := make([]string, len(claimants))
	for i, c := range claimants {
		said[i] = c.name()
	}
	return strings.Join(said, ", ")
}

// versionNewsFirstLine is the first line of a task, for a note that should not carry the whole of
// it.
func versionNewsFirstLine(task string) string {
	line, _, _ := strings.Cut(task, "\n")
	if len(line) > 160 {
		line = line[:160] + "…"
	}
	return line
}

// versionNewsNamesVersion says whether text names version n as a word of its own: "version 2",
// never the "2" of "version 21".
func versionNewsNamesVersion(text string, n int) bool {
	return regexp.MustCompile(`\bversion ` + strconv.Itoa(n) + `\b`).MatchString(text)
}

// versionNewsNamesCheck says whether text names check where the news names a changed check, at the
// head of its `Checks:` line (`Checks: "c-a7" changed.`), the one check of each tree's Verification
// document, quoted as the news quotes a block id, which is the document's own text. A bare check id
// is no proof: `c-a7` can stand inside a UUID the news prints, and the quotes are what keep
// `Checks: "c-a7"` from matching `Checks: "c-a7-open"`.
func versionNewsNamesCheck(text, check string) bool {
	return strings.Contains(text, "Checks: "+strconv.Quote(check)+" ")
}

// A person approves a changed Design section while the reviewer is in an open turn.
// A new version that changes `## Design` closes it, and while the reviewer is in a turn the person
// approves it. The reviewer's task waits behind that turn, the daemon sending its connection
// nothing, and once the driver ends the turn the task arrives naming `Design` and the two versions,
// and not the `Summary` that did not change. The issue stays in reviewing until the reviewer's
// request_backward_move, which moves it to implementing. The in-run negative: a second tree whose
// gate the approval did not move was sent nothing, in the window the reviewer's task arrived in.
//
// The first five checks hold on a daemon from before the change as well; the sixth, the task
// queued behind the turn, is the run's first one-approval check, where the negative control fails.
func (r *versionNewsLive) a2() {
	tree, unmoved := r.trees["a2"], r.trees["a2-unmoved"]
	reviewer := r.claimant(tree.root(), claim.RoleReviewer)
	others := []*versionNewsClaimant{r.claimant(unmoved.root(), claim.RoleReviewer), r.claimant(unmoved.root(), claim.RoleArchitect)}
	r.openTree(tree)
	r.openTree(unmoved)
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.held("Dispatch stored version 2 of %s's spec with a draft change to its Design section", tree.root().key)
	reviewer.startTurn()
	r.held("%s is in a turn", reviewer.name())
	mark := time.Now()
	r.approve(tree.spec, 2)
	r.awaitApproval(tree.root().key, tree.spec, 2)
	r.held("the daemon recorded the person's approval of version 2")

	queued := r.awaitQueued(reviewer, mark)
	r.held("a task for %s is queued behind its open turn (delivery %s)", reviewer.name(), queued.ID)
	time.Sleep(liveSettle)
	if prompts := reviewer.since(mark); len(prompts) > 0 {
		r.fail("%s was sent %q while its turn ran", reviewer.name(), versionNewsFirstLine(prompts[0].message))
	}
	r.held("%s's connection was sent nothing while its turn ran (%s)", reviewer.name(), liveSettle)
	ended := time.Now()
	reviewer.endTurn()
	task := reviewer.awaitPrompt("the news task", ended)
	r.note("%s was prompted, once its turn ended:\n%s", reviewer.name(), task.message)
	if task.delivery != queued.ID {
		r.fail("%s's first task after its turn is delivery %q, want %s, the one queued behind the turn", reviewer.name(), task.delivery, queued.ID)
	}
	if !strings.Contains(task.message, `"Design"`) || strings.Contains(task.message, `"Summary"`) ||
		!versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed section \"Design\", not the unchanged \"Summary\", and versions 2 and 1: %q",
			reviewer.name(), versionNewsFirstLine(task.message), task.message)
	}
	r.held("the task queued behind the turn (delivery %s) reached %s only after its turn ended, naming the section \"Design\" and versions 1 and 2, and not \"Summary\"",
		queued.ID, reviewer.name())
	r.holdPhase(tree.root().key, phase.Reviewing)
	r.held("%s stays in reviewing after the task (%s)", tree.root().key, liveSettle)
	status, failure := reviewer.backward(phase.Implementing, "version 2 of the spec changed the Design section this review read")
	if status != http.StatusOK {
		r.fail("%s's request_backward_move to implementing = %d %s: %s, want 200", reviewer.name(), status, failure.Code, failure.Error)
	}
	r.awaitPhase(tree.root().key, phase.Implementing)
	r.held("%s's request_backward_move moved %s to implementing", reviewer.name(), tree.root().key)
	r.quiet(others, mark, task.at.Add(liveSettle))
	r.held("%s, whose design did not change, were sent nothing in the window the reviewer's task arrived in", versionNewsNames(others))
}

// One request covers spec and Verification; initial approval and owner completion open the
// published design, and a draft Verification version does not close it.
func (r *versionNewsLive) a1() {
	tree := r.trees["a1"]
	key := tree.root().key
	architect := r.claimant(tree.root(), claim.RoleArchitect)
	ask := r.requestApproval(architect, tree)
	named := map[string]int{}
	for _, document := range ask.Approval.Documents {
		named[document.ArtifactID] = document.Version
	}
	if len(named) != 2 || named[tree.spec] != 1 || named[tree.verification] != 1 {
		r.fail("the approval request (ask %s) names %v, want the spec %s and the Verification document %s, each at version 1", ask.ID, named, tree.spec, tree.verification)
	}
	r.held("one approval request (ask %s) names the spec and the Verification document, each at version 1", ask.ID)
	r.completeDesign(architect)
	var opened bool
	if err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from design_openings where issue = $1)`, key).Scan(&opened); err != nil || opened {
		r.fail("design opening of %s before approval = %t, %v; want closed", key, opened, err)
	}
	r.held("the owner's design completion alone did not open the design")
	r.approve(tree.spec, 1)
	r.awaitDesignOpen(key)
	r.held("the person's first approval opened the design")
	r.awaitPhase(key, phase.Planning)
	r.held("%s started planning on the owner's completion", key)
	r.newVersion(tree, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	draft := r.designArtifactEvent(key, "artifact.version", 0, tree.verification, 2)
	r.await("the daemon to process the draft event", versionNewsWait, func() (bool, string) {
		return r.processed("dispatch", draft), "draft not processed"
	})
	if err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from design_openings where issue = $1)`, key).Scan(&opened); err != nil || !opened {
		r.fail("design opening of %s after draft = %t, %v; want open", key, opened, err)
	}
	r.held("a draft version of Verification left the design open")
}

// Step A3. Two trees register both documents. An answer to the open ask block in the
// implementing root's spec, the whole of its next version, which Dispatch approves by carrying the
// person's approval to it, sends the implementer and the tree's architect nothing; in the same
// window a checks-only version of the accepting root's Verification document, approved, reaches
// the root architect, which holds that root, and the root stays in accepting. A checks-only version
// of the implementing root's Verification document then reaches its implementer.
func (r *versionNewsLive) a3() {
	accepting, implementing := r.trees["a3-accepting"], r.trees["a3-implementing"]
	owner := r.claimant(accepting.root(), claim.RoleArchitect)
	implementer := r.claimant(implementing.root(), claim.RoleImplementer)
	silent := []*versionNewsClaimant{implementer, r.claimant(implementing.root(), claim.RoleArchitect)}
	r.openTree(accepting)
	r.openTree(implementing)

	key := implementing.root().key
	var asks []struct {
		ID      string  `json:"id"`
		BlockID *string `json:"block_id"`
	}
	r.dispatchAs(versionNewsPerson, http.MethodGet, "/api/v1/issues/"+key+"/asks?state=all", nil, &asks)
	wave := ""
	for _, ask := range asks {
		if ask.BlockID != nil && *ask.BlockID == "wave" {
			wave = ask.ID
		}
	}
	if wave == "" {
		r.fail("Dispatch lists no ask of the ask block wave on %s: %+v", key, asks)
	}
	mark := time.Now()
	r.dispatchAs(versionNewsPerson, http.MethodPost, "/api/v1/asks/"+wave+"/answer", map[string]any{"selected": []string{"Two"}, "expected_edited_at": nil}, nil)
	r.note("POST /api/v1/asks/%s/answer as %s: Two", wave, versionNewsPerson)
	r.awaitApproval(key, implementing.spec, 2)
	r.held("the answer to the ask block wrote version 2 of %s's spec with a carry of the person's approval", key)

	r.newVersion(accepting, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(accepting.verification, 2)
	task := owner.awaitPrompt("the news of the accepting root's checks", mark)
	r.note("%s was prompted:\n%s", owner.name(), task.message)
	if !versionNewsNamesCheck(task.message, accepting.check) || !strings.Contains(task.message, accepting.root().key) ||
		!strings.Contains(task.message, "which you hold in accepting") || !versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed check %s of %s, which it holds in accepting, and versions 2 and 1: %q",
			owner.name(), versionNewsFirstLine(task.message), accepting.check, accepting.root().key, task.message)
	}
	r.held("a checks-only approval reached the root architect, at entry %d of its phases row and given that entry, which holds %s in accepting, "+
		"naming the changed check %s and versions 1 and 2", r.standingEntry(owner), accepting.root().key, accepting.check)
	r.holdPhase(accepting.root().key, phase.Accepting)
	r.held("%s stays in accepting (%s)", accepting.root().key, liveSettle)
	r.quiet(silent, mark, task.at.Add(liveSettle))
	r.held("the ask-only version sent %s nothing, in the window the accepting root's task arrived in", versionNewsNames(silent))

	mark = time.Now()
	r.newVersion(implementing, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(implementing.verification, 2)
	task = implementer.awaitPrompt("the news of the implementing root's checks", mark)
	r.note("%s was prompted:\n%s", implementer.name(), task.message)
	if !versionNewsNamesCheck(task.message, implementing.check) || strings.Contains(task.message, `"Design"`) ||
		!versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed check %s and versions 2 and 1, and no spec section: %q",
			implementer.name(), versionNewsFirstLine(task.message), implementing.check, task.message)
	}
	r.held("a checks-only approval reached %s, naming the changed check %s and versions 1 and 2", implementer.name(), implementing.check)
}

// Step A5. The tester is in a turn when a checks-only version of its root's Verification document
// is approved; the task that carries the news waits behind that turn. In that same turn the tester
// completes with a pass, and its turn ends. The tester is sent nothing, since its phase is over,
// and the reviewer the pass starts is prompted with a start task naming the changed check and the
// two versions. A checks-only version changes nothing a root's child holds, since a root's checks
// are the root's alone, so in the second tree, a5-child, the reviewer that its child's tester's
// pass starts after its root's checks-only version is approved is prompted with a start task that
// names no check and no change at all: the same read that found the first root reviewer's change.
// The child stands in a tree of its own, under a root waiting at admitted, since a root in testing
// with an open child waits in awaiting_children (dispatch://INFRA-3320 R9) and its tester's pass
// is refused there.
func (r *versionNewsLive) a5() {
	tree := r.trees["a5"]
	key := tree.root().key
	tester := r.claimant(tree.root(), claim.RoleTester)
	r.openTree(tree)
	tester.startTurn()
	r.held("%s is in a turn", tester.name())
	mark := time.Now()
	r.newVersion(tree, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(tree.verification, 2)
	queued := r.awaitQueued(tester, mark)
	r.held("the news of version 2 is queued behind %s's open turn (delivery %s)", tester.name(), queued.ID)
	before := r.rt.Calls()
	status, failure := tester.complete(api.HandoffCompleteRequest{Summary: "every check passes", Verdict: "pass", Report: versionNewsReport(key, "test")})
	if status != http.StatusOK {
		r.fail("%s's completion with a pass = %d %s: %s, want 200", tester.name(), status, failure.Code, failure.Error)
	}
	tester.endTurn()
	r.awaitPhase(key, phase.Reviewing)
	r.held("%s completed with a pass in that turn, and %s moved to reviewing", tester.name(), key)
	reviewer := r.connect(tree.root(), claim.RoleReviewer, before)
	task := reviewer.awaitPrompt("the reviewer's start task", mark)
	r.note("%s was prompted:\n%s", reviewer.name(), task.message)
	if !versionNewsNamesCheck(task.message, tree.check) || !versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's start task names %s, want the changed check %s and versions 2 and 1: %q", reviewer.name(), versionNewsFirstLine(task.message), tree.check, task.message)
	}
	r.held("%s's start task names the changed check %s and versions 1 and 2", reviewer.name(), tree.check)
	r.quiet([]*versionNewsClaimant{tester}, mark, task.at.Add(liveSettle))
	r.held("%s, whose phase ended before its task could go, was sent nothing in the window the reviewer's task arrived in", tester.name())

	other := r.trees["a5-child"]
	child := other.members[1]
	childTester := r.claimant(child, claim.RoleTester)
	r.openTree(other)
	r.newVersion(other, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(other.verification, 2)
	r.awaitApproval(other.root().key, other.verification, 2)
	before = r.rt.Calls()
	if status, failure := childTester.complete(api.HandoffCompleteRequest{Summary: "every check passes", Verdict: "pass", Report: versionNewsReport(child.key, "test")}); status != http.StatusOK {
		r.fail("%s's completion with a pass = %d %s: %s, want 200", childTester.name(), status, failure.Code, failure.Error)
	}
	r.awaitPhase(child.key, phase.Reviewing)
	r.held("%s completed with a pass after version 2 of %s's checks was approved, and %s moved to reviewing", childTester.name(), other.root().key, child.key)
	childReviewer := r.connect(child, claim.RoleReviewer, before)
	start := childReviewer.awaitPrompt("the child reviewer's start task", mark)
	r.note("%s was prompted:\n%s", childReviewer.name(), start.message)
	// A change list shows as a "Checks:" line or as the news's own opening words. A bare check id
	// is not read: it can stand inside a UUID the task prints.
	names := func(message string) bool {
		return strings.Contains(message, "Checks:") || strings.Contains(message, "The approved design of")
	}
	if names(start.message) {
		r.fail("%s's start task names a change; want none, since version 2 of %s's checks changed nothing %s holds: %q", childReviewer.name(),
			other.root().key, child.key, start.message)
	}
	r.held("%s's start task names no check and no change, since version 2 of %s's checks changed nothing %s holds, where the same read finds %s in %s's",
		childReviewer.name(), other.root().key, child.key, tree.check, reviewer.name())
}

// versionNewsReport is the handoff report of key's phase word a completion of this proof carries,
// which the daemon writes as that phase's record on Dispatch.
func versionNewsReport(key, word string) string {
	return fmt.Sprintf("{\"schemaVersion\": 1, \"phase\": %q, \"issue\": %q, \"summary\": \"every check passes\"}\n", word, key)
}

// Step A6. A root in merging whose pull request GitHub reports merged moves to verifying, where its
// close waits for its child still in reviewing. It is sent nothing for a spec change the person
// approves, and its merger's request_backward_move is refused, since no role runs verifying and a
// merged change never moves back; the unmerged child's reviewer is sent the task, which is the
// delivery the root's window sees.
func (r *versionNewsLive) a6() {
	tree := r.trees["a6"]
	root, child := tree.root(), tree.members[1]
	merger := r.claimant(root, claim.RoleMerger)
	reviewer := r.claimant(child, claim.RoleReviewer)
	r.openTree(tree)
	r.publishMerged(root)
	r.await("the merge of "+root.key+"'s pull request recorded", versionNewsWait, func() (bool, string) {
		issue := r.stateIssue(root.key)
		if issue.PullRequest == nil {
			return false, "no pull request in the state"
		}
		return issue.PullRequest.State == string(record.PullRequestMerged), "pull request " + issue.PullRequest.State + " in phase " + string(issue.Phase)
	})
	r.holdPhase(root.key, phase.Verifying)
	r.held("GitHub's merge of #%d is recorded and %s waits in verifying for %s", root.pr, root.key, child.key)
	mark := time.Now()
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.approve(tree.spec, 2)
	task := reviewer.awaitPrompt("the news of the spec", mark)
	r.note("%s was prompted:\n%s", reviewer.name(), task.message)
	if !strings.Contains(task.message, `"Design"`) || !versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the section \"Design\" and versions 2 and 1: %q", reviewer.name(), versionNewsFirstLine(task.message), task.message)
	}
	r.held("%s, unmerged in reviewing, was sent the task naming \"Design\" and versions 1 and 2", reviewer.name())
	r.quiet([]*versionNewsClaimant{merger}, mark, task.at.Add(liveSettle))
	r.held("%s, on a merged pull request, was sent nothing in the window %s's task arrived in", merger.name(), child.key)
	status, failure := merger.backward(phase.Implementing, "version 2 of the spec changed the Design section")
	if status == http.StatusOK || failure.Code != "BACKWARD_REFUSED" {
		r.fail("%s's request_backward_move to implementing = %d %s: %s, want BACKWARD_REFUSED: no role runs verifying, and a merged change never moves back", merger.name(), status, failure.Code, failure.Error)
	}
	r.note("POST /legion/v1/phase/backward as %s: %d %s: %s", merger.name(), status, failure.Code, failure.Error)
	r.holdPhase(root.key, phase.Verifying)
	r.held("%s's request_backward_move was refused %s, and %s stays in verifying", merger.name(), failure.Code, root.key)
}

// publishMerged publishes GitHub's close of member's pull request as merged, as Envoy relays the
// webhook (intake's decodePullRequest reads it), and waits for the daemon to take it.
func (r *versionNewsLive) publishMerged(member *versionNewsIssue) {
	r.t.Helper()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": r.repo, "number": strconv.Itoa(member.pr), "merged": "true",
		"merge_commit_sha": "merge-" + strings.ToLower(member.key), "head_sha": versionNewsHead(member.key), "base_ref": "main",
		"head_ref": "legion/" + member.key, "head_repo": r.repo, "title": "Approved version news " + member.key,
		"url": "https://github.com/" + r.repo + "/pull/" + strconv.Itoa(member.pr), "updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(r.repo, "/", "."), member.pr)
	eventID := r.publish(subject, "github", fmt.Sprintf("pr-%d-merged", member.pr), string(payload))
	r.await("the daemon's processed_events row of GitHub event "+eventID, versionNewsWait, func() (bool, string) {
		return r.processed("github", eventID), "not processed"
	})
	r.note("published %s: pull request #%d of %s closed merged, taken as %s", subject, member.pr, member.key, eventID)
}

// processed says whether the daemon applied source's event eventID, which the intake records in
// the transaction that applies it. No route shows it.
func (r *versionNewsLive) processed(source, eventID string) bool {
	r.t.Helper()
	var taken bool
	if err := r.st.Pool().QueryRow(context.Background(),
		"select exists(select 1 from processed_events where source = $1 and event_id = $2)", source, eventID).Scan(&taken); err != nil {
		r.fail("read the processed event %s: %v", eventID, err)
	}
	return taken
}

// A newer draft does not stop a merger when retro completes.
func (r *versionNewsLive) a7() {
	draft, control := r.trees["a7"], r.trees["a7-open"]
	implementers := []*versionNewsClaimant{r.claimant(draft.root(), claim.RoleImplementer), r.claimant(control.root(), claim.RoleImplementer)}
	r.openTree(draft)
	r.openTree(control)
	r.newVersion(draft, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.held("Dispatch stored version 2 of %s's Verification document without approval", draft.root().key)
	before := r.rt.Calls()
	mark := time.Now()
	// The completion that ends a retro rates the plan the issue ran (api.PlanRatingContract, main's
	// #4488), so each one carries a rating and its reason as a production retro's does.
	rating, reason := 4, "The plan fit the work: its steps were the steps the issue ran."
	for _, implementer := range implementers {
		if status, failure := implementer.complete(api.HandoffCompleteRequest{Summary: "the retro is written", Commit: versionNewsHead(implementer.issue),
			PlanRating: &rating, PlanReason: &reason}); status != http.StatusOK {
			r.fail("%s's completion of retro = %d %s: %s, want 200", implementer.name(), status, failure.Code, failure.Error)
		}
	}
	r.awaitPhase(draft.root().key, phase.Merging)
	r.awaitPhase(control.root().key, phase.Merging)
	r.held("both completions moved %s and %s to merging", draft.root().key, control.root().key)
	for _, tree := range []*versionNewsTree{control, draft} {
		merger := r.connect(tree.root(), claim.RoleMerger, before)
		task := merger.awaitPrompt("the merger's start task", mark)
		if versionNewsNamesCheck(task.message, draft.check) {
			r.fail("%s's start treated the unapproved check %s as news: %q", merger.name(), draft.check, task.message)
		}
		r.held("%s launched and received its merging task without approval of the draft", merger.name())
	}
}

// Step R6. In a tree with children, an approved checks-only version of the root's Verification
// document reaches the worker holding the root's phase and the root's architect, whose summary
// names it, each at the entry the daemon's start path gave it, and neither child's worker is sent a
// task, so none names the changed check, in the window the root's task arrived in.
func (r *versionNewsLive) r6() {
	tree := r.trees["r6"]
	holder, architect := r.claimant(tree.root(), claim.RoleImplementer), r.claimant(tree.root(), claim.RoleArchitect)
	children := []*versionNewsClaimant{r.claimant(tree.members[1], claim.RoleImplementer), r.claimant(tree.members[2], claim.RoleTester)}
	r.openTree(tree)
	mark := time.Now()
	r.newVersion(tree, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(tree.verification, 2)
	task := holder.awaitPrompt("the news of the root's checks", mark)
	r.note("%s was prompted:\n%s", holder.name(), task.message)
	if !versionNewsNamesCheck(task.message, tree.check) || !versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed check %s and versions 2 and 1: %q", holder.name(), versionNewsFirstLine(task.message), tree.check, task.message)
	}
	r.held("the root's checks-only approval reached %s, at entry %d of its role and given that entry, naming the changed check %s and versions 1 and 2",
		holder.name(), r.standingEntry(holder), tree.check)
	summary := architect.awaitPrompt("the root architect's summary of the root's checks", mark)
	r.note("%s was prompted:\n%s", architect.name(), summary.message)
	if !versionNewsNamesCheck(summary.message, tree.check) || !versionNewsNamesVersion(summary.message, 2) || !versionNewsNamesVersion(summary.message, 1) {
		r.fail("%s's summary names %s, want the changed check %s and versions 2 and 1: %q", architect.name(), versionNewsFirstLine(summary.message), tree.check, summary.message)
	}
	r.held("the same approval reached %s, at entry %d of its phases row and given that entry, with a summary naming the changed check %s and versions 1 and 2",
		architect.name(), r.standingEntry(architect), tree.check)
	r.quiet(children, mark, task.at.Add(liveSettle))
	r.held("%s were sent no task, so none naming %s, in the window the root's task arrived in", versionNewsNames(children), tree.check)
}

// With design approval off, a later approval sends no news. Another tree's tester passing
// starts its reviewer in the same window.
func (r *versionNewsLive) off() {
	tree, control := r.trees["off"], r.trees["off-control"]
	silent := []*versionNewsClaimant{
		r.claimant(tree.root(), claim.RoleArchitect), r.claimant(tree.root(), claim.RoleImplementer), r.claimant(tree.members[1], claim.RoleReviewer),
	}
	tester := r.claimant(control.root(), claim.RoleTester)
	for _, each := range []*versionNewsTree{tree, control} {
		r.awaitDesignOpen(each.root().key)
		r.held("the earlier work start opened the design of %s without approval", each.root().key)
	}
	key := tree.root().key
	var listed struct {
		LastSeq int64 `json:"last_seq"`
	}
	r.dispatchAgent(http.MethodGet, "/api/v1/issues/"+key, nil, http.StatusOK, &listed)
	mark := time.Now()
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.approve(tree.spec, 2)
	eventID := r.designArtifactEvent(key, "artifact.approved", listed.LastSeq, tree.spec, 2)
	r.await("the daemon's processed_events row of Dispatch event "+eventID, versionNewsWait, func() (bool, string) {
		return r.processed("dispatch", eventID), "not processed"
	})
	r.held("the daemon took in the person's approval of version 2 of %s's spec (%s)", key, eventID)
	before := r.rt.Calls()
	if status, failure := tester.complete(api.HandoffCompleteRequest{Summary: "every check passes", Verdict: "pass", Report: versionNewsReport(control.root().key, "test")}); status != http.StatusOK {
		r.fail("%s's completion with a pass = %d %s: %s, want 200", tester.name(), status, failure.Code, failure.Error)
	}
	reviewer := r.connect(control.root(), claim.RoleReviewer, before)
	task := reviewer.awaitPrompt("the control reviewer's start task", mark)
	r.held("in the same window %s's pass started %s, which was sent its task", tester.name(), reviewer.name())
	r.quiet(silent, mark, task.at.Add(liveSettle))
	r.held("under gates.design off the approved version sent %s nothing, in the window %s's task arrived in", versionNewsNames(silent), reviewer.name())
}

// designArtifactEvent returns the id that the daemon records for a version or approval event.
func (r *versionNewsLive) designArtifactEvent(key, kind string, after int64, artifact string, version int) string {
	r.t.Helper()
	var found string
	r.await(fmt.Sprintf("the %s event of version %d of %s on %s", kind, version, artifact, key), versionNewsWait, func() (bool, string) {
		var events []struct {
			ID      int64  `json:"id"`
			Type    string `json:"type"`
			Payload struct {
				ArtifactID string `json:"artifact_id"`
				Version    any    `json:"version"`
			} `json:"payload"`
		}
		r.dispatchAgent(http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=200", key, after), nil, http.StatusOK, &events)
		types := make([]string, len(events))
		for i, event := range events {
			types[i] = event.Type
			value := event.Payload.Version
			if draft, ok := value.(map[string]any); ok {
				value = draft["number"]
			}
			if number, ok := value.(float64); ok && event.Type == kind && event.Payload.ArtifactID == artifact && int(number) == version {
				found = fmt.Sprintf("dispatch-%d", event.ID)
				return true, ""
			}
		}
		return false, fmt.Sprintf("events %v", types)
	})
	return found
}
