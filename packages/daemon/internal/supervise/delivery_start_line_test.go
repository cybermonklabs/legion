package supervise

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// nextChangeAt is where the role of a next change's task starts its working copy of the
// implementer's issue: the issue's branch, which the merge moved to the head of main, and the final
// head of that merge's pull request.
var nextChangeAt = StartAt{Bookmark: "legion/LEGION-209", Base: "main", MergedHead: strings.Repeat("0", 39) + "3"}

// startLine is the line every phase task of the next change at nextChangeAt opens with
// (workingCopyLine), blank line included: the command, and the plain jj a role whose `legion` has
// no such command runs instead (startFallback).
const startLine = "Start your working copy at this change's branch before you change a file: " +
	"`legion working-copy --branch legion/LEGION-209 --base main --merged-head 0000000000000000000000000000000000000003`. " +
	fallbackLabel + `(cd "$LEGION_WORKSPACE" && jj git fetch --branch legion/LEGION-209 --branch main && ` +
	`if [ -z "$(jj log --no-graph -r '@- & legion/LEGION-209' -T commit_id)" ]; then ` +
	`w=$(jj log --no-graph -T 'commit_id ++ " "' -r '::@ ~ ::(remote_bookmarks() | present(commit_id(0000000000000000000000000000000000000003))) ~ (empty() & description(exact:""))') && ` +
	`if [ -z "$w" ]; then jj new legion/LEGION-209; else echo "The copy did not move. Push these commits, then run this again: $w" >&2; false; fi; fi)` +
	"`.\n\n"

// fallbackLabel is what the start line writes before the plain jj it gives a role whose `legion`
// has no working-copy command, up to the backtick that opens it.
const fallbackLabel = "With a `legion` that has no working-copy command: `"

// nextChangeTask is a phase task of a next change of the implementer's issue, generation 6, carrying
// the start at the issue's branch.
func nextChangeTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		StartAt: nextChangeAt}
}

// opensWith says whether sent opens with line.
func opensWith(sent, line string) bool { return strings.HasPrefix(sent, line) }

// Every phase task of a next change's generation opens with the line that starts its role's working
// copy at the issue's branch, at every send and on every claim of the issue: the daemon moves no
// working copy, and it cannot tell which of the generation's tasks a role's copy has seen, so each
// carries the command, and a copy already at the branch is not moved again
// (workspace.StartAtBranch). The implementer's task carries it, so does the tester's task of the
// same generation after the implementer's turn ran, and so does a send of the implementer's task
// again after a busy answer. A task that names no start, and a task of no phase, open with no such
// line: the daemon adds none for them.
func TestEveryTaskOfANextChangesGenerationOpensWithItsStartLine(t *testing.T) {
	implementer, tester := twoClaimsOfOneIssue(t)

	implementer.conn.SetStreaming(true)
	implementer.conn.FailPrompt(busyRefusal())
	implementer.must(nextChangeTask())
	implementer.conn.FailPrompt(nil)
	implementer.conn.SetStreaming(false)
	implementer.mustQuiet(StreamTurnEnd{Claim: testToken})
	sends := implementer.wantPrompts(2)
	implementer.must(StreamTurnStart{Claim: testToken})
	implementer.must(StreamPromptResult{Claim: testToken, DeliveryID: sends[1].DeliveryID, AgentInvoked: true, Status: "completed"})

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the next change", Phase: phase.Testing, Generation: 6, StartAt: nextChangeAt})

	for name, sent := range map[string]string{
		"the implementer's first send":                     sends[0].Message,
		"the implementer's send again after a busy answer": sends[1].Message,
		"the tester's, after the implementer's turn ran":   tester.wantPrompts(1)[0].Message,
	} {
		if !opensWith(sent, startLine) || strings.Count(sent, "legion working-copy") != 1 {
			t.Fatalf("%s task of the next change was sent %q, want it to open with %q and name no other command", name, sent, startLine)
		}
	}

	for _, tc := range []struct {
		name    string
		deliver RequestDeliver
	}{
		{name: "a phase task that names no start", deliver: RequestDeliver{Claim: testToken, Task: "implement the change", Phase: phase.Implementing, Generation: 6}},
		{name: "a task of no phase that names a start", deliver: RequestDeliver{Claim: testToken, Task: "a message", StartAt: nextChangeAt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.restart()
			h.reach(StateReady)
			h.must(tc.deliver)
			if sent := h.wantPrompts(1)[0]; sent.Message != tc.deliver.Task {
				t.Fatalf("sent %q, want the task as it was queued, %q, with no start line", sent.Message, tc.deliver.Task)
			}
		})
	}
}

