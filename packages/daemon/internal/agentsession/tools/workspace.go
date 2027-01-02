package tools

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/executor"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/toolargs"
)

type bashArgs struct {
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

func (a bashArgs) Missing() string { return when(a.Command == "", "command") }

func checkBash(args json.RawMessage) (bashArgs, error) {
	a, err := toolargs.Decode[bashArgs](args)
	if err == nil && (a.Timeout < 0 || a.Timeout > 3600) {
		err = fmt.Errorf("timeout %d is outside 1 to 3600 seconds", a.Timeout)
	}
	return a, err
}

func firstOf(names ...string) string {
	for _, name := range names {
		if name != "" {
			return name
		}
	}
	return ""
}

func when(missing bool, name string) string {
	if missing {
		return name
	}
	return ""
}

// Resolver starts bash with `bash -c`; the file tools take the call's arguments on stdin
// inside legion-toolwrap's held child.
func (r *Registry) Resolver() executor.Resolver {
	return func(name string, args json.RawMessage) (executor.Program, error) {
		t, ok := r.Lookup(name)
		if !ok || t.Placement != event.PlacementExecutor {
			return executor.Program{}, fmt.Errorf("no workspace tool %q", name)
		}
		if name == Bash {
			a, err := checkBash(args)
			if err != nil {
				return executor.Program{}, fmt.Errorf("%s: %w", name, err)
			}
			return executor.Program{Argv: []string{"bash", "-c", a.Command}}, nil
		}
		if _, err := check(t, args); err != nil {
			return executor.Program{}, fmt.Errorf("%s: %w", name, err)
		}
		return executor.Program{File: name, Stdin: args}, nil
	}
}

// ExecutorRun is the executor command that runs a planned workspace call under the driver's lease
// epoch, with the session's directory and environment.
func ExecutorRun(session uuid.UUID, epoch int64, p event.ToolPlanned, dir string, env map[string]string) executor.Run {
	return executor.Run{Session: session, Call: p.CallID, Epoch: epoch, Name: p.Name, Args: p.Args,
		Dir: dir, Deadline: time.Duration(p.DeadlineMS) * time.Millisecond, Env: env}
}
