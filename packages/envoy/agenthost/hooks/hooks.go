// Package hooks runs host hook events without a running agent-host server.
package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/clikit"
)

const hookBudget = 700 * time.Millisecond

// Run consumes one hook event and writes its result. It receives the positional arguments after Cobra parses the host flag.
func Run(ctx context.Context, args []string, host agentsession.Harness, lookup agentsession.Lookup, in io.Reader, out, errOut io.Writer, _ func(context.Context, string, string, string) (string, error)) error {
	started := time.Now()
	if len(args) == 0 || (host != agentsession.ClaudeCode && host != agentsession.Codex) {
		return clikit.Usage("A hook needs a name and --host claude or --host codex.")
	}
	name := args[0]
	mode := ""
	if len(args) > 1 {
		mode = args[1]
	}
	defer func() {
		_, _ = fmt.Fprintf(errOut, "agent-host hook host=%s name=%q mode=%q elapsed_ms=%.3f\n", host, name, mode, float64(time.Since(started))/float64(time.Millisecond))
	}()
	h := hook{host: host, lookup: lookup, in: in, out: out, errOut: errOut}
	if name == "session-hook" && mode == "answers-refresh" {
		if len(args) != 4 || !validSession(args[2]) || args[3] == "" {
			return clikit.Usage("answers-refresh needs a session ID and a working directory.")
		}
		return h.refreshAnswers(ctx, args[2], args[3])
	}
	ctx, cancel := context.WithDeadline(ctx, started.Add(hookBudget))
	defer cancel()
	var run func(context.Context) error
	soft := true
	switch {
	case name == "session-hook" && len(args) == 2:
		switch mode {
		case "open-asks":
			if host == agentsession.ClaudeCode {
				run, soft = h.claudeOpenAsks, false
			}
		case "dispatch-first":
			run, soft = h.dispatchFirst, false
		case "answers":
			run = h.answers
		case "no-native-ask":
			run, soft = h.noNativeAsk, false
		case "stop-open-asks":
			run = h.stopOpenAsks
		}
	case host == agentsession.ClaudeCode && len(args) == 1:
		switch name {
		case "session-title-hook":
			run = h.sessionTitle
		case "prompt-notice-hook":
			run = h.promptNotice
		}
	case host == agentsession.Codex:
		switch {
		case name == "codex-hook" && len(args) == 2 && mode == "session-start":
			run = h.codexSessionStart
		case name == "codex-hook" && len(args) == 2 && mode == "session-end":
			run = h.codexSessionEnd
		case name == "codex-prompt-hook" && len(args) == 1:
			run = h.codexPrompt
		case name == "codex-tool-hook" && len(args) == 1:
			run = h.codexTool
		}
	}
	if run == nil {
		return clikit.Usage(fmt.Sprintf("Unknown %s hook arguments %q.", host, args))
	}
	err := run(ctx)
	var completion *inboxCompletionError
	if err != nil && soft && !errors.As(err, &completion) {
		h.warn("%s: %v", strings.Join(args, " "), err)
		return nil
	}
	return err
}

type hook struct {
	host        agentsession.Harness
	lookup      agentsession.Lookup
	in          io.Reader
	out, errOut io.Writer
}

func (h hook) env(key string) string {
	if h.lookup == nil {
		return ""
	}
	value, _ := h.lookup(key)
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return value
}

func (h hook) resolvedSession(id string) string {
	if h.host == agentsession.Codex {
		return first(strings.TrimSpace(h.env(agentsession.PodCodexVar)), id)
	}
	return id
}

func (h hook) directory(cwd string) string {
	actual, _ := os.Getwd()
	return first(h.env("CLAUDE_PROJECT_DIR"), cwd, actual)
}

func (h hook) pluginData() string {
	if h.host == agentsession.Codex {
		return first(h.env("PLUGIN_DATA"), h.env("CLAUDE_PLUGIN_DATA"))
	}
	return h.env("CLAUDE_PLUGIN_DATA")
}

func first(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func (h hook) warn(format string, args ...any) {
	_, _ = fmt.Fprintf(h.errOut, "envoy: "+format+"\n", args...)
}

func decodeInput[T any](r io.Reader) (T, error) {
	var input *T
	reader := json.NewDecoder(r)
	if err := reader.Decode(&input); err != nil {
		return *new(T), fmt.Errorf("invalid hook input: %w", err)
	}
	if input == nil {
		return *new(T), errors.New("invalid hook input: expected a JSON object")
	}
	if err := reader.Decode(new(json.RawMessage)); err != io.EOF {
		return *new(T), errors.New("invalid hook input: expected one JSON object")
	}
	return *input, nil
}

type event struct {
	Session string `json:"session_id"`
	Cwd     string `json:"cwd"`
	Name    string `json:"hook_event_name"`
}

func requireSession(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("invalid hook input: session_id must be a non-empty string")
	}
	return nil
}

type scopedContext struct {
	Event   string `json:"hookEventName"`
	Context string `json:"additionalContext"`
}

func (h hook) context(event, text string) error {
	return writeJSON(h.out, struct {
		Output scopedContext `json:"hookSpecificOutput"`
	}{scopedContext{Event: event, Context: text}})
}

func (h hook) codexContext(event, text string) error {
	return writeJSON(h.out, struct {
		Output struct {
			Context string `json:"additionalContext"`
			Event   string `json:"hookEventName"`
		} `json:"hookSpecificOutput"`
	}{Output: struct {
		Context string `json:"additionalContext"`
		Event   string `json:"hookEventName"`
	}{text, event}})
}

func jsonBytes(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'}), nil
}

func writeJSON(w io.Writer, value any) error {
	data, err := jsonBytes(value)
	if err != nil {
		return err
	}
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
