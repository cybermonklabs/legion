package api

// controller_rule.go holds the one rule that admits a project's registered Legion controller: a
// credential that proves the session the project's P0 binding (project_controllers.session, which
// the daemon publishes only with controller_p0 on) names, for that project alone. The status binding
// (status_session) admits no write here. Two kinds of write ask it. A write that makes the project's work P0 asks it in
// place of the p0 scope (refuseP0WithoutScope, decidePatchP0, refuseNewChildP0WithoutScope), which
// keeps its own proven-session and inherited-priority checks. A write of one of the project's
// settings asks it in place of the settings scope, where its route names the rule
// (routeDecl.OAuthAlternative, authorityRule.Alternative). No credential holds a controller scope:
// Credential.Holds cannot carry a project boundary, so the binding is read for the project each
// write addresses, and a controller's write to any other project, a public one included, is held
// to the scopes its credential holds.
//
// A write the rule admits holds the binding until it commits: the P0 checks under the project's
// owner lock or the row lock recheckPatchP0 takes, and a settings write under the row lock its
// commit step takes (recheckAdmittedController), which admitController installs on the request so
// that no handler has to remember it. The daemon's publication of another controller, and a
// person's clear, take the project's owner lock and then update the row (storeProjectController),
// so a binding replaced or cleared after a request was admitted refuses that request's write. A
// write that takes the owner lock takes it before the row lock, as the publication does, so the
// two cannot wait on each other.

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// controllerRoleName is the role controllerRole answers, which a P0 write's event records as its
// p0_role.
const controllerRoleName = "controller"

func provesControllerSession(caller model.Actor) bool {
	return caller.Proven && credentialProvesSession(caller)
}

// controllerRole answers controllerRoleName for a proven writer, in scope for project, whose
// session is the project's controller binding (project_controllers.session, the binding P0 and
// settings writes share). This read takes no row lock.
func controllerRole(ctx context.Context, q queryer, writer issueWriter, project string) (string, error) {
	matched, err := projectP0ControllerMatches(ctx, q, writer, project)
	if err != nil {
		return "", fmt.Errorf("read the controller of %s: %w", project, err)
	}
	if !matched {
		return "", nil
	}
	return controllerRoleName, nil
}

// lockControllerRole is controllerRole's read in a write's transaction, under a share lock on the
// binding's row: it waits for a publication or a clear that holds the row, reads the session READ
// COMMITTED leaves after that wait, and keeps the row from changing until the write commits.
func lockControllerRole(ctx context.Context, tx pgx.Tx, project, session string) (string, error) {
	matched, err := lockProjectP0ControllerMatch(ctx, tx, project, session)
	if err != nil || !matched {
		return "", err
	}
	return controllerRoleName, nil
}

type controllerAdmission struct {
	project, session string
}

type controllerAdmissionKey struct{}

func controllerRuleRefusal(scope, needer string) string {
	return fmt.Sprintf("this request's credential does not hold the %s scope, which %s requires, "+
		"and it proves no session of the registered Legion controller of the project this route writes, "+
		"which Dispatch binds for P0 and settings writes only when the project's daemon, running under dispatch_token_broker with controller_p0 on, publishes it", scope, needer)
}

const controllerRuleText = " Where the project's daemon runs under dispatch_token_broker with controller_p0 on, which binds the controller for P0 and settings writes, " +
	"the project's registered Legion controller writes it without the settings scope, on a " +
	"broker credential that proves the controller's session, for its own project alone; a controller replaced " +
	"or cleared before the write commits is refused 403 OAUTH_SCOPE_REQUIRED and nothing is written."

func (s *server) admitController(r *http.Request, route apiRoute, caller model.Actor) (*http.Request, bool, error) {
	if _, admitted := r.Context().Value(controllerAdmissionKey{}).(controllerAdmission); admitted {
		return r, true, nil
	}
	resolve, addressed := s.resolverOf(route.ProjectOf)
	if !addressed || !provesControllerSession(caller) {
		return r, false, nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return r, false, err
	}
	project, _, err := resolve(r.Context(), pool, r)
	if err != nil || project == "" {
		return r, false, err
	}
	callerProject, _ := s.callerProject(r)
	role, err := controllerRole(r.Context(), pool, issueWriter{actor: caller, credential: caller.Credential, callerProject: callerProject}, project)
	if err != nil || role == "" {
		return r, false, err
	}
	admission := controllerAdmission{project: project, session: caller.ID}
	ctx := store.WithBeforeRequestWriteCommit(context.WithValue(r.Context(), controllerAdmissionKey{}, admission), recheckAdmittedController(admission))
	if s.afterControllerAdmitted != nil {
		s.afterControllerAdmitted(ctx)
	}
	return r.WithContext(ctx), true, nil
}

