package cedarpolicy

import (
	"slices"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
)

// requestFields is every attribute of context.target Cipher's schema declares, sorted. A policy
// that reads context.target whole reads any of them, so it answers this list.
var requestFields = []string{"googleScope", "graphqlFields", "graphqlType", "host", "method", "operation", "path", "repository", "requestType"}

// RequestFields is the attributes of context.target the policy reads, sorted and each once. It is
// what the policy says about one request, and so what it cannot say about a token Cipher hands to
// a session and never sees used again: a profile behind no proxy kind is decided once, at its
// grant, and no condition on a method, a path or a request type holds afterwards.
//
// A has test counts as a read, as an access does: both make the policy's answer depend on that
// field. It reads the parsed tree and never the text, so spacing, comments and parentheses change
// nothing. A policy that reads context.target in a form this cannot take apart answers every
// field, which is the safe side of the one rule that matters here: a reader is told that the
// policy may limit a request by anything, rather than being told it limits nothing.
func (p Policy) RequestFields() []string {
	found := map[string]bool{}
	whole := false
	for _, condition := range p.tree().Conditions {
		xast.Inspect(xast.NewNode(condition.Body), func(n xast.IsNode) bool {
			var arg xast.IsNode
			var name types.String
			switch x := n.(type) {
			case xast.NodeTypeAccess:
				arg, name = x.Arg, x.Value
			case xast.NodeTypeHas:
				arg, name = x.Arg, x.Value
			default:
				return true
			}
			switch {
			case attribute(arg, "context", "target"):
				found[string(name)] = true
			case attribute(n, "context", "target"):
				// context.target reached as a value of its own, which this cannot take apart.
				whole = true
			default:
				return true
			}
			return false
		})
	}
	if whole {
		return slices.Clone(requestFields)
	}
	fields := make([]string, 0, len(found))
	for name := range found {
		fields = append(fields, name)
	}
	slices.Sort(fields)
	return fields
}
