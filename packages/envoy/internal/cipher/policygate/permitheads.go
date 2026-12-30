package policygate

import (
	"fmt"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/types"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// permitResource is the kind of resource that a converted permit of each action names.
var permitResource = map[types.String]types.EntityType{
	types.String(policy.ActionUse):          "Profile",
	types.String(policy.ActionAppOperation): "Profile",
	types.String(policy.ActionAppField):     "Credential",
	"administer":                            "Credential",
}

// comparePermitHeads holds each permit that the conversion writes to one action and one resource, both
// named with ==. A permit without its resource covers every App and profile added later, and one
// without its action every other action on its own. No request or decision of today asks about those, so
// the text of the permit says it. It reads the rows of the conversion and no copy that another
// comparison added a permit to.
func comparePermitHeads(rows policyrev.Rows, report *Report) error {
	for _, row := range rows.Policies {
		var parsed cedar.Policy
		if err := parsed.UnmarshalCedar([]byte(row.Text)); err != nil {
			return fmt.Errorf("read the head of converted policy %s: %w", row.ID, err)
		}
		head := (*xast.Policy)(parsed.AST())
		if head.Effect != xast.EffectPermit {
			continue
		}
		c := Case{Variant: "permit " + row.ID}
		if len(row.Credentials) == 1 {
			c.Credential = row.Credentials[0]
		}
		action, one := head.Action.(xast.ScopeTypeEq)
		if !one || action.Entity.Type != "Action" {
			addDecisionDifference(report, c, "one action", "a permit that names no single action")
			continue
		}
		want, known := permitResource[action.Entity.ID]
		if !known {
			addDecisionDifference(report, c, "an action the conversion writes permits for", "the action "+string(action.Entity.ID))
			continue
		}
		if resource, one := head.Resource.(xast.ScopeTypeEq); !one || resource.Entity.Type != want {
			addDecisionDifference(report, c, "one "+string(want), "a permit that names no single "+string(want))
		}
	}
	return nil
}
