package admit

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAnUnconfirmedArchitectEntryIsOneFaultWithoutASecondTask(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				registerController(t, pool)
			}
			a := quiet(t, 1)
			f := architectWakeRoot("LEGION-820")
			f.queuedAt, f.confirmed = fixedNow.Add(-pastTheHandshake), false
			seedArchitectWakeRoot(t, pool, f)
			if _, err := pool.Exec(t.Context(), `update pending_task_deliveries
				set delivered_at = $1, marked_by = 'send-1' where delivery_id = 'outbox:21'`, f.queuedAt); err != nil {
				t.Fatal(err)
			}
			applySweep(t, pool, a, "unconfirmed-1")
			assertOneStallFault(t, pool, f.key, "architect-took-nothing", "outbox:21", "phase entry", "launch", "confirmed", "send-1")
			if !registered {
				registerController(t, pool)
			}
			applySweep(t, pool, a, "unconfirmed-2")
			applySweep(t, pool, a, "unconfirmed-3")
			assertOneStallFault(t, pool, f.key, "architect-took-nothing", "outbox:21")
			if starts := architectStartsOf(t, pool, f.key); len(starts) != 0 {
				t.Fatalf("unconfirmed entry queued new starts: %+v", starts)
			}
			var deliveries int
			if err := pool.QueryRow(t.Context(), `select count(*) from pending_task_deliveries where delivery_id = 'outbox:21'`).Scan(&deliveries); err != nil || deliveries != 1 {
				t.Fatalf("original delivery count = %d, %v; want 1", deliveries, err)
			}
		})
	}
}

func TestAFailedRootClaimIsRetriedByTheDaemonBeforeItIsAFault(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				registerController(t, pool)
			}
			a := quiet(t, 1)
			f := architectWakeRoot("LEGION-820")
			f.state, f.task = supervise.StateFailed, false
			seedArchitectWakeRoot(t, pool, f)
			applySweep(t, pool, a, "failed-1")
			assertStallFaultCount(t, pool, f.key, 0)
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("the eligible recheck queued controller wakes before recovery: %v", wakes)
			}
			if marks := architectActionMarks(t, pool, f.key, f.generation); len(marks) != 0 {
				t.Fatalf("the eligible recheck spent a terminal action mark before recovery: %v", marks)
			}
			starts := architectStartsOf(t, pool, f.key)
			if len(starts) != 1 || starts[0].FreshSession || starts[0].Task != "" || starts[0].Tree != f.key || starts[0].Generation != f.generation ||
				starts[0].RecheckFailedLaunch == nil || *starts[0].RecheckFailedLaunch != f.generation {
				t.Fatalf("failed claim starts = %+v; want one taskless retry of its session", starts)
			}
			var marked bool
			recheckKey := fmt.Sprintf("architect-stall:%s:%s:%d:claim-unreachable", f.key, f.key, f.generation)
			if err := pool.QueryRow(t.Context(), `select exists(select 1 from processed_events
				where source = 'architect-stall-recheck' and event_id = $1)`, recheckKey).Scan(&marked); err != nil || !marked {
				t.Fatalf("recheck mark for %s = %t, %v; want the durable one-retry fence", f.key, marked, err)
			}
			applySweep(t, pool, a, "failed-2")
			assertStallFaultCount(t, pool, f.key, 0)
			if _, err := pool.Exec(t.Context(), `update claims set state = 'idle' where issue = $1`, f.key); err != nil {
				t.Fatal(err)
			}
			applySweep(t, pool, a, "recovered")
			assertStallFaultCount(t, pool, f.key, 0)
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("the recovered claim queued controller wakes: %v", wakes)
			}
		})
	}
}

