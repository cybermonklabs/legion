package launcher

import (
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// agentPrograms are the programs that this launcher runs itself, over the Agent Client Protocol. The
// daemon reads them in the hello and orders only one of them.
var agentPrograms = []string{shimwire.AgentProgramClaudeCode}
