package requestkit

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func ProvesControllerSession(caller model.Actor) bool {
	return caller.Proven && core.CredentialProvesSession(caller)
}

func lockControllerRole(ctx context.Context, tx pgx.Tx, project, session string) (string, error) {
	matched, err := core.LockProjectP0ControllerMatch(ctx, tx, project, session)
	if err != nil || !matched {
		return "", err
	}
	return core.ControllerRoleName, nil
}

type ControllerAdmission struct {
	Project, Session string `json:"-" dispatch:"private"`
}

func ControllerRuleRefusal(scope, needer string) string {
	return fmt.Sprintf("this request's credential does not hold the %s scope, which %s requires, "+
		"and it proves no session of the registered Legion controller of the project this route writes, "+
		"which Dispatch binds for P0 and settings writes only when the project's daemon, running under dispatch_token_broker with controller_p0 on, publishes it", scope, needer)
}

func (s *Server) WithControllerAdmission(r *http.Request, admission *ControllerAdmission) *http.Request {
	if admission == nil {
		return r
	}
	ctx := store.WithBeforeRequestWriteCommit(r.Context(), recheckAdmittedController(*admission))
	s.Hooks.RunAfterControllerAdmitted(ctx)
	return r.WithContext(ctx)
}

func recheckAdmittedController(admitted ControllerAdmission) store.BeforeCommit {
	return func(ctx context.Context, tx pgx.Tx) error {
		role, err := lockControllerRole(ctx, tx, admitted.Project, admitted.Session)
		if err != nil {
			return fmt.Errorf("lock the controller of %s: %w", admitted.Project, err)
		}
		if role == "" {
			return core.MissingScopeError(model.ScopeSettings, fmt.Sprintf(
				"the registered Legion controller of %s changed after this request was admitted, and this request's credential does not hold the %s scope",
				admitted.Project, model.ScopeSettings))
		}
		return nil
	}
}

func ControllerRuleFaults(routes []core.ApiRoute) []string {
	var faults []string
	placed := func(route core.ApiRoute, scopes routing.Scopes) string {
		switch {
		case route.Method == http.MethodGet:
			return "names the controller rule on a GET, which writes nothing"
		case route.Scope != routing.ScopeProject:
			return "names the controller rule on a write not classed as a project's, whose project the rule cannot read"
		case !slices.Equal(scopes, core.SettingsScope):
			return "names the controller rule beside scopes that are not exactly settings, the one scope it stands in for"
		}
		return ""
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if CallerRuleAlternative(route.Caller) == routing.ControllerRule {
			if fault := placed(route, CallerRuleScopes(route.Caller)); fault != "" {
				faults = append(faults, name+": "+fault)
			}
		}
		for _, rule := range route.Authorities {
			if rule.Alternative != routing.ControllerRule {
				continue
			}
			if fault := placed(route, rule.Scopes); fault != "" {
				faults = append(faults, name+" "+rule.Where.Name+": "+fault)
			}
		}
	}
	return faults
}

func NamesControllerRule(p routing.Policy) bool {
	return CallerRuleAlternative(p.Caller) == routing.ControllerRule ||
		slices.ContainsFunc(p.Authorities, func(rule routing.AuthorityRule) bool { return rule.Alternative == routing.ControllerRule })
}
