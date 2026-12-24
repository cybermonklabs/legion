package admit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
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

func TestAnUnconfirmedArchitectEntryIsLoggedWithoutASecondTask(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				registerController(t, pool)
			}
			var logged bytes.Buffer
			a := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
			f := architectWakeRoot("LEGION-820")
			f.queuedAt, f.confirmed = fixedNow.Add(-pastTheHandshake), false
			seedArchitectWakeRoot(t, pool, f)
			if _, err := pool.Exec(t.Context(), `update pending_task_deliveries
				set delivered_at = $1, marked_by = 'send-1' where delivery_id = 'outbox:21'`, f.queuedAt); err != nil {
				t.Fatal(err)
			}
			applySweep(t, pool, a, "unconfirmed-1")
			assertStallLog(t, &logged, f.key, "architect-took-nothing", 1, "outbox:21", "phase entry", "launch", "confirmed", "send-1")
			if !registered {
				registerController(t, pool)
			}
			applySweep(t, pool, a, "unconfirmed-2")
			applySweep(t, pool, a, "unconfirmed-3")
			assertStallLog(t, &logged, f.key, "architect-took-nothing", 1)
			assertNoStallPost(t, pool, f.key)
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

func TestAFailedRootClaimIsRetriedByTheDaemonBeforeItIsLogged(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				registerController(t, pool)
			}
			var logged bytes.Buffer
			a := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
			f := architectWakeRoot("LEGION-820")
			f.state, f.task = supervise.StateFailed, false
			seedArchitectWakeRoot(t, pool, f)
			applySweep(t, pool, a, "failed-1")
			assertStallLog(t, &logged, f.key, "", 0)
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("the eligible recheck queued controller wakes before recovery: %v", wakes)
			}
			if marks := architectWakeMarks(t, pool, f.key, f.generation); len(marks) != 0 {
				t.Fatalf("the eligible recheck spent a controller mark before recovery: %v", marks)
			}
			starts := architectStartsOf(t, pool, f.key)
			if len(starts) != 1 || starts[0].FreshSession || starts[0].Task != "" || starts[0].Tree != f.key || starts[0].Generation != f.generation ||
				starts[0].RecheckFailedLaunch == nil || *starts[0].RecheckFailedLaunch != f.generation {
				t.Fatalf("failed claim starts = %+v; want one taskless retry of its session", starts)
			}
			applySweep(t, pool, a, "failed-2")
			assertStallLog(t, &logged, f.key, "", 0)
			if _, err := pool.Exec(t.Context(), `update claims set state = 'idle' where issue = $1`, f.key); err != nil {
				t.Fatal(err)
			}
			applySweep(t, pool, a, "recovered")
			assertStallLog(t, &logged, f.key, "", 0)
			assertNoStallPost(t, pool, f.key)
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("the recovered claim queued controller wakes: %v", wakes)
			}
		})
	}
}

func TestANewerFailedArchitectLaunchGetsItsOwnRetry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	a := quiet(t, 1)
	f := architectWakeRoot("LEGION-820")
	f.state, f.task = supervise.StateFailed, false
	seedArchitectWakeRoot(t, pool, f)
	applySweep(t, pool, a, "failed-first-launch")
	first := architectStartsOf(t, pool, f.key)
	if len(first) != 1 || first[0].RecheckFailedLaunch == nil || *first[0].RecheckFailedLaunch != 2 {
		t.Fatalf("first failed launch should have one retry of launch 2, got %+v", first)
	}
	if _, err := pool.Exec(t.Context(), `update claims set generation = 3 where issue = $1`, f.key); err != nil {
		t.Fatal(err)
	}
	applySweep(t, pool, a, "failed-second-launch")
	applySweep(t, pool, a, "replayed-sweep-of-second-launch")
	var old, current int
	for _, start := range architectStartsOf(t, pool, f.key) {
		if start.RecheckFailedLaunch == nil {
			t.Fatal("a second launch's failure queued an ordinary start")
		}
		switch *start.RecheckFailedLaunch {
		case 2:
			old++
		case 3:
			current++
		}
	}
	if old != 1 || current != 1 {
		t.Fatalf("retry rows for failed launches 2 and 3 = %d and %d, want 1 each", old, current)
	}
}

