package supervise

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var nextChangeAt = StartAt{Bookmark: "legion/LEGION-209", Base: "main", MergedHead: strings.Repeat("0", 39) + "3"}

const startLine = "Start your working copy at this change's branch before you change a file: " +
	"`if legion working-copy --help 2>/dev/null | grep -E '^[[:space:]]*--from[[:space:]]' >/dev/null; then " +
	"legion working-copy --branch legion/LEGION-209 --base main --merged-head 0000000000000000000000000000000000000003; else "

func nextChangeTask() RequestDeliver {
	return RequestDeliver{Claim: testToken, Task: "implement the next change", Phase: phase.Implementing, Generation: 6,
		StartAt: nextChangeAt}
}

func opensWith(sent, line string) bool { return strings.HasPrefix(sent, line) }

// The step that prepares the branch receives the next-change preparation command on every send. A
// reader's carried delivery can still hold the old metadata, but that does not assign branch writes.
func TestOnlyTheStepThatPreparesTheNextChangeGetsBranchPreparation(t *testing.T) {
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
	if sent := tester.wantPrompts(1)[0].Message; sent != "test the next change" {
		t.Errorf("the tester was sent %q, want its task without a branch preparation command", sent)
	}
	planner := Delivery{Phase: phase.Planning, Task: "plan the next change", StartAt: nextChangeAt}
	if sent, _ := planner.message(Claim{Role: claim.RolePlanner}, false); sent != planner.Task {
		t.Errorf("the planner was sent %q, want its task without a branch preparation command", sent)
	}
	custom := Delivery{Phase: phase.Step, Task: "implement the next change", StartAt: nextChangeAt}
	if sent, _ := custom.message(Claim{Role: "coder"}, false); sent != custom.Task {
		t.Errorf("the custom role was sent %q without a stored implementation mark", sent)
	}
	custom.StartAt.PreparesBranch = true
	if sent, _ := custom.message(Claim{Role: "coder"}, false); !opensWith(sent, startLine) {
		t.Errorf("the custom implementation role was sent %q, want the branch preparation command", sent)
	}
	preparing := Delivery{Phase: phase.Testing, Task: "test the next change on its prepared branch", StartAt: nextChangeAt}
	preparing.StartAt.PreparesBranch = true
	if sent, _ := preparing.message(Claim{Role: claim.RoleTester}, false); !opensWith(sent, startLine) {
		t.Errorf("the tester that prepares its task's branch was sent %q, want the branch preparation command", sent)
	}

	for name, sent := range map[string]string{
		"the implementer's first send":                     sends[0].Message,
		"the implementer's send again after a busy answer": sends[1].Message,
	} {
		if !opensWith(sent, startLine) || strings.Count(sent, "legion working-copy --branch") != 1 {
			t.Fatalf("%s task of the next change was sent %q, want it to open with %q and one branch preparation command", name, sent, startLine)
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

func TestANextChangesTaskAsksTheRuntimeForNothing(t *testing.T) {
	h := newHarness(t)
	h.restart()
	h.reach(StateReady)
	before := len(h.rt.Methods())

	h.must(nextChangeTask())

	if asked := h.rt.Methods()[before:]; len(asked) != 0 {
		t.Fatalf("the next change's task asked the runtime %v, want nothing: the role starts its copy in its own turn", asked)
	}
	if sent := h.wantPrompts(1)[0]; !strings.HasPrefix(sent.Message, startLine) || !strings.HasSuffix(sent.Message, "\n\nimplement the next change") {
		t.Fatalf("sent %q, want the start line and then the task", sent.Message)
	}
}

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
	if _, err := h.store.PutClaim(h.ctx, restored); err != nil {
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
			if sent.DeliveryID != h.pending().ID || !strings.HasPrefix(sent.Message, startLine) || !strings.HasSuffix(sent.Message, "\n\nimplement the next change") {
				t.Fatalf("the send at the end of the agent's own turn = %+v, want the task behind its start line under its pending id", sent)
			}
			h.must(StreamTurnStart{Claim: testToken})
			if stored, ok := h.store.delivery(testToken); !ok || stored.ConfirmedAt.IsZero() {
				t.Fatalf("stored delivery after the turn its send started = %+v (held %t), want it confirmed", stored, ok)
			}
		})
	}
}

