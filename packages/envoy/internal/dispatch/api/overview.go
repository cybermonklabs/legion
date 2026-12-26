package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/activityoverview"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// overviewWindow is the period a read covers when it names no checkpoint: the day before its
// cut, which is the Overview's own default.
const overviewWindow = 24 * time.Hour

// overviewQuery is what a read of the Overview takes. Declaring the three here is what makes the
// generated document cover the request as well as the answer, so the page sends them typed
// rather than casting its own query: project is required, and to and since are times the
// decoder parses, so a bad one is refused before the handler runs.
//
// Each one's meaning is in the route's Description, not in a description tag: v2QueryParameters
// renders a parameter's name, type and whether it is required, and describes only the limit of a
// listing, so a description tag here would be a tag that does nothing.
type overviewQuery struct {
	Project string     `query:"project" required:"true"`
	To      *time.Time `query:"to"`
	Since   *time.Time `query:"since"`
}

func (s *server) overview(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := v2Query[overviewQuery](r)
	project := query.Project
	if !projectKeyPattern.MatchString(project) {
		writeError(w, r, apicode.InvalidQuery,
			"name the project whose issues the Overview reads, as project=<key>: "+contracts.ProjectKeyRule)
		return
	}
	// The caller's own access, carried into the read boundary rather than used here alone: every
	// statement of the Overview filters by it before it aggregates, because a count or a rank
	// computed over rows the caller cannot see leaks them whatever is filtered from the answer.
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A project this caller does not read is answered as one that does not exist, which is what
	// every other read of this server answers (readsProjectOf, project_controller.go): not an
	// empty Overview, and not a refusal that tells the caller the project is there.
	if !viewerReads(viewer, project) {
		s.writeHandlerError(w, r, errProjectNotFound())
		return
	}
	now := time.Now().UTC()
	to := now
	if query.To != nil {
		to = query.To.UTC()
	}
	checkpoint := to.Add(-overviewWindow)
	if query.Since != nil {
		checkpoint = query.Since.UTC()
	}
	if !checkpoint.Before(to) {
		writeError(w, r, apicode.InvalidQuery, "since is before to: the lists start at the checkpoint and end at the cut")
		return
	}
	tables := &activityoverview.Tables{Pool: s.deps.Store.Pool}
	// The merges come from Dispatch's own attribution rows, through delivery's exported read.
	attributor := delivery.NewAttributor()
	reader := &activityoverview.Reader{
		Tables: tables,
		Merges: &activityoverview.Merges{Pool: s.deps.Store.Pool, Source: attributor, Tables: tables},
		Open: &activityoverview.Open{Pool: s.deps.Store.Pool, Source: attributor, Tables: tables,
			Held: delivery.HeldReasons},
		Moves:       &activityoverview.ShouldMoveReader{Tables: tables},
		Completions: &activityoverview.Finished{Tables: tables},
	}
	answer, err := reader.Read(r.Context(), activityoverview.Selection{
		Project: project, Checkpoint: checkpoint, To: to,
		Historical: query.To != nil && to.Before(now),
		Reads:      activityoverview.Access{All: viewer.All, Sees: viewer.Sees},
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
