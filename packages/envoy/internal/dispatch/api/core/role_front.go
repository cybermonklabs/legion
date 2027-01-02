package core

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

// ServiceListAdmits reports whether caller, a verified service-account token, is a member of
// list: under DISPATCH_ROLE_FRONT=enforce when the roles that the role front gave the request hold
// the list's role (ServiceList.HeldBy), and otherwise when the list names the token's issuer and
// subject. Every check of a service list asks it, so no list decides under enforce.
func (s *Server) ServiceListAdmits(list ServiceList, caller model.Actor) bool {
	subject, proved := ServiceSubjectOf(caller)
	switch {
	case !proved:
		return false
	case s.Deps.RoleFront.Enforced():
		return list.HeldBy(caller.Credential.Roles)
	}
	return s.ServiceSubjectLists()[list].Names(subject)
}

// ListsAccessAccount reports whether caller is one of the access accounts, whose reads of a
// project's membership pass its sight (ServiceListAdmits).
func (s *Server) ListsAccessAccount(caller model.Actor) bool {
	return s.ServiceListAdmits(serviceListAccessAccounts, caller)
}

// AdmitsLegacySessionMove reports whether caller may assign a move from a legacy Sandbox: the one
// watch DISPATCH_SESSION_MOVE_LEGACY_WATCH names, or under DISPATCH_ROLE_FRONT=enforce a caller
// that holds the role of the session move consumers, while the legacy moves are on.
func (s *Server) AdmitsLegacySessionMove(caller model.Actor) bool {
	if s.Deps.RoleFront.Enforced() {
		return s.Deps.SessionMoveLegacy.Account != "" && s.ServiceListAdmits(serviceListSessionMoveConsumers, caller)
	}
	return s.Deps.SessionMoveLegacy.Admits(caller)
}

const (
	workloadPrincipalRefusal = "service-account token rejected (a Google ID token of a workload principal, or of no verified email: " +
		"a workload principal acts only through the role front's mapping of its Kubernetes token)"
	noSubjectRefusal = "service-account token rejected (no subject: Dispatch records the caller by the token's subject, " +
		"and an email is not a subject)"
)

func (s *Server) frontRoles(r *http.Request, claims oidc.Claims, extra serviceTokenClaims) (rolefront.Roles, error) {
	if strings.TrimSpace(claims.Subject) == "" {
		slog.Warn("dispatch: service-account token rejected", "reason", "no-subject")
		return rolefront.Roles{}, Errorf(apicode.OIDCTokenInvalid, "%s", noSubjectRefusal)
	}
	if oidc.CanonicalIssuer(claims.Issuer) == oidc.GoogleIssuer {
		email := fold.ASCII(extra.email())
		if _, workload := s.Deps.RoleFront.WorkloadPrincipal(email); workload || !oidc.EmailShape.MatchString(email) || !extra.emailVerified() {
			slog.Warn("dispatch: service-account token rejected", "reason", "workload-principal")
			return rolefront.Roles{}, Errorf(apicode.OIDCTokenInvalid, "%s", workloadPrincipalRefusal)
		}
	}
	roles, err := s.Deps.RoleFront.Roles(r.Header)
	if err != nil {
		refusal := Errorf(apicode.Unauthorized, "%s", err.Error())
		refusal.Cause = err
		return rolefront.Roles{}, refusal
	}
	return roles, nil
}

// AdminsNow answers the administrators of this Dispatch (access.Admins): DISPATCH_ADMINS, or under
// DISPATCH_ROLE_FRONT=enforce the members of the role front's admin group, and
// access.ErrGroupSetStale while Dispatch holds no group set read in the last 15 minutes.
func (s *Server) AdminsNow(ctx context.Context) ([]string, error) {
	if !s.Deps.RoleFront.Enforced() {
		return s.Deps.Admins, nil
	}
	return access.Admins(ctx, s.Deps.Store.Pool, s.Deps.RoleFront, s.Deps.Admins, s.Clock().Now())
}

// AdminsOrNone is AdminsNow, with no administrator where it answers an error: every check of
// administrator power but the gate of the administrators' routes, which answers 503
// GROUP_SET_STALE, fails closed so.
func (s *Server) AdminsOrNone(ctx context.Context) []string {
	if !s.Deps.RoleFront.Enforced() {
		return s.Deps.Admins
	}
	return s.AdminsOrNoneIn(ctx, s.Deps.Store.Pool)
}

// AdminsOrNoneIn is AdminsOrNone read through q, so that a check made while its caller holds a
// transaction reads through that transaction and waits for no second connection.
func (s *Server) AdminsOrNoneIn(ctx context.Context, q store.Queryer) []string {
	admins, err := access.Admins(ctx, q, s.Deps.RoleFront, s.Deps.Admins, s.Clock().Now())
	if err != nil {
		if !errors.Is(err, access.ErrGroupSetStale) {
			slog.Warn("dispatch: the administrators were not read; nobody administers for this request", "err", err)
		}
		return nil
	}
	return admins
}

func (s *Server) gateAdmin(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	return func(w http.ResponseWriter, r *http.Request) {
		_, ownSignIn, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		viewer, read := ViewerFrom(r.Context())
		if !read || !ownSignIn || viewer.Restricted || viewer.Person == "" {
			s.refuseAdmin(w, r, rule)
			return
		}
		admins, err := s.AdminsNow(r.Context())
		switch {
		case errors.Is(err, access.ErrGroupSetStale):
			WriteError(w, r, apicode.GroupSetStale, err.Error())
			return
		case err != nil:
			s.WriteHandlerError(w, r, err)
			return
		case !Administers(viewer, admins):
			s.refuseAdmin(w, r, rule)
			return
		}
		next(w, r)
	}
}

func (s *Server) refuseAdmin(w http.ResponseWriter, r *http.Request, rule routing.Caller) {
	if !s.Deps.RoleFront.Enforced() && r.Method == "\x00" {
		s.RefuseCaller(w, r, rule)
		return
	}
	WriteError(w, r, CallerRuleRefusalCode(rule), frontAdminRequiredText)
}
