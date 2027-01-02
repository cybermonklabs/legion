package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/rolefront"
)

const (
	roleFrontSetting        = "ENVOY_ROLE_FRONT"
	roleGroupSetting        = "ENVOY_ROLE_GROUP"
	rolePrincipalSetting    = "ENVOY_ROLE_PRINCIPAL_PREFIX"
	dispatchRole            = "dispatch"
	workloadPrincipalReason = "workload_principal"
)

func loadListenerRoleFront(getenv func(string) string) (rolefront.Front, error) {
	return rolefront.Load(getenv, roleFrontSetting, roleGroupSetting, rolePrincipalSetting)
}

func (a listenerAPIAuth) workloadPrincipal(account string) bool {
	if !a.roleFront.Enforced() {
		return false
	}
	_, named := a.roleFront.WorkloadPrincipal(account)
	return named
}

type dispatchIdentity struct {
	principal string
	front     rolefront.Front
}

func (d *listenerDeps) dispatchIdentity() dispatchIdentity {
	return dispatchIdentity{principal: d.dispatchPrincipal, front: d.roleFront}
}

func (id dispatchIdentity) admits(r *http.Request) bool {
	principal := verifiedPrincipal(r)
	if !id.front.Enforced() {
		return id.principal != "" && principal == id.principal
	}
	if principal == "" {
		return false
	}
	roles, err := id.front.Roles(r.Header)
	return err == nil && roles.Holds(dispatchRole)
}

func (id dispatchIdentity) fieldRefusal(r *http.Request, field string) string {
	if id.admits(r) {
		return ""
	}
	principal := verifiedPrincipal(r)
	if id.front.Enforced() {
		taken := fmt.Sprintf("%s is taken from a caller that the role front gives the role %s (%s) alone", field, dispatchRole, id.front.Group(dispatchRole))
		if principal == "" {
			return taken + ", and this request's credential proves no principal"
		}
		if _, err := id.front.Roles(r.Header); err != nil {
			return taken + ", and " + err.Error()
		}
		return fmt.Sprintf("%s, and it gives %s no such role", taken, principal)
	}
	switch {
	case id.principal == "":
		return field + " is taken from Dispatch's own principal alone, and this listener names none (ENVOY_DISPATCH_PRINCIPAL)"
	case principal == "":
		return field + " is taken from Dispatch's own principal alone, and this request's credential proves no principal"
	}
	return fmt.Sprintf("%s is taken from Dispatch's own principal alone, and this request's credential proves %s", field, principal)
}

func (id dispatchIdentity) describe() string {
	if id.front.Enforced() {
		return "a send's role mark and its source dispatch are taken from a caller whose identity token the listener verifies and that the role front gives " + id.front.Group(dispatchRole) + " (" + roleFrontSetting + "=enforce)"
	}
	if id.principal == "" {
		return "a send's role mark and its source dispatch are taken from no caller, since ENVOY_DISPATCH_PRINCIPAL is unset"
	}
	return "a send's role mark and its source dispatch are taken from " + id.principal + " alone"
}

func (a listenerAPIAuth) refusesWithoutFrontRole(w http.ResponseWriter, r *http.Request, principal string) bool {
	if !a.roleFront.Enforced() {
		return false
	}
	roles, err := a.roleFront.Roles(r.Header)
	if principal != "" && err == nil && len(roles.All()) > 0 {
		return false
	}
	reason, text := "no_role", "the role front gives this caller no role of this listener ("+roleGroupSetting+"), and "+roleFrontSetting+"=enforce admits an identity token only with one"
	switch {
	case principal == "":
		reason, text = "no_subject", "the identity token names no subject, and "+roleFrontSetting+"=enforce admits an identity token only for a caller the role front names"
	case errors.Is(err, rolefront.ErrMissing):
		reason, text = "roles_missing", err.Error()
	case errors.Is(err, rolefront.ErrRepeated):
		reason, text = "roles_repeated", err.Error()
	case err != nil:
		reason, text = "roles_malformed", err.Error()
	}
	attrs := []slog.Attr{slog.String("reason", reason), requestPath(r)}
	if principal != "" {
		attrs = append(attrs, slog.String("account", principal))
	}
	a.logger.Warn("listener: identity token refused without a role of the role front", attrs...)
	a.refusals.writeError(w, r, refusal.IdentityToken, http.StatusForbidden, text)
	return true
}
