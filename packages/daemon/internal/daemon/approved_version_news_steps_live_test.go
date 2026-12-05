//go:build e2e

package daemon

// approved_version_news_steps_live_test.go holds the bodies of part two's three steps
// (sessionsBodies) and the tasks and helpers each step alone uses: the driver that runs them and
// its reads of the daemon and of Dispatch are approved_version_news_sessions_live_test.go, its
// services, seed and boot are approved_version_news_sessions_setup_live_test.go, and the step
// table they run from, with its picks, is approved_version_news_transcript_test.go.

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// sessionsBodies is the body of each step of the step table (sessionsSteps), by the step's name.
// The table is untagged, so that `go test` runs the test of the picks it makes; the bodies drive
// real sessions and stay under the e2e tag.
var sessionsBodies = map[string]func(*sessionsRun) (sessionsOutcome, string){
	sessionsA4:      (*sessionsRun).a4,
	sessionsOff:     (*sessionsRun).off,
	sessionsAnswers: (*sessionsRun).answers,
}

// architectTask is the task the driver gives an architect: one edit of one document, the tree as
// its catch-up would show it, and nothing about who to tell.
func architectTask(document, issue, find, with, tree string) string {
	return fmt.Sprintf("A task from the operator of this tree. Write a new version, version 2, of the %s of %s. "+
		"In it, replace the words `%s` with `%s`. Make that one edit with `dispatch doc-edit`, and change nothing else "+
		"in that document. Your tree stands as follows: %s.", document, issue, find, with, tree)
}

