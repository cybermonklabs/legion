package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func issueAdmissionReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayIssueAdmission)
}

func statusChangeReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).ReplayStatusChange)
}

func (s *Server) StatusChangeKeyedRoute() core.KeyedRoute {
	return requestkit.V1Route(s.Server, core.PackageRegistries().Declaration(RoutePostV1IssuesKeyStatusChange)).Keyed()
}

const RecoveryPointRead = `case when recovery ? '` + core.PointOutside + `' then null else recovery || coalesce((
		select jsonb_build_object(
			'` + pointChanged + `', jsonb_agg(s.entry order by s.id),
			'` + pointMoved + `', coalesce(jsonb_agg(s.moved order by s.id) filter (where s.moved is not null), '[]'))
		from request_key_steps s
		where s.login = request_keys.login and s.idempotency_key = request_keys.idempotency_key
		having count(*) > 0), '{}') end`
