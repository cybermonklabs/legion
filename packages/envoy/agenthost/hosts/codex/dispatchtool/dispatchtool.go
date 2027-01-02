// Package dispatchtool is Codex's MCP tool dispatch: it runs the Go dispatch binary that ships
// beside agent-host as the calling Codex thread, outside Codex's sandbox.
//
// One Runner serves one Codex thread. A call runs nothing unless its arguments are valid, the
// allow-list admits the command, and Codex names that thread in _meta.threadId. The binary runs by
// its absolute path and is never looked up on PATH; the child's PATH keeps only the absolute
// entries of agent-host's PATH, as the TypeScript tool's did, so that a command the dispatch
// binary runs itself, such as an envoy.json "!" token command, still resolves. The child's
// environment carries no inherited session identifier, only CODEX_THREAD_ID of the thread, with
// CODEX_HOME, DISPATCH_HOST=codex and ENVOY_CONFIG_FILE, and the child runs in the thread's latest
// turn directory.
package dispatchtool

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsession"
)

// DefaultTimeout bounds one run of the dispatch binary when Runner.Timeout is zero: twice
// Dispatch's tool deadline of 60 s, the ask comparison wait of 15.5 s, the keyed write's run
// window of 11 min and its silence bound of 20 s, as the TypeScript tool bounds it.
const DefaultTimeout = 2*60*time.Second + 15500*time.Millisecond + 11*time.Minute + 20*time.Second

const (
	pipeGrace = 5 * time.Second

	invalidArgumentsText = "dispatch: the tool takes args (a list of strings) and an optional stdin"
	noThreadText         = "dispatch: this call names no Codex thread in _meta.threadId, so the dispatch tool ran nothing: it acts only as the thread Codex names there, never as a session a record or an argument names"
	cancelledText        = "dispatch: the call was cancelled before its command ran"
)

// Runner runs the dispatch tool for one Codex thread.
//
// Thread is the thread this server serves. Binary is the absolute path of the dispatch binary
// beside agent-host. Environ is agent-host's own environment as KEY=VALUE entries. ConfigFile is
// ENVOY_CONFIG_FILE for the child; empty leaves Environ's. Home is the thread's CODEX_HOME; empty
// means Environ's CODEX_HOME, else $HOME/.codex. Transcript is the thread's rollout and Cwd its
// recorded working directory, each empty when unknown. Timeout bounds one run; zero means
// DefaultTimeout.
type Runner struct {
	Thread     string
	Binary     string
	Environ    []string
	ConfigFile string
	Home       string
	Transcript string
	Cwd        string
	Timeout    time.Duration
}

// Tool is the definition of the dispatch tool that Codex lists.
func Tool() *mcp.Tool {
	return &mcp.Tool{
		Name: "dispatch",
		Description: "Run allowed Dispatch commands as this session, outside Codex's sandbox. Read the command output and exit code. " +
			"Use `args: [\"--help\"]` to list CLI commands, including some this tool refuses. " +
			"Use `dispatch proxy serve` and `dispatch auth login` only in a terminal outside this tool. " +
			"This tool refuses commands that start a process you name, change shared sign-in, write to a host path you name or print a credential. " +
			"`dispatch api` accepts only GET here. Omit `--method` and `--method-file`. " +
			"`dispatch result record` records this session's issue check, not a project job. Omit `--project` and `--project-file`. " +
			"Dispatch exits 0 on success, 1 on refusal or failure, 2 for invalid usage, session or configuration, 3 when `dispatch artifact check` has findings, and 75 when a write may have landed but its outcome is unknown. " +
			"The wrapper also reports 2 if it rejects the call, cannot start Dispatch, or the process stops by signal. " +
			"Read the diagnostic. If it says `stopped by`, check whether any write took effect before retrying. " +
			"Retry a read that returns `ANSWER_NOT_KEPT`. " +
			"If `dispatch issue update` with `--needs` or `--remove-needs` exits 1, check the issue before retrying. The write may have succeeded.",
		InputSchema: map[string]any{
			"properties": map[string]any{
				"args": map[string]any{
					"description": "Pass each argument after `dispatch` as one item. For example, use `[\"search\", \"--query\", \"merge queue\"]`.",
					"items":       map[string]any{"type": "string"},
					"type":        "array",
				},
				"stdin": map[string]any{
					"description": "Pass text on standard input when a flag reads `-`, for example `--body-file -`.",
					"type":        "string",
				},
			},
			"required": []string{"args"},
			"type":     "object",
		},
	}
}

