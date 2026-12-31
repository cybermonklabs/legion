//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// What the tests of asks alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AskEventKindsForTest = askEventKinds

const EventPayloadPrefixForTest = eventPayloadPrefix

type PlanTaskCancellationForTest = PlanTaskCancellation

type ReasoningPointerFieldsForTest struct {
	Action  string
	Issue   string
	Pointer graphstore.Tuple
}
