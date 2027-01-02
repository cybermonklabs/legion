package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootRecoversTheRetainedRetroStartAfterTheOwnerTaskEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		holds bool
	}{
		{name: "the retained wake still stands", holds: true},
		{name: "the retained wake no longer stands"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := retroRunningTree()
			closed := time.Now().UTC().Truncate(time.Second)
			root.Phase, root.Status, root.ClosedOnChecksAt = phase.Done, "done", &closed
			r := newRetroOutboxRig(t, []record.Issue{root})
			token := mustClaimToken(t, root.Key, claim.RoleArchitect)
			start := supervise.StartWork{Generation: root.Generation, ResumeSession: retroArchitectSession,
				RetroCloseAt: closed, RetroWakeBinding: uuid.NewString(), RetroWakeCopyUntil: closed.Add(time.Hour)}
			r.sup.deps.TaskClaim = r.st.HasTaskClaim
			r.sup.deps.RetroWakeHolds = func(_ context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
				return tc.holds && c.Session == retroArchitectSession && d.RetroWakeBinding == start.RetroWakeBinding &&
					d.RetroWakeCopyUntil.Equal(start.RetroWakeCopyUntil) && d.RetroCloseAt != nil && d.RetroCloseAt.Equal(closed), nil
			}
			c := supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: root.Key, Role: claim.RoleArchitect,
				State: supervise.StateLaunching, Session: retroArchitectSession, SessionFile: sessionFileOf(retroArchitectSession),
				Generation: 2, ServingGeneration: root.Generation, Start: start}
			ctx := r.ctx
			if _, err := r.st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1)`, root.Key); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into task_agent_launches
					(issue, task_key, attempt, launch, claim_token, session, team_run, process_generation, ended_at, execution_ended_at)
					select issue, 'acceptance:owner', $2::uuid, 1, $3, $4, team_run, 1, $5, $5
					from task_issue_custody where issue = $1`, root.Key, uuid.NewString(), token, c.Session, closed)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			restored, err := r.sup.restore(ctx, []supervise.Claim{c})
			if err != nil || len(restored) != 1 || restored[0] != token {
				t.Fatalf("restored %v (%v), want the architect's unfinished start", restored, err)
			}
			m, found := r.sup.Machine(token)
			if !found {
				t.Fatal("the unfinished architect was not restored")
			}
			s := &supervision{log: quietLogger(), supervisor: r.sup, runtime: r.rt}
			if refused := s.launchUnfinished(ctx, waitingLaunches(restored)); len(refused) != 0 {
				t.Fatalf("boot recovery did not settle: %v", refused)
			}
			testwait.Returns(t, "the recovered architect's decisions to end", m.Wait)
			got := m.Claim()
			if tc.holds {
				if got.Generation != c.Generation+1 || got.Locator == nil || got.Session != c.Session || got.Start.ResumeSession != c.Session {
					t.Fatalf("boot recovered generation %d, process=%t, session %q, retained session %q; want one resumed process in %q",
						got.Generation, got.Locator != nil, got.Session, got.Start.ResumeSession, c.Session)
				}
			} else if got.Generation != c.Generation || got.Locator != nil || m.BootRelaunchOwed() {
				t.Fatalf("a wake that no longer stands left generation %d, process=%t, relaunch owed=%t",
					got.Generation, got.Locator != nil, m.BootRelaunchOwed())
			}
		})
	}
}

