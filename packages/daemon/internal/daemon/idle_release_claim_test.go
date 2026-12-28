package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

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

func TestTheLeftPodStopRowsNameEachLiveClaim(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	view := pods.IdleView{Project: "legion", Issue: key, Tree: "LEGION-208", Generation: 1}
	view.Root.Generation = 1
	worker := mustClaimToken(t, key, claim.RoleImplementer)
	other := mustClaimToken(t, key, claim.RoleTester)
	at := time.Now()
	mark, err := leftPodStopRows(view, workflow.IdleDecision{Close: true, Claims: []store.ReleasedClaim{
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
		if !ok || got.Op != "end_session" {
			t.Fatalf("left pod stop %d = %+v, want suspend of claim %s", i, decoded, want.token)
		}
		assertClaimTarget(t, key, got, want.named, want.token)
	}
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