func startCommandOf(t *testing.T, at StartAt) string {
	t.Helper()
	line := workingCopyLine(Delivery{Phase: phase.Implementing, StartAt: at})
	_, rest, opened := strings.Cut(line, "`")
	command, _, closed := strings.Cut(rest, "`")
	if !opened || !closed || command == "" {
		t.Fatalf("the start line %q gives no shell command", line)
	}
	return command
}

func TestTheStartLineSelectsWorkingCopyByCapability(t *testing.T) {
	t.Parallel()
	const branch, base = "legion/LEGION-209", "release$channel"
	l := fixturegit.NewIssueLayout(t, branch, "legion-209")
	l.Push(l.Head("main"), base)
	head := l.Push(l.Commit(branch, map[string]string{"change.txt": "before squash\n"}, "the change"), branch)
	merged := l.SquashMerge(branch, base)
	l.Push(head, branch)
	at := StartAt{Bookmark: branch, Base: base, MergedHead: head}
	cli := `#!/bin/sh
if [ "$1" = working-copy ] && [ "$2" = --help ]; then
    printf '  --base string\n  --branch string\n  --merged-head string\n'
    if [ "$LEGION_TEST_CLI" != old ]; then printf '  --from string\n'; fi
    exit 0
fi
case "$LEGION_TEST_CLI" in
    old)
        echo 'old working-copy ran'
        cd "$LEGION_WORKSPACE" &&
            jj git fetch --ignore-working-copy --branch "$3" &&
            exec jj new "$7"
        ;;
    current)
        printf '%s\n' "$@"
        ;;
    refused)
        echo 'working-copy refused' >&2
        exit 17
        ;;
esac
`
	if err := execfile.Write(filepath.Join(l.Root, "bin", "legion"), []byte(cli), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(t *testing.T, mode string) (string, error) {
		t.Helper()
		return l.Shell("export LEGION_TEST_CLI=" + mode + "; " + startCommandOf(t, at))
	}
	parent := func() string {
		return l.Do(l.Issue, l.JJ, "log", "--no-graph", "-r", "@-", "-T", "commit_id", "--ignore-working-copy")
	}
	t.Run("old CLI on the pre-squash branch", func(t *testing.T) {
		before := parent()
		out, err := run(t, "old")
		if strings.Contains(out, "old working-copy ran") {
			t.Fatalf("the start line ran the old working-copy on origin's pre-squash branch: %s", out)
		}
		if err == nil || !strings.Contains(out, "Use a newer Legion binary") || parent() != before || l.Head(branch) != head {
			t.Fatalf("start on the pre-squash branch = %v (%s), parent %s, origin %s; want upgrade instruction, parent %s and origin %s",
				err, out, parent(), l.Head(branch), before, head)
		}
	})
	t.Run("current CLI receives the exact arguments", func(t *testing.T) {
		out, err := run(t, "current")
		want := "working-copy\n--branch\n" + branch + "\n--base\n" + base + "\n--merged-head\n" + head
		if err != nil || strings.TrimSpace(out) != want {
			t.Fatalf("current working-copy received %q (%v), want %q", out, err, want)
		}
	})
	t.Run("current CLI failure does not run the fallback", func(t *testing.T) {
		l.Push(merged, branch)
		out, err := run(t, "refused")
		var exited *exec.ExitError
		if !errors.As(err, &exited) || exited.ExitCode() != 17 || strings.TrimSpace(out) != "working-copy refused" {
			t.Fatalf("a refused working-copy returned %v (%q), want exit 17 and its own diagnostic", err, out)
		}
	})
}

func startFallbackOf(t *testing.T, at StartAt) string {
	t.Helper()
	return "legion() { return 127; }; " + startCommandOf(t, at)
}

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

func TestTheStartLinesPlainJJDoesNotStartOnAnUnpreparedBranch(t *testing.T) {
	t.Parallel()
	const branch = "legion/LEGION-209"
	for _, keep := range []bool{false, true} {
		name := "deleted"
		if keep {
			name = "kept"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := fixturegit.NewIssueLayout(t, branch, "legion-209")
			h := l.Push(l.Commit(branch, map[string]string{"change.txt": "before squash\n"}, "the change"), branch)
			l.SquashMerge(branch, "main")
			if keep {
				l.Push(h, branch)
			} else {
				l.Do(l.Seed, "git", "push", "origin", ":"+branch)
			}
			parent := func() string {
				t.Helper()
				return l.Do(l.Issue, l.JJ, "log", "--no-graph", "-r", "@-", "-T", "commit_id", "--ignore-working-copy")
			}
			before := parent()
			out, err := l.Shell(startFallbackOf(t, StartAt{Bookmark: branch, Base: "main", MergedHead: h}))
			if err == nil || !strings.Contains(out, "Use a newer Legion binary") || parent() != before {
				t.Fatalf("fallback with %s branch: %v (%s), parent %s; want upgrade instruction and parent left at %s", name, err, out, parent(), before)
			}
		})
	}
}

