package bashintercept

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
)

// The hook engine cannot interrupt regexp2's backtracking when the hook deadline expires.
const matchTimeout = time.Second

var (
	defaultRules, defaultRulesErr = compileRules(Default, matchTimeout, true)
	configuredRules               atomic.Pointer[[]compiledRule]
)

func init() {
	if defaultRulesErr != nil {
		panic(defaultRulesErr)
	}
	hooks.RegisterGo("bash-interceptor", hooks.GoFunc(run))
}

// Configure supplies the deployment's rules to the registered hook. Nil restores the default
// list; an empty, non-nil list applies no rules. Neither setting enables the hook in a session.
// If a rule cannot be compiled or its syntax is not supported, the previous list stays active.
func Configure(rules []Rule) error {
	if rules == nil {
		configuredRules.Store(nil)
		return nil
	}
	compiled, err := compileRules(rules, matchTimeout, true)
	if err != nil {
		return err
	}
	configuredRules.Store(&compiled)
	return nil
}

func run(ctx context.Context, ev hooks.Event, raw []byte) (hooks.Output, error) {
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
	message, _, err := check(ctx, args.Command, in.Tools, rules)
	if err != nil {
		return hooks.Output{}, err
	}
	if message != "" {
		// The engine keeps only stderr's tail. Put the full reason in the parsed decision too.
		type denial struct {
			Event    hooks.Event `json:"hookEventName"`
			Decision string      `json:"permissionDecision"`
			Reason   string      `json:"permissionDecisionReason"`
		}
		var stdout bytes.Buffer
		encoder := json.NewEncoder(&stdout)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(struct {
			Specific denial `json:"hookSpecificOutput"`
		}{Specific: denial{Event: hooks.PreToolUse, Decision: "deny", Reason: message}}); err != nil {
			return hooks.Output{}, err
		}
		return hooks.Output{Exit: 2, Stdout: stdout.Bytes(), Stderr: []byte(message)}, nil
	}
	return hooks.Output{}, nil
}
