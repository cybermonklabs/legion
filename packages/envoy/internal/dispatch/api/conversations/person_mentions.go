package conversations

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type issueMessageResponse struct {
	core.ShapedMessage `dispatch:"private"`
	People             []string `json:"people,omitempty"`
}
