package daemon

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A live fact the store refuses for a schema the binary is ahead of (42703, an undefined column)
// is the store's failure, not the fact's (storeFailure): it stops the daemon (w.failed), as every
// failed fact did before, so the next boot's migrate and replay settle it. It is not left
// unapplied as the fact's own failure, held back or alerted. The control is the same refusal read
// as the fact's own (settleLive's store case removed), under which it is left unapplied instead.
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