func TestAQueuedNativeRetroWakeCannotStartTheArchitectAfterASupersedingVerifiedClose(t *testing.T) {
	t.Parallel()
	r := newNativeRetroFindingRig(t)
	original := r.stopArchitect()
	r.awaitProcessGone("original architect", *original.Locator)
	r.closeIssue(nil)

	r.holdFindingStarts()
	findingA := r.keepFinding("The retrospective found an omission after the first verified Close.", "retro-first-close-finding")
	r.awaitWakeAck(findingA, findingA.wake.Sequence)
	rowA, generationA := queuedNativeRetroStartAtClose(t, r, r.closedAt)

	closedAtB, generationB := publishNativeRetroCloseBeyondMissedReopen(t, r)
	if generationA != generationB {
		t.Fatalf("start row %d serves workflow generation %d, but Close B serves %d; the generation fence would mask the Close fence", rowA, generationA, generationB)
	}

	ctx, token := t.Context(), r.token(r.architect)
	readArchitect := func() supervise.Claim {
		t.Helper()
		c, found, err := r.st.ClaimOfProject(ctx, r.project, token)
		if err != nil || !found {
			t.Fatalf("read architect claim %s: found %t, %v", token, found, err)
		}
		return c
	}
	before := readArchitect()
	if before.State != supervise.StateQueued || before.Locator != nil || before.Session != r.original.Session ||
		before.StopHolds() || before.StoppedStartRow >= rowA || before.LastStartRow >= rowA {
		t.Fatalf("before releasing start %d, architect is %s (process %t, session %s, last start %d, stop row %d); want the original session absent and able to start", rowA, before.State, before.Locator != nil, before.Session, before.LastStartRow, before.StoppedStartRow)
	}
	if got := r.releaseFindingStarts(); got != rowA {
		t.Fatalf("released finding start %d, want Close A's row %d", got, rowA)
	}
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the daemon to settle the exact start queued under Close A", func() bool {
		var remains bool
		if err := r.pool.QueryRow(ctx, `select exists(select 1 from outbox where id = $1)`, rowA).Scan(&remains); err != nil {
			t.Fatal(err)
		}
		return !remains
	})
	if after := readArchitect(); after.LastStartRow != before.LastStartRow || after.Generation != before.Generation ||
		after.State != supervise.StateQueued || after.Locator != nil {
		t.Fatalf("settling Close A's row %d left architect %s at start row %d, process generation %d; want it to remain absent at row %d, generation %d", rowA, after.State, after.LastStartRow, after.Generation, before.LastStartRow, before.Generation)
	}

	r.holdFindingStarts()
	findingB := r.keepFinding("The retrospective found a separate omission after the second verified Close.", "retro-second-close-finding")
	r.awaitWakeAck(findingB, findingB.wake.Sequence)
	rowB, freshGeneration := queuedNativeRetroStartAtClose(t, r, closedAtB)
	if rowB <= rowA || freshGeneration != generationB {
		t.Fatalf("finding under Close B queued row %d for workflow generation %d; want a row newer than %d for generation %d", rowB, freshGeneration, rowA, generationB)
	}
	if got := r.releaseFindingStarts(); got != rowB {
		t.Fatalf("released finding start %d, want Close B's row %d", got, rowB)
	}
	r.awaitFinding(findingB)
	after := readArchitect()
	if after.LastStartRow != rowB || after.Generation <= before.Generation {
		t.Fatalf("Close B's finding reached the architect at row %d, process generation %d; want row %d and a generation newer than %d", after.LastStartRow, after.Generation, rowB, before.Generation)
	}
	starts := 0
	for _, registration := range r.agents.role(r.architect.key, string(r.architect.role)).Registrations {
		if registration.Generation == after.Generation {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("the architect registered %d processes for Close B's row %d at generation %d, want one", starts, rowB, after.Generation)
	}
}

