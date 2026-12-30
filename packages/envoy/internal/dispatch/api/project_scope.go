package api

import (
	"context"

	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func (s *server) secondProjectResolverFor(route core.ApiRoute) core.ProjectResolver {
	if route.ProjectOf == core.ProjectPathResultForAPI {
		return projectOfRetractedCheck
	}
	return nil
}

func (s *server) projectOfIssue(ctx context.Context, q core.Queryer, r *http.Request) (string, bool, error) {
	return core.IssueProject(ctx, q, r.PathValue("key"))
}

func (s *server) projectOfProject(ctx context.Context, q core.Queryer, r *http.Request) (string, bool, error) {
	return core.ScanProjectKey(q.QueryRow(ctx, `select key, visibility = 'private' from public.projects where key = $1`, r.PathValue("key")))
}

func (s *server) projectOfArtifact(ctx context.Context, q core.Queryer, r *http.Request) (string, bool, error) {
	return artifactProject(ctx, q, r.PathValue("id"))
}

func artifactProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	if _, ok := core.PostgresUUID(id); !ok {
		return "", false, nil
	}
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(a.project_key, ''), coalesce(p.visibility = 'private', false)
		from public.artifacts a
		left join public.projects p on p.key = a.project_key
		where a.id = $1
	`, id))
}

func (s *server) projectOfMarkedDocument(ctx context.Context, q core.Queryer, r *http.Request) (string, bool, error) {
	if r.PathValue("kind") != "document" {
		return "", false, nil
	}
	return artifactProject(ctx, q, r.PathValue("id"))
}

func (s *server) projectOfAsk(ctx context.Context, q core.Queryer, r *http.Request) (string, bool, error) {
	return askProject(ctx, q, r.PathValue("id"))
}

func askProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from asks a`+inboxsql.AskedOfPersonJoins+`
		where a.id = $1
	`, id))
}

func (s *server) projectOfComment(ctx context.Context, q core.Queryer, r *http.Request) (string, bool, error) {
	return commentProject(ctx, q, r.PathValue("id"))
}

func commentProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ar.project_key, ''), coalesce(p.visibility = 'private', false)
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts ar on ar.id = c.artifact_id`+inboxsql.OwnerProjectJoin+`
		where c.id = $1
	`, id))
}

func (s *server) projectOfMessage(ctx context.Context, q core.Queryer, r *http.Request) (string, bool, error) {
	return messageProject(ctx, q, r.PathValue("id"))
}

func messageProject(ctx context.Context, q core.Queryer, id string) (string, bool, error) {
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from messages m
		left join issues i on i.key = m.issue_key
		left join projects p on p.key = i.project_key
		where m.id = $1
	`, id))
}

func (s *server) projectOfCheckResult(ctx context.Context, q core.Queryer, r *http.Request) (string, bool, error) {
	return core.ScanProjectKey(q.QueryRow(ctx, `
		select coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from check_results c
		left join issues i on i.key = c.issue_key
		left join projects p on p.key = i.project_key
		where c.id = $1
	`, r.PathValue("id")))
}

func (s *server) withinProjectScope(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	switch route.Scope {
	case core.ScopeProjectForAPI:
		resolve, addressed := s.resolverOf(route.ProjectOf)
		second := s.secondProjectResolverFor(route)
		namesDocumentByID := readsDocumentByID(route, documentRowOf(route))
		if !addressed {
			return func(w http.ResponseWriter, r *http.Request) {
				covers, scoped, err := s.CallerProject(r)
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				if !scoped {
					handler(w, r)
					return
				}
				s.WriteHandlerError(w, r, core.ProjectScopeRefusal(r, route, covers))
			}
		}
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
			covers := *caller.Project
			r = core.RequestWithViewer(r, caller)
			viewer, err := s.RequestViewer(r.Context())
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			credential := projectWriteCredential(caller, viewer, route)
			belongsTo, private, err := resolve(r.Context(), s.Deps.Store.Pool, r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			// (withinSeenTarget). The check does not hide which ids exist, and it does not claim
			if !projectWriteCovers(r, route, namesDocumentByID, credential, viewer, belongsTo, private) {
				s.WriteHandlerError(w, r, core.ProjectScopeRefusal(r, route, covers))
				return
			}
			if second != nil {
				checkProject, checkPrivate, err := second(r.Context(), s.Deps.Store.Pool, r)
				if err != nil {
					s.WriteHandlerError(w, r, err)
					return
				}
				if checkProject == "" || !access.CredentialCovers(credential, checkProject, checkPrivate) ||
					route.HidesRow != nil && !core.ViewerReads(viewer, checkProject) {
					s.WriteHandlerError(w, r, core.ProjectScopeRefusal(r, route, covers))
					return
				}
			}
			handler(w, r)
		}
	case core.ScopeDeploymentForAPI:
		return func(w http.ResponseWriter, r *http.Request) {
			covers, scoped, err := s.CallerProject(r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if !scoped {
				handler(w, r)
				return
			}
			core.WriteError(w, r, apicode.ProjectScopeDeployment, fmt.Sprintf(
				"this request's credential names project %s, and %s %s belongs to the deployment rather than to a project",
				covers, route.Method, route.Pattern))
		}
	default:
		return handler
	}
}

func projectWriteCredential(caller model.Actor, viewer model.Viewer, route core.ApiRoute) access.Credential {
	resultsOnly := caller.Credential != nil && caller.Credential.ResultsOnly
	delegated := caller.Credential != nil && caller.Credential.Delegated && !route.DelegationRead
	return access.Credential{Listed: []string{*caller.Project}, Restricted: resultsOnly || viewer.Restricted || delegated || route.OwnProjectOnly}
}

func projectWriteCovers(r *http.Request, route core.ApiRoute, namesDocumentByID bool, credential access.Credential, viewer model.Viewer, belongsTo string, private bool) bool {
	if belongsTo == "" || core.HidesPathTarget(r) || !access.CredentialCovers(credential, belongsTo, private) {
		return false
	}
	return !((route.HidesRow != nil || namesDocumentByID && private) && !core.ViewerReads(viewer, belongsTo))
}

func (s *server) refusesSessionOtherThanProved(w http.ResponseWriter, r *http.Request, method, pattern, addressed string) bool {
	proved, provedOne, err := s.CallerSession(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if !provedOne || addressed == proved {
		return false
	}
	core.WriteError(w, r, apicode.SessionScope, fmt.Sprintf(
		"this request's credential acts for a session of its own. %s %s writes into session %s. GET /api/v1/whoami names the credential's session",
		method, pattern, addressed))
	return true
}

func (s *server) writeNeedsASignedInPerson(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	deploysScope := route.DeploysScope
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if !deploysScope && caller.Credential != nil && caller.Credential.DeploysOnly {
			core.WriteError(w, r, apicode.DeploysOnlyToken, s.DeploysRefusal)
			return
		}
		service, required, err := s.SignInRequired(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !required {
			handler(w, r)
			return
		}
		core.WriteError(w, r, apicode.SignInRequired, fmt.Sprintf(
			"this request's credential acts for service %s and no person, so there is nobody to "+
				"record this write under; run `agent-secrets login` on this machine and try again",
			service))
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
