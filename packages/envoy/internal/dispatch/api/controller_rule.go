package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

func controllerRuleRefusal(scope, needer string) string {
	return fmt.Sprintf("this request's credential does not hold the %s scope, which %s requires, "+
		"and it proves no session of the registered Legion controller of the project this route writes, "+
		"which Dispatch binds for P0 and settings writes only when the project's daemon, running under dispatch_token_broker with controller_p0 on, publishes it", scope, needer)
}

func (s *server) controllerAdmissionFor(ctx context.Context, q core.Queryer, route *core.ApiRoute, caller model.Actor, path core.PathValues) (controllerAdmission, bool, error) {
	resolve, addressed := s.resolverOf(route.ProjectOf)
	if !addressed || !provesControllerSession(caller) {
		return controllerAdmission{}, false, nil
	}
	if q == nil {
		return controllerAdmission{}, false, core.Errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	project, _, err := resolve(ctx, q, path)
	if err != nil || project == "" {
		return controllerAdmission{}, false, err
	}
	listed := ""
	if caller.Project != nil {
		listed = *caller.Project
	}
	role, err := core.ControllerRole(ctx, q, core.IssueWriter{Actor: caller, Credential: caller.Credential, CallerProject: listed}, project)
	if err != nil || role == "" {
		return controllerAdmission{}, false, err
	}
	return controllerAdmission{project: project, session: caller.ID}, true, nil
}

func (s *server) gateControllerRule(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if callerRuleAlternative(route.Caller) != core.ControllerRuleForAPI {
		return handler
	}
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		var q core.Queryer
		if s.Deps.Store != nil {
			q = s.Deps.Store.Pool
		}
		admission, err := s.controllerScopeRefusal(r.Context(), q, caller, &mounted, r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		handler(w, s.withControllerAdmission(r, admission))
	}
}

func (s *server) controllerScopeRefusal(ctx context.Context, q core.Queryer, caller model.Actor, route *core.ApiRoute, path core.PathValues) (*controllerAdmission, error) {
	for _, scope := range callerRuleScopes(route.Caller) {
		if caller.Credential.Holds(scope) {
			continue
		}
		admission, ok, err := s.controllerAdmissionFor(ctx, q, route, caller, path)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, core.MissingScopeError(scope, controllerRuleRefusal(scope, "this route"))
		}
		return &admission, nil
	}
	return nil, nil
}

func (s *server) withControllerAdmission(r *http.Request, admission *controllerAdmission) *http.Request {
	if admission == nil {
		return r
	}
	ctx := store.WithBeforeRequestWriteCommit(r.Context(), recheckAdmittedController(*admission))
	if s.AfterControllerAdmitted != nil {
		s.AfterControllerAdmitted(ctx)
	}
	return r.WithContext(ctx)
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
