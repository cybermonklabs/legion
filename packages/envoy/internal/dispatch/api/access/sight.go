package access

import (
	"context"

	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func HoldListedProject(ctx context.Context, token *model.Credential, viewer model.Viewer, listed string) {
	if lazy, carried := ctx.Value(core.RequestViewerKey{}).(*core.LazyViewer); carried && listed != "" {
		core.HoldListed(lazy, token, viewer, listed)
	}
}

func HoldsEveryCaller(route core.ApiRoute) bool {
	return route.Method == http.MethodGet || route.Scope != routing.ScopeProject || SightHoldsNoRow(route.Sight)
}

func SightHoldsNoRow(sight routing.SightClass) bool {
	return sight == routing.SightOwn || sight == routing.SightDeployment
}

func FullMembersOnly(route core.ApiRoute) bool { return route.FullMembersOnly }

// HoldToFullMembers refuses a limited member a route that FullMembersOnly marks, and passes everyone else on to the
// route's own sight class. It stands outside every layer that reads a row, so its refusal is the same whether or not the
// row that the path names exists.
func (s *Server) HoldToFullMembers(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return s.HoldOpenViewer(fullMembersMessage(route), next)
}

func FullMembersOnlyRefusal(route core.ApiRoute, viewer model.Viewer) error {
	return core.FullMemberRefusal(fullMembersMessage(route), viewer)
}

func fullMembersMessage(route core.ApiRoute) string {
	method, pattern := route.CalledAddress()
	return method + " " + pattern + " is served to no restricted member"
}

func (s *Server) HoldToSightClass(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case routing.SightOwn, routing.SightDeployment:
		return next
	case routing.SightFiltered:
		return s.carryViewer(next)
	case routing.SightUntilPrivate, routing.SightOpenOnly:
		message, _ := SightClassMessage(route)
		return s.HoldOpenViewer(message, next)
	case routing.SightPath, routing.SightProjectSettings:
		if s.HeldByTheHiddenTargetCheck(route) {
			// The hidden-target check outside (WithinSeenTarget) holds the row this path names to
			return s.carryViewer(next)
		}
		if _, addressed := core.SightRows[route.ProjectOf]; !addressed {
			return func(w http.ResponseWriter, r *http.Request) {
				s.WriteHandlerError(w, r, fmt.Errorf("%s is classed %s and its path names no row", name, routing.SightPath))
			}
		}
		return func(w http.ResponseWriter, r *http.Request) {
			caller, human, _ := core.AdmittedCallerOf(r)
			if BrowserRefusedLater(route, human) {
				next(w, r)
				return
			}
			r, viewer, resolved, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			if s.SightPassesUnread(route, r.PathValue("key"), caller, human, viewer, resolved) {
				next(w, r)
				return
			}
			refusal, err := SightRowRefusal(r.Context(), s.Deps.Store.Pool, route, r, caller, viewer)
			if err == nil {
				err = refusal
			}
			if err != nil {
				s.WriteMissingMessage(w, r, err)
				return
			}
			next(w, r)
		}
	}
	return next
}

// ViewerNow asks again whether the caller's credential stands, and then reads afresh what the caller may
// see, past the view that the request keeps. refusal is what the route answers where the credential has
// ended, or where the caller no longer sees what its path names.
func (s *Server) ViewerNow(r *http.Request) (now model.Viewer, refusal, err error) {
	caller, human, admitted := core.AdmittedCallerOf(r)
	route, mounted := core.MountedRoute(r.Context())
	if !admitted || !mounted {
		return model.Viewer{}, nil, core.ErrNoAdmittedCaller
	}
	if err := s.CallerResolvesAgain(r); core.CredentialEnded(err) {
		return model.Viewer{}, &core.WriteCredentialRefusal{Err: err}, nil
	} else if err != nil {
		return model.Viewer{}, nil, err
	}
	now, err = s.ViewerOf(r.Context(), caller)
	if err != nil || s.SightPassesUnread(*route, r.PathValue("key"), caller, human, now, true) {
		return now, nil, err
	}
	refusal, err = SightRowRefusal(r.Context(), s.Deps.Store.Pool, *route, r, caller, now)
	return now, refusal, err
}

// ViewerNowAt is ViewerNow for a route whose body names the row that it writes on, of's row at path.
// stillResolves is the route's Callers.StillResolves.
func (s *Server) ViewerNowAt(
	ctx context.Context, caller model.Actor, stillResolves func(context.Context) error, of routing.ProjectPath, path core.PathValues,
) (now model.Viewer, refusal, err error) {
	if err := stillResolves(ctx); core.CredentialEnded(err) {
		return model.Viewer{}, &core.WriteCredentialRefusal{Err: err}, nil
	} else if err != nil {
		return model.Viewer{}, nil, err
	}
	now, err = s.ViewerOf(ctx, caller)
	if err != nil {
		return model.Viewer{}, nil, err
	}
	refusal, err = s.UnseenRowRefusal(ctx, of, path, now)
	return now, refusal, err
}

