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
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// Step A2. Each reviewer's task cites its root spec's design requirement, and the setup approval
// approves each tree's spec at version 1. A new version that changes that requirement leaves
// version 1 approved, and while the reviewer is in a turn the person approves it. The reviewer's
// task waits behind that turn, the daemon sending its connection nothing, and once the driver ends
// the turn the task arrives naming `Design` and the two versions, and not the `Summary` that did
// not change. The issue stays in reviewing until the reviewer's request_backward_move, which moves
// it to implementing. The in-run negative: a second tree whose spec did not change was sent
// nothing, in the window the reviewer's task arrived in.
//
// The first five checks hold on a daemon from before the change as well, through the base's
// versions of the seams that read and record its approvals (versionNewsApprovals,
// versionNewsRegisterForApproval); the sixth, the task queued behind the turn, is the run's first
// one-approval check, where the negative control fails.
func (r *versionNewsLive) a2() {
	tree, unmoved := r.trees["a2"], r.trees["a2-unmoved"]
	key := tree.root().key
	reviewer := r.claimant(tree.root(), claim.RoleReviewer)
	others := []*versionNewsClaimant{r.claimant(unmoved.root(), claim.RoleReviewer), r.claimant(unmoved.root(), claim.RoleArchitect)}
	r.openTree(tree)
	r.openTree(unmoved)
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	if approved := r.approvals(key); approved[record.DesignStepSpec] != 1 {
		r.fail("after version 2 of %s's spec its approvals are %s, want version 1 of the spec approved", key, versionNewsApprovalWords(approved))
	}
	r.held("version 2 of %s's spec, changing its Design section, left version 1 approved", key)
	reviewer.startTurn()
	r.held("%s is in a turn", reviewer.name())
	mark := time.Now()
	r.approve(tree.spec, 2)
	r.awaitApprovals(key, "version 2 of "+key+"'s spec approved", func(approved map[record.DesignStep]int) bool {
		return approved[record.DesignStepSpec] == 2
	})
	r.held("the person's approval of version 2 approved it")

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
	r.holdPhase(key, phase.Reviewing)
	r.held("%s stays in reviewing after the task (%s)", key, liveSettle)
	status, failure := reviewer.backward(phase.Implementing, "version 2 of the spec changed the Design section this review read")
	if status != http.StatusOK {
		r.fail("%s's request_backward_move to implementing = %d %s: %s, want 200", reviewer.name(), status, failure.Code, failure.Error)
	}
	r.awaitPhase(key, phase.Implementing)
	r.held("%s's request_backward_move moved %s to implementing", reviewer.name(), key)
	r.quiet(others, mark, task.at.Add(liveSettle))
	r.held("%s, whose spec did not change, were sent nothing in the window the reviewer's task arrived in", versionNewsNames(others))
}

