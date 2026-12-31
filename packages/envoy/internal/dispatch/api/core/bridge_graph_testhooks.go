//go:build testhooks

package core

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// What the tests of graph alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var GraphTextModeForTest = GraphTextMode

const NoCheckReasonForTest = NoCheckReason

var NodeGoneForTest = NodeGone

var PlanHeldReferencesForTest = planHeldReferences

const ReferencesSinceWaitForTest = ReferencesSinceWait

var UnderNodeKindsForTest = underNodeKinds

var ResolveUnderForTest = resolveUnder

func (p *underPlace) FieldsForTest() [3]string { return [3]string{p.kind, p.id, p.ref} }

func (p *underPlace) TuplesForTest(kind, id string, who model.Actor, at time.Time) []graphstore.Tuple {
	return p.tuples(kind, id, who, at)
}
