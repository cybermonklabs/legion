//go:build testhooks

package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/rolesend"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
)

const endsApplication = "role-copy-ends"

func endsStore(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	named := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["application_name"] = endsApplication
	})
	limits := named.Pool.TurnLimits()
	limits.GiveWay = 50 * time.Millisecond
	named.Pool.SetTurnLimitsForTest(limits)
	return named
}

type endWindow struct {
	database        *store.Store
	issue, document string
	pass            func(ctx context.Context) (failed bool)
	ended           func(t *testing.T)
}

func (w endWindow) owner() store.Owner {
	if w.document != "" {
		return store.ArtifactOwner(w.document)
	}
	return store.IssueOwner(w.issue)
}

func expiryWindow(t *testing.T, rig *roleRig, deps Deps, role string, event int64) endWindow {
	t.Helper()
	deps.Store = endsStore(t, rig.database)
	outbox := holding(t, deps)
	return endWindow{
		database: rig.database,
		pass: func(ctx context.Context) bool {
			_, failed := outbox.passKeptExpiries(ctx, unfenced{})
			return failed
		},
		ended: func(t *testing.T) {
			t.Helper()
			if outcome := lastExpiry(t, rig.database, event, role); outcome != expiryUndelivered {
				t.Fatalf("event %d's last expiry is settled %q, want %s", event, outcome, expiryUndelivered)
			}
		},
	}
}

func cannotKeepWindow(t *testing.T, rig *roleRig, role string, event int64) endWindow {
	t.Helper()
	owedExpiry(t, rig.database, event, role, 1, 999991, nil)
	refusing := failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrRefused}
	return expiryWindow(t, rig, rig.withIssueMessages(t, rig.publisherOn(refusing)), role, event)
}

func TestEachUndeliveredEndWaitsForTheOwnerOfItsCommentHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	silentRig := func(t *testing.T, role string) *roleRig {
		rig := newRoleRig(t)
		rig.silent(t, contracts.RoleTopicPrefix+role)
		return rig
	}
	for _, row := range []struct {
		name  string
		ready func(t *testing.T) endWindow
	}{
		{"the notice of the last keep", func(t *testing.T) endWindow {
			const role = "end-waits-last-notice"
			rig := silentRig(t, role)
			deps := rig.withIssueMessages(t, rig.deps())
			window := expiryWindow(t, rig, deps, role, keptToTheLastNotice(t, rig, holding(t, deps), role).ID)
			window.issue = "T-1"
			return window
		}},
		{"a copy that cannot be kept again", func(t *testing.T) endWindow {
			const role = "end-waits-cannot-keep"
			rig := silentRig(t, role)
			window := cannotKeepWindow(t, rig, role, rig.routedEvent(t, "T-1", role, alice).ID)
			window.issue = "T-1"
			return window
		}},
		{"a copy of a project document's event that cannot be kept again", func(t *testing.T) endWindow {
			const role = "end-waits-document"
			rig := silentRig(t, role)
			event, _, document := projectDocumentAnswer(t, rig, role)
			window := cannotKeepWindow(t, rig, role, event)
			window.document = document
			return window
		}},
		{"a copy that the role service refused", func(t *testing.T) endWindow {
			rig := newServedRig(t, true, func(deps *Deps) { deps.Store = endsStore(t, deps.Store) })
			event := rig.event(t)
			rig.told.tell(rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
			return endWindow{
				database: rig.database, issue: relayIssue,
				pass: func(ctx context.Context) bool {
					rig.outbox.scan(ctx, unfenced{})
					return false
				},
				ended: func(t *testing.T) {
					t.Helper()
					rig.requireEventTold(t, event, rig.now(), notDelivered, "(`key_taken`)", sendAgain)
				},
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			window := row.ready(t)
			owner := window.owner()
			holder, err := window.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the other writer: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(ctx, holder, owner); err != nil {
				t.Fatalf("hold the lock of %s: %v", owner.LockKey(), err)
			}

			passed := make(chan bool, 1)
			go func() { passed <- window.pass(ctx) }()
			pid := storetest.LockWaitingBackend(t, window.database, endsApplication, passed)
			if pid == 0 {
				t.Fatalf("the pass ended (failed: %t) while this test held the lock of %s", <-passed, owner.LockKey())
			}
			if failed, early := storetest.WaitForQueuedBehind(t, holder, pid, passed); early {
				t.Fatalf("the pass ended (failed: %t) while this test held the lock of %s", failed, owner.LockKey())
			}
			holds, err := storetest.HoldsTransactionID(ctx, window.database, pid)
			if err != nil {
				t.Fatal(err)
			}
			if holds {
				t.Fatalf("the end waits for %s, the owner of its comment, with a transaction id already open", owner.LockKey())
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the lock of %s: %v", owner.LockKey(), err)
			}

			if failed := testwait.Receive(t, "the pass to end once "+owner.LockKey()+" was released", passed); failed {
				t.Fatalf("the pass failed once %s was released", owner.LockKey())
			}
			window.ended(t)
			if comments := undeliveredComments(t, window.database); len(comments) != 1 ||
				comments[0].issue != window.issue || comments[0].document != window.document {
				t.Fatalf("the outbox's comments are %+v, want one on %s", comments, owner.LockKey())
			}
		})
	}
}