// Handle runs one call of the dispatch tool. A call it refuses runs nothing and returns an error
// result whose text ends with "[exit 2]". A call it runs returns the child's combined stdout and
// stderr and then "[exit N]" on a line of its own.
func (r Runner) Handle(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var meta mcp.Meta
	var raw json.RawMessage
	if req != nil && req.Params != nil {
		meta, raw = req.Params.Meta, req.Params.Arguments
	}
	args, stdin, ok := parseArguments(raw)
	if !ok {
		return refused(invalidArgumentsText), nil
	}
	if text := refusal(args); text != "" {
		return refused(text), nil
	}
	thread, ok := callingThread(meta)
	if !ok {
		return refused(noThreadText), nil
	}
	if own, valid := agentsession.SessionID(r.Thread); !valid || own != thread {
		return refused(fmt.Sprintf("dispatch: this call names the Codex thread %s in _meta.threadId, but this dispatch tool serves the thread %s, so it ran nothing", thread, r.Thread)), nil
	}
	if !filepath.IsAbs(r.Binary) {
		return refused(fmt.Sprintf("dispatch: agent-host has no absolute path of the dispatch binary beside it (it has %q), so the dispatch tool ran nothing", r.Binary)), nil
	}
	if ctx.Err() != nil {
		return refused(cancelledText), nil
	}
	code, output := r.run(ctx, thread, args, stdin)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: withExit(output, code)}}}, nil
}

func refused(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: withExit(text, 2)}}, IsError: true}
}

func withExit(output string, code int) string {
	if output != "" && !strings.HasSuffix(output, "\n") {
		output += "\n"
	}
	return fmt.Sprintf("%s[exit %d]", output, code)
}

func parseArguments(raw json.RawMessage) ([]string, string, bool) {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, "", false
	}
	var items []any
	if json.Unmarshal(fields["args"], &items) != nil || items == nil {
		return nil, "", false
	}
	args := make([]string, 0, len(items))
	for _, item := range items {
		word, ok := item.(string)
		if !ok {
			return nil, "", false
		}
		args = append(args, word)
	}
	rawStdin, present := fields["stdin"]
	if !present {
		return args, "", true
	}
	var stdin any
	if json.Unmarshal(rawStdin, &stdin) != nil {
		return nil, "", false
	}
	text, ok := stdin.(string)
	return args, text, ok
}

func callingThread(meta mcp.Meta) (string, bool) {
	id, ok := meta["threadId"].(string)
	if !ok {
		return "", false
	}
	return agentsession.SessionID(id)
}

func timeoutOf(r Runner) time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return DefaultTimeout
}

func (r Runner) run(ctx context.Context, thread string, args []string, stdin string) (int, string) {
	ctx, cancel := context.WithTimeout(ctx, timeoutOf(r))
	defer cancel()
	child := exec.CommandContext(ctx, r.Binary, args...)
	child.Dir = r.workingDirectory()
	child.Env = r.childEnviron(thread)
	child.Stdin = strings.NewReader(stdin)
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	child.WaitDelay = pipeGrace
	err := child.Run()
	text := strings.ToValidUTF8(output.String(), "\uFFFD")
	if child.ProcessState == nil {
		return 2, fmt.Sprintf("dispatch: could not run %s: %v\n", r.Binary, err)
	}
	if status, ok := child.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		return 2, text + "dispatch: stopped by " + signalName(status.Signal()) + "\n"
	}
	return child.ProcessState.ExitCode(), text
}

func (r Runner) workingDirectory() string {
	if cwd := latestTurnCwd(r.Transcript); cwd != "" {
		return cwd
	}
	if r.Cwd != "" {
		return r.Cwd
	}
	return homeDir(parseEnviron(r.Environ))
}

var signalNames = map[syscall.Signal]string{
	syscall.SIGABRT: "SIGABRT",
	syscall.SIGALRM: "SIGALRM",
	syscall.SIGBUS:  "SIGBUS",
	syscall.SIGFPE:  "SIGFPE",
	syscall.SIGHUP:  "SIGHUP",
	syscall.SIGILL:  "SIGILL",
	syscall.SIGINT:  "SIGINT",
	syscall.SIGKILL: "SIGKILL",
	syscall.SIGPIPE: "SIGPIPE",
	syscall.SIGQUIT: "SIGQUIT",
	syscall.SIGSEGV: "SIGSEGV",
	syscall.SIGTERM: "SIGTERM",
	syscall.SIGTRAP: "SIGTRAP",
}

func signalName(signal syscall.Signal) string {
	if name, ok := signalNames[signal]; ok {
		return name
	}
	return fmt.Sprintf("signal %d", int(signal))
}
