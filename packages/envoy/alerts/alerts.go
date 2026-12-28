// Package alerts holds the committed alert rules file, for a program that reads it where no checkout
// is. The package alertrules parses it.
package alerts

import _ "embed"

// DeliveryRules is delivery.rules.yaml as this build committed it.
//
//go:embed delivery.rules.yaml
var DeliveryRules []byte
