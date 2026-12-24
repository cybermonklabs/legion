package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestACoreObligationConfigRefusalTellsTheStepOwner(t *testing.T) {
	t.Parallel()
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered=%t", registered), func(t *testing.T) {
			pool := migratedPool(t)
			if registered {
				ctx := t.Context()
				st, err := store.Open(ctx, pool.Config().ConnString())
				if err != nil {
					t.Fatal(err)
				}
				defer st.Close()
				generation, err := st.MintController(ctx, "legion", []byte("capability"))
				if err != nil {
					t.Fatal(err)
				}
				if ok, err := st.RegisterController(ctx, "legion", generation, "ses-controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
					t.Fatalf("register the controller = %t, %v, want true, nil", ok, err)
				}
			}
			root, _ := refusedCheckerAtStep2(t, pool)
			var owed record.ObligationRef
			if err := pool.QueryRow(t.Context(), `select o.kind, o.subject, o.episode from core_live_obligations o
				join core_start_errors s on s.project = o.project and s.issue = o.issue and s.generation = o.generation and s.owed_effect = o.episode
				where o.issue = $1 and o.kind = 'step'`, root.Key).Scan(&owed.Kind, &owed.Subject, &owed.Episode); err != nil {
				t.Fatalf("read the refused start's obligation: %v", err)
			}
			notices := noticesOf(t, pool, root.Key, record.CoreObligationConfigNotice)
			if len(notices) != 1 || notices[0].Obligation == nil || *notices[0].Obligation != owed || notices[0].Reason != checkerRefused {
				t.Fatalf("configuration notices = %+v, want one with %q and obligation %+v", notices, checkerRefused, owed)
			}
			assertNoControllerConfigNotice(t, pool, root.Key)
			if posts := outboxStrings(t, pool, `select payload->>'body' from outbox where issue = $1 and kind = 'dispatch_message' and payload->>'body' like '%checker%'`, root.Key); len(posts) != 0 {
				t.Fatalf("configuration refusal posted to the issue: %v", posts)
			}
		})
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
}
