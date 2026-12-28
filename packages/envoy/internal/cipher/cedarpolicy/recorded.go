package cedarpolicy

import (
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// TurnsOnSession reports whether the policy's answer can turn on a fact of the session that the record
// of one of its requests does not hold. person is whether the record names a person's own session. The
// projects a session names are such a fact for every record. For a session of any other holder, so are
// the person it acts for, that person's groups, and its service: Cedar reads each as a parent of the
// Workload, and the record names the Workload alone.
//
// It answers for a credential with no project and no channel limit. Every use permit the conversion
// writes tests the projects, but only behind a test that such a credential fails (needsProjectLimit), so
// that test alone does not count. A record on any other credential lacks what those tests read.
func (p Policy) TurnsOnSession(person bool) bool {
	tree := p.tree()
	principal := types.EntityType("Workload")
	if person {
		principal = "Person"
	}
	switch scope := tree.Principal.(type) {
	case xast.ScopeTypeEq:
		if scope.Entity.Type != principal {
			return false
		}
	case xast.ScopeTypeIs:
		if scope.Type != principal {
			return false
		}
	case xast.ScopeTypeIsIn:
		if scope.Type != principal {
			return false
		}
	}
	unnamed := func(id types.EntityUID) bool {
		return !person && (id.Type == "Person" || id.Type == "Group" || id.Type == "Service")
	}
	found := unnamed(scopedEntity(tree.Principal))
	for _, condition := range tree.Conditions {
		xast.Inspect(xast.NewNode(condition.Body), func(n xast.IsNode) bool {
			if needsProjectLimit(n) {
				return false
			}
			if id, ok := literal[types.EntityUID](n); ok && unnamed(id) {
				found = true
			}
			if attribute(n, "principal", "projects") || attribute(n, "principal", "listsPrivate") {
				found = true
			}
			return !found
		})
	}
	return found
}

// ReadsMoved reports whether the policy reads an attribute of its credential that differs between before
// and after. A policy that reads none answers a session's request alike for both. It answers for a
// credential with no project, as TurnsOnSession does.
func (p Policy) ReadsMoved(before, after policyrev.CredentialAttributes) bool {
	was := credentialAttributes(before, "none", types.EntityMap{})
	now := credentialAttributes(after, "none", types.EntityMap{})
	found := false
	for _, condition := range p.tree().Conditions {
		xast.Inspect(xast.NewNode(condition.Body), func(n xast.IsNode) bool {
			for name, value := range was {
				if !value.Equal(now[name]) && attribute(n, "resource", name) {
					found = true
				}
			}
			return !found
		})
	}
	return found
}

// needsProjectLimit reports whether n is true only for a credential of a project or one limited by
// channel. For any other credential it is false, whatever else it reads.
func needsProjectLimit(n xast.IsNode) bool {
	switch x := n.(type) {
	case xast.NodeTypeAnd:
		return needsProjectLimit(x.Left) || needsProjectLimit(x.Right)
	case xast.NodeTypeEquals:
		state, ok := literal[types.String](x.Right)
		return ok && state == "private" && attribute(x.Left, "resource", "projectState")
	case xast.NodeTypeNotEquals:
		channels, ok := literal[types.String](x.Right)
		return ok && channels == "" && attribute(x.Left, "resource", "projectChannels")
	case xast.NodeTypeContains:
		return attribute(x.Left, "principal", "projects") && attribute(x.Right, "resource", "project")
	}
	return false
}