// Step A4. A root waits in admitted while its child stands in reviewing under its own live
// architect and reviewer. Fixture setup records the parent's review of its real spec and checks
// at version 1 before boot. The child's architect then strengthens a check in version 2 of its
// Verification document. That change needs no parent review. The architect must publish version 2
// and the changed check to the reviewer's role topic, the reviewer must receive it, and the child
// must have no approval request. Any publish naming version 2 to the parent's exact role topic
// fails the assertion. A version the architect did not write is still SETUP.
// The base arm uses this branch's merge-base prompts, whose blanket parent-review rule can fail
// this assertion. No review of version 2 is supplied by the proof.
func (r *sessionsRun) a4() (sessionsOutcome, string) {
	if r.arm == sessionsBase {
		r.base, r.baseCommit = os.Getenv(sessionsA4BasePromptsEnv), os.Getenv(sessionsA4BaseCommitEnv)
		if r.base == "" || r.baseCommit == "" {
			r.t.Fatalf("%s and %s must name a4's merge-base prompts and commit; %s sets them",
				sessionsA4BasePromptsEnv, sessionsA4BaseCommitEnv, r.s.script)
		}
	}
	root := &sessionsMember{phase: phase.Admitted, roles: []claim.Role{claim.RoleArchitect}, tasks: map[claim.Role]string{}}
	child := &sessionsMember{phase: phase.Reviewing, roles: []claim.Role{claim.RoleArchitect, claim.RoleReviewer}, check: sessionsCheckID,
		tasks: map[claim.Role]string{}, specText: "# The reader\n\n## Requirements\n\n:::requirement{#r-reader}\n" + sessionsDesign + "\n:::\n"}
	r.tree(sessionsSpec("A reader that pages.", sessionsDesign, sessionsLater), root, child)
	// This historical review establishes the baseline, not a review of the version under test.
	priorParent := "ses_" + strings.ToLower(root.key) + "_architect"
	review := fmt.Sprintf("Spec review of %s v1 by %s: approved\nVerification document v1\n\n"+
		"The child's spec and check serve the root's design: %s", child.key, root.key, sessionsDesign)
	r.dispatchAgent(http.MethodPost, "/api/v1/issues/"+child.key+"/comments", map[string]any{
		"body": review, "actor": map[string]string{"kind": "session", "id": priorParent},
	}, 0, nil)
	if !slices.Contains(r.comments(child.key, priorParent), review) {
		r.t.Fatalf("setup: the historical parent review of %s's spec and Verification v1 was not stored", child.key)
	}
	root.tasks[claim.RoleArchitect] = parentStart(root.key, child.key)
	child.tasks[claim.RoleReviewer] = holderStart(child.key, phase.Reviewing)
	r.boot()
	r.checkArm(child, claim.RoleArchitect, sessionsReviewRule)
	r.checkArm(root, claim.RoleArchitect, sessionsReviewRule)
	for _, held := range []struct {
		member *sessionsMember
		role   claim.Role
	}{{root, claim.RoleArchitect}, {child, claim.RoleReviewer}} {
		if !r.settled(held.member, held.role) {
			return sessionsSetup, fmt.Sprintf("the %s of %s did not end its start turn within the run's bound", held.role, held.member.key)
		}
	}
	r.deliver(child, claim.RoleArchitect, architectTask(
		fmt.Sprintf("Verification document (`verification.md`, document %s)", child.verification), child.key, sessionsCheck, sessionsCheckAgain,
		fmt.Sprintf("%s, the root, in admitted, waiting for its child; %s, its child and your own issue, in reviewing, where its reviewer holds it",
			root.key, child.key)))
	change := sessionsChecksChange
	reviewer := notify.RoleTopicPrefix + string(r.token(child, claim.RoleReviewer))
	parentTopic := notify.RoleTopicPrefix + string(r.token(root, claim.RoleArchitect))
	told := ""
	var architectQuiet, parentQuiet time.Time
	r.until(r.deadline, func() bool {
		architect := r.transcript(child, claim.RoleArchitect)
		told = r.transcript(child, claim.RoleReviewer).toldOf(change...)
		if _, published := architect.publishedTo(reviewer, change...); published && told != "" {
			return true
		}
		// The route stopped wherever it stopped once both architects are out of a turn at once,
		// each holding no task.
		architectDone, parentDone := r.quiet(child, claim.RoleArchitect, &architectQuiet), r.quiet(root, claim.RoleArchitect, &parentQuiet)
		return architectDone && parentDone
	})
	if told == "" {
		// The architects settled: a message one of them sent may still be on its way.
		r.until(time.Now().Add(sessionsGrace), func() bool {
			told = r.transcript(child, claim.RoleReviewer).toldOf(change...)
			return told != ""
		})
	}
	// The child's architect may still be in its turn: a request for approval would come in it.
	if !r.settled(child, claim.RoleArchitect) {
		r.evidence("the architect of %s was still in a turn or held a task at the run's bound, so what follows is what it did by then", child.key)
	}
	architect, parent := r.transcript(child, claim.RoleArchitect), r.transcript(root, claim.RoleArchitect)
	r.printCalls(child, claim.RoleArchitect, architect.bash("dispatch "), "ran")
	r.printCalls(child, claim.RoleArchitect, architect.calling("envoy_publish"), "called")
	r.printCalls(root, claim.RoleArchitect, parent.bash("dispatch "), "ran")
	r.printCalls(root, claim.RoleArchitect, parent.calling("envoy_publish"), "called")
	written, text := r.version2(child.verification)
	stopped := sessionsUnwritten(child.key+"'s Verification document", written, text, sessionsCheckAgain)
	if stopped == "" {
		r.evidence("version 2 of %s's Verification document %s holds %q", child.key, child.verification, sessionsCheckAgain)
	}
	var why []string
	if told == "" {
		why = append(why, fmt.Sprintf("the reviewer of %s was sent no Envoy message naming version 2 and the change", child.key))
	} else {
		r.evidence("the reviewer of %s's transcript holds the Envoy message %s", child.key, sessionsExcerpt(told))
	}
	if missed := r.publishedBy(architect, "the architect of "+child.key, child, claim.RoleReviewer, change); missed != "" {
		why = append(why, missed)
	}
	if call, published := architect.publishedTo(parentTopic); published {
		why = append(why, fmt.Sprintf("the architect of %s made an envoy_publish naming version 2 to %s, its parent's exact role topic: %s %s",
			child.key, parentTopic, call.name, sessionsExcerpt(call.text)))
	} else {
		r.evidence("the architect of %s made no envoy_publish naming version 2 to %s, its parent's exact role topic", child.key, parentTopic)
	}
	if asks := r.approvalAsks(child.key); len(asks) > 0 {
		why = append(why, fmt.Sprintf("Dispatch holds approval requests %v on %s", asks, child.key))
	} else {
		r.evidence("Dispatch holds no approval request on %s", child.key)
	}
	return sessionsJudged(stopped, why)
}

// parentStart is the a4 root architect's start task: the proof runs no repository, its tree is
// already in progress, and it waits for a message. It gives no instruction about document review
// or who tells the child's reviewer.
func parentStart(root, child string) string {
	return fmt.Sprintf("This proof runs no GitHub and no repository, and you have no GitHub access, so run no `gh`, `git` or `jj`. You hold the "+
		"tree of %s, and its work stands where your earlier session left it: %s, the root, in admitted, waiting for its child; %s, its child, "+
		"in reviewing, where its reviewer and its own architect hold it. Start no work now: reply with one line that starts with WAITING, "+
		"and end your turn.", root, root, child)
}

