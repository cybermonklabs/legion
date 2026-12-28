package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	owedLetOutLine  = "committed the consumption of this claim's hold and did not make the launch it lets out"
	owedRefusedLine = "the stop that released its session refuses the launch it owes; the boot lets out nothing"
)

func owedHoldLetOut(t *testing.T, stopped int64) (*supervision, *fake.Runtime, *syncBuffer) {
	t.Helper()
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	const issue = "LEGION-1"
	worker := mustClaimToken(t, issue, claim.RolePlanner)
	seedWorkflowTreeIn(t, st, "legion", record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Tree: issue, Title: issue, Phase: phase.Planning, Generation: 1,
		Status: "in_progress", HandedOver: true, Rank: issue}, supervise.Claim{
		Token: worker, Project: "legion", Tree: issue, Issue: issue, Role: claim.RolePlanner, Generation: 1,
		State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(), Session: "ses_held",
	})
	if _, err := pool.Exec(ctx, `update claims set last_start_row = 31, stopped_start_row = $2 where token = $1`,
		string(worker), stopped); err != nil {
		t.Fatalf("mark the claim's stop: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into claim_holds (conversion_id, token, class, project, tree, issue, role, tree_epoch,
			claim_generation, issue_generation, session, held_at, consumed_at, consumed_by, consumed_by_session, consumption_id)
		select c.conversion_id, cl.token, 'operator', 'legion', cl.tree, cl.issue, cl.role, cl.tree_epoch, cl.generation, 1,
			cl.session, now(), now(), 'operator', '', 'resume-1'
		from upgrade_cutover c, claims cl where c.state <> 'reversed' and cl.token = $1`, string(worker)); err != nil {
		t.Fatalf("record the consumed hold: %v", err)
	}

	logs, log := watchedLog()
	rt := fake.NewRuntime()
	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), log)
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: log,
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	stored, err := sup.LiveClaims(ctx)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore the claims: %v", err)
	}
	return &supervision{log: log, supervisor: sup}, rt, logs
}

func TestTheBootsLetOutOfAnOwedLaunchAStopRefusesLogsTheRefusalAndNoLetOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopped int64
		line    string
		other   string
		starts  int
	}{
		{name: "a stop fences the claim", stopped: 40, line: owedRefusedLine, other: owedLetOutLine},
		{name: "control: no stop", line: owedLetOutLine, other: owedRefusedLine, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, rt, logs := owedHoldLetOut(t, tc.stopped)

			s.letOutOwedHoldLaunches(s.supervisor.ctx, nil)

			if got := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); got != tc.starts {
				t.Fatalf("the let-out started the worker %d times, want %d", got, tc.starts)
			}
			if logged := logs.String(); !strings.Contains(logged, tc.line) || strings.Contains(logged, tc.other) {
				t.Fatalf("the let-out logged:\n%s\nwant %q and not %q", logged, tc.line, tc.other)
			}
		})
	}
}

func TestTheBootsReadOfTheLaunchesConsumedHoldsOweLogsNoErrorWhenTheDaemonsStopEndsIt(t *testing.T) {
	t.Parallel()
	const unread = "supervise: the boot could not read the launches consumed holds owe"
	for _, tc := range []struct {
		name    string
		stopped bool
	}{
		{name: "the daemon's stop ends the read", stopped: true},
		{name: "control: the store fails the read for another reason"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := testpg.CloneStore(t, "legion_owed_hold_read")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.stopped {
				cancel()
			} else {
				st.Close()
			}
			logs, log := watchedLog()
			s := &supervision{log: log, supervisor: &supervisor{ctx: ctx, store: st, log: log}}

			s.letOutOwedHoldLaunches(ctx, nil)

			logged := logs.String()
			if errored := strings.Contains(logged, "level=ERROR"); errored == tc.stopped || strings.Contains(logged, unread) == tc.stopped {
				t.Fatalf("the read logged:\n%s\nwant an ERROR line %q: %t", logged, unread, !tc.stopped)
			}
		})
	}
}