// Step A1. A root at admitted holds a Verification document and its plan, whose one task's first
// step is the implementer's, an implementation step, so its start waits for a person's approval of
// both documents. One approval request names both; while the root's task waits for approval the
// daemon's approvals list both documents with neither approved; one approval of the spec approves
// both and starts the implementer; and a new version of the Verification document that no person
// approves leaves both approved at version 1 and the implementer at work.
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
	r.await("task a of "+key+" waiting for approval, with neither document approved", versionNewsWait, func() (bool, string) {
		wait := ""
		for _, task := range r.tasks(key) {
			if task.ID == "a" {
				wait = task.Wait
			}
		}
		approved := r.approvals(key)
		spec, specListed := approved[record.DesignStepSpec]
		criteria, criteriaListed := approved[record.DesignStepCriteria]
		// "approval" is record.StepWaitApproval, the word the state serves for the wait.
		return wait == "approval" && specListed && criteriaListed && spec == 0 && criteria == 0,
			fmt.Sprintf("task a waits for %q; approvals %s", wait, versionNewsApprovalWords(approved))
	})
	r.held("before the approval %s's task a waits for approval, and its approvals list criteria and spec with neither approved", key)
	before := r.rt.Calls()
	r.approve(tree.spec, 1)
	approved := r.awaitApprovals(key, "both documents of "+key+" approved at version 1", func(approved map[record.DesignStep]int) bool {
		return approved[record.DesignStepCriteria] == 1 && approved[record.DesignStepSpec] == 1
	})
	r.held("one approval of the spec approved both documents: approvals %s", versionNewsApprovalWords(approved))
	implementer := r.connect(tree.root(), claim.RoleImplementer, before)
	r.held("the approval started %s, which was launched and brought to ready", implementer.name())
	r.newVersion(tree, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	approved = r.approvals(key)
	state := r.d.claim(implementer.token).State
	if approved[record.DesignStepCriteria] != 1 || approved[record.DesignStepSpec] != 1 || !supervise.SaidReady(supervise.ClaimState(state)) {
		r.fail("after version 2 of the Verification document the approvals are %s and %s stands %s, want both approved at version 1 and the implementer at work",
			versionNewsApprovalWords(approved), implementer.name(), state)
	}
	r.held("version 2 of the Verification document, which no person approved, left the approvals at version 1 (%s) and %s at work (%s)",
		versionNewsApprovalWords(approved), implementer.name(), state)
}