func TestARootClaimThatCannotBeRecoveredIsOneFault(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				registerController(t, pool)
			}
			a := quiet(t, 1)
			f := architectWakeRoot("LEGION-820")
			f.state, f.task = supervise.StateFailed, false
			seedArchitectWakeRoot(t, pool, f)
			applySweep(t, pool, a, "unreachable-1")
			var pending int64
			if err := pool.QueryRow(t.Context(), `update outbox set attempts = 1, awaits_pod_since = now(), lease_token = 'lane',
				lease_until = now() + interval '1 minute' where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' returning id`, f.key).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			applySweep(t, pool, a, "unreachable-leased")
			assertStallFaultCount(t, pool, f.key, 0)
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("a recheck with a live lease queued controller wakes: %v", wakes)
			}
			// A failed recheck backs off without taking the claim's ordinary last-start mark.
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().RetryOutbox(t.Context(), tx, pending, "lane", fixedNow, "runtime refused restart", nil); err != nil {
					t.Fatal(err)
				}
			})
			applySweep(t, pool, a, "unreachable-2")
			applySweep(t, pool, a, "unreachable-3")
			assertOneStallFault(t, pool, f.key, "architect-unreachable", "failed", "phase entry", "launch", "runtime refused restart")
			if starts := architectStartsOf(t, pool, f.key); len(starts) != 1 {
				t.Fatalf("persistent failure queued %d starts; want the original retry alone", len(starts))
			}
		})
	}
}

func TestAnAcceptanceArchitectThatCannotBeRecoveredOpensOneParkAsk(t *testing.T) {
	t.Parallel()
	for _, recovered := range []bool{false, true} {
		t.Run(fmt.Sprintf("recovered=%t", recovered), func(t *testing.T) {
			pool := migratedPool(t)
			a := quiet(t, 1)
			f := architectWakeRoot("LEGION-820")
			f.stands, f.status, f.state, f.task = phase.Accepting, "needs_review", supervise.StateFailed, false
			seedArchitectWakeRoot(t, pool, f)
			ask := func(want int) {
				t.Helper()
				var count int
				var question string
				if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(payload->>'question'), '')
					from outbox where issue = $1 and kind = 'person_ask'`, f.key).Scan(&count, &question); err != nil {
					t.Fatal(err)
				}
				if count != want || want == 1 && (!strings.Contains(question, "acceptance") || !strings.Contains(question, "backlog")) {
					t.Fatalf("person asks = %d, %q; want %d with the acceptance and backlog act", count, question, want)
				}
			}
			applySweep(t, pool, a, "first-failure")
			ask(0)
			var pending int64
			if err := pool.QueryRow(t.Context(), `update outbox set lease_token = 'lane', lease_until = now() + interval '1 minute'
				where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' returning id`, f.key).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			applySweep(t, pool, a, "live-retry")
			ask(0)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().RetryOutbox(t.Context(), tx, pending, "lane", fixedNow, "runtime refused restart", nil); err != nil {
					t.Fatal(err)
				}
			})
			want := 1
			if recovered {
				if _, err := pool.Exec(t.Context(), `update claims set state = 'idle' where issue = $1`, f.key); err != nil {
					t.Fatal(err)
				}
				want = 0
			}
			applySweep(t, pool, a, "after-retry")
			applySweep(t, pool, a, "repeated-sweep")
			ask(want)
			if root := issue(t, pool, f.key); root.Phase != phase.Accepting || root.Status != f.status {
				t.Fatalf("root moved after failure: %s at %s", root.Status, root.Phase)
			}
		})
	}
}

