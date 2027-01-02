package gateway

import (
	"fmt"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// budgetDispatch is the one service whose session/new may carry a budget key: Dispatch's own
// sessions spend from its daily budgets.
const budgetDispatch = "dispatch"

// budgetKey takes session/new's legionacp.KeyBudgetKey into spec, when it carries one. Only the
// service dispatch may set it, itself or relaying for a person (acting_for); only on a root with
// no workspace; only for a key a configured budget covers (Options.Budgets); and only for an
// agent definition whose every model has input and output prices, since a daily budget counts
// spend in USD. definition is the embedded definition, or nil when spec.Agent names one.
func (c *conn) budgetKey(meta acp.Meta, actor event.Actor, spec *sessionlog.SessionSpec, definition *legionacp.AgentDefinition) error {
	if _, ok := meta[legionacp.KeyBudgetKey]; !ok {
		return nil
	}
	var key string
	if err := metaValue(meta, legionacp.KeyBudgetKey, &key); err != nil {
		return err
	}
	if actor != event.Service(budgetDispatch) && actor.Via != budgetDispatch {
		return actorRefusal("", legionacp.ErrForbidden, fmt.Sprintf("%s may not set %s", actor, legionacp.KeyBudgetKey))
	}
	switch {
	case key == "":
		return invalidParams("%s must not be empty", legionacp.KeyBudgetKey)
	case spec.Workspace != nil:
		return invalidParams("%s is for a session with no workspace", legionacp.KeyBudgetKey)
	case c.g.opts.Budgets.Limit(key) <= 0:
		return invalidParams("%s %q names no configured budget", legionacp.KeyBudgetKey, key)
	}
	var body []byte
	if definition != nil {
		body = []byte(definition.Body)
	} else {
		var err error
		if body, _, err = c.g.opts.Agents(spec.Agent); err != nil {
			return invalidParams("agent %q: %v", spec.Agent, err)
		}
	}
	def, err := agentdef.Parse(body)
	if err == nil {
		err = c.g.opts.Deployment.RequirePrices(def)
	}
	if err != nil {
		return invalidParams("%s: %v", legionacp.KeyBudgetKey, err)
	}
	spec.BudgetKey = key
	return nil
}