// The start line is the only thing a next change's task asks of its working copy, and the role
// runs it: the send itself asks the runtime for nothing.
func TestANextChangesTaskAsksTheRuntimeForNothing(t *testing.T) {
	h := newHarness(t)
	h.restart()
	h.reach(StateReady)
	before := len(h.rt.Methods())

	h.must(nextChangeTask())

	if asked := h.rt.Methods()[before:]; len(asked) != 0 {
		t.Fatalf("the next change's task asked the runtime %v, want nothing: the role starts its copy in its own turn", asked)
	}
	if sent := h.wantPrompts(1)[0]; sent.Message != startLine+"implement the next change" {
		t.Fatalf("sent %q, want the start line and then the task", sent.Message)
	}
}

// restoredStartTask is a daemon restarted over a ready claim that holds a task of a next change
// whose prompt no agent acknowledged (Delivery.DeliveredAt zero). The restart arms its question
// over the task (askFirst), as over every unconfirmed task it restores. The agent is in a turn of
// its own, an Envoy message's, so it answers a prompt busy.
func restoredStartTask(t *testing.T) *harness {
	t.Helper()
	restored := queuedClaim()
	restored.State, restored.Generation = StateReady, 3
	restored.Session, restored.SessionFile = session, sessionFile
	restored.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	restored.Pending = &Delivery{ID: "outbox:47", Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		QueuedAt: epoch, StartAt: nextChangeAt}
	h := newBareHarness(t)
	if err := h.store.PutClaim(h.ctx, restored); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutDelivery(h.ctx, testToken, *restored.Pending); err != nil {
		t.Fatalf("seed the restored delivery: %v", err)
	}
	h.conns.Register(testToken, h.conn)
	h.conn.SetStreaming(true)
	h.conn.FailPrompt(busyRefusal())
	h.start(restored)
	return h
}

// After a restart, a next change's task whose prompt no agent acknowledged is never confirmed by a
// turn the agent started by itself: the agent never read it, and its confirmation would retire a
// task whose start of the working copy nobody ran (unsentStart). So the question the restart left
// (askFirst) never takes the agent's turn for the task's, at either place it could: the send the
// ready makes, and a turn's start seen before anything was sent. The task stays unconfirmed, and
// its send at the end of the agent's own turn, with the start line, is what its own turn confirms.
func TestARestartNeverConfirmsANextChangesTaskNoPromptCarriedByATurnOfTheAgentsOwn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first Event
	}{
		{name: "the ready's send finds the agent in a turn of its own", first: RequestReady{Claim: testToken, Generation: 3, Session: session}},
		{name: "a turn of the agent's own starts before anything is sent", first: StreamTurnStart{Claim: testToken}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := restoredStartTask(t)

			h.must(tc.first)

			if stored, ok := h.store.delivery(testToken); !ok || !stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after %s = %+v (held %t), want outbox:47 unconfirmed: no prompt of it was acknowledged", tc.name, stored, ok)
			}
			h.wantState(StateWorking)

			h.conn.FailPrompt(nil)
			h.conn.SetStreaming(false)
			h.mustQuiet(StreamTurnEnd{Claim: testToken})

			prompts := h.prompts()
			if len(prompts) == 0 {
				t.Fatal("the end of the agent's own turn sent nothing, want the task")
			}
			sent := prompts[len(prompts)-1]
			if sent.DeliveryID != h.pending().ID || sent.Message != startLine+"implement the next change" {
				t.Fatalf("the send at the end of the agent's own turn = %+v, want the task behind its start line under its pending id", sent)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if stored, ok := h.store.delivery(testToken); !ok || stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after the turn its send started = %+v (held %t), want it confirmed", stored, ok)
			}
		})
	}
}

