//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ClosedSettlementSpec = "Context\n\n" +
	":::ask{#withdrawn-decision urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n\n" +
	":::ask{#answered-decision urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"

func AwaitOwingNothingOn(t *testing.T, database *store.Store, document string, clocks ...*clocktest.Fake) {
	t.Helper()
	AwaitSettledOn(t, fmt.Sprintf("document %s to owe no settlement (whether it owes one)", document), func() (bool, bool) {
		owed := DocumentOwesSettlement(t, database, document)
		return owed, !owed
	}, clocks...)
}

// SettleNow settles document and returns once that settlement has ended. It holds while the test
// has no other write of document open, whose settlement could come after. A document that owes none
// can still have one running: the service starts one at once, whether or not the document owes it.
// So SettleNow waits until the service runs no settlement, of any document. A browser's write can
// be stored after a settlement started, and then the next one waits for the service's own delay. So
// SettleNow asks for another for as long as the idle service leaves the document owing one.
func SettleNow(t testing.TB, documents *docs.Service, database *store.Store, document string, clocks ...*clocktest.Fake) {
	t.Helper()
	documents.SettleNow(document)
	ctx := testwait.GiveUpContext(t)
	AwaitSettledOn(t, fmt.Sprintf("document %s to owe no settlement and its document service to run none (what is left)", document), func() (string, bool) {
		if err := documents.IdleForTest(ctx); err != nil {
			return err.Error(), false
		}
		if DocumentOwesSettlement(t, database, document) {
			documents.SettleNow(document)
			return "it owes one", false
		}
		return "nothing", true
	}, clocks...)
}

func CloseIssueThroughPatch(t *testing.T, handler http.Handler, database *store.Store, issue string) {
	t.Helper()
	CloseArtifactIssue(t, handler, issue)
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() + make_interval(secs => $2) where key = $1`, issue, PastTheRun.Seconds()); err != nil {
		t.Fatalf("move the close of %s past the run: %v", issue, err)
	}
}

func IssueAskEventCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and type like 'ask.%'
	`, issue).Scan(&count); err != nil {
		t.Fatalf("count the ask events of %s: %v", issue, err)
	}
	return count
}

func IssueAskCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the asks of %s: %v", issue, err)
	}
	return count
}

func DocumentOwesSettlement(t testing.TB, database *store.Store, document string) bool {
	t.Helper()
	ctx := context.Background()
	if end, bounded := testwait.GiveUpAt(t); bounded && testwait.Now().Before(end) {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end)
		defer cancel()
	}
	var owed bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (select from doc_settlements_pending where artifact_id = $1)
	`, document).Scan(&owed); err != nil {
		t.Fatalf("read whether %s owes a settlement: %v", document, err)
	}
	return owed
}
