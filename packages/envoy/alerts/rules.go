// Package alerts holds the alert rules file in the binaries built from this module, so the turn-on
// read judges a stack's installed alert policies against the rules the read itself was built from.
package alerts

import _ "embed"

// DeliveryRules is delivery.rules.yaml as this binary was built with it, which alertrules.Parse
// reads.
//
//go:embed delivery.rules.yaml
var DeliveryRules []byte