// UnseenRowRefusal is what a route whose body names a row answers where that row is not there, and in the
// same words where viewer does not see it. It is nil for a row that viewer sees.
func (s *Server) UnseenRowRefusal(ctx context.Context, of routing.ProjectPath, path core.PathValues, viewer model.Viewer) (refusal, err error) {
	found, sees, err := core.ReadSightRow(asof.WithoutCut(ctx), s.Deps.Store.Pool, of, path, viewer)
	if err != nil || found && sees {
		return nil, err
	}
	code, message := SightNotFound(of, nil)
	return core.Errorf(code, "%s", message), nil
}

func BrowserRefusedLater(route core.ApiRoute, human bool) bool {
	return human && core.CallerKindFactsOf(route.Caller.Kind).BrowserLate
}

func (s *Server) SightPassesUnread(route core.ApiRoute, key string, caller model.Actor, human bool, viewer model.Viewer, resolved bool) bool {
	return !resolved || access.SeesEveryRow(viewer) ||
		route.Caller.Kind == routing.CallerExclusionRosterReader && s.ReadsExclusionRoster(caller, key) ||
		route.PrivacyStoresReach && s.PrivacyStoreOf(caller) != "" ||
		route.AdminsReach && core.AdminReachesCaller(viewer, caller, human, key, s.Deps.Admins) ||
		route.AccessAccountsReach && ListsServiceAccount(caller, s.Deps.AccessAccounts)
}

func SightRowRefusal(ctx context.Context, q core.Queryer, route core.ApiRoute, path core.PathValues, caller model.Actor, viewer model.Viewer) (refusal, err error) {
	found, sees, err := core.ReadSightRow(asof.WithoutCut(ctx), q, route.ProjectOf, path, viewer)
	if err == nil && !sees && route.IDs != nil && route.IDs.OrDefinition {
		found, sees, err = ReadSightDefinition(asof.WithoutCut(ctx), q, path.PathValue("id"), viewer)
	}
	if err != nil || found && sees {
		return nil, err
	}
	code, message := SightNotFound(route.ProjectOf, route.IDs)
	refusal = core.Errorf(code, "%s", message)
	if route.SendsOnLaterPost && core.CredentialProvesSession(caller) {
		return core.MissingMessageRefusal(ctx, q, path.PathValue("id"), refusal)
	}
	return refusal, nil
}

// RequireSeenRow repeats, for a read that waited, the check that routing.SightPath makes before the handler, and answers as
// it does. of is the kind of the row that r's path names.
func (s *Server) RequireSeenRow(w http.ResponseWriter, r *http.Request, of routing.ProjectPath) bool {
	reads, err := s.ReadsRow(r.Context(), of, r)
	if err == nil && !reads {
		code, message := SightNotFound(of, nil)
		err = core.Errorf(code, "%s", message)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return err == nil
}

func (s *Server) carryViewer(next http.HandlerFunc) http.HandlerFunc {
	return CarryViewer(func(r *http.Request) (*http.Request, error) {
		r, _, _, err := s.RequestViewerOf(r)
		return r, err
	}, s.WriteAuthenticationError, next)
}

// CarryViewer serves next with the request that viewerOf answers, which carries what its caller may see. It refuses no caller for that:
// next judges each row that it gives. refuse answers a read that failed.
func CarryViewer(viewerOf func(*http.Request) (*http.Request, error),
	refuse func(http.ResponseWriter, *http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, err := viewerOf(r)
		if err != nil {
			refuse(w, r, err)
			return
		}
		next(w, r)
	}
}

func SightClassMessage(route core.ApiRoute) (string, bool) {
	method, pattern := route.CalledAddress()
	name := method + " " + pattern
	switch route.Sight {
	case routing.SightUntilPrivate:
		return name + " does not yet hold what it answers to the projects its caller sees, so it answers no restricted member", true
	case routing.SightOpenOnly:
		return fullMembersMessage(route), true
	}
	return "", false
}

var (
	sightDefinitionQuery = `select ` + core.DefinitionVisible("d", "$2") + ` from definitions d where d.id = $1`
)

func SightNotFound(of routing.ProjectPath, ids *routing.IDRoute) (apicode.Code, string) {
	row, held := core.SightRows[of]
	if !held {
		return apicode.NotFound, "row not found"
	}
	code, message := row.Code, row.Noun+" not found"
	if ids != nil && row.Kind != "" && ids.Kind == row.Kind && !ids.NotFound.IsZero() {
		code = ids.NotFound
		if ids.NotFoundMessage != "" {
			message = ids.NotFoundMessage
		}
	}
	return code, message
}

func ReadSightDefinition(ctx context.Context, q core.Queryer, id string, viewer model.Viewer) (found, sees bool, err error) {
	defer core.AuthTimeOf(ctx).Span()()
	canonical, valid := access.CanonicalID(id)
	if !valid {
		return false, false, nil
	}
	return core.ScanSeen(q.QueryRow(ctx, sightDefinitionQuery, canonical, access.VisibilityArgument(viewer)), "the definition "+canonical)
}

func SightClassRefusal(route core.ApiRoute, viewer model.Viewer) error {
	if message, held := SightClassMessage(route); held {
		return core.FullMemberRefusal(message, viewer)
	}
	return nil
}

var (
	PrivacyStoresReachRows = map[string]string{ProjectPrivacyStatePattern: http.MethodGet, ProjectPrivacyAckPattern: http.MethodPut}
)