// startFallbackOf is the plain jj the start line of a next change's task at at gives a role whose
// `legion` has no working-copy command, cut from the line as workingCopyLine composes it: what
// stands between fallbackLabel and the backtick that ends the line's last sentence.
func startFallbackOf(t *testing.T, at StartAt) string {
	t.Helper()
	line := workingCopyLine(Delivery{Phase: phase.Implementing, StartAt: at})
	_, rest, labelled := strings.Cut(line, fallbackLabel)
	fallback, _, closed := strings.Cut(rest, "`.\n\n")
	if !labelled || !closed || fallback == "" {
		t.Fatalf("the start line %q gives no plain jj after %q", line, fallbackLabel)
	}
	return fallback
}

// A role whose image's `legion` has no working-copy command, in a pod the release before made,
// runs the plain jj its start line gives (startFallback) in the issue's working copy of a real jj
// layout as provisioning leaves it (fixturegit.IssueLayout), with the jj on the test's PATH. After a
// squash merge moved the issue's branch to main's new head, a copy that holds no work origin lacks
// starts there: its parent is the branch's commit. Run again, on the branch with an edit not
// committed, the line changes nothing and the edit stays. Once the branch moves on again while the
// copy holds a commit not pushed and an edit not committed, the line moves nothing, fails naming
// the commit, and the commit and the edit are where they were.
//
// The faults it catches are a line that leaves work behind or refuses a clean start, each seen
// failing a check below with the scratch run of the same commands: a left-behind revset that
// subtracts the copy's own ancestry (`::@ ~ ::(@ | …)`) moves the copy in the last case, whose files
// then lack the edit; one that leaves out the merged head refuses the first start, naming the merged
// pull request's own commit; and one with no read of the copy's parent refuses the second run,
// naming the edit's working-copy commit.
func TestTheStartLinesPlainJJStartsTheCopyOnlyWhereItLeavesNoWork(t *testing.T) {
	t.Parallel()
	const branch = "legion/LEGION-209"
	l := fixturegit.NewIssueLayout(t, branch, "legion-209")
	jj := func(args ...string) string {
		t.Helper()
		return l.Do(l.Issue, append(append([]string{l.JJ}, args...), "--color=never", "-R", l.Issue)...)
	}
	parent := func() string {
		t.Helper()
		return jj("log", "--no-graph", "-r", "@-", "-T", "commit_id", "--ignore-working-copy")
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(l.Issue, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	holds := func(name, content string) bool {
		got, err := os.ReadFile(filepath.Join(l.Issue, name))
		return err == nil && string(got) == content
	}

	write("work.txt", "the change's work\n")
	jj("commit", "-m", "the change's work")
	jj("bookmark", "set", branch, "-r", "@-")
	jj("git", "push", "--bookmark", branch)
	mergedHead := l.Head(branch)
	merged := l.SquashMerge(branch, "main")
	fallback := startFallbackOf(t, StartAt{Bookmark: branch, Base: "main", MergedHead: mergedHead})

	if out, err := l.Shell(fallback); err != nil || parent() != merged || !holds("work.txt", "the change's work\n") {
		t.Fatalf("the start line's plain jj after the squash merge = %v (%s), the copy's parent %s; want the copy started at %s, the branch's head, which holds the merged work",
			err, out, parent(), merged)
	}
	const afterStart = "an edit after the start\n"
	write("after-start.txt", afterStart)
	if out, err := l.Shell(fallback); err != nil || parent() != merged || !holds("after-start.txt", afterStart) {
		t.Fatalf("the start line's plain jj run again on the branch = %v (%s), the copy's parent %s; want nothing changed: the copy on %s and its edit kept",
			err, out, parent(), merged)
	}

	write("unpushed.txt", "a commit not pushed\n")
	jj("commit", "-m", "a commit not pushed")
	unpushed := parent()
	const edit = "an edit not committed\n"
	write("wip.txt", edit)
	l.Push(l.Push(l.Commit("main", map[string]string{"later.txt": "a later change\n"}, "a later change"), "main"), branch)
	out, err := l.Shell(fallback)
	if err == nil || !strings.Contains(out, "The copy did not move.") || !strings.Contains(out, unpushed) {
		t.Fatalf("the start line's plain jj over a commit not pushed and an edit not committed = %v (%s), want it refused, naming %s", err, out, unpushed)
	}
	if parent() != unpushed || !holds("wip.txt", edit) || !holds("unpushed.txt", "a commit not pushed\n") || !holds("after-start.txt", afterStart) {
		t.Fatalf("after the refused start the copy's parent is %s, want %s, the commit not pushed, with the edit and every file where they were", parent(), unpushed)
	}
}
