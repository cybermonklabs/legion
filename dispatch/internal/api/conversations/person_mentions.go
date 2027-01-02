package conversations

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

type issueMessageResponse struct {
	core.ShapedMessage `dispatch:"private"`
	People             []string `json:"people,omitempty"`
}
