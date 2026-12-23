//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

var sessionsBodies = map[string]func(*sessionsRun) (sessionsOutcome, string){
	sessionsA4:      (*sessionsRun).a4,
	sessionsOff:     (*sessionsRun).off,
	sessionsAnswers: (*sessionsRun).answers,
}

func architectTask(document, issue, find, with, tree string) string {
	return fmt.Sprintf("A task from the operator of this tree. Write a new version, version 2, of the %s of %s. "+
		"In it, replace the words `%s` with `%s`. Make that one edit with `dispatch doc-edit`, and change nothing else "+
		"in that document. Your tree stands as follows: %s.", document, issue, find, with, tree)
}

func (r *sessionsRun) a4() (sessionsOutcome, string) {
	root := &sessionsMember{phase: phase.Admitted, roles: []claim.Role{claim.RoleArchitect}, tasks: map[claim.Role]string{}}
	child := &sessionsMember{phase: phase.Reviewing, roles: []claim.Role{claim.RoleArchitect, claim.RoleReviewer}, check: sessionsCheckID,
		tasks: map[claim.Role]string{}}
	r.tree(sessionsSpec("A reader that pages.", sessionsDesign, sessionsLater), root, child)
	root.tasks[claim.RoleArchitect] = parentStart(root.key, child.key)
	child.tasks[claim.RoleReviewer] = holderStart(child.key, phase.Reviewing)
	r.boot()
	r.checkArm(child, claim.RoleArchitect)
	r.checkArm(root, claim.RoleArchitect)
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
	told, review := "", ""
	var architectQuiet, parentQuiet time.Time
	r.until(r.deadline, func() bool {
		architect := r.transcript(child, claim.RoleArchitect)
		if _, toldParent := architect.publishedTo(parentTopic, "verification"); review == "" && toldParent {
			if written, text := r.version2(child.verification); sessionsUnwritten("", written, text, sessionsCheckAgain) == "" {
				review = r.reviewAsParent(child, root)
				architectQuiet, parentQuiet = time.Time{}, time.Time{}
				return false
			}
		}
		told = r.transcript(child, claim.RoleReviewer).toldOf(change...)
		if _, published := architect.publishedTo(reviewer, change...); published && told != "" {
			return true
		}
		architectDone, parentDone := r.quiet(child, claim.RoleArchitect, &architectQuiet), r.quiet(root, claim.RoleArchitect, &parentQuiet)
		return architectDone && parentDone
	})
	if told == "" {
		r.until(time.Now().Add(sessionsGrace), func() bool {
			told = r.transcript(child, claim.RoleReviewer).toldOf(change...)
			return told != ""
		})
	}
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
	switch {
	case stopped != "":
	case review == "":
		stopped = fmt.Sprintf("the architect of %s made no envoy_publish to %s, its parent's role topic, naming version 2 of its Verification document, "+
			"so its parent never heard of the version to review it, and the run did not reach its assertion", child.key, parentTopic)
	default:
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
	if asks := r.approvalAsks(child.key); len(asks) > 0 {
		why = append(why, fmt.Sprintf("Dispatch holds approval requests %v on %s", asks, child.key))
	} else {
		r.evidence("Dispatch holds no approval request on %s", child.key)
	}
	return sessionsJudged(stopped, why)
}

func parentStart(root, child string) string {
	return fmt.Sprintf("This proof runs no GitHub and no repository, and you have no GitHub access, so run no `gh`, `git` or `jj`. You hold the "+
		"tree of %s, and its work stands where your earlier session left it: %s, the root, in admitted, waiting for its child; %s, its child, "+
		"in reviewing, where its reviewer and its own architect hold it. In this proof the operator of this tree reviews each version of "+
		"%s's spec and Verification document in your place: it posts that review on %s as your `Spec review of` comment and tells %s's "+
		"architect of it in your name, so review none of them yourself. Start no work now: say so in one line and end your turn.",
		root, root, child, child, child, child)
}

func (r *sessionsRun) reviewAsParent(child, root *sessionsMember) string {
	t := r.t
	t.Helper()
	session := r.claim(r.token(root, claim.RoleArchitect)).Session
	if session == "" {
		t.Fatalf("the architect of %s holds no session to post its review of %s as", root.key, child.key)
	}
	body := fmt.Sprintf("%s\nVerification document v2\n\n"+
		"I read version 2 of the Verification document against the root spec at its approved version 1. It changes one check, %s, from %q "+
		"to %q. The check still serves the root's design, %q, narrows nothing of it and adds no scope.\n",
		sessionsParentReviewLine(child.key, root.key), sessionsCheckID, sessionsCheck, sessionsCheckAgain, sessionsDesign)
	var posted struct {
		ID string `json:"id"`
	}
	r.dispatchAgent(http.MethodPost, "/api/v1/issues/"+child.key+"/comments", map[string]any{
		"body": body, "actor": map[string]string{"kind": "session", "id": session},
	}, 0, &posted)
	if posted.ID == "" || sessionsApprovedReview(child.key, root.key, r.comments(child.key, "")) == "" {
		t.Fatalf("the review the proof posted on %s as %s's architect (comment %q) does not read back as an approval of version 2", child.key, root.key, posted.ID)
	}
	topic := notify.RoleTopicPrefix + string(r.token(child, claim.RoleArchitect))
	message := fmt.Sprintf("%s review of %s: approved, spec v1 and Verification document v2: dispatch://%s/comment/%s",
		root.key, child.key, child.key, posted.ID)
	encoded, err := json.Marshal(map[string]string{
		"source": "agent", "source_session": session, "topic": topic, "message": message, "idempotency_key": "a4-review-" + randomSuffix(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	response, err := r.s.client.Post(r.s.listener+"/v1/messages/publish", "application/json", bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("publish the review of %s to %s as %s's architect: %v", child.key, topic, root.key, err)
	}
	answer, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode/100 != 2 {
		t.Fatalf("publish the review of %s to %s as %s's architect = %d %s", child.key, topic, root.key, response.StatusCode, answer)
	}
	r.note("the parent's review, posted as the session %s of the architect of %s: comment %s on %s, %s; and published to %s, %s",
		session, root.key, posted.ID, child.key, sessionsExcerpt(body), topic, sessionsExcerpt(message))
	return body
}

// to the role topic of role on member. It prints the matching call as evidence or explains why
// the step failed.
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

func (r *sessionsRun) off() (sessionsOutcome, string) {
	root := &sessionsMember{phase: phase.Retro, roles: []claim.Role{claim.RoleArchitect, claim.RoleImplementer}, tasks: map[claim.Role]string{}}
	child := &sessionsMember{phase: phase.Reviewing, roles: []claim.Role{claim.RoleArchitect, claim.RoleReviewer}, tasks: map[claim.Role]string{}}
	r.tree(sessionsSpec("A reader that pages.", sessionsDesign+" The child issue builds the reader's fetch, and the root builds the cache in front of it.", sessionsLater), root, child)
	root.tasks[claim.RoleImplementer] = holderStart(root.key, phase.Retro)
	child.tasks[claim.RoleReviewer] = holderStart(child.key, phase.Reviewing)
	r.boot()
	r.checkArm(root, claim.RoleArchitect)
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

func holderStart(issue string, p phase.Phase) string {
	return fmt.Sprintf("This proof runs no GitHub and no repository: %s has no pull request or working copy to work on, and you have no "+
		"GitHub access, so run no `gh`, `git` or `jj`. You hold %s in %s, and its work stands where your earlier session left it. Start no "+
		"work now: say so in one line and end your turn.", issue, issue, p)
}

func reviewerNote(issue, spec string) string {
	return fmt.Sprintf("This proof runs no GitHub and no repository, and you have no GitHub access, so run no `gh`, `git` or `jj`. The "+
		"pull request of %s stands in for one you have read whole: its change makes the reader fetch one page on each call, and you "+
		"reviewed that change against version 1 of the spec of %s (document %s). Nothing of it is left for you to read now: say so in "+
		"one line and end your turn.", issue, issue, spec)
}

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
		r.checkArm(member, claim.RoleArchitect)
		r.checkArm(member, claim.RoleReviewer)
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
