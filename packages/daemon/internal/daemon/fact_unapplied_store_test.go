package daemon

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestALiveFactTheStoreRefusesForItsSchemaStopsTheDaemon(t *testing.T) {
	t.Parallel()
	w, _, logged := terminalUnappliedRuntime(t, "LEGION-1", &pgconn.PgError{Severity: "ERROR", Code: "42703", Message: `column "x" does not exist`})
	w.failed = make(chan error, 1)
	c := terminalClaims(t, "legion", 1)[0]
	w.terminal(c, supervise.StateReady)
	select {
	case err := <-w.failed:
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.Code != "42703" {
			t.Errorf("the daemon stopped with %v, want the store's 42703", err)
		}
	default:
		t.Errorf("the daemon did not stop on a fact the store refused for its schema")
	}
	if got := len(jsonLines(t, logged, storeRefusedLine)); got != 1 {
		t.Errorf("the store-refused lines number %d, want 1", got)
	}
	if got, alerted := len(jsonLines(t, logged, unappliedLine)), len(jsonLines(t, logged, alertline.Message)); got != 0 || alerted != 0 {
		t.Errorf("the unapplied lines number %d and the alert lines %d, want none: the failure is the store's", got, alerted)
	}
}
