package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// tellerApplication names the pool of the teller a test holds a lock against.
const tellerApplication = "merge-bot-teller"

// tellHolding is a lock another writer holds against the teller, written out so the test runs as
// it stands at main's tip too, where the teller waits for each inside its transaction: the
// departure's issue's owner, which every writer of the issue holds, and a staging writer of this
// build, which holds the repository's staging key and then the departure's row the tell's trigger
// marks told.
type tellHolding struct {
	name    string
	noIssue bool
	hold    func(left mergebot.StagingLeft) storetest.InvocationHold
}

var tellHoldings = []tellHolding{
	{name: "the issue's owner", hold: func(left mergebot.StagingLeft) storetest.InvocationHold {
		return storetest.InvocationHold{
			Hold: func(ctx context.Context, conn *pgx.Conn) error {
				tx, err := conn.Begin(ctx)
				if err != nil {
					return err
				}
				return store.LockOwner(ctx, tx, store.IssueOwner(left.IssueKey))
			},
			Release: `rollback`,
		}
	}},
	{name: "a staging writer of this build", hold: stagingWriterHold},
	{name: "a staging writer of this build, a departure with no issue", noIssue: true, hold: stagingWriterHold},
}

func stagingWriterHold(left mergebot.StagingLeft) storetest.InvocationHold {
	return storetest.InvocationRows(
		fmt.Sprintf(`select pg_advisory_xact_lock(hashtextextended('%s', 0))`, left.Repo),
		fmt.Sprintf(`select 1 from merge_bot_staging_left where repo = '%s' and staging = '%s' and number = %d for update`, left.Repo, left.Staging, left.Number))
}

// namedTeller is a teller of database's whose every connection shows tellerApplication.
func namedTeller(t *testing.T, database *store.Store) *MergeBotTeller {
	t.Helper()
	named := storetest.InvocationStore(t, database, tellerApplication)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: named, Events: broker})
	testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
	return NewMergeBotTeller(Deps{Store: named, Docs: documents, Events: broker})
}

// requireTold fails t unless left's tell is recorded, with its comment where left names an issue.
func requireTold(t *testing.T, database *store.Store, left mergebot.StagingLeft) {
	t.Helper()
	var n int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from merge_bot_tells
		where repo = $1 and number = $2 and head = $3 and staging = $4 and ($5 = '' or comment_id is not null)`,
		left.Repo, left.Number, left.Head, left.Staging, left.IssueKey).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the tell of %+v: %d rows, %v; want 1", left, n, err)
	}
}

// The teller, beside each lock another writer holds against it for 6 s, waits for it before its
// transaction begins (Verification v27, merge bot sites): from before the wait until the tell
// commits, every transaction of the teller ends within 5 s, its bounded tries included; no
// transaction that waited is the one that wrote the tell; that one began after the holder let go;
// and the tell, with its comment where the departure names an issue, commits. Not parallel: the
// witness's samplers judge gaps of 100 ms.
func TestTheMergeBotTellerWaitsForItsLocksBeforeItsTransaction(t *testing.T) {
	for _, holding := range tellHoldings {
		t.Run(holding.name, func(t *testing.T) {
			_, database, left := newTellerCase(t, mergebot.ModeStage)
			if holding.noIssue {
				left.IssueKey = ""
			}
			storetest.RecordInvocationWrites(t, database, "merge_bot_tells")
			teller := namedTeller(t, database)
			told, invocation := storetest.WitnessInvocation(t, database, tellerApplication, holding.hold(left), func(ctx context.Context) error {
				told, err := teller.Tell(ctx, left)
				if err == nil && !told {
					err = fmt.Errorf("the teller answered false once the holder let go")
				}
				return err
			})
			if told != nil {
				t.Fatalf("Tell: %v", told)
			}
			invocation.RequireMovedWait(t)
			requireTold(t, database, left)
		})
	}
}

// The teller whose context ends while it waits behind each lock answers the cancellation, leaves
// no transaction open and no lock held, and tells the departure once the holder let go.
func TestTheMergeBotTellerCancelledInItsWaitLeavesNothing(t *testing.T) {
	for _, holding := range tellHoldings {
		t.Run(holding.name, func(t *testing.T) {
			base, database, left := newTellerCase(t, mergebot.ModeStage)
			if holding.noIssue {
				left.IssueKey = ""
			}
			teller := namedTeller(t, database)
			storetest.CancelledInvocation(t, database, tellerApplication, holding.hold(left), func(ctx context.Context) error {
				_, err := teller.Tell(ctx, left)
				return err
			})
			if told, err := base.Tell(t.Context(), left); err != nil || !told {
				t.Fatalf("Tell once the holder let go = %t, %v", told, err)
			}
			requireTold(t, database, left)
		})
	}
}
