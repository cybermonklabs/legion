package core

import (
	"encoding/json"

	"github.com/cybermonklabs/legion/dispatch/internal/goingtools"
	"github.com/cybermonklabs/legion/dispatch/internal/toolspec"
)

const (
	GoingWriteNoToolYet = "no dispatch tool performs it yet"

	GoingWriteLeftOutToolCall = "the write of a tool goingToolsLeftOut names"
)

// GoingRoute is one row of the server's table an action writes.
type GoingRoute struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`

	Path         map[string]string            `json:"-" dispatch:"private"`
	WhenArgument string                       `json:"-" dispatch:"private"`
	WhenValue    goingtools.Guard             `json:"-" dispatch:"private"`
	State        goingtools.State             `json:"-" dispatch:"private"`
	Members      map[string]goingtools.Member `json:"-" dispatch:"private"`
}

// GoingAction is one action an agent may propose: a dispatch tool that writes, with the
// description and the arguments the tool spec itself states.
type GoingAction struct {
	Action      string               `json:"action"`
	Description string               `json:"description"`
	Routes      []GoingRoute         `json:"routes"`
	Relations   []string             `json:"relations,omitempty"`
	Request     []toolspec.ToolField `json:"request"`
	Example     json.RawMessage      `json:"example"`
}

// GoingCatalogue is every action an agent may propose, read whole, at its /api/v2 rows.
type GoingCatalogue struct {
	ActionsForAPI []GoingAction   `json:"-" dispatch:"private"`
	ByAction      map[string]int  `json:"-" dispatch:"private"`
	ActionsV2     []GoingActionV2 `json:"-" dispatch:"private"`
}

// Actions is the catalogue in the order the tool specs state the tools.
func (c GoingCatalogue) Actions() []GoingAction {
	return c.ActionsForAPI
}

// Lookup is the action that name holds, and whether the catalogue holds one at all.
func (c GoingCatalogue) Lookup(name string) (GoingAction, bool) {
	index, held := c.ByAction[name]
	if !held {
		return GoingAction{}, false
	}
	return c.ActionsForAPI[index], true
}

type GoingActionV2 struct {
	Action      string               `json:"action"`
	Description string               `json:"description"`
	Routes      []GoingRouteV2       `json:"routes"`
	Relations   []string             `json:"relations,omitempty"`
	Request     []toolspec.ToolField `json:"request"`
	Example     json.RawMessage      `json:"example"`
}

type GoingRouteV2 struct {
	Method  string                     `json:"method"`
	Pattern string                     `json:"pattern"`
	Body    map[string]json.RawMessage `json:"body,omitempty"`
}
