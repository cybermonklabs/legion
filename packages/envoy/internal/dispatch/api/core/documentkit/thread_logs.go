package documentkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// ThreadLogRefusals are what a log of an issue's threads refuses, and more.
func ThreadLogRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return core.ListRefusals(append([]apicode.Refusal{
		core.PositionRefusal, IssueMissingRefusal, {Condition: apicode.ThreadAuthorEmpty, Code: apicode.InvalidQuery},
	}, more...)...)
}
