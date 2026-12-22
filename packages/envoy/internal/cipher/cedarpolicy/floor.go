package cedarpolicy

import (
	"fmt"

	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

func decisionCheck(n xast.IsNode) types.String {
	eq, ok := n.(xast.NodeTypeEquals)
	if !ok {
		return ""
	}
	if attribute(eq.Left, "context", "decision") {
		value, _ := literal[types.String](eq.Right)
		return value
	}
	if attribute(eq.Right, "context", "decision") {
		value, _ := literal[types.String](eq.Left)
		return value
	}
	return ""
}

func IsFloor(p Policy) bool {
	if p.tree().Effect != xast.EffectForbid {
		return false
	}
	var body xast.IsNode
	for _, c := range p.tree().Conditions {
		if c.Condition == xast.ConditionUnless {
			if body != nil {
				return false
			}
			body = c.Body
		}
	}
	switch decisionCheck(body) {
	case "judge", "person":
		return true
	}
	if or, ok := body.(xast.NodeTypeOr); ok {
		l, r := decisionCheck(or.Left), decisionCheck(or.Right)
		return l == "judge" && r == "person" || l == "person" && r == "judge"
	}
	return false
}

// NamesOneApp resolves profile references from the proposed revision, not from profile names.
func NamesOneApp(p Policy, credentials map[string]policyrev.CredentialAttributes, profiles map[string]string) (string, bool, error) {
	if p.tree().Effect != xast.EffectForbid {
		return "", false, nil
	}
	name := ""
	var err error
	remember := func(n string) {
		if credentials[n].Kind == policy.TypeGitHubApp && (name == "" || n < name) {
			name = n
		}
	}
	entity := func(uid types.EntityUID) {
		switch uid.Type {
		case "Credential":
			remember(string(uid.ID))
		case "Profile":
			profile := string(uid.ID)
			parent, ok := profiles[profile]
			if _, exists := credentials[parent]; !ok || !exists {
				err = fmt.Errorf("policy %q names profile %q without a known credential", p.id, profile)
				return
			}
			remember(parent)
		}
	}
	compare := func(left, right xast.IsNode) {
		if variable(left, "resource") {
			if uid, ok := literal[types.EntityUID](right); ok {
				entity(uid)
			}
		}
		str, ok := literal[types.String](right)
		if !ok {
			return
		}
		if attribute(left, "resource", "credential") {
			remember(string(str))
		}
		if attribute(left, "resource", "appId") {
			for n, a := range credentials {
				if a.AppID == string(str) {
					remember(n)
				}
			}
		}
	}
	compareMembership := func(value, members xast.IsNode) {
		if set, ok := members.(xast.NodeTypeSet); ok {
			for _, element := range set.Elements {
				compare(value, element)
			}
		} else {
			compare(value, members)
		}
	}
	entity(scopedEntity(p.tree().Resource))
	if err != nil {
		return "", false, err
	}
	for _, clause := range p.tree().Conditions {
		xast.Inspect(xast.NewNode(clause.Body), func(n xast.IsNode) bool {
			switch n := n.(type) {
			case xast.NodeTypeEquals:
				compare(n.Left, n.Right)
				compare(n.Right, n.Left)
			case xast.NodeTypeNotEquals:
				compare(n.Left, n.Right)
				compare(n.Right, n.Left)
			case xast.NodeTypeIn:
				compareMembership(n.Left, n.Right)
			case xast.NodeTypeIsIn:
				compare(n.Left, n.Entity)
			case xast.NodeTypeContains:
				compareMembership(n.Right, n.Left)
			case xast.NodeTypeContainsAny:
				if set, ok := n.Left.(xast.NodeTypeSet); ok {
					for _, element := range set.Elements {
						compareMembership(element, n.Right)
					}
				}
				if set, ok := n.Right.(xast.NodeTypeSet); ok {
					for _, element := range set.Elements {
						compareMembership(element, n.Left)
					}
				}
			case xast.NodeTypeLike:
				if attribute(n.Arg, "resource", "appId") {
					// A wildcard that matches different App IDs is not a one-App scope.
					first, appID := "", ""
					for key, app := range credentials {
						if app.Kind != policy.TypeGitHubApp || app.AppID == "" || !n.Value.Match(types.String(app.AppID)) {
							continue
						}
						if appID != "" && app.AppID != appID {
							first = ""
							break
						}
						appID = app.AppID
						if first == "" || key < first {
							first = key
						}
					}
					remember(first)
				}
			}
			return err == nil
		})
		if err != nil {
			return "", false, err
		}
	}
	return name, name != "", nil
}
