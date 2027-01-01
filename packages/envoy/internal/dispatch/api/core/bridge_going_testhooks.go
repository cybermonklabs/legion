//go:build testhooks

package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
)

// What the tests of going alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentResponseForTest = AgentResponse

var CheckGoingArgumentsForTest = CheckGoingArguments

type DeciderFieldsForTest struct {
	Model   agentloop.Model
	Timeout time.Duration
}

type GoingAnswerItemsFieldsForTest struct {
	Ctx    context.Context
	Q      Queryer
	Reader any
	Sees   []byte
}

type GoingDocumentBaseForTest = GoingDocumentBase

func NewDeciderForTest(f DeciderFieldsForTest) *Decider {
	return &Decider{ModelForAPI: f.Model, Timeout: f.Timeout}
}
