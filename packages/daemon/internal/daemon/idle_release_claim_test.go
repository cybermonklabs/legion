package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func seedSecondIdleClaim(t *testing.T, rig *idleRig, role claim.Role) *supervise.Machine {
	t.Helper()
	ctx := t.Context()
	second := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	locator, err := rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: second, Role: role})
	if err != nil {
		t.Fatal(err)
	}
	stored := supervise.Claim{Token: second, Project: "legion", Tree: rig.issue.Tree, Issue: rig.issue.Key,
		Role: role, TreeEpoch: 1, Generation: 1, ServingGeneration: 1,
		State: supervise.StateIdle, Locator: &locator, Session: "ses-second", SessionFile: t.TempDir() + "/session.jsonl",
		PluginContract: api.DaemonAPIVersion()}
	if err := rig.st.PutClaim(ctx, stored); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatal(err)
	}
	machine, ok := rig.sup.Machine(second)
	if !ok {
		t.Fatalf("no machine for %s", second)
	}
	if _, err := rig.pool.Exec(ctx, `update claims set updated_at = now() - interval '30 minutes',
		activity_at = now() - interval '25 minutes', activity_background = false,
		activity_kinds = '', activity_next_reminder_at = null where issue = $1`, rig.issue.Key); err != nil {
		t.Fatal(err)
	}
	return machine
}

func outboxClaimRequests(t *testing.T, pool *store.Pool, key string, op record.SuperviseOp) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = $2
		order by payload->>'role', coalesce(payload->>'claim', '')`, key, string(op))
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.SuperviseRequest, error) {
		var payload []byte
		if err := row.Scan(&payload); err != nil {
			return record.SuperviseRequest{}, err
		}
		data, err := record.DecodeOutboxPayload(record.OutboxRow{Issue: key, Kind: record.OutboxKindSupervise, Payload: payload})
		if err != nil {
			return record.SuperviseRequest{}, err
		}
		return data.(record.SuperviseRequest), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func assertClaimTarget(t *testing.T, issue string, row record.SuperviseRequest, named, token claim.Token) {
	t.Helper()
	if row.Claim != named {
		t.Fatalf("%s row names claim %q, want %q (target %s)", row.Op, row.Claim, named, token)
	}
	if got, err := row.ClaimOf("legion", issue); err != nil || got != token {
		t.Fatalf("%s row resolves to %s (%v), want %s", row.Op, got, err, token)
	}
}

func TestTheReleaseRowsNameEachLiveClaimAndSuspendIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		role claim.Role
	}{
		{"two claims of one role", claim.RoleImplementer},
		{"both stops suspend their claim", claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			second := seedSecondIdleClaim(t, rig, tc.role)
			rig.w.releaseIdlePod(t.Context(), rig.issue.Key)
			stops := outboxClaimRequests(t, rig.pool, rig.issue.Key, "release")
			if len(stops) != 2 {
				t.Fatalf("release queued %d stops, want two", len(stops))
			}
			secondToken := second.Claim().Token
			var secondNamed claim.Token
			if tc.role == claim.RoleImplementer {
				secondNamed = secondToken
			}
			assertClaimTarget(t, rig.issue.Key, stops[0], "", rig.token)
			assertClaimTarget(t, rig.issue.Key, stops[1], secondNamed, secondToken)
			// The release mark records suspensions by role (ReleaseSuspendedClaim).
			// Drain only the case whose claims hold distinct roles.
			if tc.role == claim.RoleTester {
				rig.drain(t)
				for _, m := range []*supervise.Machine{rig.machine, second} {
					if c := m.Claim(); !c.Released() {
						t.Errorf("claim %s = %s by %s, want released", c.Token, c.State, c.SuspendedBy)
					}
				}
			}
		})
	}
}

func TestTheLeftPodStopRowsNameEachLiveClaim(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	view := pods.IdleView{Project: "legion", Issue: key, Tree: "LEGION-208", Generation: 1}
	view.Root.Generation = 1
	worker := mustClaimToken(t, key, claim.RoleImplementer)
	other := mustClaimToken(t, key, claim.RoleTester)
	at := time.Now()
	mark, err := leftPodStopRows(view, workflow.IdleDecision{Close: true, Claims: []record.IssueClaim{
		{Token: worker, Role: claim.RoleImplementer}, {Token: other, Role: claim.RoleImplementer},
	}}, at, at, "")
	if err != nil || len(mark.Rows) != 3 {
		t.Fatalf("left pod stop rows = %+v, %v; want two stops and sandbox suspension", mark.Rows, err)
	}
	for i, want := range []struct{ named, token claim.Token }{{"", worker}, {other, other}} {
		row := mark.Rows[i]
		decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Issue: key, Kind: record.OutboxKind(row.Kind), Payload: row.Payload})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := decoded.(record.SuperviseRequest)
		if !ok || got.Op != "suspend" {
			t.Fatalf("left pod stop %d = %+v, want suspend of claim %s", i, decoded, want.token)
		}
		assertClaimTarget(t, key, got, want.named, want.token)
	}
}

func TestACancelledReleaseResumesEachClaimByItsToken(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	second := seedSecondIdleClaim(t, rig, claim.RoleImplementer)
	ctx := t.Context()
	rig.w.releaseIdlePod(ctx, rig.issue.Key)
	var boundary int64
	if err := rig.pool.QueryRow(ctx, `select boundary_row from issue_releases where issue = $1`, rig.issue.Key).Scan(&boundary); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*supervise.Machine{rig.machine, second} {
		c := m.Claim()
		c.State, c.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
		if err := rig.st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := rig.st.ReleaseSuspendedClaim(ctx, "legion", rig.issue.Key, claim.RoleImplementer, boundary); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.st.CancelIssueRelease(ctx, "legion", rig.issue.Key, rig.runner.releaseResume(rig.issue.Key, rig.issue.Tree),
		record.OutOfWorkflow, store.ReleaseCancelPause{At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	starts := outboxClaimRequests(t, rig.pool, rig.issue.Key, "start")
	if len(starts) != 2 {
		t.Fatalf("cancel queued %d resumes, want two", len(starts))
	}
	assertClaimTarget(t, rig.issue.Key, starts[0], "", rig.token)
	assertClaimTarget(t, rig.issue.Key, starts[1], second.Claim().Token, second.Claim().Token)
}

func TestTheSameWorkspaceWorkIsNewsToAnotherClaimOfTheSameRole(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	other := mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	work := runtime.WorkspaceWork{Head: "unchanged-head", Count: 1}
	for i, token := range []claim.Token{rig.token, other, other} {
		decline, _, _, err := rig.runner.roleDecline(rig.issue.Key,
			record.IssueWorkspaceCheck{Role: claim.RoleImplementer, Claim: token}, time.Now(), work, nil)
		if err != nil {
			t.Fatal(err)
		}
		told, err := rig.st.DeclineLeftPodClose(ctx, "legion", rig.issue.Key, decline)
		if want := i < 2; err != nil || told != want {
			t.Fatalf("decline %d for %s queued a notice = %t, %v; want %t", i, token, told, err, want)
		}
		wantNamed := token
		if i == 0 {
			wantNamed = ""
		}
		var named claim.Token
		if err := rig.pool.QueryRow(ctx, `select claim from idle_release_declines where issue = $1`, rig.issue.Key).Scan(&named); err != nil || named != wantNamed {
			t.Fatalf("decline %d names %q, %v; want %q", i, named, err, wantNamed)
		}
	}
}
