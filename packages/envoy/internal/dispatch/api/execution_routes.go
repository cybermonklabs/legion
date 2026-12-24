package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/execution"
)

func (s *server) bindExecution() {
	s.deliverySettingsRoutes = execution.NewDeliverySettings(execution.DeliverySettingsDeps{
		Store:                s.deps.Store,
		GitHub:               s.deps.GitHub,
		RequireAuthenticated: s.requireAuthenticated,
		RequireActor:         s.requireActor,
		DecodeJSON:           decodeJSON,
		ParseSourceRepo:      parseSourceRepo,
		WarnOfALoneCR:        warnOfALoneCR,
		WriteHandlerError:    s.writeHandlerError,
		WriteError:           writeError,
		WriteRetryAfter:      s.writeRetryAfter,
		GitHubReason:         gitHubReason,
		WriteJSON:            WriteJSON,
	})
	s.sessionLookup = execution.NewSessionLookup(execution.KnownSessionsDeps{
		Store:                s.deps.Store,
		RequireAuthenticated: s.requireAuthenticated,
		WriteHandlerError:    s.writeHandlerError,
		Errorf:               apiErrorf,
		WriteJSON:            WriteJSON,
		Query:                v2Query[execution.KnownSessionsV2Query],
		WritePage: func(w http.ResponseWriter, sessions []execution.KnownSession, limit, offset int) {
			WriteJSON(w, http.StatusOK, pageOf(sessions, pageQuery{Limit: limit, Offset: offset}))
		},
	})
}

var _ = declareRow(func(s *server) routeRow {
	return bindDomainRow(execution.DeliverySettingsReadRoute(s.deliverySettingsRoutes.Get))
})

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(execution.DeliverySettingsWriteRoute(s.deliverySettingsRoutes.Put))
	row.OAuthScopes = settingsScope
	return row
})

func (s *server) listKnownSessions(w http.ResponseWriter, r *http.Request) {
	s.sessionLookup.ListLegacy(w, r)
}

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(execution.KnownSessionsRoute(s.sessionLookup.List))
	row.Read = declaredRead("GET /api/v1/agents/known")
	row.Shape.Response = page[execution.KnownSession]{}
	row.Refusals = listRefusals()
	return row
})
