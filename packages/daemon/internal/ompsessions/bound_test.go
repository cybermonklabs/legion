package ompsessions

import (
	"context"
	"strings"
	"testing"
)

func TestATransactionUsesAtMostFourServerConnections(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn, admin := repairDatabase(t, "legion_ompsessions_bound")
	_, roleURL := testLogin(t, admin, dsn, "legion_ompsessions_bound_norights")
	trace := &tracer{}
	conn := tracedConn(t, roleURL, trace)
	trace.take()
	_, _, err := Written(ctx, conn, podSessionFile)
	sent, connects := trace.take()
	pids := openings(sent)
	if err == nil || !strings.Contains(err.Error(), "each of its 4 tries") || !strings.Contains(err.Error(), "SQLSTATE 42501") {
		t.Errorf("Written as a login every try refuses = %v; want it to fail naming its 4 tries and SQLSTATE 42501", err)
	}
	if connects != 3 || len(pids) != 4 || !distinct(pids) {
		t.Fatalf("the client opened %d connections and opened its transaction on %v; want 3 opened and 4 distinct backends", connects, pids)
	}
	gone(t, admin, pids)
	if !conn.IsClosed() {
		t.Error("after the fourth try the Conn is open, want its connection closed")
	}
	if failure := noRollback(sent); failure != "" {
		t.Error(failure)
	}
}