func TestTheStartLineGivesEachValueAsOneShellWord(t *testing.T) {
	t.Parallel()
	at := nextChangeAt
	at.Base = "release$channel"
	command := startCommandOf(t, at)
	sh := exec.CommandContext(testwait.Context(t), "sh", "-c", `
legion() {
    if [ "$2" = --help ]; then printf '  --from string\n'; else printf '%s\n' "$@"; fi
}
`+command)
	sh.Env = []string{"PATH=" + os.Getenv("PATH")}
	read, err := sh.Output()
	if want := strings.Join([]string{"working-copy", "--branch", at.Bookmark, "--base", at.Base, "--merged-head", at.MergedHead}, "\n") + "\n"; err != nil || string(read) != want {
		t.Fatalf("sh read the start line's command %q as %q (%v), want the words %q", command, read, err, want)
	}
	if fallback := startFallbackOf(t, at); !strings.Contains(fallback, ` --branch 'exact:"release$channel"' `) {
		t.Fatalf("the start line's plain jj %q does not name the base as one literal pattern", fallback)
	}
}

func TestTheStartLinesPlainJJHoldsToTheStartsRule(t *testing.T) {
	t.Parallel()
	const branch = "legion/LEGION-209"
	layout := func(t *testing.T) (*fixturegit.IssueLayout, func(args ...string) string) {
		t.Helper()
		l := fixturegit.NewIssueLayout(t, branch, "legion-209")
		return l, func(args ...string) string {
			t.Helper()
			return l.Do(l.Issue, append(append([]string{l.JJ}, args...), "--color=never", "-R", l.Issue)...)
		}
	}
	parents := func(jj func(args ...string) string) string {
		return jj("log", "--no-graph", "-r", "@-", "-T", `commit_id ++ " "`, "--ignore-working-copy")
	}
	holds := func(l *fixturegit.IssueLayout, name, content string) bool {
		got, err := os.ReadFile(filepath.Join(l.Issue, name))
		return err == nil && string(got) == content
	}

	t.Run("a copy on the branch and a second parent", func(t *testing.T) {
		t.Parallel()
		l, jj := layout(t)
		onBranch := l.Push(l.Commit(branch, map[string]string{"one.txt": "one\n"}, "one"), branch)
		second := l.Push(l.Commit("main", map[string]string{"two.txt": "two\n"}, "two"), "other")
		l.Push(onBranch, "main")
		jj("git", "fetch", "--branch", branch, "--branch", "other")
		jj("bookmark", "track", "other@origin")
		jj("new", onBranch, second)
		out, err := l.Shell(startFallbackOf(t, StartAt{Bookmark: branch, Base: "main", MergedHead: onBranch}))
		if err != nil || parents(jj) != onBranch {
			t.Fatalf("the start line's plain jj over the parents %s and %s = %v (%s), the copy's parents %s; want the copy started on %s alone",
				onBranch, second, err, out, parents(jj), onBranch)
		}
		if _, err := os.Stat(filepath.Join(l.Issue, "two.txt")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the copy after the start holds the second parent's two.txt (%v), want it gone with that parent", err)
		}
	})

	t.Run("a local bookmark that does not stand where origin's does", func(t *testing.T) {
		t.Parallel()
		l, jj := layout(t)
		l.Push(l.Commit(branch, map[string]string{"a.txt": "a\n"}, "a"), branch)
		jj("git", "fetch", "--branch", branch)
		jj("bookmark", "untrack", branch+"@origin")
		l.Push(l.Commit(branch, map[string]string{"b.txt": "b\n"}, "b"), branch)
		before := parents(jj)
		out, err := l.Shell(startFallbackOf(t, StartAt{Bookmark: branch, Base: "main", MergedHead: l.Head("main")}))
		if err == nil || !strings.Contains(out, "does not stand where origin's does") || parents(jj) != before {
			t.Fatalf("the start line's plain jj with the local bookmark behind origin's = %v (%s), the copy's parents %s; want it refused, the copy on %s",
				err, out, parents(jj), before)
		}
	})

	t.Run("a clone that abandons what a fetch leaves unreachable", func(t *testing.T) {
		t.Parallel()
		l, jj := layout(t)
		const work, edit = "the change's work\n", "an edit not committed\n"
		if err := os.WriteFile(filepath.Join(l.Issue, "work.txt"), []byte(work), 0o644); err != nil {
			t.Fatal(err)
		}
		jj("commit", "-m", "the change's work")
		jj("bookmark", "set", branch, "-r", "@-")
		jj("git", "push", "--bookmark", branch)
		mergedHead := l.Head(branch)
		l.Do(l.Clone, l.JJ, "config", "set", "--repo", "git.abandon-unreachable-commits", "true", "-R", l.Clone)
		if err := os.WriteFile(filepath.Join(l.Issue, "wip.txt"), []byte(edit), 0o644); err != nil {
			t.Fatal(err)
		}
		l.SquashMerge(branch, "main")
		out, err := l.Shell(startFallbackOf(t, StartAt{Bookmark: branch, Base: "main", MergedHead: mergedHead}))
		if err == nil || !strings.Contains(out, "The copy did not move.") {
			t.Fatalf("the start line's plain jj over an edit not committed = %v (%s), want it refused", err, out)
		}
		if parents(jj) != mergedHead || !holds(l, "work.txt", work) || !holds(l, "wip.txt", edit) {
			t.Fatalf("after the refused start the copy's parents are %s, want %s, the merged head, with its work.txt and the edit where they were", parents(jj), mergedHead)
		}
	})

	t.Run("a bookmark another role moves after the read", func(t *testing.T) {
		t.Parallel()
		l, jj := layout(t)
		target := l.Push(l.Commit(branch, map[string]string{"t.txt": "t\n"}, "t"), branch)
		l.Push(target, "main")
		elsewhere := l.Push(l.Commit("main", map[string]string{"x.txt": "x\n"}, "x"), "other")
		jj("git", "fetch", "--branch", "other")
		bin := t.TempDir()
		mover := "#!/bin/sh\nfor a; do if [ \"$a\" = new ]; then '" + l.JJ + "' bookmark set " + branch + " -r " + elsewhere +
			" --allow-backwards --ignore-working-copy -R \"$LEGION_WORKSPACE\" >/dev/null 2>&1; fi; done\nexec '" + l.JJ + "' \"$@\"\n"
		if err := execfile.Write(filepath.Join(bin, "jj"), []byte(mover), 0o755); err != nil {
			t.Fatal(err)
		}
		out, err := l.Shell("PATH='" + bin + "':\"$PATH\"; " + startFallbackOf(t, StartAt{Bookmark: branch, Base: "main", MergedHead: target}))
		if moved := jj("log", "--no-graph", "-r", branch, "-T", "commit_id", "--ignore-working-copy"); moved != elsewhere {
			t.Fatalf("the local bookmark %s stands on %s after the line, want %s: the jj ahead of the real one did not move it", branch, moved, elsewhere)
		}
		if err != nil || parents(jj) != target {
			t.Fatalf("the start line's plain jj with the bookmark moved after its read = %v (%s), the copy's parents %s; want the copy started on %s, the commit it read",
				err, out, parents(jj), target)
		}
	})
}
