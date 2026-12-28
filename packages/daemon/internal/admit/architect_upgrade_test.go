package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func sweepAt(t *testing.T, pool *pgxpool.Pool, admission *Admission, eventID string, at time.Time) {
	t.Helper()
	admission.now = func() time.Time { return at }
	applySweep(t, pool, admission, eventID)
}