func TestAQueuedNativeRetroWakeCannotBorrowItsReplacementLaunchProof(t *testing.T) {
	t.Parallel()
	r := newNativeRetroFindingRig(t)
	original := r.stopArchitect()
	r.awaitProcessGone("original architect", *original.Locator)
	r.closeIssue(nil)

	ctx, token := t.Context(), r.token(r.architect)
	const wakeID = "retro-bare-wake-before-launch-replacement"
	payload, err := json.Marshal(listenerwire.LegionWakeReport{
		Kind: listenerwire.WakeKindRole, Role: string(token), At: r.clock.Now().UnixMilli(), Kept: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.holdFindingStarts()
	seq := r.publish("notifications.legion.wake", "envoy", wakeID, string(payload))
	r.awaitWakeAck(nativeRetroFinding{id: wakeID}, seq)
	row, generation := queuedNativeRetroStartAtClose(t, r, r.closedAt)
	var binding string
	if err := r.pool.QueryRow(ctx, `select payload->>'retroWakeBinding' from outbox where id = $1`, row).Scan(&binding); err != nil {
		t.Fatal(err)
	}
	launch := r.readRetroLaunch()
	if binding != launch.BindingID {
		t.Fatalf("bare wake on row %d bound to %q, want original launch %q", row, binding, launch.BindingID)
	}
	readArchitect := func() supervise.Claim {
		t.Helper()
		held, found, err := r.st.ClaimOfProject(ctx, r.project, token)
		if err != nil || !found {
			t.Fatalf("read original architect: found %t, %v", found, err)
		}
		return held
	}
	before := readArchitect()
	gate := workflowRuntime{pool: r.pool, records: r.records, now: r.clock.Now}
	delivery := supervise.Delivery{
		ID: supervise.RetroWakeTaskID(string(token)), Generation: generation,
		RetroCloseAt: &r.closedAt, RetroWakeBinding: binding,
	}
	if holds, err := gate.retroWakeHolds(ctx, before, delivery); err != nil || !holds {
		t.Fatalf("the accepted bare wake did not stand under its original running launch: %t, %v", holds, err)
	}
	if _, err := r.pool.Exec(ctx, `insert into task_agent_launches
		(issue, task_key, attempt, launch, claim_token, team_run, session, process_generation, process_locator,
		 ended_at, retro_exit_observed_at, retro_finding_until, retro_finding_close_at)
		select issue, task_key, attempt, launch + 1, claim_token, team_run, 'replacement-retro', process_generation + 1,
			jsonb_build_object('incarnation', 'replacement-retro'), $2, $2, $3, $2
		from task_agent_launches where binding_id = $1`, binding, r.closedAt, r.closedAt.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var replacement string
	if err := r.pool.QueryRow(ctx, `select binding_id::text from task_agent_launches where issue = $1 and session = 'replacement-retro'`, r.issue.key).Scan(&replacement); err != nil {
		t.Fatal(err)
	}
	fresh := delivery
	fresh.RetroWakeBinding = replacement
	fresh.RetroWakeCopyUntil = r.closedAt.Add(time.Hour)
	if holds, err := gate.retroWakeHolds(ctx, before, fresh); err != nil || !holds {
		t.Fatalf("the replacement's own retained evidence did not authorize its own delivery: %t, %v", holds, err)
	}
	if holds, err := gate.retroWakeHolds(ctx, before, delivery); err != nil || holds {
		t.Fatalf("the final delivery fence borrowed the replacement's authorized receipt: %t, %v", holds, err)
	}
	if got := r.releaseFindingStarts(); got != row {
		t.Fatalf("released start %d, want the original bare wake at %d", got, row)
	}
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the daemon to settle the superseded launch's bare wake", func() bool {
		return !outboxRowPending(t, r.pool, row)
	})
	after := readArchitect()
	if after.Generation != before.Generation || after.LastStartRow != before.LastStartRow || after.State != supervise.StateQueued || after.Locator != nil {
		t.Fatalf("the superseded launch restarted its architect: state %s, start row %d, process %t",
			after.State, after.LastStartRow, after.Locator != nil)
	}
}

func queuedNativeRetroStartAtClose(t *testing.T, r *nativeRetroFindingRig, closedAt time.Time) (id int64, generation uint64) {
	t.Helper()
	r.requireQueuedFindingStarts(1)
	var authorizedAt *time.Time
	err := r.pool.QueryRow(t.Context(), `select id, (payload->>'generation')::bigint, (payload->>'retroCloseAt')::timestamptz
		from outbox`+findingStartRows+` and payload->>'retroWake' = 'true'`, r.issue.key).Scan(&id, &generation, &authorizedAt)
	if err != nil || authorizedAt == nil || !authorizedAt.Equal(closedAt) {
		t.Fatalf("queued native retrospective start %d has Close %v, want %s: %v", id, authorizedAt, closedAt, err)
	}
	return id, generation
}

func publishNativeRetroCloseBeyondMissedReopen(t *testing.T, r *nativeRetroFindingRig) (time.Time, uint64) {
	t.Helper()
	ctx, key := t.Context(), r.issue.key
	snapshot, err := r.client.WorkflowSnapshot(ctx, key)
	if err != nil || snapshot.Open || snapshot.Status != record.DoneStatus {
		t.Fatalf("Dispatch must show Close A before the next close: open %t, status %q, %v", snapshot.Open, snapshot.Status, err)
	}
	r.board.storeNextOf(key, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.updated", "notify": true, "created_at": time.Now().UTC(),
			"actor": map[string]string{"kind": "user", "id": "fixture-person"},
			"payload": map[string]any{"key": key, "status": "in_progress", "title": "An idle pod", "rank": "U",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "closed_at": nil, "changed": []string{"status", "closed_at"}},
		}
	})
	closedAt := time.Now().UTC().Truncate(time.Microsecond)
	if !closedAt.After(r.closedAt) {
		t.Fatalf("Close B at %s must follow Close A at %s", closedAt, r.closedAt)
	}
	revision, event, id := r.board.storeNextOf(key, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.closed", "notify": true, "created_at": closedAt,
			"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(r.cfg.Project)},
			"payload": map[string]any{"key": key, "status": record.DoneStatus, "title": "An idle pod", "rank": "U",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "closed_at": closedAt,
				"close": map[string]string{"disposition": "verified", "request_id": uuid.NewString()}},
		}
	})
	snapshot.Revision = revision
	r.board.showWorkflow(key, snapshot)
	r.publish("notifications.dispatch.issue."+key+".issue.closed", "dispatch", id, string(event))

	var generation uint64
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "verified Close B and its native retrospective to authorize a wake", func() bool {
		current, err := store.ReadOnly(ctx, r.pool, "read Close B and its retrospective", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			root, err := r.records.Issue(ctx, tx, key)
			if err != nil || root == nil || !root.VerifiedClosedRoot() || !root.ClosedOnChecksAt.Equal(closedAt) {
				return false, err
			}
			generation = root.ArchitectGeneration()
			binding, pending, err := record.NativeRetroWakeStatus(ctx, tx, key, r.clock.Now(), closedAt, "", record.NativeRetroPublication{})
			return binding != "" && !pending, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return current
	})
	return closedAt, generation
}
