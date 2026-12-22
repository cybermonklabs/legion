package cedarpolicy

import (
	"encoding/json"
	"slices"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// Return false for expressions that can observe a principal's identity without
// naming a fixed entity, such as a test on principal.spelling.
func selectionIdentityNames(p Policy, names map[types.EntityUID]bool) bool {
	tree := p.tree()
	if !scopeCanMatch(tree.Action, uid("Action", string(policy.ActionUse))) {
		return true
	}
	if eq, ok := tree.Resource.(xast.ScopeTypeEq); ok && eq.Entity.Type != "Credential" {
		return true
	}
	if name := scopedEntity(tree.Principal); name.Type != "" {
		names[name] = true
	}
	var fixed func(xast.IsNode) bool
	fixed = func(n xast.IsNode) bool {
		if name, ok := literal[types.EntityUID](n); ok {
			names[name] = true
			return true
		}
		if set, ok := n.(xast.NodeTypeSet); ok {
			for _, element := range set.Elements {
				if !fixed(element) {
					return false
				}
			}
			return true
		}
		return false
	}
	ok := true
	for _, clause := range tree.Conditions {
		xast.Inspect(xast.NewNode(clause.Body), func(node xast.IsNode) bool {
			var left, right xast.IsNode
			switch n := node.(type) {
			case xast.NodeTypeAccess:
				if attribute(n, "principal", "projects") || attribute(n, "principal", "listsPrivate") {
					return false
				}
			case xast.NodeTypeEquals:
				left, right = n.Left, n.Right
			case xast.NodeTypeNotEquals:
				left, right = n.Left, n.Right
			case xast.NodeTypeIn:
				left, right = n.Left, n.Right
			case xast.NodeTypeIsIn:
				left, right = n.Left, n.Entity
			case xast.NodeTypeIs:
				if variable(n.Left, "principal") {
					return false
				}
			}
			if left != nil && (variable(left, "principal") && fixed(right) || variable(right, "principal") && fixed(left)) {
				return false
			}
			if name, yes := literal[types.EntityUID](node); yes {
				names[name] = true
			}
			if variable(node, "principal") {
				ok = false
			}
			return ok
		})
		if !ok {
			return false
		}
	}
	return true
}

// SelectionPrincipalClasses returns representative requesters and, for each input,
// the index of its representative. Nil indices mean that no cases can be combined.
// Use only for transport selection; App operations and by-name decisions have other scopes.
func (c *Compiled) SelectionPrincipalClasses(principals []policy.Requester, groups record.Groups) ([]policy.Requester, []int) {
	if c.selectionIdentities == nil || len(principals) < 2 {
		return principals, nil
	}
	var projectKeys []string
	for _, credential := range c.credentials {
		if project := credential.Attributes.Project; project != "" {
			projectKeys = append(projectKeys, project)
		}
	}
	slices.Sort(projectKeys)
	projectKeys = slices.Compact(projectKeys)
	projectStates := make([]policy.ProjectState, len(projectKeys))

	var samples []policy.Requester
	var index []int
	seen := make(map[string]int, len(principals))
	for i, r := range principals {
		key := struct {
			policy.Requester
			HasOperator, HasService, ListsPrivate bool
			Fresh, Stale                          []types.EntityUID
			CredentialProjectStates               []policy.ProjectState `json:",omitempty"`
		}{Requester: r, HasOperator: r.Operator != "", HasService: r.Service != ""}
		// Cedar observes Named only through ListsPrivate and resolves state only for the resource's project.
		key.ListsPrivate = r.ListsPrivate()
		key.Named, key.ProjectStates = nil, nil
		for j, project := range projectKeys {
			projectStates[j] = r.ProjectStates[project]
		}
		key.CredentialProjectStates = projectStates
		if r.Operator != "" {
			login := record.CanonicalLogin(r.Operator)
			key.Fresh, key.Stale = c.memberships(groups, login)
			if !c.selectionIdentities[uid("Person", login)] {
				key.Operator = ""
			}
		}
		if r.Person || !c.selectionIdentities[uid("Workload", r.Holder)] {
			key.Holder = ""
		}
		if !c.selectionIdentities[uid("Service", r.Service)] {
			key.Service = ""
		}
		value, err := json.Marshal(key)
		if err != nil {
			return principals, nil
		}
		pos, exists := seen[string(value)]
		if exists && index == nil {
			index = make([]int, len(principals))
			samples = append(make([]policy.Requester, 0, i), principals[:i]...)
			for j := range i {
				index[j] = j
			}
		}
		if !exists {
			pos = len(seen)
			seen[string(value)] = pos
			if index != nil {
				samples = append(samples, r)
			}
		}
		if index != nil {
			index[i] = pos
		}
	}
	if index == nil {
		return principals, nil
	}
	return samples, index
}
