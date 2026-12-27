package cedarpolicy

import (
	"fmt"
	"slices"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/types"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// Answer reports the first allowed kind and its permits, or the deciding forbids if denied.
// Errors and Err always leave Kind empty. Forbids includes every deciding forbid across the kinds examined.
type Answer struct {
	Kind                                   string
	Policies, Forbids, Errors, StaleGroups []string
	StaleWouldAllow                        bool
	Err                                    error
}

type groupID struct {
	uid     types.EntityUID
	address string
}

type Compiled struct {
	credentials         map[string]policyrev.CredentialRow
	profiles            map[string]policyrev.ProfileRow
	groupIDs            []groupID
	policies            cedar.PolicyMap
	resourceViews       map[resourceKey]cedar.PolicyMap
	principalIdentities map[types.EntityUID]bool
}

type resourceKey struct {
	action, resource types.EntityUID
}

// Authorize normally stops at the first allowed kind. A specific Decision asks only that kind.
func (c *Compiled) Authorize(req Request) Answer {
	if req.Requester.Restricted {
		return Answer{}
	}
	e, err := c.entities(req)
	if err != nil {
		return Answer{Err: err}
	}
	v, err := loadValidator()
	if err != nil {
		return Answer{Err: err}
	}
	action := uid("Action", string(req.Action))
	request := types.Request{Principal: e.principal, Resource: e.resource, Action: action, Context: types.NewRecord(e.context)}
	if err := v.Request(request); err != nil {
		return Answer{Err: err}
	}
	kinds := []string{policy.Automatic, "judge", "person"}
	if req.Decision != "" {
		if !slices.Contains(kinds, req.Decision) {
			return Answer{Err: fmt.Errorf("unknown Cedar decision kind %q", req.Decision)}
		}
		kinds = []string{req.Decision}
	} else if !req.JudgeAsked {
		kinds = []string{policy.Automatic, "person"}
	}
	a := c.ask(e, request, kinds)
	for _, g := range e.stale {
		a.StaleGroups = append(a.StaleGroups, groupAddress(g.ID))
	}
	a.StaleGroups = orderedUnique(a.StaleGroups)
	if a.Kind == "" && len(a.Errors) == 0 && len(e.stale) > 0 {
		person := e.entities[e.person]
		parents := slices.Collect(person.Parents.All())
		person.Parents = types.NewEntityUIDSet(append(parents, e.stale...)...)
		e.entities[e.person] = person
		a.StaleWouldAllow = c.ask(e, request, kinds).Kind != ""
	}
	return a
}

func (c *Compiled) ask(e requestEntities, request types.Request, kinds []string) Answer {
	var a Answer
	policies, ok := c.resourceViews[resourceKey{request.Action, request.Resource}]
	if !ok {
		policies = c.policies
	}
	for _, kind := range kinds {
		e.context["decision"] = types.String(kind)
		request.Context = types.NewRecord(e.context)
		decision, diag := cedar.Authorize(policies, e.entities, request)
		for _, entry := range diag.Errors {
			a.Errors = append(a.Errors, string(entry.PolicyID))
		}
		if decision == cedar.Deny {
			a.Forbids = append(a.Forbids, reasonIDs(diag.Reasons)...)
		}
		if len(a.Errors) != 0 {
			break
		}
		if decision == cedar.Allow {
			a.Kind = kind
			a.Policies = reasonIDs(diag.Reasons)
			break
		}
	}
	a.Forbids = orderedUnique(a.Forbids)
	a.Errors = orderedUnique(a.Errors)
	if a.Kind == "" && len(a.Errors) == 0 {
		a.Policies = a.Forbids
	}
	return a
}

func reasonIDs(reasons []types.DiagnosticReason) []string {
	var ids []string
	if len(reasons) != 0 {
		ids = make([]string, 0, len(reasons))
	}
	for _, r := range reasons {
		ids = append(ids, string(r.PolicyID))
	}
	return orderedUnique(ids)
}

func orderedUnique(s []string) []string { slices.Sort(s); return slices.Compact(s) }
