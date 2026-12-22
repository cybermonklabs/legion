package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A pod where only the reviewer runs is read through no shim (read), and a reviewer in no turn
// whose activity report names background work that runs holds it as any role's report does (asks,
// background): the release asks the reviewer and, once it has answered, holds the pod at each of
// its rereads while the report runs (wait), and deletes it once the session reports that nothing
// runs, before the bound, its line naming the reviewer answered.
func TestProjectReleaseAsksAndWaitsForALoneReviewerWhoseReportNamesBackgroundWork(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	reviewer := mustClaimToken(t, "LEGION-209", claim.RoleReviewer)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: reviewer, Project: "legion", Tree: "LEGION-209",
		Issue: "LEGION-209", Role: claim.RoleReviewer, Generation: 1, Session: "ses_reviewer", State: supervise.StateReady,
		Locator: workingPane(reviewer), ActivityAt: time.Now(), ActivityBackground: true, ActivityKinds: []string{"subagent"}}, ""); err != nil {
		t.Fatal(err)
	}
	rel := releaseOverReports(t, sup, "LEGION-209", nil, time.Minute)
	rel.awaitAnswered(t, "its reviewer, in no turn, reports a running subagent")
	rel.heldWhileReported(t, "its reviewer reports a running subagent")

	reportOf(t, sup, reviewer, time.Now())
	result, at := rel.finished(t)
	if !at.Before(rel.boundAt) {
		t.Errorf("the release finished at %s, at or after its bound %s, want it finished once the reviewer's report ended",
			at.Format(time.RFC3339Nano), rel.boundAt.Format(time.RFC3339Nano))
	}
	line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, "legion-legion-legion-209")
	if len(line.Asked) != 1 || line.Asked[0].Token != reviewer || line.Asked[0].AnsweredAt == nil || line.Asked[0].Bound {
		t.Errorf("the pod's line is %s, want its reviewer asked and answered before the bound", lineJSON(line))
	}
	if deleted := rel.deleted(); !slices.Equal(deleted, []string{"LEGION-209"}) {
		t.Errorf("the release deleted the pods of %v, want LEGION-209's", deleted)
	}
}

// Every asked role of a pod has answered and no turn of it runs, and a role still reports
// background work running: the release holds the pod at each of its rereads while that report
// runs (wait, background), and deletes it only once the report ends, or once the bound passes
// where it does not end. The implementer is asked for its turn, answers at once and ends the
// turn, and its report, read since its last turn started, still names a running subagent.
func TestProjectReleaseHoldsAnAnsweredPodWhileARoleReportsBackgroundWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		bound time.Duration
		ends  bool
	}{
		{name: "until the report ends", bound: time.Minute, ends: true},
		{name: "until the bound", bound: 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
				Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateWorking,
				Locator: workingPane(implementer), ActivityAt: time.Now(), ActivityBackground: true, ActivityKinds: []string{"subagent"}}, "")
			if err != nil {
				t.Fatal(err)
			}
			rel := releaseOverReports(t, sup, "LEGION-208", &runtime.UnpushedWork{}, tc.bound)
			rel.awaitAnswered(t, "its implementer is in a turn")
			if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: implementer}); err != nil {
				t.Fatalf("end the implementer's turn: %v", err)
			}
			m.Wait()
			rel.heldWhileReported(t, "its implementer, which answered and ended its turn, reports a running subagent")

			if tc.ends {
				reportOf(t, sup, implementer, time.Now())
			}
			result, at := rel.finished(t)
			switch {
			case tc.ends && !at.Before(rel.boundAt):
				t.Errorf("the release finished at %s, at or after its bound %s, want it finished once the implementer's report ended",
					at.Format(time.RFC3339Nano), rel.boundAt.Format(time.RFC3339Nano))
			case !tc.ends && at.Before(rel.boundAt):
				t.Errorf("the release finished at %s, before its bound %s, while the implementer's report still named a running subagent",
					at.Format(time.RFC3339Nano), rel.boundAt.Format(time.RFC3339Nano))
			}
			line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, "legion-legion-legion-208")
			if line.Outcome != api.ReleaseDeletedClean || len(line.Asked) != 1 || line.Asked[0].Token != implementer ||
				line.Asked[0].AnsweredAt == nil || line.Asked[0].Bound {
				t.Errorf("the pod's line is %s, want deleted_clean with its implementer answered before the bound", lineJSON(line))
			}
			if deleted := rel.deleted(); !slices.Equal(deleted, []string{"LEGION-208"}) {
				t.Errorf("the release deleted the pods of %v, want LEGION-208's", deleted)
			}
		})
	}
}

