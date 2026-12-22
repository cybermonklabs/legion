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
			if got := outboxRows(t, pool); got != 1 {
				t.Fatalf("project fault wrote %d outbox rows; want only the unchanged controller copy", got)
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

func TestARootArchitectsWorkerDiedNoticeKeepsStructuredFailure(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			registerReplacementTestController(t, pool, registered)
			root := acceptingRoot(t, pool)
			engine := stepEngine(nil)
			applyOwned(t, pool, engine, "failed-root", intake.ClaimFailed{Issue: root.Key, Role: claim.RoleArchitect,
				Reason: budgetRanOut, Death: evictedDeath(claim.RoleArchitect), PodEnd: evictedPodEnd, Cause: supervise.CauseDied})
			notices := noticesOf(t, pool, root.Key, "worker-died")
			if len(notices) != 1 {
				t.Fatalf("worker-died notices = %+v; want the architect copy", notices)
			}
			n := notices[0]
			if n.Failure == nil || n.Failure.Detail != budgetRanOut || n.Failure.Death != evictedDeath(claim.RoleArchitect) {
				t.Fatalf("architect's structured failure = %+v", n.Failure)
			}
			if !strings.Contains(n.Reason, evictedPodEnd) || !strings.Contains(n.Reason, "the daemon starts it again now") || strings.Contains(n.Reason, budgetRanOut) {
				t.Fatalf("architect's reason = %q; want the pod end and restart without duplicating the failure detail", n.Reason)
			}
			if controller := outboxStrings(t, pool, `select payload->>'kind' from outbox where issue = $1 and kind = 'controller_notice' and payload->>'kind' = 'worker-died'`, root.Key); len(controller) != 1 {
				t.Fatalf("legacy controller copies = %v; want one", controller)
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
	rows := outboxStrings(t, pool, `select f.evidence::text from operator_faults f join outbox o on o.id = f.notice_row
		where f.issue = $1 and f.kind = '`+kind+`' and o.kind = 'controller_notice' and o.issue = f.issue`, issue)
	if len(rows) != 1 {
		t.Fatalf("operator faults with a legacy notice link for %s = %v; want one", issue, rows)
	}
	for _, part := range fragments {
		if !strings.Contains(rows[0], part) {
			t.Errorf("operator fault evidence %q omits %q", rows[0], part)
		}
	}
}
