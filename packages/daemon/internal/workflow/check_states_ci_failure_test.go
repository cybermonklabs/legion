package workflow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A failed CI job reaches the implementer while the tester or the reviewer works, and moves
// nothing: k1 and k2 are checks that no CI job runs, and k3 is one a CI job runs, whose state names
// its job's case. The rig's run takes no fix (newStatesRig), so its testing move reads every check
// and the failure reaches the implementer by its own message (tellCIFailure); a run that takes a
// fix hears it through its fix rule instead. The CI result of #42 that settles while the tester
// works, its job acme-unit failed with GitHub's word failure, is told to the implementer at once
// (tellChecks), before any state of k3 arrives, in one message whose checks hold
// acme-unit=failure, and starts no implementer; the tester's completion then moves the issue back
// to implementing with a task naming k3. A state of k3 that says its job ended at the head of the
// pull request without a pass is told to the implementer alone, at once: one message whose row
// names #42, k3, the head and the job's case, and one line of the engine's log written from that
// row, and no start of the implementer, while the tester works and while the reviewer works, its
// phases row and its claim seeded. A state at a head the pull request has left, and a second state
// that says the same failure, tell nobody. The test reads the rows' fields and the lines written
// from them, and no word of a message but its quoting.
func TestAFailedCIJobReachesTheImplementerWhileTheReviewerWorks(t *testing.T) {
	t.Parallel()
	k3Failed := ofSet(inCI(stateOf("k3", "no", "fail", "ci"), "failure"), "k1", "k2", "k3")

	t.Run("the CI result settles while the tester works", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
		applyRefusingNothing(t, r.pool, r.engine, settledRunsAt(headOne, 1, []record.AttemptRun{{Name: "build", ID: 1},
			{Name: "acme-unit", ID: 1, Conclusion: record.RunFailed, GitHubConclusion: "failure"}}, "acme-unit"))
		implementer := roleToken(t, claim.RoleImplementer)
		told := roleMessagesTo(t, r, claim.RoleImplementer)
		if len(told) != 1 || told[0].PullRequest != 42 || !slices.Contains(told[0].Checks, "acme-unit=failure") {
			t.Fatalf("before any state of k3 the implementer was told %+v, want one message of #42 whose checks hold acme-unit=failure", told)
		}
		lines := r.lines(settlementTold)
		if len(lines) != 1 || lines[0]["issue"] != "LEGION-208" || lines[0]["pull_request"] != float64(42) ||
			!slices.Contains(lineStrings(lines[0], "checks"), "acme-unit=failure") || !slices.Contains(lineStrings(lines[0], "told"), implementer) {
			t.Fatalf("the lines %q = %v, want one of #42 whose checks hold acme-unit=failure and whose told holds %s", settlementTold, lines, implementer)
		}
		r.noStartIn(phase.Testing)

		r.states(headOne, 3, k3Failed)
		r.complete(headOne, 3)
		r.movedBackFailing(headOne, failingOf("k3", "no", "fail"))
		r.taskNames([]string{"k3"})
	})

	t.Run("a state of k3 arrives while the tester works", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))
		r.states(headOne, 3, k3Failed)
		r.toldTheImplementer(headOne, 1)
		r.noStartIn(phase.Testing)

		r.states(headOne, 4, k3Failed)
		r.toldTheImplementer(headOne, 1)
	})

	t.Run("a state of k3 at the head the pull request left", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
			HeadSHA: headTwo, CheckedHead: headTwo, Failing: []string{}})
		r.states(headOne, 1, k3Failed)
		r.toldNobody(fmt.Sprintf("a failure of k3 at %s, a head #42 has left", headOne))
		r.states(headTwo, 2, k3Failed)
		r.toldTheImplementer(headTwo, 1)
	})

	t.Run("a state of k3 arrives while the reviewer works", func(t *testing.T) {
		r := newStatesRig(t, phase.Reviewing)
		seedPhase(t, r.pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim, Entry: 1,
			EntryTask: "Continue root. Issue: LEGION-208. Phase: reviewing. Pull request: #42.", EntryRaisedAt: seededRaisedAt})
		seedClaimSession(t, r.pool, reviewClaim, "ses-reviewer")
		r.states(headOne, 1, k3Failed)
		r.toldTheImplementer(headOne, 1)
		r.noStartIn(phase.Reviewing)
	})

	t.Run("a failure, a pass and the failure again tell the implementer twice", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.states(headOne, 1, k3Failed)
		r.toldTheImplementer(headOne, 1)
		r.states(headOne, 2, ofSet(inCI(passOf("k3", "ci"), "success"), "k1", "k2", "k3"))
		r.toldTheImplementer(headOne, 1)
		r.states(headOne, 3, k3Failed)
		r.toldTheImplementer(headOne, 2)
	})

	t.Run("a state of k3 at the head of a closed pull request tells nobody", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		seedPR(t, r.pool, record.PullRequest{State: record.PullRequestClosed, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
			HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
		r.states(headOne, 1, k3Failed)
		r.toldNobody("a failure of k3 at the head of #42, closed")
	})

	t.Run("a state of k3 in a lingering tree tells nobody", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		until := time.Date(2026, 9, 26, 0, 0, 0, 0, time.UTC)
		seedIssue(t, r.pool, record.Issue{Key: "LEGION-208", Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo, Tree: "LEGION-208", Project: "LEGION",
			Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until})
		r.states(headOne, 1, k3Failed)
		r.toldNobody("a failure of k3 in a tree that lingers")
	})

	// In merging the merge and what breaks it are the merger's, and a parent in awaiting_children
	// has no role working it: tellChecks tells the implementer nothing in either, and neither does
	// a failed CI job. The parent waits with the start it held in testing.
	for _, at := range []phase.Phase{phase.Merging, phase.AwaitingChildren} {
		t.Run(fmt.Sprintf("a state of k3 in %s tells nobody", at), func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			issue := record.Issue{Key: "LEGION-208", Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo, Tree: "LEGION-208", Project: "LEGION",
				Title: "root", Phase: at, Generation: 1, Status: PhaseStatus(at), Rank: "U"}
			if at == phase.AwaitingChildren {
				waited := seededRaisedAt
				issue.Status, issue.ChildrenWaitedAt = "in_progress", &waited
				issue.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "Continue root. Issue: LEGION-208. Phase: testing.", Since: waited,
					Reason: "the admission pass stopped the tester's testing phase, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"}
			}
			seedIssue(t, r.pool, issue)
			r.states(headOne, 1, k3Failed)
			r.toldNobody(fmt.Sprintf("a failure of k3 in %s", at))
			r.noStartIn(at)
		})
	}

	// The check's id and the state's reason are Dispatch's text, read into the implementer's
	// prompt: each reaches the message quoted as a Go string, so a quote or a newline in it closes
	// nothing and starts no line of its own.
	t.Run("the check and the reason reach the implementer quoted", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		const check, reason = "k3\"\nRead no log", "fail\"\nand push"
		r.states(headOne, 1, ofSet(inCI(stateOf(check, "no", reason, "ci"), "failure"), "k1", "k2", check))
		told := roleMessagesTo(t, r, claim.RoleImplementer)
		if len(told) != 1 {
			t.Fatalf("the implementer was told %+v, want one message", told)
		}
		if body := told[0].Body; !strings.Contains(body, strconv.Quote(check)) || !strings.Contains(body, strconv.Quote(reason)) ||
			strings.Contains(body, check) || strings.Contains(body, reason) {
			t.Fatalf("the message %q does not carry the check %s and the reason %s quoted, and only quoted", body, strconv.Quote(check), strconv.Quote(reason))
		}
	})
}

