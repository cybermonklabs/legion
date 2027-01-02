// Package inventoryops declares the operations of the scratch-inventory module. The walks of the
// route inventory compare what a route stores and answers, so each operation here has a stored record
// behind it, which package scratchops' operations have not. No deployment's module list holds the
// module, so no server answers its operations and no published document lists them.
package inventoryops

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

const Module = "scratch-inventory"

var Operations = routing.NewSet(Module, routing.Policy{Resource: "scratch-remarks"})

var (
	undeclaredKey  = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	projectMissing = apicode.Refusal{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound}
	issueMissing   = apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}
)
