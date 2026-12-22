package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const cutoverReleaseSandbox = "legion-legion-legion-484"

var cutoverReleaseRoles = []claim.Role{claim.RoleImplementer, claim.RoleTester}

// Keep the checkout read methods local so the proof can still catch a call after the shared fake drops them.
type cutoverReleasePods struct {
	*releasePods
	shimReads     atomic.Int32
	launcherReads atomic.Int32
	beforeDelete  func() error
}

func (p *cutoverReleasePods) ReadUnpushed(context.Context, runtime.UnpushedRead, claim.Token) (runtime.UnpushedWork, error) {
	p.shimReads.Add(1)
	return runtime.UnpushedWork{Commits: 1, WorkingCopyChanged: true}, nil
}

func (p *cutoverReleasePods) PodWorkspaceWork(context.Context, string, bool, []string) (runtime.WorkspaceWork, error) {
	p.launcherReads.Add(1)
	return runtime.WorkspaceWork{Head: "0123456789abcdef", Changed: true, Count: 1, Commits: []string{"abcdef0123456789"}}, nil
}

func (p *cutoverReleasePods) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	var allowed bool
	err := p.releasePods.SuspendIssue(ctx, issue, tree, func(ctx context.Context) (bool, error) {
		ok, err := authorize(ctx)
		if err != nil || !ok {
			return ok, err
		}
		if p.beforeDelete != nil {
			if err := p.beforeDelete(); err != nil {
				return false, err
			}
		}
		allowed = true
		return true, nil
	}, settle...)
	if err != nil || !allowed {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.sandboxes) != 1 || p.sandboxes[0].Issue != issue || p.sandboxes[0].Tree != tree {
		return fmt.Errorf("cannot delete %s in %s: current Sandboxes are %+v", issue, tree, p.sandboxes)
	}
	p.sandboxes = nil
	return nil
}

func (p *cutoverReleasePods) requireNoSandboxReads(t *testing.T) {
	t.Helper()
	if shim, launcher := p.shimReads.Load(), p.launcherReads.Load(); shim != 0 || launcher != 0 {
		t.Errorf("sandbox reads: %d through a role's shim, %d through the launcher; want none", shim, launcher)
	}
}

func newCutoverProjectRelease(t *testing.T) (*podUpdateRig, *projectReleaser, *cutoverReleasePods) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	for _, role := range cutoverReleaseRoles {
		rig.reportsBackgroundWork(role, "async-job")
	}
	pods := &cutoverReleasePods{releasePods: &releasePods{sandboxes: []runtime.ProjectSandbox{{
		Name: cutoverReleaseSandbox, Kind: runtime.ProjectSandboxIssue, Issue: podUpdateIssue, Tree: podUpdateIssue,
		PodUID: podUpdatePod, ConfiguredImage: true,
	}}}}
	release := testReleaser(t.Context(), &projectRelease{}, rig.st, rig.sup, pods.releasePods)
	release.pods = pods
	return rig, release, pods
}

func TestAProjectReleaseStopsAndDeletesWithNoRead(t *testing.T) {
	t.Parallel()
	rig, release, pods := newCutoverProjectRelease(t)
	pods.beforeDelete = func() error {
		var stopped []claim.Token
		for _, act := range rig.rt.CallsOf("Suspend") {
			if act.Locator.Sandbox == nil || act.Locator.Sandbox.PodUID != podUpdatePod {
				return fmt.Errorf("suspension targeted %+v, want a role in pod %s", act.Locator, podUpdatePod)
			}
			stopped = append(stopped, act.Locator.Claim)
		}
		slices.Sort(stopped)
		if want := []claim.Token{rig.tokens[claim.RoleImplementer], rig.tokens[claim.RoleTester]}; !slices.Equal(stopped, want) {
			return fmt.Errorf("before deleting pod %s, stopped %v, want %v", podUpdatePod, stopped, want)
		}
		return nil
	}
	answerAtOnce(rig.sup)(release)
	answer := release.enqueue
	release.enqueue = func(ctx context.Context, issue string, rows ...record.OutboxPayload) (bool, error) {
		for _, row := range rows {
			ask, ok := row.(record.UpdateAsk)
			if !ok || ask.Pod != podUpdatePod || !strings.Contains(strings.ToLower(ask.Text), "push") {
				return false, fmt.Errorf("release sent %+v, want a push request for pod %s", row, podUpdatePod)
			}
			token, err := ask.ClaimOf(podUpdateProject, issue)
			if err != nil {
				return false, err
			}
			machine, ok := rig.sup.Machine(token)
			if !ok {
				return false, fmt.Errorf("no running claim %s to answer the push request", token)
			}
			known, err := rig.st.PutClaimActivity(ctx, token, machine.View().Generation, claim.SessionActivity{At: time.Now().UTC()})
			if err != nil || !known {
				return false, fmt.Errorf("clear activity for %s before answering: known=%t, error=%v", token, known, err)
			}
		}
		return answer(ctx, issue, rows...)
	}

	started, running, err := release.Start(t.Context(), 15*time.Second, false)
	if err != nil || !running || started.ID == 0 {
		t.Fatalf("start project release: running=%t, id=%d, error=%v", running, started.ID, err)
	}
	var finished api.ProjectReleaseResponse
	testwait.Eventually(t, "project release finished", func() bool {
		var found bool
		var err error
		finished, found, err = release.Read(t.Context())
		return err == nil && found && finished.ID == started.ID && finished.FinishedAt != nil
	})
	pods.requireNoSandboxReads(t)
	line := releaseLine(t, finished, cutoverReleaseSandbox)
	if !line.Deleted() {
		t.Errorf("the release did not delete pod %s: %+v", podUpdatePod, line)
	}
	if listed, err := pods.ProjectSandboxesFromAPI(t.Context()); err != nil || len(listed) != 0 {
		t.Errorf("Sandboxes after release = %+v (%v), want none", listed, err)
	}
	if got := askedRoles(line); !sameRoles(got, cutoverReleaseRoles) {
		t.Errorf("push requests went to %v, want %v", got, cutoverReleaseRoles)
	}
	for _, ask := range line.Asked {
		if ask.AnsweredAt == nil || !ask.AnsweredAt.Before(finished.BoundAt) || ask.Bound {
			t.Errorf("push request to %s = %+v, want it answered before the bound", ask.Token, ask)
		}
	}
	for _, role := range cutoverReleaseRoles {
		c := releaseClaimLine(t, finished, rig.tokens[role])
		if c.Ended != api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease) || !c.BootStarts || c.Session == "" {
			t.Errorf("released %s = %+v, want it stopped with its session kept for the next boot", role, c)
		}
	}
}

