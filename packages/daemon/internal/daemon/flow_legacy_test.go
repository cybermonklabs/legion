package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func (r *flowDeliveryRig) wantLegacyRepositories(first time.Time, want ...string) {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(r.t.Context(), `select first_boot_at from flow_boots where project=$1`, r.issue.Project).Scan(&at); err != nil || !at.Equal(first) {
		r.t.Fatalf("first boot: got %v (%v), want %v", at, err, first)
	}
	var got []string
	for repo, reasons := range r.readFlowReasons() {
		if slices.Contains(reasons, "merges-before-record") {
			got = append(got, repo)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		r.t.Fatalf("legacy repositories at %v: got %v, want %v", r.now, got, want)
	}
	var delivered int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from flow_runs where project=$1 and delivered_at is not null`, r.issue.Project).Scan(&delivered); err != nil || delivered != 0 {
		r.t.Fatalf("legacy deliveries at %v: got %d (%v), want 0", r.now, delivered, err)
	}
}

func TestFlowActiveBeforeRecordIsUnknownUntilItLeaves(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	if _, err := r.pool.Exec(t.Context(), `delete from flow_runs where id=$1`, r.run); err != nil {
		t.Fatal(err)
	}
	r.fact("first-boot", intake.DaemonBooted{Boot: 1})
	wantUnseeded := func(want bool) {
		t.Helper()
		var got bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from flow_unseeded where project=$1 and issue=$2)`,
			r.issue.Project, r.issue.Key).Scan(&got); err != nil || got != want {
			t.Fatalf("the old run needs seeding: got %t (%v), want %t", got, err, want)
		}
		if unknown := slices.Contains(r.readFlowReasons()[r.issue.Repo], "runs-before-record"); unknown != want {
			t.Fatalf("the in-flight reading reports a pre-record run: got %t, want %t", unknown, want)
		}
	}
	wantUnseeded(true)
	r.fact("leave", intake.DispatchIssue{Key: r.issue.Key, ResolvedRepo: r.issue.Repo, Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: r.issue.Title, Rank: r.issue.Rank, HandedOver: true})
	wantUnseeded(false)
}

func (r *flowDeliveryRig) readFlowReasons() map[string][]string {
	r.t.Helper()
	w := workflowRuntime{pool: r.pool, dispatchProject: r.issue.Project}
	var reasons map[string][]string
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reasons, err = w.flowReadingReasons(ctx, tx, r.now)
		return err
	})
	return reasons
}