func TestABlockedArchitectRecheckStopsSuppressingAFaultAtTheExistingBound(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		for _, tc := range []struct {
			name       string
			awaitsPod  bool
			pauseFloor bool
		}{
			{name: "unattempted"},
			{name: "unattempted after a pause", pauseFloor: true},
			{name: "waiting for a pod", awaitsPod: true},
			{name: "waiting for a pod after a pause", awaitsPod: true, pauseFloor: true},
		} {
			t.Run(fmt.Sprintf("%s/registered=%t", tc.name, registered), func(t *testing.T) {
				pool := migratedPool(t)
				if registered {
					registerController(t, pool)
				}
				a := quiet(t, 1)
				f := architectWakeRoot("LEGION-820")
				f.state, f.task = supervise.StateFailed, false
				seedArchitectWakeRoot(t, pool, f)
				applySweep(t, pool, a, "queue-blocked-recheck")
				attempts := 0
				if tc.awaitsPod {
					ctx := t.Context()
					inTx(t, pool, func(tx pgx.Tx) {
						var row int64
						if err := tx.QueryRow(ctx, `update outbox set lease_token = 'lane', lease_until = now() + interval '1 minute'
							where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' returning id`, f.key).Scan(&row); err != nil {
							t.Fatal(err)
						}
						if err := record.NewStore().RetryOutbox(ctx, tx, row, "lane", fixedNow, "waiting for a pod update", &fixedNow); err != nil {
							t.Fatal(err)
						}
					})
					attempts = 1
					applySweep(t, pool, a, "young-pod-wait")
					assertStallFaultCount(t, pool, f.key, 0)
					if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
						t.Fatalf("a young recheck waiting for a pod queued controller wakes: %v", wakes)
					}
				}
				ageArchitectStarts(t, pool, f.key, attempts)
				if tc.pauseFloor {
					pause := pauseTestProject(t, pool, fixedNow.Add(-pastTheHandshake))
					endTestPause(t, pool, pause, fixedNow.Add(-time.Minute))
				}
				applySweep(t, pool, a, "read-blocked-recheck")
				if tc.pauseFloor {
					assertStallFaultCount(t, pool, f.key, 0)
					if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
						t.Fatalf("the pause floor kept the recheck within its bound, but it queued wakes: %v", wakes)
					}
				} else {
					assertOneStallFault(t, pool, f.key, "architect-unreachable", fmt.Sprintf("%d unsuccessful attempts", attempts))
				}
				if starts := architectStartsOf(t, pool, f.key); len(starts) != 1 {
					t.Fatalf("blocked recheck queued %d starts; want the original probe alone", len(starts))
				}
			})
		}
	}
}

func TestOnlyAnActingArchitectStartPreventsARecheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		news       bool
		obsolete   bool
		expired    bool
		wantNew    int
		wantFaults int
	}{
		{name: "news alone", news: true, wantNew: 1},
		{name: "recheck names an earlier launch", obsolete: true, wantNew: 1},
		{name: "ordinary start on its way"},
		{name: "ordinary start past the bound still stands in the outbox", expired: true, wantFaults: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			a := quiet(t, 1)
			f := architectWakeRoot("LEGION-820")
			f.state, f.task = supervise.StateFailed, false
			seedArchitectWakeRoot(t, pool, f)
			inTx(t, pool, func(tx pgx.Tx) {
				start := record.SuperviseRequest{Op: "start", Tree: f.key, Role: claim.RoleArchitect, Generation: f.generation, News: tc.news}
				if tc.obsolete {
					start.RecheckFailedLaunch = new(f.generation - 1)
				}
				row, err := record.NewOutboxRow(f.key, start, fixedNow)
				if err != nil {
					t.Fatal(err)
				}
				if err := record.NewStore().Enqueue(t.Context(), tx, row); err != nil {
					t.Fatal(err)
				}
			})
			if tc.expired {
				ageUnattemptedArchitectStarts(t, pool, f.key)
			}
			applySweep(t, pool, a, "already-queued-start")
			var probes int
			for _, r := range architectStartsOf(t, pool, f.key) {
				if r.RecheckFailedLaunch != nil && *r.RecheckFailedLaunch == f.generation {
					probes++
				}
			}
			if probes != tc.wantNew {
				t.Fatalf("queued %d rechecks of the current failed launch, want %d", probes, tc.wantNew)
			}
			assertStallFaultCount(t, pool, f.key, tc.wantFaults)
		})
	}
}

func ageUnattemptedArchitectStarts(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	ageArchitectStarts(t, pool, key, 0)
}

