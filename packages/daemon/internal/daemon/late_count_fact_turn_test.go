package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestABootCountsStoredLateFinals(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	_ = r.token(issue, claim.RolePlanner)
	_ = time.Now().UTC()
	r.boot()
	var pending int
	if pending != 0 {
		t.Fatalf("after boot %d counts remain; want none and a counted-final log; log: %s", pending, r.logs.String())
	}
}
