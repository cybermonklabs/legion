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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProjectReleaseHoldsAPodWhileALoneReviewersReportNamesBackgroundWork(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	reviewer := mustClaimToken(t, "LEGION-209", claim.RoleReviewer)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: reviewer, Project: "legion", Tree: "LEGION-209",
		Issue: "LEGION-209", Role: claim.RoleReviewer, Generation: 1, Session: "ses_reviewer", State: supervise.StateReady,
		Locator: workingPane(reviewer), ActivityAt: time.Now(), ActivityBackground: true, ActivityKinds: []string{"subagent"}}); err != nil {
		t.Fatal(err)
	}
	rel := releaseOverReports(t, sup, "LEGION-209", time.Minute)
	rel.heldWhileReported(t, "its reviewer reports a running subagent")

	reportOf(t, sup, reviewer, time.Now())
	result, at := rel.finished(t)
	if !at.Before(rel.boundAt) {
		t.Errorf("the release finished at %s, at or after its bound %s, want it finished once the reviewer's report ended",
			at.Format(time.RFC3339Nano), rel.boundAt.Format(time.RFC3339Nano))
	}
	line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, "legion-legion-legion-209")
	if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
		t.Errorf("the pod's line is %s, want it deleted with nobody asked", lineJSON(line))
	}
	if deleted := rel.deleted(); !slices.Equal(deleted, []string{"LEGION-209"}) {
		t.Errorf("the release deleted the pods of %v, want LEGION-209's", deleted)
	}
	rel.readNoWorkspace(t)
}

func TestProjectReleaseHoldsAPodWhileARoleIsInATurnOrReportsBackgroundWork(t *testing.T) {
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
				Locator: workingPane(implementer), ActivityAt: time.Now(), ActivityBackground: true, ActivityKinds: []string{"subagent"}})
			if err != nil {
				t.Fatal(err)
			}
			rel := releaseOverReports(t, sup, "LEGION-208", tc.bound)
			rel.heldInTurn(t, "its implementer is in a turn")
			if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: implementer}); err != nil {
				t.Fatalf("end the implementer's turn: %v", err)
			}
			m.Wait()
			rel.heldWhileReported(t, "its implementer, which ended its turn, reports a running subagent")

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
			if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
				t.Errorf("the pod's line is %s, want it deleted with nobody asked", lineJSON(line))
			}
			if deleted := rel.deleted(); !slices.Equal(deleted, []string{"LEGION-208"}) {
				t.Errorf("the release deleted the pods of %v, want LEGION-208's", deleted)
			}
			rel.readNoWorkspace(t)
		})
	}
}

func TestProjectReleaseHoldsAPodWhileTheLauncherSaysThatItsIdleAgentRunsAJob(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-210"
	for _, tc := range []struct {
		name  string
		bound time.Duration
		says  shimwire.LauncherAdmissionStatus
		err   error
		held  bool
		ends  bool
	}{
		{name: "until the job ends", bound: time.Minute, says: shimwire.LauncherAdmissionStatus{JobsRunning: true}, held: true, ends: true},
		{name: "until the bound", bound: 2 * time.Second, says: shimwire.LauncherAdmissionStatus{JobsRunning: true}, held: true},
		{name: "not when nothing runs", bound: time.Minute},
		{name: "not when it gives no answer", bound: time.Minute, err: runtime.ErrOrderUnanswered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			implementer := mustClaimToken(t, issue, claim.RoleImplementer)
			agent := supervise.Claim{Token: implementer, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
				Generation: 1, Session: "ses_implementer", State: supervise.StateIdle, Locator: workingPane(implementer)}
			if _, _, err := createPinnedForTest(t, sup, context.Background(), agent); err != nil {
				t.Fatal(err)
			}
			rel := releaseOver(t, sup, issue, tc.bound, func(r *projectReleaser) {
				r.agentRuns, r.taskEnds = idleLauncherRuns(agent), &taskEnds{issues: map[string][]taskEnd{issue: nil}}
				r.pods.(*releasePods).launcherSays(tc.says, tc.err)
			})
			if tc.held {
				rel.heldInTurn(t, "the launcher of its implementer says that a background job runs")
			}
			if tc.ends {
				rel.pods.launcherSays(shimwire.LauncherAdmissionStatus{}, nil)
			}
			_, at := rel.finished(t)
			if cut := tc.held && !tc.ends; cut == at.Before(rel.boundAt) {
				t.Errorf("the release finished at %s with its bound at %s, want it finished by its bound: %t",
					at.Format(time.RFC3339Nano), rel.boundAt.Format(time.RFC3339Nano), cut)
			}
			if deleted := rel.deleted(); !slices.Equal(deleted, []string{issue}) {
				t.Errorf("the release deleted the pods of %v, want %s's", deleted, issue)
			}
		})
	}
}

const reportReleaseReread = 10 * time.Millisecond

type reportRelease struct {
	records *releaseRecord
	pods    *releasePods
	reads   atomic.Int64
	boundAt time.Time
}

func releaseOverReports(t *testing.T, sup *supervisor, issue string, bound time.Duration) *reportRelease {
	t.Helper()
	return releaseOver(t, sup, issue, bound, nil)
}

// releaseOver starts a release of the issue's pod with the bound given, after set has adjusted the releaser.
func releaseOver(t *testing.T, sup *supervisor, issue string, bound time.Duration, set func(*projectReleaser)) *reportRelease {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	rel := &reportRelease{pods: &releasePods{
		sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-" + strings.ToLower(issue), Kind: runtime.ProjectSandboxIssue,
			Issue: issue, Tree: issue, PodUID: "uid-" + issue, ConfiguredImage: true}},
	}}
	rel.records = &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		activityRead: func(claim.Token) { rel.reads.Add(1) }}
	r := testReleaser(ctx, &projectRelease{}, rel.records, sup, rel.pods)
	r.reread = reportReleaseReread
	if set != nil {
		set(r)
	}
	view, started, err := r.Start(ctx, bound, false)
	if err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	rel.boundAt = view.BoundAt
	return rel
}

func (rel *reportRelease) heldInTurn(t *testing.T, why string) {
	t.Helper()
	if testwait.Holds(50*reportReleaseReread, testwait.Poll, func() bool {
		return len(rel.deleted()) != 0 || rel.records.finishWrites() != 0
	}) {
		t.Fatalf("the release deleted the pods of %v and wrote its finish %d times while %s, want the pod held",
			rel.deleted(), rel.records.finishWrites(), why)
	}
}

func (rel *reportRelease) readNoWorkspace(t *testing.T) {
	t.Helper()
	rel.pods.mu.Lock()
	defer rel.pods.mu.Unlock()
	if reads := len(rel.pods.reads) + len(rel.pods.launcherReads); reads != 0 {
		t.Errorf("the release read the pod's workspace %d times through its shim and %d through its launcher, want no read",
			len(rel.pods.reads), len(rel.pods.launcherReads))
	}
}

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

func (rel *reportRelease) deleted() []string {
	rel.pods.mu.Lock()
	defer rel.pods.mu.Unlock()
	return slices.Clone(rel.pods.deleted)
}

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
