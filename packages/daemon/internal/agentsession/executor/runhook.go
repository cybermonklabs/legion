package executor

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// RunHook is a deployment hook, not a tool. It takes the executor's identity, never the tool user's.
type RunHook struct {
	Session uuid.UUID  `json:"session"`
	Epoch   int64      `json:"epoch"`
	Workdir string     `json:"workdir"`
	Hook    hooks.Spec `json:"hook"`
	Input   []byte     `json:"input"`
	Env     hooks.Env  `json:"env"`
}

type HookCommander interface {
	RunHook(context.Context, RunHook) (hooks.Output, error)
}

func (e *Executor) RunHook(ctx context.Context, cmd RunHook) (hooks.Output, error) {
	if err := e.checkWorkdir(cmd.Workdir); err != nil {
		return hooks.Output{}, err
	}
	s := e.session(cmd.Session)
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return hooks.Output{}, err
	}
	if err := e.checkIdentity(); err != nil {
		return hooks.Output{}, err
	}
	if err := e.observe(s, cmd.Session, cmd.Epoch); err != nil {
		return hooks.Output{}, err
	}
	if cmd.Hook.Type != hooks.TypeCommand {
		return hooks.Output{}, fmt.Errorf("executor: hook %s is not a command hook", cmd.Hook.ID)
	}
	cmd.Env.ProjectDir = e.cfg.Workdir
	return hooks.Run(ctx, cmd.Hook, cmd.Input, cmd.Env, e.cfg.Workdir, nil), nil
}

func (c *Client) RunHook(ctx context.Context, cmd RunHook) (hooks.Output, error) {
	deadline := cmd.Hook.Timeout
	if deadline <= 0 || deadline > hooks.MaxTimeout {
		deadline = hooks.MaxTimeout
	}
	// The executor enforces the hook deadline. Leave room for group cleanup and the HTTP reply.
	ctx, cancel := context.WithTimeout(ctx, deadline+procgroup.StopGrace+procgroup.WaitDelay+time.Second)
	defer cancel()
	var out hooks.Output
	err := c.call(ctx, "/run-hook", cmd, &out)
	return out, err
}

func (c *keptClient) RunHook(ctx context.Context, cmd RunHook) (hooks.Output, error) {
	out, err := c.client.RunHook(ctx, cmd)
	return out, c.invalidate(err)
}

func registerHookRoute(mux *http.ServeMux, c Commander) {
	if runner, ok := c.(HookCommander); ok {
		mux.HandleFunc("POST /run-hook", serve(func(ctx context.Context, cmd RunHook) (any, error) {
			return runner.RunHook(ctx, cmd)
		}))
	}
}
