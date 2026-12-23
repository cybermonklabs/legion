package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// relayPoolName is the application_name every connection of the delivery relay's pool names
// itself (store.OpenRelay), and no other pool's does.
const relayPoolName = "dispatch-relay"

// The delivery relay works through a pool of its own (store.OnRelayPool), so a request that
// waits for its delivery's outcome waits behind no other request's connection. Each transaction
// of the relay that holds its post's owner or its rows before it begins takes its connection
// there too, for its waits and its transaction. Here the server's store has the relay's pool open,
// as cmd/dispatch opens it, and a relay of a mention and of an issue message runs its claim and its
// settle under the relay's mark: each commits on a connection of the relay's pool.
func TestTheRelaysHeldTransactionsRunOnTheRelaysPool(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		kind relayPost
	}{{"mention", relayMention}, {"issue message", relayIssueMessage}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRig(t, "POOL", row.kind)
			if err := rig.database.Pool.OpenRelay(); err != nil {
				t.Fatalf("open the relay's pool: %v", err)
			}
			var names []string
			ctx := store.WithBeforeCommit(store.OnRelayPool(context.Background()), func(ctx context.Context, tx pgx.Tx) error {
				var name string
				if err := tx.QueryRow(ctx, `select current_setting('application_name')`).Scan(&name); err != nil {
					return err
				}
				names = append(names, name)
				return nil
			})
			attempt := rig.served.relayedAttemptOf(rig.intent)
			if found, err := attempt.load(ctx); err != nil || !found {
				t.Fatalf("load the post of the intent: found %t, %v", found, err)
			}
			state, err := attempt.inspectAndClaim(ctx)
			if err != nil || state.claim.claimedAt.IsZero() {
				t.Fatalf("claim the attempt: %+v, %v", state, err)
			}
			if _, err := rig.served.settleRelayIntent(ctx, rig.intent, attempt, relaySettle{
				claim: state.claim, intentState: model.IntentSent, attemptState: model.DeliveryStateSent, updateAttempt: true,
			}, model.Fence{}); err != nil {
				t.Fatalf("settle the attempt: %v", err)
			}
			if len(names) != 2 {
				t.Fatalf("the claim and the settle committed %d transactions (%q), want two", len(names), names)
			}
			for _, name := range names {
				if name != relayPoolName {
					t.Errorf("a held transaction of the relay committed on a connection named %q, want the relay pool's %q", name, relayPoolName)
				}
			}
		})
	}
}
