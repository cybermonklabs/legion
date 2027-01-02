package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestAReadScopedJoinsAnOuterReadScopedTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := migratedStore(t)
	project := base.Pool().Project()
	sent := &sentStatements{}
	s, err := OpenGated(ctx, base.Pool().Config().ConnString(), pg.Gate{Project: project}, sent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.Pool().UseProject("DIFFERENT")
	err = ReadScoped(ctx, s.Pool(), "outer read", treelock.Exclusive(), func(ctx context.Context, _ pgx.Tx) error {
		if got := treelock.HeldOf(ctx).Project(); got != project {
			t.Errorf("held project = %q, want the gate project %q", got, project)
		}
		return ReadScoped(ctx, s.Pool(), "inner read", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			var mode string
			if err := tx.QueryRow(ctx, "show transaction_read_only").Scan(&mode); err != nil {
				return err
			}
			if mode != "on" {
				t.Errorf("inner transaction_read_only = %q, want on", mode)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if begins, readOnly, ids, barriers := sent.opened(); begins != 1 || readOnly != 1 || ids != 0 || barriers != 1 {
		t.Fatalf("begins=%d read-only=%d ID reads=%d project barriers=%d; want 1,1,0,1", begins, readOnly, ids, barriers)
	}
	for _, sql := range sent.statements() {
		if strings.Contains(sql, "pg_advisory_xact_lock_shared(1208002") || strings.Contains(sql, "from leader") {
			t.Errorf("a scoped read before the epoch take sent %q", sql)
		}
	}
}

func TestPodUpdateRoomReadsUseAProjectGatedStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := migratedStore(t)
	project := base.Pool().Project()
	const issue, pod = "ACME-1", "current-pod"
	began := time.Now().UTC().Truncate(time.Second)
	if err := base.StartPodUpdateRoom(ctx, project, issue, pod, began); err != nil {
		t.Fatal(err)
	}
	if err := base.WithdrawPodUpdateForRoom(ctx, project, issue, pod, 0, "controller request", func(context.Context, pgx.Tx) error {
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gated, err := OpenGated(ctx, base.Pool().Config().ConnString(), pg.Gate{Project: project}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)

	t.Run("pending requests", func(t *testing.T) {
		requests, err := gated.PodUpdateRoomRequests(ctx, project)
		if err != nil || len(requests) != 1 || len(requests[issue]) != 1 || requests[issue][0] != pod {
			t.Fatalf("pending requests = %v, %v, want only %s", requests, err, pod)
		}
	})
	t.Run("active hold", func(t *testing.T) {
		room, err := gated.ReadPodUpdateRoom(ctx, project, issue, pod, began.Add(time.Minute))
		if err != nil || !room.Since.Equal(began) || room.ActiveFor != time.Minute || room.Withdrawals != 1 {
			t.Fatalf("room hold = %+v, %v, want one minute active since %v with one withdrawal", room, err, began)
		}
	})
	t.Run("withdrawn round", func(t *testing.T) {
		withdrawn, err := gated.PodUpdateWithdrawn(ctx, project, issue, supervise.PodRound(pod))
		if err != nil || !withdrawn {
			t.Fatalf("original round withdrawn = %t, %v, want true", withdrawn, err)
		}
		fresh, err := gated.PodUpdateWithdrawn(ctx, project, issue, supervise.PodRoundAfter(pod, 1))
		if err != nil || fresh {
			t.Fatalf("new round withdrawn = %t, %v, want false", fresh, err)
		}
	})
}
