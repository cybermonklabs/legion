package admit

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestTheReleaseOfAnUnslottedRootNeverTakesAWaitingClose(t *testing.T) {
	t.Parallel()
	a := &Admission{}
	r := rand.New(rand.NewPCG(3570, 42))
	statuses := []string{"todo", "in_progress", "testing", "needs_review", "retro", "done", "backlog", "icebox", "triage"}
	linger := fixedNow.Add(time.Hour)
	waiting, spared := 0, 0
	for range 20000 {
		key := "LEGION-1"
		tree := key
		if r.IntN(4) == 0 {
			tree = "LEGION-9"
		}
		issue := record.Issue{Key: key, Tree: tree, Project: testProject, Phase: phase.All[r.IntN(len(phase.All))],
			Status: statuses[r.IntN(len(statuses))], Generation: uint64(1 + r.IntN(3))}
		if r.IntN(2) == 0 {
			issue.NextChange = uint64(r.IntN(4))
		}
		if r.IntN(6) == 0 {
			issue.LingerUntil = &linger
		}
		if issue.Phase == phase.AwaitingPerson && r.IntN(2) == 0 {
			issue.Awaiting = &record.Awaiting{}
		}
		live := map[string]struct{}{}
		if r.IntN(3) == 0 {
			live[key] = struct{}{}
		}
		waits := map[string]record.ChildWait{}
		if r.IntN(5) == 0 {
			waits[key] = record.ChildWait{}
		}
		if issue.Phase != phase.Verifying && !record.OnNextChange(issue) {
			continue
		}
		waiting++
		if a.unslotted(issue, live, waits) {
			t.Fatalf("unslotted(%+v) = true: admission would take an issue whose close waits, or whose next change runs, out of the workflow", issue)
		}
		moved := issue
		moved.Phase, moved.NextChange = phase.Implementing, 0
		if a.unslotted(moved, live, waits) {
			spared++
		}
	}
	if waiting == 0 || spared == 0 {
		t.Fatalf("UNKNOWN: %d generated issues in verifying or on a next change, %d of which only that rule spared: the property read nothing", waiting, spared)
	}
	t.Logf("%d issues in verifying or on a next change, %d of them spared by that rule alone", waiting, spared)
}
