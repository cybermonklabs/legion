package daemon

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReleaseEpisodeConsumerGap(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	w := rig.w
	w.projectID = "capture"
	st := outboxTreeStore(t, w.pool)
	ctx := t.Context()
	first, _, err := st.StartProjectRelease(ctx, "CAPTURE", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishProjectRelease(ctx, first.ID, json.RawMessage(`{}`), time.Now()); err != nil {
		t.Fatal(err)
	}
	current, _, err := st.StartProjectRelease(ctx, "CAPTURE", time.Now, time.Minute)
	if err != nil || current.ID <= first.ID {
		t.Fatalf("start a newer episode after %d: id=%d error=%v", first.ID, current.ID, err)
	}
	w.releaseMark = releasedMark(t)
	a, aStarts, runA := releaseEpisodeRunner(t, w.pool, w.records, "CAPTURE", reconcileRunning, w.releaseMark)
	w.outbox = a
	w.outboxWake.Store(a)
	a.handlers = w.handlers
	stale := record.ReleaseCompleted{Project: "capture", Episode: first.ID}
	if err := a.execute(ctx, mustOutboxRow(t, "CAPTURE", stale, time.Now().UTC())); err != nil {
		t.Fatalf("deliver the older episode's completion: %v", err)
	}
	runA()
	if got := aStarts(); got != 0 {
		t.Fatalf("active episode %d: project A spawned %d processes, want none", current.ID, got)
	}
	t.Logf("earlier completion %d during episode %d: %d launches for project CAPTURE", first.ID, current.ID, aStarts())

	if release, found, err := st.ReadProjectRelease(ctx, "outside"); err != nil || found {
		t.Fatalf("read OUTSIDE's release with only CAPTURE paused: release %d, found=%t, error=%v; want no release", release.ID, found, err)
	}
	const otherIssue = "OUTSIDE-1"
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: otherIssue, Tree: otherIssue, Project: "OUTSIDE", Title: "Other project",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	_, bStarts, runB := releaseEpisodeRunner(t, w.pool, w.records, "OUTSIDE", otherIssue, &projectRelease{})
	runB()
	if got := bStarts(); got != 1 {
		t.Fatalf("during CAPTURE's episode %d: project OUTSIDE spawned %d processes, want one", current.ID, got)
	}
	t.Logf("project OUTSIDE launches while CAPTURE is held: %d", bStarts())

	if err := st.FinishProjectRelease(ctx, current.ID, json.RawMessage(`{}`), time.Now()); err != nil {
		t.Fatalf("commit current completion without publication: %v", err)
	}
	rig.client.move(t, reconcileWaiting, "labels", func(summary *dispatch.IssueSummary) { summary.HandedOver = false })
	w.wakeIssueRelist()
	w.reconcileOwed(ctx)
	if got := viewOf(t, w.pool, reconcileWaiting).LastDispatchSeq; got != 2 {
		t.Fatalf("the other issue reached sequence %d after gap recovery, want 2", got)
	}
	runA()
	if got := aStarts(); got != 1 {
		t.Fatalf("after the durable repaired issue sequence 2, CAPTURE spawned %d processes, want one", got)
	}
	w.wakeIssueRelist()
	w.reconcileOwed(ctx)
	runA()
	if got := aStarts(); got != 1 {
		t.Fatalf("repeated recovery left %d spawns, want the original one", got)
	}
	t.Logf("after the consumer gap and a repeated recovery: %d launches for project CAPTURE", aStarts())
}

func releaseEpisodeRunner(t *testing.T, pool *store.Pool, records record.Store, project, issue string, mark *projectRelease) (*outbox, func() int32, func()) {
	t.Helper()
	ctx := t.Context()
	projectID := strings.ToLower(project)
	sup, rt := newOutboxSupervisor(t, projectID, t.TempDir())
	var spawned atomic.Int32
	rt.OnSpawn = func(ctx context.Context) error {
		if err := exec.CommandContext(ctx, "/bin/true").Run(); err != nil {
			return err
		}
		spawned.Add(1)
		return nil
	}
	token, err := claim.NewToken(projectID, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: projectID, Tree: issue,
		Issue: issue, Role: claim.RoleImplementer, Generation: 1, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatal(err)
	}
	runner := &outbox{dispatchProject: project, pool: pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: projectID,
		stateDir: t.TempDir(), now: time.Now, log: quietLogger(), release: mark}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.SuperviseRequest{Op: "start", Tree: issue,
		Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 1, Task: "Implement the change."}, time.Now().UTC()))
	return runner, spawned.Load, func() {
		rows, err := runner.listDue(ctx, issue, []record.OutboxKind{record.OutboxKindSupervise}, time.Now().UTC())
		if err != nil {
			t.Fatalf("list starts for %s: %v", issue, err)
		}
		for _, row := range rows {
			if err := runner.runRow(ctx, row); err != nil {
				t.Fatalf("run start %d for %s: %v", row.ID, issue, err)
			}
		}
		testwait.Returns(t, "the start decision to settle", machine.Wait)
	}
}
