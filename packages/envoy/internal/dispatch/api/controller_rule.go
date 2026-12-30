package api

// place of the p0 scope (refuseP0WithoutScope, decidePatchP0, refuseNewChildP0WithoutScope), which

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func provesControllerSession(caller model.Actor) bool {
	return caller.Proven && core.CredentialProvesSession(caller)
}

func lockControllerRole(ctx context.Context, tx pgx.Tx, project, session string) (string, error) {
	matched, err := core.LockProjectP0ControllerMatch(ctx, tx, project, session)
	if err != nil || !matched {
		return "", err
	}
	return core.ControllerRoleName, nil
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

func (s *server) admitController(r *http.Request, route core.ApiRoute, caller model.Actor) (*http.Request, bool, error) {
	if _, admitted := r.Context().Value(controllerAdmissionKey{}).(controllerAdmission); admitted {
		return r, true, nil
	}
	resolve, addressed := s.resolverOf(route.ProjectOf)
	if !addressed || !provesControllerSession(caller) {
		return r, false, nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return r, false, err
	}
	project, _, err := resolve(r.Context(), pool, r)
	if err != nil || project == "" {
		return r, false, err
	}
	callerProject, _, err := s.CallerProject(r)
	if err != nil {
		return r, false, err
	}
	role, err := core.ControllerRole(r.Context(), pool, core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: callerProject}, project)
	if err != nil || role == "" {
		return r, false, err
	}
	admission := controllerAdmission{project: project, session: caller.ID}
	ctx := store.WithBeforeRequestWriteCommit(context.WithValue(r.Context(), controllerAdmissionKey{}, admission), recheckAdmittedController(admission))
	if s.AfterControllerAdmitted != nil {
		s.AfterControllerAdmitted(ctx)
	}
	return r.WithContext(ctx), true, nil
}

func (s *server) gateControllerRule(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if callerRuleAlternative(route.Caller) != core.ControllerRuleForAPI {
		return handler
	}
	scopes := callerRuleScopes(route.Caller)
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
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
			s.WriteHandlerError(w, r, err)
			return
		}
		if !ok {
			core.RefuseMissingScope(w, r, missing, controllerRuleRefusal(missing, "this route"))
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
			return core.MissingScopeError(model.ScopeSettings, fmt.Sprintf(
				"the registered Legion controller of %s changed after this request was admitted, and this request's credential does not hold the %s scope",
				admitted.project, model.ScopeSettings))
		}
		return nil
	}
}

func controllerRuleFaults(routes []core.ApiRoute) []string {
	var faults []string
	placed := func(route core.ApiRoute, scopes core.RouteScopeSet) string {
		switch {
		case route.Method == http.MethodGet:
			return "names the controller rule on a GET, which writes nothing"
		case route.Scope != core.ScopeProjectForAPI:
			return "names the controller rule on a write not classed as a project's, whose project the rule cannot read"
		case !slices.Equal(scopes, core.SettingsScope):
			return "names the controller rule beside scopes that are not exactly settings, the one scope it stands in for"
		}
		return ""
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if callerRuleAlternative(route.Caller) == core.ControllerRuleForAPI {
			if fault := placed(route, callerRuleScopes(route.Caller)); fault != "" {
				faults = append(faults, name+": "+fault)
			}
		}
		for _, rule := range route.Authorities {
			if rule.Alternative != core.ControllerRuleForAPI {
				continue
			}
			if fault := placed(route, rule.Scopes); fault != "" {
				faults = append(faults, name+" "+rule.Where.Name+": "+fault)
			}
		}
	}
	return faults
}

func namesControllerRule(p core.Policy) bool {
	return callerRuleAlternative(p.Caller) == core.ControllerRuleForAPI ||
		slices.ContainsFunc(p.Authorities, func(rule core.AuthorityRuleForAPI) bool { return rule.Alternative == core.ControllerRuleForAPI })
}