func TestAProjectReleaseDryRunChangesNothing(t *testing.T) {
	t.Parallel()
	rig, release, pods := newCutoverProjectRelease(t)
	release.store = cutoverReadOnlyStore(t, rig.st)
	var pushes atomic.Int32
	release.enqueue = func(_ context.Context, _ string, rows ...record.OutboxPayload) (bool, error) {
		pushes.Add(int32(len(rows)))
		return true, nil
	}
	original := map[claim.Role]supervise.Claim{}
	for _, role := range cutoverReleaseRoles {
		c := rig.claimOf(role)
		loc := c.Locator
		if !supervise.SaidReady(c.State) || loc == nil || loc.Sandbox == nil || loc.Sandbox.PodUID != podUpdatePod {
			t.Fatalf("dry-run fixture has no ready %s process in pod %s: state=%s, locator=%+v", role, podUpdatePod, c.State, loc)
		}
		original[role] = c
	}
	before := cutoverReleaseDatabaseState(t, rig.st)
	view, started, err := release.Start(t.Context(), 15*time.Second, true)
	if err != nil || started || !view.DryRun || view.ID != 0 || release.mark.held() {
		t.Fatalf("dry run: started=%t, view=%+v, held=%t, error=%v", started, view, release.mark.held(), err)
	}

	pods.requireNoSandboxReads(t)
	line := releaseLine(t, view, cutoverReleaseSandbox)
	if got := askedRoles(line); !sameRoles(got, cutoverReleaseRoles) {
		t.Errorf("dry run previews push requests to %v, want %v", got, cutoverReleaseRoles)
	}
	for _, role := range cutoverReleaseRoles {
		token := rig.tokens[role]
		c := rig.claimOf(role)
		if c.State != original[role].State || c.Locator == nil || c.Locator.Sandbox == nil ||
			c.Locator.Sandbox.PodUID != podUpdatePod || c.Locator.Incarnation != original[role].Locator.Incarnation {
			t.Errorf("dry run left %s in %s at %+v, want its original state and process in pod %s", role, c.State, c.Locator, podUpdatePod)
		}
		report, found, err := rig.st.ClaimActivity(t.Context(), token, c.Generation)
		if err != nil || !found || !report.Background {
			t.Errorf("dry run left %s's activity as %+v (found=%t, error=%v), want its background work still recorded", role, report, found, err)
		}
		if c := releaseClaimLine(t, view, token); !c.BootStarts || c.Ended != api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease) {
			t.Errorf("dry run previews %+v for %s, want a stop and a start at the next boot", c, role)
		}
	}
	listed, err := pods.ProjectSandboxesFromAPI(t.Context())
	if err != nil || len(listed) != 1 || listed[0].PodUID != podUpdatePod {
		t.Errorf("Sandboxes after dry run = %+v (%v), want the same pod %s", listed, err, podUpdatePod)
	}
	if n := pushes.Load(); n != 0 {
		t.Errorf("dry run sent %d push requests, want none", n)
	}
	if n := len(rig.rt.CallsOf("Suspend")) + len(rig.rt.CallsOf("Release")); n != 0 {
		t.Errorf("dry run called the runtime to stop roles %d times, want none", n)
	}
	if after := cutoverReleaseDatabaseState(t, rig.st); after != before {
		t.Errorf("dry run changed database rows: before %s, after %s", before, after)
	}
	if _, found, err := release.Read(t.Context()); err != nil || found {
		t.Errorf("dry run left a release record: found=%t, error=%v", found, err)
	}
}

func cutoverReadOnlyStore(t *testing.T, st *store.Store) *store.Store {
	t.Helper()
	dsn, err := url.Parse(st.Pool().Config().ConnString())
	if err != nil {
		t.Fatal("parse the isolated test database URL")
	}
	params := dsn.Query()
	params.Set("default_transaction_read_only", "on")
	dsn.RawQuery = params.Encode()
	readOnly, err := store.Open(t.Context(), dsn.String())
	if err != nil {
		t.Fatalf("open the read-only store: %v", err)
	}
	t.Cleanup(readOnly.Close)
	// This statement cannot change a row even if the connection is writable.
	_, err = readOnly.Pool().Exec(t.Context(), `update project_releases set started_at = started_at where false`)
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "25006" {
		t.Fatalf("the dry run's store did not reject a write as read-only: %v", err)
	}
	return readOnly
}

func cutoverReleaseDatabaseState(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.Pool().QueryRow(t.Context(), `select jsonb_build_object(
		'claims', (select jsonb_object_agg(token, xmin::text) from claims),
		'outbox', (select jsonb_object_agg(id, xmin::text) from outbox),
		'issue_releases', (select jsonb_object_agg(issue, xmin::text) from issue_releases),
		'project_releases', (select jsonb_object_agg(id, xmin::text) from project_releases))::text`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}
