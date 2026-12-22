package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAControllerMemoryGuardKillIsOneProjectFault(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			registerReplacementTestController(t, pool, registered)
			engine := testEngine(config.DesignGateRootIssues, nil)
			report := memoryGuardKillReport()
			applyControllerKill(t, pool, engine, claim.ControllerToken("legion"), report)
			applyControllerKill(t, pool, engine, claim.ControllerToken("legion"), report)
			assertReplacementFault(t, pool, "LEGION", "memory-guard-kill", "pod-controller", "guard-7f3a", "python3", "4242", "4.00 GiB")
			if rows := outboxStrings(t, pool, `select kind from outbox where issue = $1 and kind in ('notice', 'controller_notice', 'dispatch_message')`, "LEGION"); len(rows) != 0 {
				t.Fatalf("project fault queued unrelated messages: %v", rows)
			}
		})
	}
}

func TestARefusedCoreObligationStartTellsTheOwnerAndRecordsOneFault(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			registerReplacementTestController(t, pool, registered)
			root, owed := refusedCheckerAtStep2(t, pool)
			assertReplacementFault(t, pool, root.Key, "core-obligation-config", "checker", "roles", "step 2")
			var found []record.Notice
			for _, payload := range noticeRows(t, pool) {
				if notice, ok := payload.(record.Notice); ok && notice.Obligation != nil && *notice.Obligation == owed &&
					strings.Contains(notice.Reason, "checker") && strings.Contains(notice.Reason, "roles") {
					found = append(found, notice)
				}
			}
			if len(found) != 1 {
				t.Fatalf("owner notices naming the refused obligation and setting = %+v; want one", found)
			}
			if posts := outboxStrings(t, pool, `select payload->>'body' from outbox where issue = $1 and kind = 'dispatch_message' and payload->>'body' like '%checker%'`, root.Key); len(posts) != 1 {
				t.Fatalf("operator issue messages = %v; want one reason", posts)
			}
		})
	}
}

func TestARootArchitectDeathQueuesNoControllerNotice(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			registerReplacementTestController(t, pool, registered)
			root := acceptingRoot(t, pool)
			engine := stepEngine(nil)
			death := evictedDeath(claim.RoleArchitect)
			const startFailure = "the preceding launch could not start the process"
			applyOwned(t, pool, engine, "failed-root", intake.ClaimFailed{Issue: root.Key, Role: claim.RoleArchitect,
				Reason: budgetRanOut, Death: death, PodEnd: evictedPodEnd,
				StartFailure: startFailure, Cause: supervise.CauseDied,
				Budgets: supervise.Budgets{LaunchFailures: 1, Deaths: 3, PromptFailures: 2, PromptRetires: 1},
				Limits:  supervise.Limits{LaunchFailures: 3, PromptFailures: 5, PromptRetires: 2}})
			notices := noticesOf(t, pool, root.Key, "worker-died")
			if len(notices) != 1 {
				t.Fatalf("worker-died notices = %+v; want the architect copy", notices)
			}
			n := notices[0]
			want := record.NoticeFailure{Cause: "died", Detail: budgetRanOut, Death: death, StartFailure: startFailure,
				LaunchFailures: record.FailureBudget{Count: 1, Limit: 3}, Deaths: record.FailureBudget{Count: 3, Limit: 3},
				PromptFailures: record.FailureBudget{Count: 2, Limit: 5}, PromptRetires: record.FailureBudget{Count: 1, Limit: 2}}
			if n.Role != claim.RoleArchitect || n.Phase != phase.Accepting || n.Failure == nil || *n.Failure != want {
				t.Fatalf("architect's worker-died = %+v with failure %+v; want the accepting architect and %+v", n, n.Failure, want)
			}
			if !strings.Contains(n.Reason, evictedPodEnd) || !strings.Contains(n.Reason, "the daemon starts it again now") || strings.Contains(n.Reason, budgetRanOut) {
				t.Fatalf("architect's reason = %q; want the pod end and restart without duplicating the failure detail", n.Reason)
			}
			if controller := outboxStrings(t, pool, `select payload->>'kind' from outbox where issue = $1 and kind = 'controller_notice'`, root.Key); len(controller) != 0 {
				t.Fatalf("the root architect's death queued controller notices %v, want none", controller)
			}
		})
	}
}

func registerReplacementTestController(t *testing.T, pool *pgxpool.Pool, registered bool) {
	t.Helper()
	if !registered {
		return
	}
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	generation, err := st.MintController(t.Context(), "legion", []byte("capability"))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.RegisterController(t.Context(), "legion", generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
		t.Fatalf("register controller = %t, %v", ok, err)
	}
}

func assertReplacementFault(t *testing.T, pool *pgxpool.Pool, issue, kind string, fragments ...string) {
	t.Helper()
	rows := outboxStrings(t, pool, `select evidence::text from operator_faults where issue = $1 and kind = '`+kind+`'`, issue)
	if len(rows) != 1 {
		t.Fatalf("operator faults of kind %s for %s = %v; want one", kind, issue, rows)
	}
	if legacy := outboxStrings(t, pool, `select payload::text from outbox where issue = $1 and kind = 'controller_notice'`, issue); len(legacy) != 0 {
		t.Fatalf("fault for %s also queued controller copies: %v", issue, legacy)
	}
	if linked := outboxStrings(t, pool, `select notice_row::text from operator_faults where issue = $1 and notice_row is not null`, issue); len(linked) != 0 {
		t.Fatalf("new fault for %s links to controller rows %v", issue, linked)
	}
	for _, part := range fragments {
		if !strings.Contains(rows[0], part) {
			t.Errorf("operator fault evidence %q omits %q", rows[0], part)
		}
	}
}