func ageArchitectStarts(t *testing.T, pool *pgxpool.Pool, key string, attempts int) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update outbox set created_at = now() - make_interval(secs => $2)
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and attempts = $3 and lease_token = ''`,
		key, (workflow.StrandedReleaseWake + time.Minute).Seconds(), attempts)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the blocked start without a lease and with %d attempts: %v, %v; want one row", attempts, tag, err)
	}
}

func TestArchitectStallWayBackKeepsLegacyNoticesAndOperatorEvidence(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const root = "LEGION-820"
	owed := &record.ObligationRef{Kind: "step", Subject: root + "/a", Episode: 1}
	start := record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: 2}
	recheck := start
	recheck.RecheckFailedLaunch = new(uint64(2))
	wake := record.ControllerNotice{Kind: record.ArchitectStalledNotice, Role: claim.RoleArchitect,
		Reason: record.ArchitectClaimUnreachable.Words() + ": the root's architect claim failed"}
	cases := []struct {
		payload record.OutboxPayload
		kept    bool
	}{
		{start, true},
		{recheck, false},
		{record.Notice{Kind: record.ArchitectStalledNotice, Role: claim.RoleArchitect, Reason: "The root has no registered design gate."}, false},
		{record.Notice{Kind: record.CoreObligationConfigNotice, Obligation: owed, Reason: "The checker role is not configured."}, false},
		{record.ControllerNotice{Kind: record.CoreObligationControllerNotice, Obligation: owed, Reason: "The checker role is not configured."}, true},
		{wake, true},
		{record.MessagePost{Body: "The architect claim failed."}, true},
	}
	ctx := t.Context()
	var ids []int64
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		for _, source := range []string{architectStallRecheckSource, architectStallActionSource} {
			if fresh, err := records.MarkProcessed(ctx, tx, source, "rollback-test"); err != nil || !fresh {
				t.Fatalf("record the rollback control mark for %s: %t, %v", source, fresh, err)
			}
		}
		for _, tc := range cases {
			row, err := record.NewOutboxRow(root, tc.payload, fixedNow)
			if err != nil {
				t.Fatal(err)
			}
			id, err := records.EnqueueID(ctx, tx, row)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
			if tc.payload.OutboxKind() == record.OutboxKindControllerNotice && tc.payload.(record.ControllerNotice).Kind == record.ArchitectStalledNotice {
				if _, err := records.RecordOperatorFault(ctx, tx, record.OperatorFault{
					Kind: "architect-unreachable", Issue: root, Dedupe: "rollback-test", NoticeRow: &id, Evidence: wake, OpenedAt: fixedNow,
				}, false); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	if _, err := pool.Exec(ctx, headerWayBack(t, 20261222082912)); err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		var found bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, ids[i]).Scan(&found); err != nil || found != tc.kept {
			t.Errorf("after rollback, row %T %+v remains = %t, %v; want %t", tc.payload, tc.payload, found, err, tc.kept)
		}
	}
	assertStallFaultCount(t, pool, root, 1)
	var retainedMarks int
	if err := pool.QueryRow(ctx, `select count(*) from processed_events where event_id = 'rollback-test'
		and source in ($1, $2)`, architectStallRecheckSource, architectStallActionSource).Scan(&retainedMarks); err != nil || retainedMarks != 2 {
		t.Fatalf("rollback retained %d recovery and reporting marks, %v; want both", retainedMarks, err)
	}
}

func TestARetiredOrSuspendedRootClaimIsNotRetried(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		for _, state := range []supervise.ClaimState{supervise.StateRetired, supervise.StateSuspended} {
			t.Run(fmt.Sprintf("%s/registered=%t", state, registered), func(t *testing.T) {
				pool := migratedPool(t)
				if registered {
					registerController(t, pool)
				}
				a := quiet(t, 1)
				f := architectWakeRoot("LEGION-820")
				f.state, f.task = state, false
				seedArchitectWakeRoot(t, pool, f)
				applySweep(t, pool, a, "held-1")
				applySweep(t, pool, a, "held-2")
				if starts := architectStartsOf(t, pool, f.key); len(starts) != 0 {
					t.Fatalf("%s claim queued starts: %+v", state, starts)
				}
				if state == supervise.StateRetired {
					assertOneStallFault(t, pool, f.key, "architect-unreachable", "retired")
				} else {
					assertStallFaultCount(t, pool, f.key, 0)
				}
			})
		}
	}
}

func TestAProjectPauseOrIssueHoldPreventsFailedRootRecheck(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		for _, paused := range []bool{false, true} {
			t.Run(fmt.Sprintf("registered=%t/paused=%t", registered, paused), func(t *testing.T) {
				pool := migratedPool(t)
				if registered {
					registerController(t, pool)
				}
				f := architectWakeRoot("LEGION-820")
				f.state, f.task = supervise.StateFailed, false
				seedArchitectWakeRoot(t, pool, f)
				if paused {
					pauseTestProject(t, pool, fixedNow)
				} else {
					root := issue(t, pool, f.key)
					root.Phase, root.Hold = phase.Held, &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}
					putIssue(t, pool, root)
				}
				applySweep(t, pool, quiet(t, 1), "paused-or-held")
				if starts := architectStartsOf(t, pool, f.key); len(starts) != 0 {
					t.Fatalf("paused or held root queued recovery: %+v", starts)
				}
				if paused {
					assertStallFaultCount(t, pool, f.key, 0)
				}
			})
		}
	}
}

func TestARootSlowBeforeItsGateNotifiesItsArchitectOnce(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				registerController(t, pool)
			}
			a := quiet(t, 1)
			f := architectWakeRoot("LEGION-820")
			f.admittedAt, f.raisedAt, f.queuedAt = fixedNow.Add(-pastTheGate), fixedNow.Add(-pastTheGate), fixedNow.Add(-pastTheGate)
			seedArchitectWakeRoot(t, pool, f)
			applySweep(t, pool, a, "before-gate-1")
			applySweep(t, pool, a, "before-gate-2")
			var count int
			var reason string
			if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(payload->>'reason'), '') from outbox where issue = $1
				and kind = 'notice' and payload->>'kind' = $2 and payload->>'phase' = $3`, f.key, record.ArchitectStalledNotice, phase.Admitted).Scan(&count, &reason); err != nil {
				t.Fatal(err)
			}
			if count != 1 || !strings.Contains(reason, "slot 0") || !strings.Contains(reason, "design gate") || !strings.Contains(reason, f.admittedAt.Format("2006-01-02T15:04:05Z07:00")) {
				t.Fatalf("architect notice = %d, %q; want one notice naming the slot, admission time and gate absence", count, reason)
			}
			assertStallFaultCount(t, pool, f.key, 0)
			if got := architectWakes(t, pool, f.key); len(got) != 0 {
				t.Fatalf("slow gate queued controller notices: %v", got)
			}
		})
	}
}

