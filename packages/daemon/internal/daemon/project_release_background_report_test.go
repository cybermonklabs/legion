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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProjectReleaseWaitsForALoneReviewersBackgroundWork(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	reviewer := mustClaimToken(t, "LEGION-209", claim.RoleReviewer)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: reviewer, Project: "legion", Tree: "LEGION-209",
		Issue: "LEGION-209", Role: claim.RoleReviewer, Generation: 1, Session: "ses_reviewer", State: supervise.StateReady,
		Locator: workingPane(reviewer), ActivityAt: time.Now(), ActivityBackground: true, ActivityKinds: []string{"subagent"}}); err != nil {
		t.Fatal(err)
	}
	rel := releaseOverReports(t, sup, "LEGION-209", time.Minute)
	rel.heldWhileReported(t, "its reviewer reports a subagent")
	reportOf(t, sup, reviewer, time.Now())
	result, at := rel.finished(t)
	if !at.Before(rel.boundAt) {
		t.Errorf("the release finished at %s, want it finished before %s after the reviewer's report ended", at, rel.boundAt)
	}
	line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, "legion-legion-legion-209")
	if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
		t.Errorf("the pod's line is %s, want it deleted without a worker request", lineJSON(line))
	}
	if deleted := rel.deleted(); !slices.Equal(deleted, []string{"LEGION-209"}) {
		t.Errorf("the release deleted the pods of %v, want LEGION-209's", deleted)
	}
}

func TestProjectReleaseWaitsForBackgroundWorkOrItsBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		bound   time.Duration
		missing bool
		settles bool
	}{
		{name: "the report clears background work", bound: time.Minute, settles: true},
		{name: "background work lasts to the bound", bound: 2 * time.Second},
		{name: "the first report finds no background work", bound: time.Minute, missing: true, settles: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			c := supervise.Claim{Token: implementer, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
				Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateWorking,
				Locator: workingPane(implementer)}
			if !tc.missing {
				c.ActivityAt, c.ActivityBackground, c.ActivityKinds = time.Now(), true, []string{"subagent"}
			}
			m, _, err := createPinnedForTest(t, sup, ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			rel := releaseOverReports(t, sup, "LEGION-208", tc.bound)
			if err := m.Handle(ctx, supervise.StreamTurnEnd{Claim: implementer}); err != nil {
				t.Fatalf("end the implementer's turn: %v", err)
			}
			m.Wait()
			rel.heldWhileReported(t, "the implementer's normal activity is unresolved after its turn")
			if tc.settles {
				reportOf(t, sup, implementer, time.Now())
			}
			result, at := rel.finished(t)
			if at.Before(rel.boundAt) != tc.settles {
				t.Errorf("the release finished at %s, bound %s, activity settled=%t", at, rel.boundAt, tc.settles)
			}
			line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, "legion-legion-legion-208")
			if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
				t.Errorf("the pod's line is %s, want it deleted without a worker request", lineJSON(line))
			}
			if deleted := rel.deleted(); !slices.Equal(deleted, []string{"LEGION-208"}) {
				t.Errorf("the release deleted the pods of %v, want LEGION-208's", deleted)
			}
		})
	}
}

type reportRelease struct {
	records *releaseRecord
	pods    *releasePods
	reads   atomic.Int64
	boundAt time.Time
}

func releaseOverReports(t *testing.T, sup *supervisor, issue string, bound time.Duration) *reportRelease {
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
	r.reread = 10 * time.Millisecond
	view, started, err := r.Start(ctx, bound, false)
	if err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	rel.boundAt = view.BoundAt
	return rel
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
		t.Fatal(err)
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