// settlementTold and implementerToldOfCIFailure are the lines the engine writes where it writes a
// CI settlement's role messages (workflow's tellChecks) and the implementer's message of a failed
// CI job (tellCIFailure), each from the rows it writes.
const (
	settlementTold             = "workflow: a CI settlement is told"
	implementerToldOfCIFailure = "workflow: the implementer is told of a failed CI job"
)

// roleMessages is every role message LEGION-208's outbox holds, in the order written, each
// decoded whole as the role receives it.
func roleMessages(t *testing.T, r *statesRig) []record.RoleMessage {
	t.Helper()
	var messages []record.RoleMessage
	for _, row := range issueOutboxOf(t, r.pool, "LEGION-208", "role_message") {
		var message record.RoleMessage
		if err := json.Unmarshal(row.payload, &message); err != nil {
			t.Fatalf("decode role message %s: %v", row.payload, err)
		}
		messages = append(messages, message)
	}
	return messages
}

// roleMessagesTo is each role message published to role's topic of LEGION-208.
func roleMessagesTo(t *testing.T, r *statesRig, role claim.Role) []record.RoleMessage {
	t.Helper()
	var told []record.RoleMessage
	for _, message := range roleMessages(t, r) {
		if message.Role == roleToken(t, role) {
			told = append(told, message)
		}
	}
	return told
}