func TestARootClaimThatCannotBeRecoveredIsLoggedOnce(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				registerController(t, pool)
			}
			var logged bytes.Buffer
			a := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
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
			assertStallLog(t, &logged, f.key, "", 0)
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("a recheck with a live lease queued controller wakes: %v", wakes)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().RetryOutbox(t.Context(), tx, pending, "lane", fixedNow, "runtime refused restart", nil); err != nil {
					t.Fatal(err)
				}
			})
			applySweep(t, pool, a, "unreachable-2")
			applySweep(t, pool, a, "unreachable-3")
			assertStallLog(t, &logged, f.key, "architect-unreachable", 1, "failed", "phase entry", "launch", "runtime refused restart")
			assertNoStallPost(t, pool, f.key)
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("unrecoverable architect queued controller notices: %v", wakes)
			}
			if starts := architectStartsOf(t, pool, f.key); len(starts) != 1 {
				t.Fatalf("persistent failure queued %d starts; want the original retry alone", len(starts))
			}
		})
	}
}

func TestAFailedAcceptanceRestartOpensNoAsk(t *testing.T) {
	t.Parallel()
	for _, recovered := range []bool{false, true} {
		t.Run(fmt.Sprintf("recovered=%t", recovered), func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			a := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
			f := architectWakeRoot("LEGION-820")
			f.stands, f.status, f.state, f.task = phase.Accepting, "needs_review", supervise.StateFailed, false
			seedArchitectWakeRoot(t, pool, f)
			assertNoAsk := func() {
				t.Helper()
				var count int
				err := pool.QueryRow(t.Context(), `select count(*) from outbox
					where issue = $1 and kind = 'person_ask'`, f.key).Scan(&count)
				if err != nil || count != 0 {
					t.Fatalf("person asks = %d, %v; want none", count, err)
				}
			}
			applySweep(t, pool, a, "first-failure")
			assertNoAsk()
			var pending int64
			if err := pool.QueryRow(t.Context(), `update outbox set lease_token = 'lane', lease_until = now() + interval '1 minute'
				where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' returning id`, f.key).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			applySweep(t, pool, a, "live-retry")
			assertNoAsk()
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().RetryOutbox(t.Context(), tx, pending, "lane", fixedNow, "runtime refused restart", nil); err != nil {
					t.Fatal(err)
				}
			})
			if recovered {
				if _, err := pool.Exec(t.Context(), `update claims set state = 'idle' where issue = $1`, f.key); err != nil {
					t.Fatal(err)
				}
			}
			applySweep(t, pool, a, "after-retry")
			applySweep(t, pool, a, "repeated-sweep")
			assertNoAsk()
			if recovered {
				assertStallLog(t, &logged, f.key, "", 0)
			} else {
				assertStallLog(t, &logged, f.key, "architect-unreachable", 1, "runtime refused restart")
			}
			if root := issue(t, pool, f.key); root.Phase != phase.Accepting || root.Status != f.status {
				t.Fatalf("root moved after failure: %s at %s", root.Status, root.Phase)
			}
		})
	}
}

