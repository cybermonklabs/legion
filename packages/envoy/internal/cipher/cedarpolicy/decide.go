package cedarpolicy

import (
	"fmt"
	"slices"

	cedar "github.com/cedar-policy/cedar-go"
	cedarast "github.com/cedar-policy/cedar-go/ast"
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// Answer reports the first allowed kind and its permits, or the deciding forbids if denied.
// Errors and Err always leave Kind empty. Forbids includes every applicable forbid across the
// kinds examined, even when Authorize is evaluating permits only.
type Answer struct {
	Kind                                   string
	Policies, Forbids, Errors, StaleGroups []string
	StaleWouldAllow                        bool
	Err                                    error
}

type policyView uint8

const (
	allPolicies policyView = iota
	permitPolicies
	principalPolicies
)

type groupID struct {
	uid     types.EntityUID
	address string
}

type Compiled struct {
	credentials                       map[string]policyrev.CredentialRow
	profiles                          map[string]policyrev.ProfileRow
	view                              policyView
	groupIDs                          []groupID
	policies, permits, principalParts cedar.PolicyMap
	permissions                       map[string]string
	selectionViews                    map[selectionKey]selectionViews
	selectionIdentities               map[types.EntityUID]bool
}

type selectionKey struct {
	action, resource types.EntityUID
}

type selectionViews struct {
	all, permits cedar.PolicyMap
}

func (c *Compiled) GitHubPermissions(id string) (string, bool) {
	value, ok := c.permissions[id]
	return value, ok
}
func (c *Compiled) PermitsOnly() *Compiled {
	selected := *c
	selected.view = permitPolicies
	return &selected
}
func (c *Compiled) PrincipalParts() *Compiled {
	selected := *c
	selected.view = principalPolicies
	return &selected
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
	policies := c.policies
	all := c.policies
	permits := c.permits
	if selected, ok := c.selectionViews[selectionKey{request.Action, request.Resource}]; ok {
		all, permits = selected.all, selected.permits
		policies = all
	}
	switch c.view {
	case permitPolicies:
		policies = permits
	case principalPolicies:
		policies = c.principalParts
	}
	for _, kind := range kinds {
		e.context["decision"] = types.String(kind)
		request.Context = types.NewRecord(e.context)
		decision, diag := cedar.Authorize(policies, e.entities, request)
		if c.view == permitPolicies {
			full, fullDiag := cedar.Authorize(all, e.entities, request)
			if full == cedar.Deny {
				a.Forbids = append(a.Forbids, reasonIDs(fullDiag.Reasons)...)
			}
			diag.Errors = fullDiag.Errors
		}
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

func principalPart(p Policy) *cedar.Policy {
	ast := *p.tree()
	ast.Conditions = nil
	for _, c := range p.tree().Conditions {
		if c.Condition == xast.ConditionWhen {
			for body := range conjuncts(c.Body) {
				if principalCondition(body) {
					ast.Conditions = append(ast.Conditions, xast.ConditionType{Condition: xast.ConditionWhen, Body: body})
				}
			}
		}
	}
	return cedar.NewPolicyFromAST((*cedarast.Policy)(&ast))
}

func principalCondition(n xast.IsNode) bool {
	keep := true
	xast.Inspect(xast.NewNode(n), func(n xast.IsNode) bool {
		switch n := n.(type) {
		case xast.NodeTypeAccess:
			if variable(n.Arg, "context") {
				if n.Value != "decision" {
					keep = false
				}
				return false
			}
		case xast.NodeTypeVariable:
			keep = keep && n.Name == "principal"
		}
		return keep
	})
	return keep
}
