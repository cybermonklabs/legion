package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/architecture-syncs", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Import a project's architecture sources now: repos names the sources to import, each " +
			"owner/name (400 SOURCE_INPUT for one that is not), and absent or [] imports the sources of the project. " +
			"Each source is imported whatever another's import recorded on its row, and each failure - an access " +
			"failure, a credential or branch problem, included - is on its own row's last_error, the previous " +
			"projection kept up; a failure that could not be recorded on its row is a 500, the sources after it not " +
			"imported where repos is named and the sources imported first where it is absent or []. " +
			"404 SOURCE_NOT_FOUND answers a named source the project " +
			"has no source from, naming it, before any is imported; a named source removed while the sync runs, naming " +
			"it, once the sources before it are imported; absent or [] on a project with none; and absent or [] on a " +
			"project whose every source is removed while the sync runs. An import stores the source's sync " +
			"bookkeeping and, on a change, its " +
			"components, and appends architecture.synced or architecture.sync_failed only when the source's state " +
			"changes. Answers 200 the sources imported in the order they were added: " +
			architectureSourceText + ". 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Going:   goingapi.Declared{Row: "Import the architecture sources of", Example: "import the architecture sources of WEB again", Outside: true},
		Handler: (&Server{Server: s}).syncArchitectureV2,
		// A second run finds what the first imported unchanged, and imports the rest.
		Resumes:  true,
		Resource: "architecture-syncs", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: ArchitectureSyncV2Input{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.Page[model.ArchitectureSource]{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Refusals: []apicode.Refusal{core.UndeclaredKeyRefusal, core.ProjectMissingRefusal, core.SourceInputRefusal,
			sourceMissingRefusal, projectHasNoSourceRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
