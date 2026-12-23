package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestACoreObligationConfigRefusalTellsTheStepOwner(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root, owed := refusedCheckerAtStep2(t, pool)
	notices := noticesOf(t, pool, root.Key, "core-obligation-config")
	if len(notices) != 1 {
		t.Fatalf("configuration refusal notices = %+v; want one for the step owner", notices)
	}
	n := notices[0]
	if n.Obligation == nil || *n.Obligation != owed ||
		!strings.Contains(n.Reason, "role checker, whose model m-b") || !strings.Contains(n.Reason, "`models` setting") {
		t.Fatalf("configuration refusal notice = %+v; want the obligation, the refused role and its unlisted model", n)
	}
	if posts := outboxStrings(t, pool, `select payload->>'body' from outbox where issue = $1 and kind = 'dispatch_message' and payload->>'body' like '%checker%'`, root.Key); len(posts) != 0 {
		t.Fatalf("configuration refusal posted to the issue: %v", posts)
	}
}

func TestARootArchitectDeathNoticeCarriesTheFailureFields(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	engine := stepEngine(nil)
	applyOwned(t, pool, engine, "failed-root", intake.ClaimFailed{Issue: root.Key, Role: claim.RoleArchitect,
		Reason: budgetRanOut, Death: evictedDeath(claim.RoleArchitect), PodEnd: evictedPodEnd, Cause: supervise.CauseDied})
	notices := noticesOf(t, pool, root.Key, "worker-died")
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
		t.Fatalf("worker-died notices = %+v; want one architect copy", notices)
	}
	n := notices[0]
	if n.Failure == nil || n.Failure.Detail != budgetRanOut || n.Failure.Death != evictedDeath(claim.RoleArchitect) {
		t.Fatalf("architect's structured failure = %+v", n.Failure)
	}
	if !strings.Contains(n.Reason, evictedPodEnd) || !strings.Contains(n.Reason, "the daemon starts it again now") || strings.Contains(n.Reason, budgetRanOut) {
		t.Fatalf("architect's reason = %q; want the pod end and restart without duplicating the failure detail", n.Reason)
	}
	if copies := outboxStrings(t, pool, `select payload->>'kind' from outbox where issue = $1
		and kind = 'controller_notice' and payload->>'kind' = 'worker-died'`, root.Key); len(copies) != 0 {
		t.Fatalf("root architect death was copied to the controller: %v", copies)
	}
}
