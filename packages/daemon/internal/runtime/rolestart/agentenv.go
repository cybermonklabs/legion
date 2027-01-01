package rolestart

import (
	"strconv"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

// AgentEnvironment returns, as NAME=value, the variables that tell a role's agent what it serves,
// as a pod's launch sets them, in two parts. kind holds those of the role's kind: for the
// controller LEGION_CONTROLLER=1, and for an issue's role LEGION_TREE, LEGION_ISSUE and, when the
// spec names a trailer, LEGION_ISSUE_TRAILER. role holds those of every role: LEGION_ROLE,
// LEGION_GENERATION and LEGION_PROJECT.
func AgentEnvironment(spec runtime.SpawnSpec) (kind, role []string) {
	if spec.Role == claim.RoleController {
		kind = []string{"LEGION_CONTROLLER=1"}
	} else {
		kind = []string{"LEGION_TREE=" + spec.Tree, "LEGION_ISSUE=" + spec.Issue}
		if spec.IssueTrailer != "" {
			kind = append(kind, "LEGION_ISSUE_TRAILER="+spec.IssueTrailer)
		}
	}
	role = []string{
		"LEGION_ROLE=" + string(spec.Role),
		"LEGION_GENERATION=" + strconv.FormatUint(spec.Generation, 10),
		"LEGION_PROJECT=" + spec.Project,
	}
	return kind, role
}
