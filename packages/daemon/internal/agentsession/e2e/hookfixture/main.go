// Command hookfixture is a Claude Code-format command hook whose answer its arguments choose, for
// the tests of the hook engine and of hooks in a session. It reads the hook's input on stdin.
//
//	hookfixture [count <file>] [whoami <file>] <mode> [argument]...
//
// The prefixes run first, in this order, each at most once: count appends one line to its file per
// run, and whoami appends "<pid> <ppid> <uid> <hook_event_name>". The modes:
//
//	allow                    exit 0, print nothing
//	deny <reason>            permissionDecision deny with the reason
//	deny-path <prefix>       deny when tool_input.file_path, or a > target in tool_input.command,
//	                         is the prefix or under it (relative to the input's cwd); else allow
//	exit2 <text>             the text on stderr, exit 2
//	crash                    "boom" on stderr, exit 1
//	badjson                  print {"hookSpecificOutput": and exit 0
//	json-exit1               a valid allow, exit 1
//	sleep <seconds>          start sleep as a child in this process group, print "sleeper <pid>"
//	                         on stderr, and wait for it
//	context <text>           hookSpecificOutput.additionalContext
//	stop-block <reason>      decision block with the reason
//	print <exit> <stdout> [<stderr>]
//	                         print both as given and exit with the code
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

type input struct {
	Event     string `json:"hook_event_name"`
	Cwd       string `json:"cwd"`
	ToolInput struct {
		FilePath string `json:"file_path"`
		Command  string `json:"command"`
	} `json:"tool_input"`
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	raw, err := io.ReadAll(os.Stdin)
	if err != nil {
		return fail("read stdin: %v", err)
	}
	var in input
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return fail("the input is no JSON object: %v", err)
		}
	}
	for len(args) >= 2 && (args[0] == "count" || args[0] == "whoami") {
		line := "1"
		if args[0] == "whoami" {
			line = fmt.Sprintf("%d %d %d %s", os.Getpid(), os.Getppid(), os.Getuid(), in.Event)
		}
		if err := appendLine(args[1], line); err != nil {
			return fail("%s: %v", args[0], err)
		}
		args = args[2:]
	}
	if len(args) == 0 {
		return fail("no mode")
	}
	mode, rest := args[0], args[1:]
	arg := func(i int) string {
		if i < len(rest) {
			return rest[i]
		}
		return ""
	}
	switch mode {
	case "allow":
		return 0
	case "deny":
		return printJSON(map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": in.Event, "permissionDecision": "deny", "permissionDecisionReason": arg(0)}})
	case "deny-path":
		if target, ok := under(in, arg(0)); ok {
			return printJSON(map[string]any{"hookSpecificOutput": map[string]any{
				"hookEventName": in.Event, "permissionDecision": "deny",
				"permissionDecisionReason": fmt.Sprintf("%s is under %s, which this hook guards", target, arg(0))}})
		}
		return 0
	case "exit2":
		fmt.Fprint(os.Stderr, arg(0))
		return 2
	case "crash":
		fmt.Fprint(os.Stderr, "boom")
		return 1
	case "badjson":
		fmt.Print(`{"hookSpecificOutput":`)
		return 0
	case "json-exit1":
		printJSON(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": in.Event, "permissionDecision": "allow"}})
		return 1
	case "sleep":
		cmd := exec.Command("sleep", arg(0))
		if err := cmd.Start(); err != nil {
			return fail("start sleep: %v", err)
		}
		fmt.Fprintf(os.Stderr, "sleeper %d\n", cmd.Process.Pid)
		_ = cmd.Wait()
		return 0
	case "context":
		return printJSON(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": in.Event, "additionalContext": arg(0)}})
	case "stop-block":
		return printJSON(map[string]any{"decision": "block", "reason": arg(0)})
	case "print":
		code, err := strconv.Atoi(arg(0))
		if err != nil {
			return fail("print: exit code %q: %v", arg(0), err)
		}
		fmt.Print(arg(1))
		fmt.Fprint(os.Stderr, arg(2))
		return code
	}
	return fail("unknown mode %q", mode)
}

// redirect is a shell output redirection and its target word.
var redirect = regexp.MustCompile(`>>?\s*([^\s;&|<>]+)`)

// under is the first path the call writes that is prefix or below it: tool_input.file_path, or a
// target of > or >> in tool_input.command.
func under(in input, prefix string) (string, bool) {
	prefix = filepath.Clean(prefix)
	targets := []string{in.ToolInput.FilePath}
	for _, m := range redirect.FindAllStringSubmatch(in.ToolInput.Command, -1) {
		targets = append(targets, strings.Trim(m[1], `'"`))
	}
	for _, target := range targets {
		if target == "" {
			continue
		}
		path := target
		if !filepath.IsAbs(path) {
			path = filepath.Join(in.Cwd, path)
		}
		path = filepath.Clean(path)
		if path == prefix || strings.HasPrefix(path, prefix+string(filepath.Separator)) {
			return target, true
		}
	}
	return "", false
}

func printJSON(v any) int {
	out, err := json.Marshal(v)
	if err != nil {
		return fail("encode the answer: %v", err)
	}
	fmt.Println(string(out))
	return 0
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, line); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// fail is an error of the fixture itself, which exits 3: neither the 0 nor the 2 a test asks for.
func fail(format string, a ...any) int {
	fmt.Fprintf(os.Stderr, "hookfixture: "+format+"\n", a...)
	return 3
}
