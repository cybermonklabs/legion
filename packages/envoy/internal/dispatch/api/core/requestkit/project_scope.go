package requestkit

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func PathObjectOf(collection, wildcard string) routing.ProjectPath {
	if collection == "agents" && wildcard == "{session_id}" {
		return routing.ProjectPathSession
	}
	return core.ProjectPathOf(routing.ProjectPathNone, "/"+collection+"/"+wildcard)
}

func (s *Server) ProjectOfIssue(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	return core.IssueProject(ctx, q, path.PathValue("key"))
}

func (s *Server) ProjectOfProject(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	return core.ScanProjectKey(q.QueryRow(ctx, `select key, visibility = 'private' from public.projects where key = $1`, path.PathValue("key")))
}

// ProjectOfKey is the Project hook of an operation whose path names a project by its key. It reads the
// database of the server that server answers.
func ProjectOfKey(server func() *core.Server) func(context.Context, routing.PathValues) (string, bool, error) {
	return func(ctx context.Context, path routing.PathValues) (string, bool, error) {
		running := server()
		pool, err := running.ReadyPool()
		if err != nil {
			return "", false, err
		}
		return Of(running).ProjectOfProject(ctx, pool, path)
	}
}

func (s *Server) ProjectOfArtifact(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	return artifactProject(ctx, q, path.PathValue("id"))
}

func artifactProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	if _, ok := access.CanonicalID(id); !ok {
		return "", false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(a.project_key, ''), coalesce(p.visibility = 'private', false)
		from public.artifacts a
		left join public.projects p on p.key = a.project_key
		where a.id = $1
	`, id))
}

func (s *Server) ProjectOfAsk(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	return AskProject(ctx, q, path.PathValue("id"))
}

func AskProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	id, ok := access.CanonicalID(id)
	if !ok {
		return "", false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(a.project_key, ''), coalesce(p.visibility = 'private', false)
		from `+askrows.Judged(askrows.ID, askrows.ProjectKey)+` a
		left join projects p on p.key = a.project_key
		where a.id = $1
	`, id))
}

func (s *Server) ProjectOfMessage(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	return MessageProject(ctx, q, path.PathValue("id"))
}

func MessageProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	id, ok := access.CanonicalID(id)
	if !ok {
		return "", false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from messages m
		left join issues i on i.key = m.issue_key
		left join projects p on p.key = i.project_key
		where m.id = $1
	`, id))
}

func (s *Server) ProjectOfCheckResult(ctx context.Context, q core.Queryer, path core.PathValues) (string, bool, error) {
	id, ok := access.CanonicalID(path.PathValue("id"))
	if !ok {
		return "", false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from check_results c
		left join issues i on i.key = c.issue_key
		left join projects p on p.key = i.project_key
		where c.id = $1
	`, id))
}

func (s *Server) RefusesSessionOtherThanProved(w http.ResponseWriter, r *http.Request, method, pattern, addressed string) bool {
	proved, _, err := s.CallerSession(r)
	if err == nil {
		err = OtherSessionRefusal(proved, method, pattern, addressed)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	return false
}

func OtherSessionRefusal(provedSession, method, pattern, addressed string) error {
	if provedSession == "" || addressed == provedSession {
		return nil
	}
	return core.Errorf(apicode.SessionScope,
		"this request's credential acts for a session of its own. %s %s writes into session %s. GET /api/v1/whoami names the credential's session",
		method, pattern, addressed)
}

func (s *Server) WriteNeedsASignedInPerson(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	deploysScope, introspection := route.DeploysScope, route.CallerIntrospection
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if err := core.DeploysScopeRefusal(caller.Credential, deploysScope || introspection, s.DeploysRefusal); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !introspection {
			actor, broker, err := s.BrokerCredentialActor(r)
			if err == nil {
				err = core.SignInRefusal(actor, broker)
			}
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		handler(w, r)
	}
}
