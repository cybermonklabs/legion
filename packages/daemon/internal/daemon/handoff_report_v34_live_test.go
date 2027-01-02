//go:build e2e

package daemon

import (
	"net/http"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func legacyImplementationBefore(r *lateCompletionLive) map[string]bool {
	r.t.Helper()
	var listed stepRecordsRead
	started := make(map[string]bool)
	r.await("new Dispatch to project the released implementer's open run", time.Minute, func() bool {
		clear(started)
		r.dispatch.user(http.MethodGet, "/api/v1/issues/"+r.key+"/steps", nil, http.StatusOK, &listed)
		open := 0
		for _, step := range listed.records() {
			if step.Kind != "step" || step.StartedAt == nil {
				continue
			}
			switch step.Role {
			case string(claim.RoleImplementer):
				started[step.ID] = step.EndedAt == nil
				if step.EndedAt == nil {
					open++
				}
			case string(claim.RoleTester):
				r.t.Fatalf("the testing run %s started before the implementation report", step.ID)
			}
		}
		if open > 1 {
			r.t.Fatalf("Dispatch shows %d simultaneous implementation runs before the handoff; want one", open)
		}
		return open == 1
	})
	return started
}
