package api

import (
	"cmp"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// listCIReconcilePasses answers the CI reconcile passes of the last day, newest first.
//
// The pass logs one INFO line and the container log rotates - the production pod's reached back
// 45 minutes - so the counts also live in ci_reconcile_passes, and this is how a person or an agent
// reads them without a shell on the pod. It reads rows and nothing else: a row with no end time is
// read as a pass still running only while its process is live, the lease is held and it is the
// newest row (cireconcile.RecentPasses), and this route decides none of that itself. A pass names
// a process and its counts and no project's row, so the sight gate serves it to every caller but a
// restricted member (sightOpenOnly) and it holds nothing to keep from one.
func (s *server) listCIReconcilePasses(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	passes, err := cireconcile.RecentPasses(r.Context(), s.deps.Store.Pool, s.ciPassLiveWindow())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, passes)
}

// ciPassLiveWindow is the live window both CI reconcile passes routes judge a pass's process by:
// processes.LiveWindow, unless a test gave this server a window of its own (processLiveWindow).
func (s *server) ciPassLiveWindow() time.Duration {
	return cmp.Or(s.processLiveWindow, processes.LiveWindow)
}
