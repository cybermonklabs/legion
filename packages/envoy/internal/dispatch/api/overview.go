package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/activityoverview"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// overviewWindow is the window a read covers when it names none: the day before its cut, which is
// the Overview's own default.
const overviewWindow = 24 * time.Hour

func (s *server) overview(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project := r.URL.Query().Get("project")
	if !projectKeyPattern.MatchString(project) {
		writeError(w, r, apicode.InvalidQuery,
			"name the project whose issues the Overview reads, as project=<key>: "+contracts.ProjectKeyRule)
		return
	}
	if _, err := s.callerViewer(r); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	to := time.Now().UTC()
	if at := r.URL.Query().Get("to"); at != "" {
		parsed, err := time.Parse(time.RFC3339, at)
		if err != nil {
			writeError(w, r, apicode.InvalidQuery, "to is a UTC time in RFC 3339, or absent for now")
			return
		}
		to = parsed.UTC()
	}
	tables := &activityoverview.Tables{Pool: s.deps.Store.Pool}
	// The merges come from Dispatch's own attribution rows, through delivery's exported read.
	attributor := delivery.NewAttributor()
	reader := &activityoverview.Reader{
		Tables: tables,
		Merges: &activityoverview.Merges{Pool: s.deps.Store.Pool, Source: attributor, Tables: tables},
		Open:   &activityoverview.Open{Pool: s.deps.Store.Pool, Source: attributor, Tables: tables},
		Moves:  &activityoverview.ShouldMoveReader{Tables: tables},
	}
	answer, err := reader.Read(r.Context(), activityoverview.Selection{
		Project: project, Checkpoint: to.Add(-overviewWindow), To: to,
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
