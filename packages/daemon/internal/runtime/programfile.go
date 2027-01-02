package runtime

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// ProgramFile is what a file of the deployment says of an agent program that is none of Backends: the command that
// starts it, and what the launcher gives it.
type ProgramFile struct {
	Command []string
	Launch  shimwire.LauncherProgramFile
}

// BackendOf gives what Legion knows of backend. A name that is none of Backends is a program with a file, which only
// the launcher of a pod starts.
func BackendOf(backend Backend) BackendInfo {
	if info, own := Backends[Of(backend)]; own {
		return info
	}
	return BackendInfo{
		Name: string(backend), Roles: []claim.Role{}, Why: "only the launcher of a pod starts a program with a file",
		Runtimes: []string{"kubernetes"}, AgentProgram: shimwire.AgentProgramFromFile,
	}
}

// RoleDirectories are the variables that name a directory in the environment of every role of a pod. A file of
// agent_programs can use them.
var RoleDirectories = []string{"HOME", "XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"}