// Step A3. Two trees, each with both documents approved at version 1, each task citing its spec's
// design requirement. An answer to the open ask block in the implementing root's spec, the whole of
// its next version, which Dispatch approves by carrying the person's approval to it, changes no
// block of the work, so it sends the implementer and the tree's architect nothing; in the same
// window a checks-only version of the accepting root's Verification document, approved, reaches the
// root architect, which holds that root, and the root stays in accepting. A checks-only version of
// the implementing root's Verification document then reaches that tree's architect alone: no task
// cites a check, so its implementer is sent nothing.
func (r *versionNewsLive) a3() {
	accepting, implementing := r.trees["a3-accepting"], r.trees["a3-implementing"]
	owner := r.claimant(accepting.root(), claim.RoleArchitect)
	implementer := r.claimant(implementing.root(), claim.RoleImplementer)
	implementingArchitect := r.claimant(implementing.root(), claim.RoleArchitect)
	silent := []*versionNewsClaimant{implementer, implementingArchitect}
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
	r.awaitApprovals(key, "the answer's version 2 of "+key+"'s spec approved", func(approved map[record.DesignStep]int) bool {
		return approved[record.DesignStepSpec] == 2
	})
	r.held("the answer to the ask block wrote version 2 of %s's spec, which Dispatch approved by carrying the person's approval, and the daemon records it approved", key)

	r.newVersion(accepting, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(accepting.verification, 2)
	task := owner.awaitPrompt("the news of the accepting root's checks", mark)
	r.note("%s was prompted:\n%s", owner.name(), task.message)
	if !versionNewsNamesCheck(task.message, accepting.check) || !strings.Contains(task.message, accepting.root().key) ||
		!versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's task names %s, want the changed check %s of %s and versions 2 and 1: %q",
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
	summary := implementingArchitect.awaitPrompt("the implementing root architect's summary of its checks", mark)
	r.note("%s was prompted:\n%s", implementingArchitect.name(), summary.message)
	if !versionNewsNamesCheck(summary.message, implementing.check) || !versionNewsNamesVersion(summary.message, 2) || !versionNewsNamesVersion(summary.message, 1) {
		r.fail("%s's summary names %s, want the changed check %s and versions 2 and 1: %q",
			implementingArchitect.name(), versionNewsFirstLine(summary.message), implementing.check, summary.message)
	}
	r.quiet([]*versionNewsClaimant{implementer}, mark, summary.at.Add(liveSettle))
	r.held("the implementing root's checks-only approval reached %s, naming the changed check %s and versions 1 and 2, and %s, whose task cites no check, "+
		"was sent nothing in the window the summary arrived in", implementingArchitect.name(), implementing.check, implementer.name())
}

// Step A5. The tester, whose task cites the root spec's design requirement, is in a turn when a
// version of the spec that changes that requirement is approved; the task that carries the news
// waits behind that turn. In that same turn the tester completes with a pass, and its turn ends.
// The tester is sent nothing, since its phase is over, and the reviewer the pass starts is prompted
// with a start task naming `Design` and the two versions. In a second tree, a5-child, whose child's
// task cites no block, a checks-only version of the root's Verification document is approved: it
// reaches the root's architect, whose summary names it, and the reviewer the child tester's pass
// then starts is prompted with a start task that names no check and no change at all, since a
// change of the checks reaches no task. The child stands in a tree of its own, under a root waiting
// at admitted, since a root in testing with an open child waits in awaiting_children
// (dispatch://INFRA-3320 R9) and its tester's pass is refused there.
func (r *versionNewsLive) a5() {
	tree := r.trees["a5"]
	key := tree.root().key
	tester := r.claimant(tree.root(), claim.RoleTester)
	r.openTree(tree)
	tester.startTurn()
	r.held("%s is in a turn", tester.name())
	mark := time.Now()
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.approve(tree.spec, 2)
	queued := r.awaitQueued(tester, mark)
	r.held("the news of version 2 is queued behind %s's open turn (delivery %s)", tester.name(), queued.ID)
	id, version := r.writeHandoff(key, "test", tester.session)
	before := r.rt.Calls()
	status, failure := tester.complete(api.HandoffCompleteRequest{Summary: "every check passes", Verdict: "pass", HandoffID: id, HandoffVersion: version})
	if status != http.StatusOK {
		r.fail("%s's completion with a pass = %d %s: %s, want 200", tester.name(), status, failure.Code, failure.Error)
	}
	tester.endTurn()
	r.awaitPhase(key, phase.Reviewing)
	r.held("%s completed with a pass in that turn, and %s moved to reviewing", tester.name(), key)
	reviewer := r.connect(tree.root(), claim.RoleReviewer, before)
	task := reviewer.awaitPrompt("the reviewer's start task", mark)
	r.note("%s was prompted:\n%s", reviewer.name(), task.message)
	if !strings.Contains(task.message, `"Design"`) || !versionNewsNamesVersion(task.message, 2) || !versionNewsNamesVersion(task.message, 1) {
		r.fail("%s's start task names %s, want the changed section \"Design\" and versions 2 and 1: %q", reviewer.name(), versionNewsFirstLine(task.message), task.message)
	}
	r.held("%s's start task names the changed section \"Design\" and versions 1 and 2", reviewer.name())
	r.quiet([]*versionNewsClaimant{tester}, mark, task.at.Add(liveSettle))
	r.held("%s, whose phase ended before its task could go, was sent nothing in the window the reviewer's task arrived in", tester.name())

	other := r.trees["a5-child"]
	child := other.members[1]
	childTester := r.claimant(child, claim.RoleTester)
	otherArchitect := r.claimant(other.root(), claim.RoleArchitect)
	r.openTree(other)
	mark = time.Now()
	r.newVersion(other, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.approve(other.verification, 2)
	summary := otherArchitect.awaitPrompt("the root architect's summary of its checks", mark)
	r.note("%s was prompted:\n%s", otherArchitect.name(), summary.message)
	if !versionNewsNamesCheck(summary.message, other.check) || !versionNewsNamesVersion(summary.message, 2) || !versionNewsNamesVersion(summary.message, 1) {
		r.fail("%s's summary names %s, want the changed check %s and versions 2 and 1: %q", otherArchitect.name(), versionNewsFirstLine(summary.message), other.check, summary.message)
	}
	id, version = r.writeHandoff(child.key, "test", childTester.session)
	before = r.rt.Calls()
	if status, failure := childTester.complete(api.HandoffCompleteRequest{Summary: "every check passes", Verdict: "pass", HandoffID: id, HandoffVersion: version}); status != http.StatusOK {
		r.fail("%s's completion with a pass = %d %s: %s, want 200", childTester.name(), status, failure.Code, failure.Error)
	}
	r.awaitPhase(child.key, phase.Reviewing)
	r.held("version 2 of %s's checks, approved, reached %s with a summary naming %s; %s then completed with a pass, and %s moved to reviewing",
		other.root().key, otherArchitect.name(), other.check, childTester.name(), child.key)
	childReviewer := r.connect(child, claim.RoleReviewer, before)
	start := childReviewer.awaitPrompt("the child reviewer's start task", mark)
	r.note("%s was prompted:\n%s", childReviewer.name(), start.message)
	// A change list shows as a "Checks:" line or as the news's own opening words. A bare check id
	// is not read: it can stand inside a UUID the task prints.
	names := func(message string) bool {
		return strings.Contains(message, "Checks:") || strings.Contains(message, "The approved design of")
	}
	if names(start.message) {
		r.fail("%s's start task names a change; want none, since a change of %s's checks reaches no task: %q", childReviewer.name(),
			other.root().key, start.message)
	}
	r.held("%s's start task names no check and no change: a change of %s's checks reaches its architect and no task, where the same read finds "+
		"\"Design\" in %s's", childReviewer.name(), other.root().key, reviewer.name())
}

// writeHandoff records the handoff of key's phase word under session on Dispatch's own route, as
// `dispatch handoff-write` does, and returns the record's id and version.
func (r *versionNewsLive) writeHandoff(key, word, session string) (string, int) {
	r.t.Helper()
	r.dispatchAgent(http.MethodPost, "/api/v1/issues/"+key+"/handoffs/"+word, map[string]any{
		"actor": map[string]string{"kind": "session", "id": session},
		"body":  fmt.Sprintf("{\"schemaVersion\": 1, \"phase\": %q, \"issue\": %q, \"summary\": \"every check passes\"}\n", word, key),
	}, http.StatusCreated, nil)
	var latest struct {
		ID      string `json:"id"`
		Version int    `json:"version"`
	}
	r.dispatchAgent(http.MethodGet, "/api/v1/issues/"+key+"/handoffs/"+word+"/latest", nil, http.StatusOK, &latest)
	if latest.ID == "" || latest.Version < 1 {
		r.fail("the %s handoff of %s reads back as %+v", word, key, latest)
	}
	r.note("POST /api/v1/issues/%s/handoffs/%s as session %s: version %d (id %s)", key, word, session, latest.Version, latest.ID)
	return latest.ID, latest.Version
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

// Step A7. Two trees in retro, each with both documents approved at version 1. A checks-only
// version of the first one's Verification document, which no person approves yet, is a draft: both
// implementers complete retro, both mergers are launched in one window, the draft holding neither,
// and neither is sent news in that window. The person's approval of the draft then reaches the
// first tree's architect, whose summary names the changed check, and neither merger: no task cites
// a check, so a change of the checks reaches the root's architect alone.
func (r *versionNewsLive) a7() {
	drafted, other := r.trees["a7"], r.trees["a7-open"]
	implementers := []*versionNewsClaimant{r.claimant(drafted.root(), claim.RoleImplementer), r.claimant(other.root(), claim.RoleImplementer)}
	r.note("%s", r.approveTree(drafted))
	r.note("%s", r.approveTree(other))
	r.newVersion(drafted, record.DesignStepCriteria, versionNewsCheck, versionNewsCheckAgain, 2)
	r.note("version 2 of %s's Verification document, which no person approves yet, is a draft", drafted.root().key)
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
	r.awaitPhase(drafted.root().key, phase.Merging)
	r.awaitPhase(other.root().key, phase.Merging)
	r.held("both retros completed, and %s and %s are in merging", drafted.root().key, other.root().key)
	mergers := []*versionNewsClaimant{r.connect(drafted.root(), claim.RoleMerger, before), r.connect(other.root(), claim.RoleMerger, before)}
	r.held("the mergers of %s, whose Verification document holds a draft, and of %s were both launched and brought to ready in the window the retros' "+
		"completions opened", drafted.root().key, other.root().key)
	var last time.Time
	for _, merger := range mergers {
		start := merger.awaitPrompt("the merger's start task", mark)
		if start.at.After(last) {
			last = start.at
		}
	}
	time.Sleep(time.Until(last.Add(liveSettle)))
	for _, merger := range mergers {
		for _, prompt := range merger.since(mark) {
			if versionNewsNamesCheck(prompt.message, drafted.check) || strings.Contains(prompt.message, "The approved design of") {
				r.fail("%s was sent news while the draft stood unapproved: %q", merger.name(), prompt.message)
			}
		}
	}
	r.held("neither merger was sent news in that window: the draft is no approved version")
	architect := r.claimant(drafted.root(), claim.RoleArchitect)
	mark = time.Now()
	r.approve(drafted.verification, 2)
	summary := architect.awaitPrompt("the root architect's summary of the approved checks", mark)
	r.note("%s was prompted:\n%s", architect.name(), summary.message)
	if !versionNewsNamesCheck(summary.message, drafted.check) || !versionNewsNamesVersion(summary.message, 2) || !versionNewsNamesVersion(summary.message, 1) {
		r.fail("%s's summary names %s, want the changed check %s and versions 2 and 1: %q", architect.name(), versionNewsFirstLine(summary.message), drafted.check, summary.message)
	}
	r.held("the approval of version 2 reached %s with a summary naming the changed check %s and versions 1 and 2", architect.name(), drafted.check)
	r.quiet(mergers, mark, summary.at.Add(liveSettle))
	r.held("neither merger was sent the approved version, in the window %s's summary arrived in: a change of the checks reaches no task", architect.name())
}

// Step R6. In a tree with children, version 2 of the root's spec, changing its design requirement,
// is approved. It reaches the root's implementer, which holds the root in retro and whose task cites
// that requirement, and the root's architect, whose summary names it, each at the entry the daemon's
// start path gave it; it reaches the implementing child's implementer, whose task cites it too; and
// the testing child's tester, whose task cites no block, is sent no task in the window the others'
// tasks arrived in.
func (r *versionNewsLive) r6() {
	tree := r.trees["r6"]
	holder, architect := r.claimant(tree.root(), claim.RoleImplementer), r.claimant(tree.root(), claim.RoleArchitect)
	citing, silent := r.claimant(tree.members[1], claim.RoleImplementer), r.claimant(tree.members[2], claim.RoleTester)
	r.note("%s", r.approveTree(tree))
	mark := time.Now()
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.approve(tree.spec, 2)
	names := func(text string) bool {
		return strings.Contains(text, `"Design"`) && versionNewsNamesVersion(text, 2) && versionNewsNamesVersion(text, 1)
	}
	task := holder.awaitPrompt("the news of the root's spec", mark)
	r.note("%s was prompted:\n%s", holder.name(), task.message)
	if !names(task.message) {
		r.fail("%s's task names %s, want the changed section \"Design\" and versions 2 and 1: %q", holder.name(), versionNewsFirstLine(task.message), task.message)
	}
	r.held("the root's approved spec reached %s, whose task cites its design requirement, at entry %d of its role and given that entry, naming \"Design\" and versions 1 and 2",
		holder.name(), r.standingEntry(holder))
	summary := architect.awaitPrompt("the root architect's summary of the root's spec", mark)
	r.note("%s was prompted:\n%s", architect.name(), summary.message)
	if !names(summary.message) {
		r.fail("%s's summary names %s, want the changed section \"Design\" and versions 2 and 1: %q", architect.name(), versionNewsFirstLine(summary.message), summary.message)
	}
	r.held("the same approval reached %s, at entry %d of its phases row and given that entry, with a summary naming \"Design\" and versions 1 and 2",
		architect.name(), r.standingEntry(architect))
	childTask := citing.awaitPrompt("the news of the root's spec", mark)
	r.note("%s was prompted:\n%s", citing.name(), childTask.message)
	if !names(childTask.message) {
		r.fail("%s's task names %s, want the changed section \"Design\" and versions 2 and 1: %q", citing.name(), versionNewsFirstLine(childTask.message), childTask.message)
	}
	r.held("the same approval reached %s, whose task cites the root's design requirement too, at entry %d of its role, naming \"Design\" and versions 1 and 2",
		citing.name(), r.standingEntry(citing))
	seen := task.at
	if childTask.at.After(seen) {
		seen = childTask.at
	}
	r.quiet([]*versionNewsClaimant{silent}, mark, seen.Add(liveSettle))
	r.held("%s, whose task cites no block, was sent no task in the window the others' tasks arrived in", silent.name())
}

// Step off. A second daemon, on a configuration and a database of its own, requires no approval.
// Each root's architect gives its plan again with register_plan, which takes it as the plan its tree
// runs on, and no person is asked for anything. A new version of one tree's spec, which the person
// approves and the daemon takes in, sends no holder of that tree anything, though the root's task
// and its child's cite the requirement it changes, in the window in which the other tree's tester
// passes and the reviewer that pass starts is sent its task.
func (r *versionNewsLive) off() {
	tree, control := r.trees["off"], r.trees["off-control"]
	silent := []*versionNewsClaimant{
		r.claimant(tree.root(), claim.RoleArchitect), r.claimant(tree.root(), claim.RoleImplementer), r.claimant(tree.members[1], claim.RoleReviewer),
	}
	tester := r.claimant(control.root(), claim.RoleTester)
	for _, each := range []*versionNewsTree{tree, control} {
		key := each.root().key
		taken := r.registerPlan(r.claimant(each.root(), claim.RoleArchitect), each)
		running := ""
		for _, task := range taken.Plan.Tasks {
			if task.ID == "a" && len(task.Running) == 1 {
				running = fmt.Sprintf("the %s at %s %d", task.Running[0].Role, task.Running[0].Kind, task.Running[0].Place)
			}
		}
		if taken.Plan.Version != 1 || running == "" {
			r.fail("register_plan of %s's plan took version %d with tasks %+v, want version 1 with task a running", key, taken.Plan.Version, taken.Plan.Tasks)
		}
		if approved := r.approvals(key); len(approved) != 0 {
			r.fail("GET /legion/v1/state lists %s's approvals %s, want none: under gates.design off no approval is required", key, versionNewsApprovalWords(approved))
		}
		r.held("under gates.design off the architect's register_plan took version 1 of %s's plan, its task a running (%s), and the state lists no approval: "+
			"no person was asked", key, running)
	}
	key := tree.root().key
	after := r.lastSeq(key)
	mark := time.Now()
	r.newVersion(tree, record.DesignStepSpec, versionNewsDesign, versionNewsDesignAgain, 2)
	r.approve(tree.spec, 2)
	eventID := r.documentEvent(key, after, "artifact.approved", tree.spec, 2)
	r.await("the daemon's processed_events row of Dispatch event "+eventID, versionNewsWait, func() (bool, string) {
		return r.processed("dispatch", eventID), "not processed"
	})
	r.held("the daemon took in the person's approval of version 2 of %s's spec (%s)", key, eventID)
	id, version := r.writeHandoff(control.root().key, "test", tester.session)
	before := r.rt.Calls()
	if status, failure := tester.complete(api.HandoffCompleteRequest{Summary: "every check passes", Verdict: "pass", HandoffID: id, HandoffVersion: version}); status != http.StatusOK {
		r.fail("%s's completion with a pass = %d %s: %s, want 200", tester.name(), status, failure.Code, failure.Error)
	}
	reviewer := r.connect(control.root(), claim.RoleReviewer, before)
	task := reviewer.awaitPrompt("the control reviewer's start task", mark)
	r.held("in the same window %s's pass started %s, which was sent its task", tester.name(), reviewer.name())
	r.quiet(silent, mark, task.at.Add(liveSettle))
	r.held("under gates.design off the approved version sent %s nothing, in the window %s's task arrived in", versionNewsNames(silent), reviewer.name())
}
