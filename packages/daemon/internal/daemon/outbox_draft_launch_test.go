package daemon

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestOutboxLaunchesWithNewerDesignDraft(t *testing.T) {
	t.Parallel()
	steps := config.DesignGateRootIssues.Steps()
	for _, draft := range []struct {
		name string
		gate *record.DesignGate
	}{
		{name: "recorded draft", gate: closedGate()},
		{name: "draft only in Dispatch", gate: startsGate()},
	} {
		for _, launch := range []struct {
			name  string
			issue string
			start func(*startsRig) record.SuperviseRequest
		}{
			{name: "first phase", issue: startsChild, start: func(r *startsRig) record.SuperviseRequest { return r.firstPhase(startsChild) }},
			{name: "merger", issue: startsRoot, start: (*startsRig).merger},
		} {
			t.Run(draft.name+"/"+launch.name, func(t *testing.T) {
				r := newStartsRig(t, steps, draft.gate)
				r.client.answers(startsNotStanding())
				r.recordWorkStart(launch.issue)
				if err := r.execute(launch.issue, launch.start(r)); err != nil {
					t.Fatalf("start with a newer draft: %v", err)
				}
				if got := r.spawns(); got != 1 {
					t.Fatalf("spawned %d sessions, want 1", got)
				}
				var seeds int
				if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind in ('gate_seed', 'pending_basis_seed')`).Scan(&seeds); err != nil {
					t.Fatal(err)
				}
				if reads := r.client.reads(); reads != 0 || seeds != 0 {
					t.Fatalf("start read %d approvals and queued %d retired reads, want neither", reads, seeds)
				}
			})
		}
	}
}

func TestOutboxSweepFinishesRetiredApprovalReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	if _, err := pool.Exec(ctx, `insert into outbox
		(kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
		values
			('gate_seed', 'LEGION-208', '{}', 9, now() + interval '1 hour', 'old error', '', null),
			('pending_basis_seed', 'LEGION-209', '{}', 0, now(), '', 'expired', now() - interval '1 hour'),
			('gate_seed', 'LEGION-210', '{}', 0, now(), '', 'live', now() + interval '1 hour'),
			('gate_seed', 'OTHER-208', '{}', 0, now(), '', '', null),
			('pending_basis_seed', 'OTHER-208', '{}', 0, now(), '', '', null),
			('reparent_seed', 'LEGION-211', '{}', 0, now(), '', '', null),
			('newer_kind', 'LEGION-212', '{}', 0, now(), '', '', null)`); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	runner := &outbox{pool: pool, records: record.NewStore(), dispatchProject: "LEGION", log: slog.New(slog.NewJSONHandler(&log, nil))}
	assertRows := func(want ...string) {
		t.Helper()
		var got []string
		if err := pool.QueryRow(ctx, `select array_agg(kind || ':' || issue order by id) from outbox`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("outbox rows = %v, want %v", got, want)
		}
	}
	kept := []string{"gate_seed:LEGION-210", "gate_seed:OTHER-208", "pending_basis_seed:OTHER-208",
		"reparent_seed:LEGION-211", "newer_kind:LEGION-212"}
	runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneGatewayClass }
	runner.sweep(ctx)
	assertRows(append([]string{"gate_seed:LEGION-208", "pending_basis_seed:LEGION-209"}, kept...)...)

	runner.runs = nil
	runner.sweep(ctx)
	runner.sweep(ctx)
	assertRows(kept...)
	if got := strings.Count(log.String(), `"level":"INFO","msg":"retired approval read finished"`); got != 2 {
		t.Fatalf("retired approval reads logged at info = %d, want one per finished row:\n%s", got, &log)
	}
}