// reportRelease is a project release over one issue pod whose roles' activity reports a test
// drives (reportOf): each ask of it is answered at once (answerAtOnce) and counted (answered),
// each read of a role's report is counted (reads), and its finish comes on records.finished.
type reportRelease struct {
	records  *releaseRecord
	pods     *releasePods
	answered atomic.Int64
	reads    atomic.Int64
	boundAt  time.Time
}

// releaseOverReports starts a project release of the project legion, bounded by bound, over
// sup's machines and the one pod of issue, whose role's shim reads unpushed, nil for a pod read
// through no shim, and whose launcher reads a clean workspace. The release looks at an asked pod
// again every 10 ms.
func releaseOverReports(t *testing.T, sup *supervisor, issue string, unpushed *runtime.UnpushedWork, bound time.Duration) *reportRelease {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rel := &reportRelease{pods: &releasePods{
		sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-" + strings.ToLower(issue), Kind: runtime.ProjectSandboxIssue,
			Issue: issue, Tree: issue, PodUID: "uid-" + issue, ConfiguredImage: true}},
		unpushed: unpushed, launcherAnswers: []launcherAnswer{{work: runtime.WorkspaceWork{Head: passedOverHead}}},
	}}
	rel.records = &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		activityRead: func(claim.Token) { rel.reads.Add(1) }}
	r := testReleaser(ctx, &projectRelease{}, rel.records, sup, rel.pods)
	r.reread = 10 * time.Millisecond
	answerAtOnce(sup)(r)
	answer := r.enqueue
	r.enqueue = func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
		written, err := answer(ctx, issue, payloads...)
		if err == nil {
			rel.answered.Add(int64(len(payloads)))
		}
		return written, err
	}
	view, started, err := r.Start(ctx, bound, false)
	if err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	rel.boundAt = view.BoundAt
	return rel
}

// awaitAnswered waits until the release has asked the pod and its roles have answered, and fails
// t where the release finished first, having asked the pod nothing, though why holds.
func (rel *reportRelease) awaitAnswered(t *testing.T, why string) {
	t.Helper()
	testwait.Eventually(t, "the answers to the release's ask of the pod, or the release's finish", func() bool {
		return rel.answered.Load() > 0 || rel.records.finishWrites() > 0
	})
	if rel.answered.Load() == 0 {
		t.Fatalf("the release finished having asked the pod nothing, want it asked: %s", why)
	}
}

// heldWhileReported fails t unless the release reads the pod's reports three times more, the
// looks of three of its rereads (wait), and deletes nothing and does not finish meanwhile, while
// why holds.
func (rel *reportRelease) heldWhileReported(t *testing.T, why string) {
	t.Helper()
	from := rel.reads.Load()
	testwait.Eventually(t, "three more reads of the pod's activity reports, or the release's finish", func() bool {
		return rel.reads.Load() >= from+3 || rel.records.finishWrites() > 0
	})
	if deleted, finishes := rel.deleted(), rel.records.finishWrites(); len(deleted) != 0 || finishes != 0 {
		t.Fatalf("the release deleted the pods of %v and wrote its finish %d times while %s, want the pod held", deleted, finishes, why)
	}
}

// finished is the result the release's finish recorded, and when the test read it.
func (rel *reportRelease) finished(t *testing.T) (api.ProjectReleaseResult, time.Time) {
	t.Helper()
	raw := testwait.Receive(t, "the release's finish", rel.records.finished)
	at := time.Now()
	var result api.ProjectReleaseResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode the finished result: %v", err)
	}
	return result, at
}

// deleted is the issues whose pods the release deleted, in order.
func (rel *reportRelease) deleted() []string {
	rel.pods.mu.Lock()
	defer rel.pods.mu.Unlock()
	return slices.Clone(rel.pods.deleted)
}

// reportOf stores token's activity report as the activity route stores it, read at at and naming
// kinds as the background work that runs, none where kinds is empty: the route writes the store
// alone, and the release reads the report from there (background).
func reportOf(t *testing.T, sup *supervisor, token claim.Token, at time.Time, kinds ...string) {
	t.Helper()
	stored := sup.deps.Store.(*outboxClaimStore)
	stored.mu.Lock()
	defer stored.mu.Unlock()
	c, ok := stored.claims[token]
	if !ok {
		t.Fatalf("the store holds no claim %s to report for", token)
	}
	c.ActivityAt, c.ActivityBackground, c.ActivityKinds = at, len(kinds) > 0, kinds
	stored.claims[token] = c
}