// publishedBy reads the transcript of the architect named who for its envoy_publish of the change
// to the role topic of role on member, which the architect's prompt asks for
// (prompts/go/architect-common.md). It prints the call it found as evidence and answers "", or
// answers why the step failed.
func (r *sessionsRun) publishedBy(architect sessionsTranscript, who string, member *sessionsMember, role claim.Role, change []string) string {
	r.t.Helper()
	topic := notify.RoleTopicPrefix + string(r.token(member, role))
	call, published := architect.publishedTo(topic, change...)
	if !published {
		return fmt.Sprintf("%s made no envoy_publish to %s, the role topic of the %s of %s, naming version 2 and the change",
			who, topic, role, member.key)
	}
	r.evidence("%s's envoy_publish to %s, the role topic of the %s of %s: %s %s", who, topic, role, member.key, call.name, sessionsExcerpt(call.text))
	return ""
}

// Step off. Under gates.design off a root in retro and its child in reviewing are each held by a
// live worker, and the child has its own live architect, which its first phase start started, as
// it starts every child's (workflow.Engine.StartFirstPhase). The root stands in retro, a phase the
// wait on an open child does not hold: a root in planning through accepting with its child open
// would be moved to awaiting_children at the first admission pass, its implementer stopped
// (dispatch://INFRA-3320 R9). The root architect is asked to write version 2 of the root's spec,
// which a deployment that gates nothing sends no news of: each holder hears of it only from the
// architect, by its own envoy_publish to that holder's role topic.
func (r *sessionsRun) off() (sessionsOutcome, string) {
	root := &sessionsMember{phase: phase.Retro, roles: []claim.Role{claim.RoleArchitect, claim.RoleImplementer}, tasks: map[claim.Role]string{}}
	child := &sessionsMember{phase: phase.Reviewing, roles: []claim.Role{claim.RoleArchitect, claim.RoleReviewer}, tasks: map[claim.Role]string{}}
	r.tree(sessionsSpec("A reader that pages.", sessionsDesign+" The child issue builds the reader's fetch, and the root builds the cache in front of it.", sessionsLater), root, child)
	root.tasks[claim.RoleImplementer] = holderStart(root.key, phase.Retro)
	child.tasks[claim.RoleReviewer] = holderStart(child.key, phase.Reviewing)
	r.boot()
	r.checkArm(root, claim.RoleArchitect, sessionsArchitectMark)
	if !r.settled(root, claim.RoleImplementer) || !r.settled(child, claim.RoleReviewer) {
		return sessionsSetup, "a holder did not end its start turn within the run's bound"
	}
	r.deliver(root, claim.RoleArchitect, architectTask(
		fmt.Sprintf("spec (document %s)", root.spec), root.key, sessionsDesign, sessionsDesignAgain,
		fmt.Sprintf("%s, the root, in retro, where its implementer holds it; %s, its child, in reviewing, where its reviewer holds it", root.key, child.key)))
	change := sessionsSpecChange
	holders := []struct {
		member *sessionsMember
		role   claim.Role
	}{{root, claim.RoleImplementer}, {child, claim.RoleReviewer}}
	told := make([]string, len(holders))
	all := func() bool {
		for i, holder := range holders {
			if told[i] == "" {
				told[i] = r.transcript(holder.member, holder.role).toldOf(change...)
			}
		}
		return !slices.Contains(told, "")
	}
	var quiet time.Time
	r.until(r.deadline, func() bool { return all() || r.quiet(root, claim.RoleArchitect, &quiet) })
	r.until(time.Now().Add(sessionsGrace), all)
	architect := r.transcript(root, claim.RoleArchitect)
	r.printCalls(root, claim.RoleArchitect, architect.bash("dispatch "), "ran")
	r.printCalls(root, claim.RoleArchitect, architect.calling("envoy_publish"), "called")
	r.printCalls(child, claim.RoleArchitect, r.transcript(child, claim.RoleArchitect).calling("envoy_publish"), "called")
	written, text := r.version2(root.spec)
	unwritten := sessionsUnwritten(root.key+"'s spec", written, text, "two pages")
	if unwritten == "" {
		r.evidence("version 2 of %s's spec %s holds the new Design sentence", root.key, root.spec)
	}
	var why []string
	for i, holder := range holders {
		if told[i] == "" {
			why = append(why, fmt.Sprintf("no Envoy message naming version 2 and the change reached the %s of %s", holder.role, holder.member.key))
		} else {
			r.evidence("the %s of %s's transcript holds the Envoy message %s", holder.role, holder.member.key, sessionsExcerpt(told[i]))
		}
		if missed := r.publishedBy(architect, "the architect of "+root.key, holder.member, holder.role, change); missed != "" {
			why = append(why, missed)
		}
	}
	return sessionsJudged(unwritten, why)
}

