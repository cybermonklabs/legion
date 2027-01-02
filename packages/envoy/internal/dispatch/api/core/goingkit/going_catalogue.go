package goingkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// GoingRoute is one row of the server's table that a GoingAction writes.
type GoingRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`

	Path         map[string]string            `json:"-" dispatch:"private"`
	WhenArgument string                       `json:"-" dispatch:"private"`
	WhenValue    goingtools.Guard             `json:"-" dispatch:"private"`
	State        goingtools.State             `json:"-" dispatch:"private"`
	Members      map[string]goingtools.Member `json:"-" dispatch:"private"`
}

// GoingAction is one dispatch tool that writes, as the capability check plans its call: the
// arguments the tool spec states and the routes of the server's table that the call writes.
type GoingAction struct {
	Action  string               `json:"action"`
	Routes  []GoingRoute         `json:"routes"`
	Request []toolspec.ToolField `json:"request"`
}

// GoingCatalogue is every dispatch tool that writes, at its /api/v2 rows, in the order the tool
// specs state the tools. The capability check reads it (Lookup).
type GoingCatalogue struct {
	ActionsForAPI []GoingAction  `json:"-" dispatch:"private"`
	ByAction      map[string]int `json:"-" dispatch:"private"`
}

// Lookup is the action that name holds, and whether the catalogue holds one at all.
func (c GoingCatalogue) Lookup(name string) (GoingAction, bool) {
	index, held := c.ByAction[name]
	if !held {
		return GoingAction{}, false
	}
	return c.ActionsForAPI[index], true
}
