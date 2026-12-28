package cedarpolicy

import (
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
)

// ConfersAuthority reports whether the policy can decide on Cipher's own authority: an action on the
// Broker, such as enrol or login.
func (p Policy) ConfersAuthority() bool {
	authority, _ := p.confers()
	return authority
}

// ConfersAccess reports whether the policy can decide on a credential or a profile, which every other
// action is on. A policy that names several actions, or none, can confer both.
func (p Policy) ConfersAccess() bool {
	_, access := p.confers()
	return access
}

// confers pairs the policy's scope with the schema, which says what each action applies to, so an action
// the schema gains is read here with no other change. It leaves the conditions out: a condition narrows
// what the scope names and adds nothing to it.
func (p Policy) confers() (authority, access bool) {
	schema, err := loadSchema()
	if err != nil {
		// CheckBuiltSchema stops the boot on this. Both is what the fewest people may change.
		return true, true
	}
	tree := p.tree()
	named := resourceType(tree.Resource)
	for action, declared := range schema.Actions {
		if declared.AppliesTo == nil || !scopeCovers(tree.Action, action, types.EntityUID{}) {
			continue
		}
		for _, resource := range declared.AppliesTo.Resources {
			onBroker := resource == "Broker"
			if named != "" && onBroker != (named == "Broker") {
				continue
			}
			authority, access = authority || onBroker, access || !onBroker
		}
	}
	return authority, access
}

// resourceType is the entity type a policy's resource scope names in any form, and "" where it names
// none.
func resourceType(scope xast.IsResourceScopeNode) types.EntityType {
	switch s := scope.(type) {
	case xast.ScopeTypeEq:
		return s.Entity.Type
	case xast.ScopeTypeIn:
		return s.Entity.Type
	case xast.ScopeTypeIs:
		return s.Type
	case xast.ScopeTypeIsIn:
		return s.Type
	}
	return ""
}
