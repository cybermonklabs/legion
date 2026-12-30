package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) resolverOf(of core.ProjectPathForAPI) (core.ProjectResolver, bool) {
	switch of {
	case core.ProjectPathIssueForAPI:
		return s.projectOfIssue, true
	case core.ProjectPathProjectForAPI:
		return s.projectOfProject, true
	case core.ProjectPathArtifactForAPI:
		return s.projectOfArtifact, true
	case core.ProjectPathAskForAPI:
		return s.projectOfAsk, true
	case core.ProjectPathCommentForAPI:
		return s.projectOfComment, true
	case core.ProjectPathMessageForAPI:
		return s.projectOfMessage, true
	case core.ProjectPathResultForAPI:
		return s.projectOfCheckResult, true
	case core.ProjectPathMarkedDocument:
		return s.projectOfMarkedDocument, true
	}
	return nil, false
}

func pathObjectOf(collection, wildcard string) core.ProjectPathForAPI {
	if collection == "agents" && wildcard == "{session_id}" {
		return core.ProjectPathSessionForAPI
	}
	return core.ProjectPathOf(core.ProjectPathNoneForAPI, "/"+collection+"/"+wildcard)
}

func (s *server) secondProjectResolverFor(route core.ApiRoute) core.ProjectResolver {
	if route.ProjectOf == core.ProjectPathResultForAPI {
		return projectOfRetractedCheck
	}
	return nil
}

func (s *server) projectOfIssue(ctx context.Context, q store.Queryer, path core.PathValues) (project string, private, found bool, err error) {
	return core.IssueProject(ctx, q, path.PathValue("key"))
}

func resolveProjectScope(ctx context.Context, q store.Queryer, path core.PathValues, resolve core.ProjectResolver) (project string, private, found bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerFiltersIssueKeys, func(q store.Queryer) error {
		project, private, found, err = resolve(ctx, q, path)
		return err
	})
	return project, private, found, err
}

func (s *server) projectOfProject(ctx context.Context, q store.Queryer, path core.PathValues) (project string, private, found bool, err error) {
	return core.ScanProjectKey(q.QueryRow(ctx, `select key, visibility = 'private' from public.projects where key = $1`, path.PathValue("key")))
}

func (s *server) projectOfArtifact(ctx context.Context, q store.Queryer, path core.PathValues) (project string, private, found bool, err error) {
	return artifactProject(ctx, q, path.PathValue("id"))
}

func artifactProject(ctx context.Context, q store.Queryer, id string) (project string, private, found bool, err error) {
	if _, ok := access.CanonicalID(id); !ok {
		return "", false, false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(a.project_key, ''), coalesce(p.visibility = 'private', false)
		from public.artifacts a
		left join public.projects p on p.key = a.project_key
		where a.id = $1
	`, id))
}

func (s *server) projectOfMarkedDocument(ctx context.Context, q store.Queryer, path core.PathValues) (project string, private, found bool, err error) {
	if path.PathValue("kind") != "document" {
		return "", false, false, nil
	}
	return artifactProject(ctx, q, path.PathValue("id"))
}

func (s *server) projectOfAsk(ctx context.Context, q store.Queryer, path core.PathValues) (project string, private, found bool, err error) {
	return askProject(ctx, q, path.PathValue("id"))
}

func askProject(ctx context.Context, q store.Queryer, id string) (project string, private, found bool, err error) {
	id, ok := access.CanonicalID(id)
	if !ok {
		return "", false, false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(a.project_key, ''), coalesce(p.visibility = 'private', false)
		from `+askrows.Judged(askrows.ID, askrows.IssueKey, askrows.IssueTitle, askrows.ProjectKey)+` a
		left join projects p on p.key = a.project_key
		where a.id = $1 and (a.issue_key is null or a.issue_title is not null)
	`, id))
}

func (s *server) projectOfComment(ctx context.Context, q store.Queryer, path core.PathValues) (project string, private, found bool, err error) {
	return commentProject(ctx, q, path.PathValue("id"))
}

func commentProject(ctx context.Context, q store.Queryer, id string) (project string, private, found bool, err error) {
	id, ok := access.CanonicalID(id)
	if !ok {
		return "", false, false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+askrows.OwnerProjectJoin+`
		where c.id = $1 and (c.issue_key is null or i.key is not null)
	`, id))
}

func (s *server) projectOfMessage(ctx context.Context, q store.Queryer, path core.PathValues) (project string, private, found bool, err error) {
	return messageProject(ctx, q, path.PathValue("id"))
}

func messageProject(ctx context.Context, q store.Queryer, id string) (project string, private, found bool, err error) {
	id, ok := access.CanonicalID(id)
	if !ok {
		return "", false, false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from messages m
		left join issues i on i.key = m.issue_key
		left join projects p on p.key = i.project_key
		where m.id = $1 and (m.issue_key is null or i.key is not null)
	`, id))
}

func (s *server) projectOfCheckResult(ctx context.Context, q store.Queryer, path core.PathValues) (project string, private, found bool, err error) {
	id, ok := access.CanonicalID(path.PathValue("id"))
	if !ok {
		return "", false, false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from check_results c
		left join issues i on i.key = c.issue_key
		left join projects p on p.key = i.project_key
		where c.id = $1 and (c.issue_key is null or i.key is not null)
	`, id))
}