func assertStallFaultCount(t *testing.T, pool *pgxpool.Pool, issue string, want int) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from operator_faults where issue = $1`, issue).Scan(&count); err != nil || count != want {
		t.Fatalf("operator faults on %s = %d, %v; want %d", issue, count, err, want)
	}
}

func assertOneStallFault(t *testing.T, pool *pgxpool.Pool, issue, kind string, facts ...string) {
	t.Helper()
	assertStallFaultCount(t, pool, issue, 1)
	var evidence string
	var row *int64
	if err := pool.QueryRow(t.Context(), `select notice_row, evidence::text from operator_faults where issue = $1 and kind = $2`, issue, kind).Scan(&row, &evidence); err != nil {
		t.Fatal(err)
	}
	wakes := architectWakes(t, pool, issue)
	if row != nil || len(wakes) != 0 {
		t.Fatalf("fault row link = %v, queued controller notices = %v; want neither", row, wakes)
	}
	for _, fact := range facts {
		if !strings.Contains(evidence, fact) {
			t.Errorf("fault evidence %q omits %q", evidence, fact)
		}
	}
	var posts int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox o join operator_faults f on f.issue = o.issue
		and f.evidence->>'reason' = o.payload->>'body' where f.issue = $1 and f.kind = $2 and o.kind = 'dispatch_message'`, issue, kind).
		Scan(&posts); err != nil || posts != 1 {
		t.Fatalf("issue reason posts = %d, %v; want 1", posts, err)
	}
}
