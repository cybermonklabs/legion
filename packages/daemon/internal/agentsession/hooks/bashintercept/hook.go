package bashintercept

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
)

var (
	defaultRules    = compileRules(Default)
	configuredRules atomic.Pointer[[]compiledRule]
)

func init() {
	hooks.RegisterGo("bash-interceptor", hooks.GoFunc(run))
}

// Configure supplies the deployment's rules to the registered hook. Nil restores the default
// list; an empty, non-nil list applies no rules. Neither setting enables the hook in a session.
func Configure(rules []Rule) {
	if rules == nil {
		configuredRules.Store(nil)
		return
	}
	compiled := compileRules(rules)
	configuredRules.Store(&compiled)
}

func run(_ context.Context, ev hooks.Event, raw []byte) (hooks.Output, error) {
	if ev != hooks.PreToolUse {
		return hooks.Output{}, nil
	}
	var in struct {
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
		Tools     []string        `json:"legion_tools"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return hooks.Output{}, fmt.Errorf("decode bash-interceptor hook input: %w", err)
	}
	if in.ToolName != "Bash" {
		return hooks.Output{}, nil
	}
	var args struct{ Command string }
	if err := json.Unmarshal(in.ToolInput, &args); err != nil {
		return hooks.Output{}, fmt.Errorf("decode Bash tool input: %w", err)
	}
	rules := defaultRules
	if configured := configuredRules.Load(); configured != nil {
		rules = *configured
	}
	if block, message, _ := check(args.Command, in.Tools, rules); block {
		return hooks.Output{Exit: 2, Stderr: []byte(message)}, nil
	}
	return hooks.Output{}, nil
}
