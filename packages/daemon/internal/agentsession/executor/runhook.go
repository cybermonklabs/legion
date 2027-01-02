package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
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
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
		defer e.cfg.Activity(-1)
	}
	s := e.session(cmd.Session)
	defer s.unlock()
	if err := ctx.Err(); err != nil {
		return hooks.Output{}, err
	}
	if err := e.checkIdentity(); err != nil {
		return hooks.Output{}, err
	}
	if err := e.checkWorkdir(ctx, cmd.Session, cmd.Workdir); err != nil {
		return hooks.Output{}, err
	}
	if err := e.observe(s, cmd.Session, cmd.Epoch); err != nil {
		return hooks.Output{}, err
	}
	if cmd.Hook.Type != hooks.TypeCommand {
		return hooks.Output{}, fmt.Errorf("executor: hook %s is not a command hook", cmd.Hook.ID)
	}
	cmd.Env.ProjectDir = cmd.Workdir
	if cmd.Hook.ToolProcesses {
		timeout := cmd.Hook.Timeout
		if timeout <= 0 || timeout > hooks.MaxTimeout {
			timeout = hooks.MaxTimeout
		}
		scope, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		input, err := e.withHeldScripts(scope, cmd.Input)
		if err != nil {
			return hooks.Output{}, fmt.Errorf("inspect tool scripts: %w", err)
		}
		output := hooks.Run(scope, cmd.Hook, input, cmd.Env, cmd.Workdir, nil)
		output.InputSHA256 = fmt.Sprintf("%x", sha256.Sum256(input))
		return output, nil
	}
	return hooks.Run(ctx, cmd.Hook, cmd.Input, cmd.Env, cmd.Workdir, nil), nil
}

func (e *Executor) withHeldScripts(ctx context.Context, input []byte) ([]byte, error) {
	scripts := json.RawMessage("[]")
	if user := e.cfg.User; user != nil {
		identity, err := json.Marshal(user)
		if err != nil {
			return nil, err
		}
		cmd := exec.CommandContext(ctx, e.cfg.Toolwrap, toolwrap.ModeInspectScripts)
		cmd.Env = []string{}
		cmd.Stdin = bytes.NewReader(identity)
		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		cmd.WaitDelay = procgroup.WaitDelay
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%w: %s", err, stderr.Bytes())
		}
		scripts = bytes.TrimSpace(raw)
		if !bytes.HasPrefix(scripts, []byte("[")) || !json.Valid(scripts) {
			return nil, fmt.Errorf("script probe did not return a JSON array")
		}
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(input, &object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, fmt.Errorf("hook input is not a JSON object")
	}
	object["legion_tool_scripts"] = scripts
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(object); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func (c *Client) RunHook(ctx context.Context, cmd RunHook) (hooks.Output, error) {
	deadline := cmd.Hook.Timeout
	if deadline <= 0 || deadline > hooks.MaxTimeout {
		deadline = hooks.MaxTimeout
	}
	// A hook returns only after its subprocess exits. The ordinary executor RPC timeout
	// must not hide the hook's own timeout result. Keep the caller's cancellation and the
	// bounded time for group cleanup and the reply without changing the shared HTTP client.
	budget := deadline + procgroup.StopGrace + procgroup.WaitDelay + time.Second
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if c.http.Timeout > 0 && c.http.Timeout < budget {
		hc := *c.http
		hc.Timeout = 0
		requestClient := *c
		requestClient.http = &hc
		c = &requestClient
	}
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
