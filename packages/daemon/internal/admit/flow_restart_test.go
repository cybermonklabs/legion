package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func grantReturningMemberFlow(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	var alreadyOpen bool
	if err := pool.QueryRow(ctx, `select exists (
		select 1 from flow_runs where project = $1 and issue = $2 and ended_at is null
	)`, testProject, rmImplementing).Scan(&alreadyOpen); err != nil || alreadyOpen {
		t.Fatalf("before capacity returned, the member had an open flow row = %t (%v), want none", alreadyOpen, err)
	}
	seedNoRankRoute(t, pool)
	reader := returningMemberAdmission(t, pool, 3)
	ctx = readFixtureTaskAdmission(t, pool, reader, ctx, append([]string{rmRoot, rmActive}, rmMembers...))
	if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := reader.Apply(ctx, tx, intake.ControllerTick{})
		return err
	}); err != nil {
		t.Fatalf("grant the returning member's slot: %v", err)
	}
	if !holdsSlot(t, pool, rmImplementing) {
		apply(t, pool, reader, "flow-other-parked", intake.DispatchIssue{
			Key: rmActive, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "backlog", Title: rmActive, Rank: "A", HandedOver: handed,
		}, reader.engine)
		seedNoRankRoute(t, pool)
		ctx = readFixtureTaskAdmission(t, pool, reader, t.Context(), append([]string{rmRoot, rmActive}, rmMembers...))
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := reader.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatalf("grant the returning member's slot after the competing issue parked: %v", err)
		}
	}
	if !holdsSlot(t, pool, rmImplementing) {
		t.Fatalf("the returning member did not take a slot once capacity opened; slot holders: %+v", slots(t, pool))
	}
}