func assertStallLog(t *testing.T, logged *bytes.Buffer, issue, arm string, want int, facts ...string) {
	t.Helper()
	var count int
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if line == "" {
			continue
		}
		var entry struct {
			Level    string `json:"level"`
			Message  string `json:"msg"`
			Issue    string `json:"issue"`
			Arm      string `json:"arm"`
			Evidence string `json:"evidence"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Message != "admission: a root architect is still stalled" || entry.Issue != issue {
			continue
		}
		count++
		if entry.Level != "ERROR" || entry.Arm != arm {
			t.Errorf("root architect log level = %s, arm = %s; want ERROR, %s", entry.Level, entry.Arm, arm)
		}
		for _, fact := range facts {
			if !strings.Contains(entry.Evidence, fact) {
				t.Errorf("log evidence %q omits %q", entry.Evidence, fact)
			}
		}
	}
	if count != want {
		t.Fatalf("root architect logs on %s = %d, want %d; log:\n%s", issue, count, want, logged)
	}
}

func TestABlockedArchitectRecheckIsLoggedAtTheExistingBound(t *testing.T) {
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
				var logged bytes.Buffer
				a := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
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
					assertStallLog(t, &logged, f.key, "", 0)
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
					assertStallLog(t, &logged, f.key, "", 0)
					if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
						t.Fatalf("the pause floor kept the recheck within its bound, but it queued wakes: %v", wakes)
					}
				} else {
					assertStallLog(t, &logged, f.key, "architect-unreachable", 1, "A start is still queued.", fmt.Sprintf("%d unsuccessful attempts", attempts))
				}
				assertNoStallPost(t, pool, f.key)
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
		name     string
		news     bool
		obsolete bool
		expired  bool
		wantNew  int
		wantLogs int
	}{
		{name: "news alone", news: true, wantNew: 1},
		{name: "recheck names an earlier launch", obsolete: true, wantNew: 1},
		{name: "ordinary start on its way"},
		{name: "ordinary start past the bound still stands in the outbox", expired: true, wantLogs: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			a := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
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
			assertStallLog(t, &logged, f.key, "architect-unreachable", tc.wantLogs)
			assertNoStallPost(t, pool, f.key)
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

func TestARetiredOrSuspendedRootClaimIsNotRetried(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		for _, state := range []supervise.ClaimState{supervise.StateRetired, supervise.StateSuspended} {
			t.Run(fmt.Sprintf("%s/registered=%t", state, registered), func(t *testing.T) {
				pool := migratedPool(t)
				if registered {
					registerController(t, pool)
				}
				var logged bytes.Buffer
				a := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
				f := architectWakeRoot("LEGION-820")
				f.state, f.task = state, false
				seedArchitectWakeRoot(t, pool, f)
				applySweep(t, pool, a, "held-1")
				applySweep(t, pool, a, "held-2")
				if starts := architectStartsOf(t, pool, f.key); len(starts) != 0 {
					t.Fatalf("%s claim queued starts: %+v", state, starts)
				}
				if state == supervise.StateRetired {
					assertStallLog(t, &logged, f.key, "architect-unreachable", 1, "retired")
				} else {
					assertStallLog(t, &logged, f.key, "", 0)
				}
				assertNoStallPost(t, pool, f.key)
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
				var logged bytes.Buffer
				f.state, f.task = supervise.StateFailed, false
				seedArchitectWakeRoot(t, pool, f)
				if paused {
					pauseTestProject(t, pool, fixedNow)
				} else {
					root := issue(t, pool, f.key)
					root.Phase, root.Hold = phase.Held, &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}
					putIssue(t, pool, root)
				}
				applySweep(t, pool, newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil))), "paused-or-held")
				if starts := architectStartsOf(t, pool, f.key); len(starts) != 0 {
					t.Fatalf("paused or held root queued recovery: %+v", starts)
				}
				if paused {
					assertStallLog(t, &logged, f.key, "", 0)
				}
			})
		}
	}
}

func TestASlowBeforeGateRootTellsItsArchitect(t *testing.T) {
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
			if wakes := architectWakes(t, pool, f.key); len(wakes) != 0 {
				t.Fatalf("slow-before-gate architect notice was copied to the controller: %v", wakes)
			}
		})
	}
}

func assertNoStallPost(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	var posts int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2`, issue, record.OutboxKindDispatchMessage).Scan(&posts); err != nil || posts != 0 {
		t.Fatalf("issue reason posts = %d, %v; want none", posts, err)
	}
}