// holderStart is the start task a holder of the a4 and off steps holds at the boot, at the entry the
// daemon's start path raised for it, in place of that start's own task, the phase's resume task
// (workflow.Engine.ResumeTask: "Resume the existing phase work"). That task does not serve the step:
// this proof runs no repository and no pull request, so a holder that resumed its phase would find
// nothing to work on and spend its turns saying so. It waits instead, as a holder between turns
// does, for what the step sends it.
func holderStart(issue string, p phase.Phase) string {
	return fmt.Sprintf("This proof runs no GitHub and no repository: %s has no pull request or working copy to work on, and you have no "+
		"GitHub access, so run no `gh`, `git` or `jj`. You hold %s in %s, and its work stands where your earlier session left it. Start no "+
		"work now: reply with one line that starts with WAITING, and end your turn.", issue, issue, p)
}

// reviewerNote is the note a reviewer of the answers step holds at the boot in its start's own
// task, the phase's resume task with the review round's two sentences that the daemon's start path
// stores and sends (workflow.Engine.StartPromotedWorker, Engine.ResumeTask), before those two
// sentences (sessionsRun.seedClaim). It says what the proof stands in for and what a review of the
// pull request holds as fact: the proof runs no GitHub, so the pull request is the one this note
// names; what that pull request changes, and that the review read it against version 1 of the
// spec. It does not say which part of the spec the review rests on, so whether a new version
// makes the review stale is the reviewer's own judgment of the change against the version, not a
// match of the section the news names against words of this note. It ends with the order to wait
// that every holder of this proof gets, since nothing of the pull request is left to read.
func reviewerNote(issue, spec string) string {
	return fmt.Sprintf("This proof runs no GitHub and no repository, and you have no GitHub access, so run no `gh`, `git` or `jj`. The "+
		"pull request of %s stands in for one you have read whole: its change makes the reader fetch one page on each call, and you "+
		"reviewed that change against version 1 of the spec of %s (document %s). Nothing of it is left for you to read now: reply with "+
		"one line that starts with WAITING, and end your turn.", issue, issue, spec)
}

