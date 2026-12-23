package api

// place of the p0 scope (refuseP0WithoutScope, decidePatchP0, refuseNewChildP0WithoutScope), which

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const controllerRoleName = "controller"

func provesControllerSession(caller model.Actor) bool {
	return caller.Proven && credentialProvesSession(caller)
}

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
	callerProject, _, err := s.callerProject(r)
	if err != nil {
		return r, false, err
	}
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

// gateControllerRule is the part of a caller rule whose alternative is the controller rule
// (callerSettingsOrController), mounted just inside the project check once it has named the
// project the route writes: it passes the caller the gate admitted where that caller holds the
// rule's scopes, admits the project's registered controller in their place (admitController), and
// refuses every other caller 403 OAUTH_SCOPE_REQUIRED naming the first scope it lacks.
func (s *server) gateControllerRule(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Caller.alternative() != controllerRule {
		return handler
	}
	scopes := route.Caller.scopes()
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		missing := ""
		for _, scope := range scopes {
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
		if route.Caller.alternative() == controllerRule {
			if fault := placed(route, route.Caller.scopes()); fault != "" {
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
