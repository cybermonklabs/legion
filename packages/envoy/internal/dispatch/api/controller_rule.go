package api

// controller_rule.go holds the one rule that admits a project's registered Legion controller: a
// credential that proves the session the project's binding in project_controllers names, for that
// project alone. Two kinds of write ask it. A write that makes the project's work P0 asks it in
// place of the p0 scope (refuseP0WithoutScope, decidePatchP0, refuseNewChildP0WithoutScope), which
// keeps its own proven-session and inherited-priority checks. A write of one of the project's
// settings asks it in place of the settings scope, where its route names the rule
// (routeDecl.OAuthAlternative, authorityRule.Alternative). No credential holds a controller scope:
// Credential.Holds cannot carry a project boundary, so the binding is read for the project each
// write addresses, and a controller's write to any other project, a public one included, is held
// to the scopes its credential holds.
//
// A write the rule admits holds the binding until it commits: the P0 checks under the project's
// owner lock or the row lock recheckPatchP0 takes, and a settings write under the row lock
// commitSettingsWrite takes just before it commits. The daemon's publication of another
// controller, and a person's clear, take the project's owner lock and then update the row
// (storeProjectController), so a binding replaced or cleared after a request was admitted refuses
// that request's write. A write that takes the owner lock takes it before the row lock, as the
// publication does, so the two cannot wait on each other.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// controllerRoleName is the role controllerRole answers, which a P0 write's event records as its
// p0_role.
const controllerRoleName = "controller"

// provesControllerSession reports whether caller can be any project's controller at all: its
// credential itself proved the session it acts as (model.Actor.Proven), which only a broker token
// does. A credential that names its session in a body or a query proves nothing.
func provesControllerSession(caller model.Actor) bool {
	return caller.Proven && credentialProvesSession(caller)
}

// canUseControllerRole reports whether writer may be project's controller: it proves its session,
// and its credential names no project or names this one.
func canUseControllerRole(writer issueWriter, project string) bool {
	return provesControllerSession(writer.actor) &&
		(writer.callerProject == "" || writer.callerProject == project)
}

// controllerSelect finds the binding by its project key and matches the credential's session.
const controllerSelect = `select 1 from project_controllers where project_key = $1 and session = $2`

// controllerRole returns "controller" for a proven, in-scope writer whose session matches the
// written project's binding, and "" for every other writer. This read takes no row lock: a write it
// admits holds the binding again before it commits (recheckPatchP0, commitSettingsWrite, or the
// project's owner lock a create takes).
func controllerRole(ctx context.Context, q queryer, writer issueWriter, project string) (string, error) {
	if !canUseControllerRole(writer, project) {
		return "", nil
	}
	role, err := queryControllerRole(ctx, q, controllerSelect, project, writer.actor.ID)
	if err != nil {
		return "", fmt.Errorf("read the controller of %s: %w", project, err)
	}
	return role, nil
}

// lockControllerRole is controllerRole's read in a write's transaction, under a share lock on the
// binding's row: it waits for a publication or a clear that holds the row, reads the session READ
// COMMITTED leaves after that wait, and keeps the row from changing until the write commits.
func lockControllerRole(ctx context.Context, tx pgx.Tx, project, session string) (string, error) {
	return queryControllerRole(ctx, tx, controllerSelect+` for share`, project, session)
}

func queryControllerRole(ctx context.Context, q queryer, statement, project, session string) (string, error) {
	var matched int
	err := q.QueryRow(ctx, statement, project, session).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return controllerRoleName, nil
}

// controllerAdmission is the project and the session the controller rule admitted a request's
// settings write for, which the request's context carries (controllerAdmissionKey) from the gate
// that admitted it to the write that commits it (commitSettingsWrite).
type controllerAdmission struct {
	project, session string
}

type controllerAdmissionKey struct{}

// controllerRuleRefusal is the message of the 403 OAUTH_SCOPE_REQUIRED a route that names the
// controller rule answers a credential that lacks scope and that the rule does not admit; needer
// names what needs the scope, as the gate's other refusals name it: "this route", or an authority
// rule (`the member default_assignee`).
func controllerRuleRefusal(scope, needer string) string {
	return fmt.Sprintf("this request's credential does not hold the %s scope, which %s requires, "+
		"and it proves no session of the registered Legion controller of the project this route writes", scope, needer)
}

// controllerRuleText is the sentence the description of every route that names the controller
// rule ends with, so each says the rule in the same words.
const controllerRuleText = " The project's registered Legion controller writes it without the settings scope, on a " +
	"broker credential that proves the controller's session, for its own project alone; a controller replaced " +
	"or cleared before the write commits is refused 403 OAUTH_SCOPE_REQUIRED and nothing is written."

// admitController asks the controller rule whether caller writes the project route addresses as
// that project's controller. It answers r with the admission on its context where it does, and a
// request already admitted (a PATCH whose second member asks again) as it is. The project is the
// one route's path names (routeRow.ProjectOf), read as withinProjectScope reads it; a path that
// resolves to no project admits nothing, and the handler answers it.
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
	ctx := context.WithValue(r.Context(), controllerAdmissionKey{}, controllerAdmission{project: project, session: caller.ID})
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

// commitSettingsWrite commits a write of a project's settings. Where the controller rule admitted
// the request (controllerAdmission on ctx), it first reads the binding again in tx under a share
// lock (lockControllerRole): a controller replaced or cleared since the request was admitted is 403
// OAUTH_SCOPE_REQUIRED naming settings, and nothing commits; a match holds the binding until the
// commit. Every handler a route naming the rule serves commits its write through it. It reads the
// binding after the write's own statements, so a write that takes the project's owner lock has
// taken it first, in the order the publication takes the two.
func commitSettingsWrite(ctx context.Context, tx pgx.Tx) error {
	if admitted, ok := ctx.Value(controllerAdmissionKey{}).(controllerAdmission); ok {
		role, err := lockControllerRole(ctx, tx, admitted.project, admitted.session)
		if err != nil {
			return fmt.Errorf("lock the controller of %s: %w", admitted.project, err)
		}
		if role == "" {
			return missingScopeError(model.ScopeSettings, fmt.Sprintf(
				"the registered Legion controller of %s changed after this request was admitted, and this request's credential does not hold the %s scope",
				admitted.project, model.ScopeSettings))
		}
	}
	return tx.Commit(ctx)
}