func (s *server) withinProjectScope(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Scope != core.ScopeProjectForAPI && route.Scope != core.ScopeDeploymentForAPI {
		return handler
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		caller, broker, err := s.BrokerCredentialActor(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !broker || caller.Project == nil || *caller.Project == "" {
			handler(w, r)
			return
		}
		var q core.Queryer
		if s.Deps.Store != nil {
			q = s.Deps.Store.Pool
		}
		viewed := r
		if err := s.projectScopeRefusal(r.Context(), q, *caller.Project, caller.Credential, func(context.Context) (model.Viewer, error) {
			viewed = core.RequestWithViewer(viewed, caller)
			return s.RequestViewer(viewed.Context())
		}, &mounted, r); err != nil {
			s.WriteHandlerError(w, viewed, err)
			return
		}
		handler(w, viewed)
	}
}

func (s *server) projectScopeRefusal(
	ctx context.Context,
	q core.Queryer,
	callerProject string,
	token *model.Credential,
	viewer func(context.Context) (model.Viewer, error),
	route *core.ApiRoute,
	path core.PathValues,
) error {
	if callerProject == "" {
		return nil
	}
	switch route.Scope {
	case core.ScopeProjectForAPI:
	case core.ScopeDeploymentForAPI:
		return core.Errorf(apicode.ProjectScopeDeployment,
			"this request's credential names project %s, and %s %s belongs to the deployment rather than to a project",
			callerProject, route.Method, route.Pattern)
	default:
		return nil
	}
	delegatedWrite := token != nil && token.Delegated && !route.DelegationRead
	resolve, addressed := s.resolverOf(route.ProjectOf)
	if !addressed {
		return core.OutsideScopeRefusal(callerProject, delegatedWrite)
	}
	reads, err := viewer(ctx)
	if err != nil {
		return fmt.Errorf("read which projects the caller reads: %w", err)
	}
	credential := access.Credential{Listed: []string{callerProject}, Restricted: (token != nil && token.ResultsOnly) || reads.Restricted || delegatedWrite || route.OwnProjectOnly}
	belongsTo, private, _, err := resolveProjectScope(ctx, q, path, resolve)
	if err != nil {
		return fmt.Errorf("read the project of the write's target: %w", err)
	}
	if belongsTo == "" || access.HidesTarget(ctx, path.PathValue("id"), path.PathValue("key")) || !access.CredentialCovers(credential, belongsTo, private) {
		return core.OutsideScopeRefusal(callerProject, delegatedWrite)
	}
	if (route.HidesRow != nil || private && readsDocumentByID(*route, documentRowOf(*route))) && !reads.Reads(belongsTo) {
		return core.OutsideScopeRefusal(callerProject, delegatedWrite)
	}
	if second := s.secondProjectResolverFor(*route); second != nil {
		checkProject, checkPrivate, _, err := resolveProjectScope(ctx, q, path, second)
		if err != nil {
			return fmt.Errorf("read the project of the retracted check: %w", err)
		}
		if checkProject == "" || !access.CredentialCovers(credential, checkProject, checkPrivate) ||
			route.HidesRow != nil && !reads.Reads(checkProject) {
			return core.OutsideScopeRefusal(callerProject, delegatedWrite)
		}
	}
	return nil
}

func (s *server) refusesSessionOtherThanProved(w http.ResponseWriter, r *http.Request, method, pattern, addressed string) bool {
	proved, _, err := s.CallerSession(r)
	if err == nil {
		err = otherSessionRefusal(proved, method, pattern, addressed)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	return false
}

func otherSessionRefusal(provedSession, method, pattern, addressed string) error {
	if provedSession == "" || addressed == provedSession {
		return nil
	}
	return core.Errorf(apicode.SessionScope,
		"this request's credential acts for a session of its own. %s %s writes into session %s. GET /api/v1/whoami names the credential's session",
		method, pattern, addressed)
}

func (s *server) writeNeedsASignedInPerson(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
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

func (s *server) undecidableWrites(routes []core.ApiRoute) []string {
	var undecidable []string
	for _, route := range routes {
		if route.Method == http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		switch route.Scope {
		case core.ScopeSessionForAPI, core.ScopeDeploymentForAPI, core.ScopeProjectInBodyForAPI, core.ScopeNoWriteForAPI:
		case core.ScopeProjectForAPI:
			if _, addressed := s.resolverOf(route.ProjectOf); !addressed {
				undecidable = append(undecidable, name+": classed as a project's write, but its address names no object whose project can be resolved")
			}
		default:
			source := "routeDecl.WriteClass"
			if route.Columns {
				source = "its Scope column"
			}
			undecidable = append(undecidable, name+": no write class ("+source+")")
		}
	}
	return undecidable
}