// gateControllerRule holds a request to a route that names the controller rule
// (routeRow.OAuthAlternative) to the route's OAuth scopes or to that rule. gateRouteScopes, which
// runs before the project the route writes is known, lets such a request through without the
// scopes only where its credential proves a session; register mounts this gate inside the project
// check and outside the keyed layer, so a refused write claims no idempotency key. A credential
// that holds the scopes passes, the rule admits its own project's controller, and every other
// credential is 403 OAUTH_SCOPE_REQUIRED naming the first scope it lacks.
func (s *server) gateControllerRule(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.OAuthAlternative != controllerRule {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		missing := ""
		for _, scope := range route.OAuthScopes {
			if !caller.Credential.Holds(scope) {
				missing = scope
				break
			}
		}
		if missing == "" {
			handler(w, r)
			return
		}
		admitted, ok, err := s.admitController(r, route, caller)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !ok {
			refuseMissingScope(w, r, missing, controllerRuleRefusal(missing, "this route"))
			return
		}
		handler(w, admitted)
	}
}

// recheckAdmittedController is the request-write commit step installed for an admitted controller.
// It reads the binding again under a share lock (lockControllerRole): a controller replaced or
// cleared since admission is refused with OAUTH_SCOPE_REQUIRED; a match holds the binding until
// commit. An independent rate-limit record omits this check but keeps idempotency bookkeeping.
// The step runs after the write's own statements, so a write that takes the project's owner lock
// has taken it first, in the order the publication takes the two.
func recheckAdmittedController(admitted controllerAdmission) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		role, err := lockControllerRole(ctx, tx, admitted.project, admitted.session)
		if err != nil {
			return fmt.Errorf("lock the controller of %s: %w", admitted.project, err)
		}
		if role == "" {
			return missingScopeError(model.ScopeSettings, fmt.Sprintf(
				"the registered Legion controller of %s changed after this request was admitted, and this request's credential does not hold the %s scope",
				admitted.project, model.ScopeSettings))
		}
		return nil
	}
}

// controllerRuleFaults names each route of routes that names the controller rule where it may not
// stand: the rule admits a controller in place of the settings scope alone, on a write of the one
// project the row addresses, so a route or an authority rule naming it must be a write that is not
// a GET, classed scopeProject, whose scopes are exactly settings. register refuses a table it
// names anything in.
func controllerRuleFaults(routes []apiRoute) []string {
	var faults []string
	placed := func(route apiRoute, scopes routeScopeSet) string {
		switch {
		case route.Method == http.MethodGet:
			return "names the controller rule on a GET, which writes nothing"
		case route.Scope != scopeProject:
			return "names the controller rule on a write not classed as a project's, whose project the rule cannot read"
		case !slices.Equal(scopes, settingsScope):
			return "names the controller rule beside scopes that are not exactly settings, the one scope it stands in for"
		}
		return ""
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if route.OAuthAlternative == controllerRule {
			if fault := placed(route, route.OAuthScopes); fault != "" {
				faults = append(faults, name+": "+fault)
			}
		}
		for _, rule := range route.Authorities {
			if rule.Alternative != controllerRule {
				continue
			}
			if fault := placed(route, rule.Scopes); fault != "" {
				faults = append(faults, name+" "+rule.Where.Name+": "+fault)
			}
		}
	}
	return faults
}

// namesControllerRule reports whether route admits a project's controller without its scopes,
// as the row's alternative (OAuthAlternative) or as an authority rule's.
func namesControllerRule(route apiRoute) bool {
	return route.OAuthAlternative == controllerRule ||
		slices.ContainsFunc(route.Authorities, func(rule authorityRule) bool { return rule.Alternative == controllerRule })
}
