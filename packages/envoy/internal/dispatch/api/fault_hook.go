package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The fault test hook: PUT /api/v1/_test/faults/{point} sets a point and DELETE clears it (and
// the same at /api/v2/_test/faults/{point}), on the process the call lands on, as the slow-write
// hook does. A set point makes one read fail, so its route takes the branch it takes when that
// read really fails and answers that branch's own status, code and words. No state the API can
// make reaches those branches, and a browser test's stub of such an answer is checked against the
// real server's, so the server makes the answer itself rather than the test writing one. A point
// holds until a DELETE clears it or the process ends: the harness's reset of the database between
// scenarios leaves it set, as it leaves a live write pause armed. Test-only: mounted only under
// Deps.TestHooksEnabled.

// faultPoint is one read the fault test hook can make fail.
type faultPoint int

const (
	// faultEventHead fails the read of the event log's head that GET /auth/whoami answers
	// (eventFeedHead), which whoami answers 503 EVENT_HEAD_READ_FAILED.
	faultEventHead faultPoint = iota
	// faultSearchResults fails the results read of the search routes (searchAnswer), which they
	// answer as every failure no refusal names (writeHandlerError).
	faultSearchResults
	faultPointCount
)

// faultPointNames is each point by the name the hook's path gives it.
var faultPointNames = [faultPointCount]string{
	faultEventHead:     "event-head",
	faultSearchResults: "search-results",
}

// faultAt is the failure point stands in for while the hook has it set on this process, and nil
// otherwise, which is every call on a server without TestHooksEnabled.
func (s *server) faultAt(point faultPoint) error {
	if !s.faults[point].Load() {
		return nil
	}
	return fmt.Errorf("the fault test hook has set the point %s", faultPointNames[point])
}

// setFault is PUT /api/v1/_test/faults/{point} and PUT /api/v2/_test/faults/{point}: 204 once the
// point is set, whether or not it was set already.
func (s *server) setFault(w http.ResponseWriter, r *http.Request) {
	if point, ok := s.faultPointOf(w, r); ok {
		s.faults[point].Store(true)
		w.WriteHeader(http.StatusNoContent)
	}
}

// clearFault is DELETE /api/v1/_test/faults/{point} and DELETE /api/v2/_test/faults/{point}: 204
// once the point is clear, whether or not it was set, so a test can clear a point it may have left
// set without reading first.
func (s *server) clearFault(w http.ResponseWriter, r *http.Request) {
	if point, ok := s.faultPointOf(w, r); ok {
		s.faults[point].Store(false)
		w.WriteHeader(http.StatusNoContent)
	}
}

// faultPointOf authenticates the caller, as every test hook does, and answers the point the path
// names, refusing a name no point has 400 FAULT_POINT_INPUT.
func (s *server) faultPointOf(w http.ResponseWriter, r *http.Request) (faultPoint, bool) {
	if !s.requireAuthenticated(w, r) {
		return 0, false
	}
	name := r.PathValue("point")
	for point, known := range faultPointNames {
		if name == known {
			return faultPoint(point), true
		}
	}
	writeError(w, r, apicode.FaultPointInput, "point must be one of "+strings.Join(faultPointNames[:], ", "))
	return 0, false
}
