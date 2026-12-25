package store

import (
	"fmt"
	"testing"
)

func TestUpgradeDropsOldFaultCopiesWithoutDroppingAgentNotices(t *testing.T) {
	t.Parallel()
	const version = 20261225065604
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)

	cases := []struct {
		lane, kind string
		kept       bool
	}{
		{"controller_notice", "architect-stalled", false},
		{"controller_notice", "intake-gave-up", false},
		{"controller_notice", "provider-errors", false},
		{"controller_notice", "memory-guard-kill", false},
		{"controller_notice", "core-obligation-controller", false},
		{"controller_notice", "claim-write-refused", false},
		{"controller_notice", "pod-wait-held", false},
		{"controller_notice", "update-stalled", false},
		{"controller_notice", "workspace-kept", false},
		{"controller_notice", "workspace-taken", false},
		{"controller_notice", "workspace-no-reader", false},
		{"controller_notice", "closed-check-failed", false},
		{"controller_notice", "merge-unread", false},
		{"controller_notice", "production-check-held", false},
		{"controller_notice", "session-store-fault", false},
		{"controller_notice", "core-obligation-alert", false},
		{"controller_notice", "worker-stalled", false},
		{"notice", "provider-errors", false},
		{"notice", "event-given-up", true},
		{"notice", "claim-write-refused", true},
		{"notice", "closed-check-failed", true},
		{"notice", "merge-unread", true},
		{"notice", "production-check-held", true},
		{"notice", "workspace-no-reader", true},
		{"controller_notice", "held", true},
	}
	ids := make([]int64, len(cases))
	for i, c := range cases {
		issue := fmt.Sprintf("EXAMPLE-%d", i+1)
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, jsonb_build_object('kind', $3::text), 1, now() + interval '1 day', 'test held notice')
			returning id`, c.lane, issue, c.kind).Scan(&ids[i]); err != nil {
			t.Fatalf("seed older %s/%s: %v", c.lane, c.kind, err)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		var present bool
		if err := st.Pool().QueryRow(ctx, `select exists(select 1 from outbox where id = $1)`, ids[i]).Scan(&present); err != nil {
			t.Fatal(err)
		}
		if present != c.kept {
			t.Errorf("older %s/%s row present after upgrade = %t, want %t", c.lane, c.kind, present, c.kept)
		}
	}
}