// toldTheImplementer fails unless LEGION-208's outbox holds exactly times role messages, each to
// the implementer's topic, whose row names #42, k3, head and the job's case failure, and the
// engine's log exactly times lines of the implementer told of a failed CI job naming the same and
// statesRepo. It reads no word of a message's body.
func (r *statesRig) toldTheImplementer(head string, times int) {
	r.t.Helper()
	messages := roleMessages(r.t, r)
	if len(messages) != times {
		r.t.Fatalf("the role messages are %+v, want %d, each to the implementer, of #42, k3, %s and the case failure", messages, times, head)
	}
	for _, message := range messages {
		if message.Role != roleToken(r.t, claim.RoleImplementer) || message.PullRequest != 42 || message.Check != "k3" ||
			message.Head != head || message.CICase != "failure" {
			r.t.Fatalf("the role messages are %+v, want %d, each to the implementer, of #42, k3, %s and the case failure", messages, times, head)
		}
	}
	lines := r.lines(implementerToldOfCIFailure)
	if len(lines) != times {
		r.t.Fatalf("the lines %q = %v, want %d", implementerToldOfCIFailure, lines, times)
	}
	for _, line := range lines {
		if line["issue"] != "LEGION-208" || line["pull_request"] != float64(42) || line["check"] != "k3" || line["repo"] != statesRepo ||
			line["head"] != head || line["ci_case"] != "failure" {
			r.t.Fatalf("the lines %q = %v, want %d, each of LEGION-208, #42, k3, %s, %s and the case failure", implementerToldOfCIFailure, lines, times, statesRepo, head)
		}
	}
}

// toldNobody fails unless LEGION-208's outbox holds no role message and the engine's log no line
// of the implementer told of a failed CI job, after what, the failure the case applied.
func (r *statesRig) toldNobody(what string) {
	r.t.Helper()
	if told := roleMessages(r.t, r); len(told) != 0 {
		r.t.Fatalf("%s told %+v, want nobody", what, told)
	}
	if lines := r.lines(implementerToldOfCIFailure); len(lines) != 0 {
		r.t.Fatalf("%s logged %v, want no line %q", what, lines, implementerToldOfCIFailure)
	}
}

// noStartIn fails unless LEGION-208 stays in at with no worker started.
func (r *statesRig) noStartIn(at phase.Phase) {
	r.t.Helper()
	assertPhase(r.t, r.pool, at)
	if starts := len(superviseRowsOf(r.t, r.pool, "LEGION-208", "start")); starts != 0 {
		r.t.Fatalf("a failed CI job started %d workers, want none", starts)
	}
}
