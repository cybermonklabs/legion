package intake

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The close of a request on LEGION-9, an issue no row records, reads the steps pending on that
// request (workflow's basisAskClosed, record's GatesByPendingAsk) under its production scope
// (ScopeOf) on its first, shared attempt: the scope holds the issue's own key (issue/LEGION-9),
// under which the ancestor guard allows the read, as a document event's scope does
// (DispatchArtifact). Control: the scope without the issue key, under which the guard refuses the
// read (ErrNeedsExclusive) and the close runs again exclusive (review of #9298, finding 12).
func TestAnAskCloseOnAnUnrecordedIssueReadsItsPendingStepsShared(t *testing.T) {
	t.Parallel()
	st, err := testpg.OpenStore(context.Background(), testpg.Clone(t, "legion_intake_test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject("LEGION")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	closed := DispatchAskClosed{Key: "LEGION-9", Ask: "ask-1", Kind: record.AskApproval, State: "answered"}
	var attempts int
	var first error
	if err := store.TransactScoped(ctx, st.Pool(), "the close of ask-1", ScopeOf(closed), func(ctx context.Context, tx pgx.Tx) error {
		attempts++
		_, err := record.NewStore().GatesByPendingAsk(ctx, tx, closed.Key, closed.Ask)
		if attempts == 1 {
			first = err
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || first != nil {
		t.Fatalf("the close ran %d times, its first read answering %v, want one shared attempt whose read the guard allows", attempts, first)
	}
}
