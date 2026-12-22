//go:build leancopy && cgo

package leancopy_test

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const closeTaskHeadsProject = "../../lean"

var closeTaskHeads = leanlink.NewTheorems(closeTaskHeadsProject, "Cores.Close.TaskHeads",
	"Close.TaskHeads.no_close_over_unproved")
var ignoredTaskHeads = leanlink.NewTheorems(closeTaskHeadsProject, "Cores.Close.Faults.IgnoredTaskHeads",
	"Close.Faults.IgnoredTaskHeads.refutes", "Close.Faults.IgnoredTaskHeads.control")

func TestLean_CloseTaskHeads_no_close_over_unproved(t *testing.T) {
	closeTaskHeads.Check(t, "Close.TaskHeads.no_close_over_unproved")
	t.Run("CloseWaitOf_parity", checkCloseTaskHeadsParity)
}

func TestLean_IgnoredTaskHeads_refutes(t *testing.T) {
	ignoredTaskHeads.Check(t, "Close.Faults.IgnoredTaskHeads.refutes")
}

func TestLean_IgnoredTaskHeads_control(t *testing.T) {
	ignoredTaskHeads.Check(t, "Close.Faults.IgnoredTaskHeads.control")
}

// checkCloseTaskHeadsParity compares the held tuples, not just whether the issue
// would close for any reason. It starts at CloseFacts, after selecting open pull requests
// and normalizing their repositories. Only the time-fence case lacks a counted check read.
func checkCloseTaskHeadsParity(t *testing.T) {
	current := record.CloseTaskHead{Task: "t", Repo: "owner/repo", Number: 44, Head: "head-t", DefaultBranch: "main"}
	open := []record.CloseTaskHead{current}
	old, task, repo, pull, branch, incomplete := current, current, current, current, current, current
	old.Head, task.Task, repo.Repo, pull.Number, branch.DefaultBranch, incomplete.Head = "old-t", "m", "owner/other", 42, "other", ""
	entered := time.Unix(100, 0)

	cases := []struct {
		name   string
		open   []record.CloseTaskHead
		proof  []record.CloseTaskHead
		held   []record.CloseTaskHead
		alter  func(*record.CheckRead)
		unread bool
	}{
		{name: "no_own"},
		{name: "no_positive_proof", open: open, held: open},
		{name: "stale_head", open: open, proof: []record.CloseTaskHead{old}, held: open},
		{name: "exact_head", open: open, proof: open},
		{name: "wrong_task", open: open, proof: []record.CloseTaskHead{task}, held: open},
		{name: "wrong_repo", open: open, proof: []record.CloseTaskHead{repo}, held: open},
		{name: "wrong_pull", open: open, proof: []record.CloseTaskHead{pull}, held: open},
		{name: "wrong_default_branch", open: open, proof: []record.CloseTaskHead{branch}, held: open},
		{name: "incomplete_tuple", open: []record.CloseTaskHead{incomplete}, proof: []record.CloseTaskHead{incomplete}, held: []record.CloseTaskHead{incomplete}},
		{name: "wrong_issue", open: open, proof: open, held: open, alter: func(r *record.CheckRead) { r.Issue = "LEG-2" }},
		{name: "wrong_generation", open: open, proof: open, held: open, alter: func(r *record.CheckRead) { r.Generation-- }},
		{name: "not_after_entry", open: open, proof: open, held: open, unread: true, alter: func(r *record.CheckRead) { r.ReadAt = entered }},
		{name: "one_of_two_proved", open: []record.CloseTaskHead{current, task}, proof: open, held: []record.CloseTaskHead{task}},
	}

	var src strings.Builder
	src.WriteString("import Cores.Close.TaskHeads\nopen Close.TaskHeads\n")
	for _, c := range cases {
		answer, err := json.Marshal(record.CheckReadAnswer{TaskHeadsOnDefault: c.proof})
		if err != nil {
			t.Fatal(err)
		}
		f := record.CloseFacts{Issue: "LEG-1", Generation: 3, Entered: entered, OpenTaskHeads: c.open}
		read := record.CheckRead{Issue: f.Issue, Generation: f.Generation, ReadAt: entered.Add(time.Second), Answer: answer}
		if c.alter != nil {
			c.alter(&read)
		}
		f.Read = &read
		wait := record.CloseWaitOf(f)
		if wait.Unread != c.unread || !slices.Equal(wait.UnmergedTaskHeads, c.held) || wait.Done() != (!c.unread && len(c.held) == 0) {
			t.Fatalf("%s: CloseWaitOf = %+v, want unread=%t held=%+v", c.name, wait, c.unread, c.held)
		}

		fmt.Fprintf(&src, "def %s : Facts := ⟨%q, %d, %d, %s, some ⟨%q, %d, %d, %s⟩⟩\n",
			c.name, f.Issue, f.Generation, f.Entered.Unix(), closeTaskHeadsLeanList(c.open),
			read.Issue, read.Generation, read.ReadAt.Unix(), closeTaskHeadsLeanList(c.proof))
		fmt.Fprintf(&src, "example : unmergedTaskHeads %s = %s := by decide +kernel\n",
			c.name, closeTaskHeadsLeanList(wait.UnmergedTaskHeads))
	}

	lean := exec.CommandContext(t.Context(), "lake", "env", "lean", "--stdin")
	lean.Dir = closeTaskHeadsProject
	lean.Stdin = strings.NewReader(src.String())
	if out, err := lean.CombinedOutput(); err != nil {
		t.Fatalf("Lean close guard disagrees with CloseWaitOf: %v\n%s", err, out)
	}
}

// The literals come only from the ASCII test fixtures above, not an external source.
func closeTaskHeadsLeanList(heads []record.CloseTaskHead) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, h := range heads {
		if i != 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "⟨%q, %q, %d, %q, %q⟩", h.Task, h.Repo, h.Number, h.Head, h.DefaultBranch)
	}
	b.WriteByte(']')
	return b.String()
}
