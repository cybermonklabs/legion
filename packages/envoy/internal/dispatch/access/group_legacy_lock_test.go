package access

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAccessLocksExcludeThePreviousRelease(t *testing.T) {
	t.Parallel()
	const provenance = "854c264ee3aa8477c7c4077acd9e76796c06094d:packages/envoy/internal/dispatch/access/store.go"
	storetest.RequireLegacyLockBindings(t, []storetest.LegacyLock{
		{
			Name: "group name", Provenance: provenance + ":LockGroupName",
			Previous: `select pg_advisory_xact_lock(hashtextextended('access_group:' || $1, 0))`, Args: []any{"operators"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return LockGroupName(ctx, tx, "operators") },
			Bindings: storetest.LegacyExtended | storetest.LegacyConcat | storetest.LegacyAdvisory | storetest.LegacySeedOverload,
		},
		{
			Name: "Slack channels", Provenance: provenance + ":lockSlackChannels",
			Previous: `select pg_advisory_xact_lock(hashtext('dispatch-slack-channel'), 0)`,
			Current:  lockSlackChannels, Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
		{
			Name: "owner groups", Provenance: provenance + ":roomForAGroup",
			Previous: `select pg_advisory_xact_lock(hashtext('dispatch-group-owner'), hashtext($1))`, Args: []any{"owner@example.test"},
			Current:  func(ctx context.Context, tx pgx.Tx) error { return roomForAGroup(ctx, tx, "owner@example.test") },
			Bindings: storetest.LegacyHashtext | storetest.LegacyAdvisory,
		},
	})
}
