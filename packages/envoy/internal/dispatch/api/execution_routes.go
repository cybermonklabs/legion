package api

import "github.com/sjawhar/envoy/internal/dispatch/api/execution"

func (s *server) bindExecution() {
	s.deliverySettings = execution.NewDeliverySettings(execution.DeliverySettingsDeps{
		Store: s.deps.Store,
		GitHub: s.deps.GitHub,
		RequireAuthenticated: s.requireAuthenticated,
		RequireActor: s.requireActor,
		DecodeJSON: decodeJSON,
		ParseSourceRepo: parseSourceRepo,
		WarnOfALoneCR: warnOfALoneCR,
		WriteHandlerError: s.writeHandlerError,
		WriteError: writeError,
		WriteJSON: WriteJSON,
	})
}

var _ = declareRow(func(s *server) routeRow {
	return bindDomainRow(execution.DeliverySettingsReadRoute(s.deliverySettings.Get))
})

var _ = declareRow(func(s *server) routeRow {
	row := bindDomainRow(execution.DeliverySettingsWriteRoute(s.deliverySettings.Put))
	row.OAuthScopes = settingsScope
	return row
})