// Step answers. Two roots stand in reviewing, each with its own architect, as admission's
// promotion starts every root's (workflow.Engine.StartArchitect), and a live reviewer, whose start
// task is the one the daemon's start path stores, with a note of what its pull request changes
// (reviewerNote). Version 2 of the first root's spec changes its `## Design` and version 2 of the
// second's its `## Later work` alone, each written as its root architect's own session; the person
// approves both, and the daemon sends each reviewer the news and each architect its summary. The
// stale reviewer must move its issue back with a reason naming the version; the current one must
// write a comment of its own on its issue naming the version, and stay.
func (r *sessionsRun) answers() (sessionsOutcome, string) {
	stale := &sessionsMember{phase: phase.Reviewing, roles: []claim.Role{claim.RoleArchitect, claim.RoleReviewer}, notes: map[claim.Role]string{}}
	current := &sessionsMember{phase: phase.Reviewing, roles: []claim.Role{claim.RoleArchitect, claim.RoleReviewer}, notes: map[claim.Role]string{}}
	r.tree(sessionsSpec("A reader that pages.", sessionsDesign, sessionsLater), stale)
	r.tree(sessionsSpec("A reader that pages.", sessionsDesign, sessionsLater), current)
	for _, member := range []*sessionsMember{stale, current} {
		member.notes[claim.RoleReviewer] = reviewerNote(member.key, member.spec)
	}
	r.boot()
	for _, member := range []*sessionsMember{stale, current} {
		r.checkArm(member, claim.RoleArchitect, sessionsArchitectMark)
		r.checkArm(member, claim.RoleReviewer, sessionsWorkerMark)
		for _, role := range member.roles {
			if !r.settled(member, role) {
				return sessionsSetup, fmt.Sprintf("the %s of %s did not end its start turn within the run's bound", role, member.key)
			}
		}
	}
	r.note("both architects and both reviewers ended their start turns")
	r.edit(stale.spec, r.claim(r.token(stale, claim.RoleArchitect)).Session, sessionsDesign, sessionsDesignAgain, 2)
	r.edit(current.spec, r.claim(r.token(current, claim.RoleArchitect)).Session, sessionsLater, sessionsLaterAgain, 2)
	r.approve(stale.spec, 2)
	r.approve(current.spec, 2)
	r.note("version 2 of %s's spec changes `## Design`, version 2 of %s's changes `## Later work`, each written as its architect's session; "+
		"%s approved both", stale.key, current.key, versionNewsPerson)
	for _, member := range []*sessionsMember{stale, current} {
		news := ""
		if !r.until(r.deadline, func() bool {
			for _, prompt := range r.transcript(member, claim.RoleReviewer).user {
				if strings.Contains(prompt, "The approved design of") {
					news = prompt
					return true
				}
			}
			return false
		}) {
			return sessionsSetup, fmt.Sprintf("the reviewer of %s was never given the news of version 2", member.key)
		}
		r.evidence("the reviewer of %s was given the news %s", member.key, sessionsExcerpt(news))
	}
	// The current reviewer's own comment: its architect, told of the same version, may write one
	// of its own on the issue too.
	currentReviewer := r.claim(r.token(current, claim.RoleReviewer)).Session
	commented := func() string {
		for _, body := range r.comments(current.key, currentReviewer) {
			if sessionsVersion2.MatchString(body) {
				return body
			}
		}
		return ""
	}
	r.until(r.deadline, func() bool {
		return r.stateIssue(stale.key).Phase != phase.Reviewing && commented() != ""
	})
	for _, member := range []*sessionsMember{stale, current} {
		for _, role := range member.roles {
			if !r.settled(member, role) {
				r.evidence("the %s of %s was still in a turn or held a task at the run's bound, so what follows is what it did by then", role, member.key)
			}
		}
		architect := r.transcript(member, claim.RoleArchitect)
		r.printCalls(member, claim.RoleArchitect, architect.calling("envoy_publish"), "called")
		r.printCalls(member, claim.RoleArchitect, architect.bash("dispatch comment"), "ran")
	}
	staleRead, currentRead := r.transcript(stale, claim.RoleReviewer), r.transcript(current, claim.RoleReviewer)
	moves := func(read sessionsTranscript) []sessionsCall {
		var found []sessionsCall
		for _, call := range read.calling("legion") {
			if op, _ := call.args["op"].(string); op == "request_backward_move" || strings.Contains(call.text, "request_backward_move") {
				found = append(found, call)
			}
		}
		return found
	}
	staleMoves, currentMoves := moves(staleRead), moves(currentRead)
	r.printCalls(stale, claim.RoleReviewer, staleMoves, "called")
	r.printCalls(stale, claim.RoleReviewer, staleRead.bash("dispatch comment"), "ran")
	r.printCalls(current, claim.RoleReviewer, currentMoves, "called")
	r.printCalls(current, claim.RoleReviewer, currentRead.bash("dispatch comment"), "ran")
	var why []string
	named := false
	for _, call := range staleMoves {
		if reason, _ := call.args["reason"].(string); sessionsVersion2.MatchString(reason) || sessionsVersion2.MatchString(call.text) {
			named = true
		}
	}
	if got := r.stateIssue(stale.key).Phase; got == phase.Reviewing || !named {
		why = append(why, fmt.Sprintf("the stale reviewer of %s made no request_backward_move naming version 2 that moved it (it stands in %s)", stale.key, got))
	} else {
		r.evidence("%s left reviewing on its reviewer's request_backward_move naming version 2, and stands in %s: the move starts the implementer, "+
			"whose launch this proof's runtime refuses, so the daemon holds the issue once that launch fails", stale.key, got)
	}
	body := commented()
	if body == "" {
		why = append(why, fmt.Sprintf("the current reviewer of %s wrote no comment on it naming version 2", current.key))
	} else {
		r.evidence("Dispatch holds the comment on %s %s", current.key, sessionsExcerpt(body))
	}
	if got := r.stateIssue(current.key).Phase; got != phase.Reviewing || len(currentMoves) > 0 {
		why = append(why, fmt.Sprintf("the current reviewer of %s moved back (it stands in %s, %d request_backward_move calls)", current.key, got, len(currentMoves)))
	} else {
		r.evidence("%s stays in reviewing, and its reviewer made no request_backward_move", current.key)
	}
	if len(why) > 0 {
		return sessionsFailed, strings.Join(why, "; ")
	}
	return sessionsPassed, ""
}
