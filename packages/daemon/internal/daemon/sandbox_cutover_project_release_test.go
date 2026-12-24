package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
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

type cutoverReleasePods struct {
	*releasePods
	beforeDelete func(context.Context) error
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
			if err := p.beforeDelete(ctx); err != nil {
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
	pods.beforeDelete = func(ctx context.Context) error {
		var stopped []claim.Token
		for _, act := range rig.rt.CallsOf("Stop") {
			if act.Locator.Sandbox == nil || act.Locator.Sandbox.PodUID != podUpdatePod {
				return fmt.Errorf("stop targeted %+v, want a role in pod %s", act.Locator, podUpdatePod)
			}
			stopped = append(stopped, act.Locator.Claim)
		}
		slices.Sort(stopped)
		if want := []claim.Token{rig.tokens[claim.RoleImplementer], rig.tokens[claim.RoleTester]}; !slices.Equal(stopped, want) {
			return fmt.Errorf("before deleting pod %s, stopped %v, want %v", podUpdatePod, stopped, want)
		}
		for _, token := range stopped {
			c, found, err := rig.st.ReadClaim(ctx, token)
			if err != nil || !found || !c.ProjectReleased() || c.Locator != nil {
				return fmt.Errorf("before deleting pod %s, claim %s is %s with release mark %t and locator %+v (found=%t, error=%v)",
					podUpdatePod, token, c.State, c.ProjectReleaseStopped, c.Locator, found, err)
			}
		}
		return nil
	}
	started, running, err := release.Start(t.Context(), 15*time.Second, false)
	if err != nil || !running || started.ID == 0 {
		t.Fatalf("start project release: running=%t, id=%d, error=%v", running, started.ID, err)
	}
	for _, role := range cutoverReleaseRoles {
		token := rig.tokens[role]
		if known, err := rig.st.PutClaimActivity(t.Context(), token, rig.claimOf(role).Generation, claim.SessionActivity{At: time.Now().UTC()}); err != nil || !known {
			t.Fatalf("end the background work of the %s: known=%t, error=%v", role, known, err)
		}
	}
	var finished api.ProjectReleaseResponse
	testwait.Eventually(t, "project release finished", func() bool {
		var found bool
		var err error
		finished, found, err = release.Read(t.Context())
		return err == nil && found && finished.ID == started.ID && finished.FinishedAt != nil
	})
	line := releaseLine(t, finished, cutoverReleaseSandbox)
	if !line.Deleted() {
		t.Errorf("the release did not delete pod %s: %+v", podUpdatePod, line)
	}
	if listed, err := pods.ProjectSandboxesFromAPI(t.Context()); err != nil || len(listed) != 0 {
		t.Errorf("Sandboxes after release = %+v (%v), want none", listed, err)
	}
	if asks := rig.rows(record.OutboxKindUpdateAsk); len(asks) != 0 {
		t.Errorf("the release queued %d asks to its roles, want none", len(asks))
	}
	for _, role := range cutoverReleaseRoles {
		c := releaseClaimLine(t, finished, rig.tokens[role])
		if c.Ended != api.ReleasedClaimStopped || !c.BootStarts || c.Session == "" {
			t.Errorf("released %s = %+v, want it stopped with its session kept for the next boot", role, c)
		}
	}
}

type countedActivityReads struct {
	projectReleaseStore
	reads atomic.Int32
}

func (s *countedActivityReads) ClaimActivity(ctx context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	s.reads.Add(1)
	return s.projectReleaseStore.ClaimActivity(ctx, token, generation)
}

func TestAProjectReleaseAsksNoRoleAndDeletesOnceItsRolesAreQuiet(t *testing.T) {
	t.Parallel()
	rig, release, pods := newCutoverProjectRelease(t)
	reads := &countedActivityReads{projectReleaseStore: release.store}
	release.store, release.reread = reads, 50*time.Millisecond
	var quiet atomic.Bool
	pods.beforeDelete = func(context.Context) error {
		if !quiet.Load() {
			return fmt.Errorf("the release deleted pod %s while its roles reported background work", podUpdatePod)
		}
		return nil
	}
	started, running, err := release.Start(t.Context(), time.Minute, false)
	if err != nil || !running || started.ID == 0 {
		t.Fatalf("start project release: running=%t, id=%d, error=%v", running, started.ID, err)
	}
	finished := func() (api.ProjectReleaseResponse, bool) {
		view, found, err := release.Read(t.Context())
		return view, err == nil && found && view.ID == started.ID && view.FinishedAt != nil
	}
	testwait.Eventually(t, "the release to read its roles' activity again, or to finish", func() bool {
		_, done := finished()
		return done || reads.reads.Load() > int32(2*len(cutoverReleaseRoles))
	})
	if listed, err := pods.ProjectSandboxesFromAPI(t.Context()); err != nil || len(listed) != 1 {
		t.Fatalf("Sandboxes while the roles report background work = %+v (%v), want pod %s still there", listed, err, podUpdatePod)
	}
	quiet.Store(true)
	for _, role := range cutoverReleaseRoles {
		token := rig.tokens[role]
		if known, err := rig.st.PutClaimActivity(t.Context(), token, rig.claimOf(role).Generation, claim.SessionActivity{At: time.Now().UTC()}); err != nil || !known {
			t.Fatalf("end the background work of the %s: known=%t, error=%v", role, known, err)
		}
	}
	var view api.ProjectReleaseResponse
	testwait.Eventually(t, "project release finished", func() bool {
		var done bool
		view, done = finished()
		return done
	})
	if line := releaseLine(t, view, cutoverReleaseSandbox); !line.Deleted() {
		t.Errorf("the release did not delete pod %s once its roles were quiet: %+v", podUpdatePod, line)
	}
	if listed, err := pods.ProjectSandboxesFromAPI(t.Context()); err != nil || len(listed) != 0 {
		t.Errorf("Sandboxes after release = %+v (%v), want none", listed, err)
	}
	for _, role := range cutoverReleaseRoles {
		if c := releaseClaimLine(t, view, rig.tokens[role]); c.Ended != api.ReleasedClaimStopped || !c.BootStarts {
			t.Errorf("released %s = %+v, want it stopped and started at the next boot", role, c)
		}
	}
	if asks := rig.rows(record.OutboxKindUpdateAsk); len(asks) != 0 {
		t.Errorf("the release queued %d asks to its roles, want none", len(asks))
	}
}

func TestAProjectReleaseDryRunChangesNothing(t *testing.T) {
	t.Parallel()
	rig, release, pods := newCutoverProjectRelease(t)
	release.store = cutoverReadOnlyStore(t, rig.st)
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

	line := releaseLine(t, view, cutoverReleaseSandbox)
	if line.Outcome != api.ReleaseDeleted {
		t.Errorf("dry run previews %+v, want deletion of pod %s", line, podUpdatePod)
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
		if c := releaseClaimLine(t, view, token); !c.BootStarts || c.Ended != api.ReleasedClaimStopped {
			t.Errorf("dry run previews %+v for %s, want a stop and a start at the next boot", c, role)
		}
	}
	listed, err := pods.ProjectSandboxesFromAPI(t.Context())
	if err != nil || len(listed) != 1 || listed[0].PodUID != podUpdatePod {
		t.Errorf("Sandboxes after dry run = %+v (%v), want the same pod %s", listed, err, podUpdatePod)
	}
	if asks := rig.rows(record.OutboxKindUpdateAsk); len(asks) != 0 {
		t.Errorf("dry run queued %d asks to its roles, want none", len(asks))
	}
	if n := len(rig.rt.CallsOf("Stop")) + len(rig.rt.CallsOf("Release")); n != 0 {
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
