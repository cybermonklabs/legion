package cedarpolicy

import (
	"fmt"
	"regexp"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
)

var policyID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:-]{0,254}$`)

type Policy struct {
	id    string
	cedar *cedar.Policy
}

func (p Policy) tree() *xast.Policy { return (*xast.Policy)(p.cedar.AST()) }

func (p Policy) Effect() string {
	if p.tree().Effect == xast.EffectPermit {
		return "permit"
	}
	return "forbid"
}
func ParsePolicy(id, text string) (Policy, error) {
	v, err := loadValidator()
	if err != nil {
		return Policy{}, err
	}
	return parsePolicy(id, text, v.Policy)
}

func parsePolicy(id, text string, validate func(string, *xast.Policy) error) (Policy, error) {
	if !policyID.MatchString(id) {
		return Policy{}, fmt.Errorf("invalid Cedar policy ID %q", id)
	}
	p := Policy{id: id, cedar: new(cedar.Policy)}
	if err := p.cedar.UnmarshalCedar([]byte(text)); err != nil {
		return Policy{}, fmt.Errorf("policy %q: %w", id, err)
	}
	// UnmarshalCedar reads the first policy and leaves what follows it unread, so a reader of the text would
	// take a second one for a rule that holds.
	if all, err := cedar.NewPolicyListFromBytes("", []byte(text)); err != nil || len(all) != 1 {
		return Policy{}, fmt.Errorf("policy %q: its text goes on after the end of the policy; write one policy for each id", id)
	}
	for _, a := range p.tree().Annotations {
		if a.Key == "id" {
			return Policy{}, fmt.Errorf("policy %q must not declare @id", id)
		}
	}
	if validate != nil {
		if err := validate(id, p.tree()); err != nil {
			return Policy{}, fmt.Errorf("policy %q: %w", id, err)
		}
	}
	return p, nil
}

func variable(n xast.IsNode, name types.String) bool {
	v, ok := n.(xast.NodeTypeVariable)
	return ok && v.Name == name
}

func attribute(n xast.IsNode, base, attr types.String) bool {
	a, ok := n.(xast.NodeTypeAccess)
	return ok && a.Value == attr && variable(a.Arg, base)
}

func literal[T types.Value](n xast.IsNode) (T, bool) {
	if v, ok := n.(xast.NodeValue); ok {
		x, ok := v.Value.(T)
		return x, ok
	}
	var zero T
	return zero, false
}

func scopedEntity(s xast.IsScopeNode) types.EntityUID {
	switch s := s.(type) {
	case xast.ScopeTypeEq:
		return s.Entity
	case xast.ScopeTypeIn:
		return s.Entity
	case xast.ScopeTypeIsIn:
		return s.Entity
	}
	return types.EntityUID{}
}
