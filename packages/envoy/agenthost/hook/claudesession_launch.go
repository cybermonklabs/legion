package hook

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type optionKind int

const (
	optionFlag optionKind = iota + 1
	optionValue
	optionOptional
)

type launchOptions map[string]optionKind

var harmlessOptions = launchOptions{
	"--add-dir":                            optionValue,
	"--agent":                              optionValue,
	"--agents":                             optionValue,
	"--allow-account-switch":               optionFlag,
	"--allow-dangerously-skip-permissions": optionFlag,
	"--allowed-tools":                      optionValue,
	"--allowedTools":                       optionValue,
	"--append-system-prompt":               optionValue,
	"--autocompact":                        optionValue,
	"--ax-screen-reader":                   optionFlag,
	"--bare":                               optionFlag,
	"--betas":                              optionValue,
	"--brief":                              optionFlag,
	"--chrome":                             optionFlag,
	"--dangerously-skip-permissions":       optionFlag,
	"--debug":                              optionOptional,
	"--debug-file":                         optionValue,
	"--disable-slash-commands":             optionFlag,
	"--disallowed-tools":                   optionValue,
	"--disallowedTools":                    optionValue,
	"--effort":                             optionValue,
	"--exclude-dynamic-system-prompt-sections": optionFlag,
	"--fallback-model":                         optionValue,
	"--file":                                   optionValue,
	"--forward-subagent-text":                  optionFlag,
	"--ide":                                    optionFlag,
	"--include-hook-events":                    optionFlag,
	"--include-partial-messages":               optionFlag,
	"--json-schema":                            optionValue,
	"--max-budget-usd":                         optionValue,
	"--mcp-config":                             optionValue,
	"--model":                                  optionValue,
	"--name":                                   optionValue,
	"--no-chrome":                              optionFlag,
	"--no-session-persistence":                 optionFlag,
	"--output-format":                          optionValue,
	"--permission-mode":                        optionValue,
	"--permission-prompts":                     optionValue,
	"--plugin-dir":                             optionValue,
	"--plugin-url":                             optionValue,
	"--print":                                  optionFlag,
	"--prompt-suggestions":                     optionOptional,
	"--remote-control":                         optionOptional,
	"--remote-control-session-name-prefix":     optionValue,
	"--replay-user-messages":                   optionFlag,
	"--restricted":                             optionFlag,
	"--safe-mode":                              optionFlag,
	"--session-id":                             optionValue,
	"--setting-sources":                        optionValue,
	"--settings":                               optionValue,
	"--strict-mcp-config":                      optionFlag,
	"--system-prompt":                          optionValue,
	"--system-prompt-snapshot":                 optionValue,
	"--tmux":                                   optionOptional,
	"--tools":                                  optionValue,
	"--verbose":                                optionFlag,
	"--worktree":                               optionOptional,
	"-d":                                       optionOptional,
	"-n":                                       optionValue,
	"-p":                                       optionFlag,
	"-w":                                       optionOptional,
}

var paneOptions = launchOptions{
	"--append-system-prompt-file": optionValue,
	"--input-format":              optionValue,
	"--thinking-display":          optionValue,
}

const (
	forkOption         = "--fork-session"
	psLineMaxUnits     = 4095
	commandLinePsBound = time.Second
)

var forkOptions = mergedOptions(harmlessOptions, launchOptions{
	forkOption: optionFlag,
	"--resume": optionOptional,
	"-r":       optionOptional,
})

var laterStartOptions = mergedOptions(forkOptions, launchOptions{
	"--continue": optionFlag,
	"-c":         optionFlag,
})

func mergedOptions(base, more launchOptions) launchOptions {
	out := launchOptions{}
	for name, kind := range base {
		out[name] = kind
	}
	for name, kind := range more {
		out[name] = kind
	}
	return out
}

func withPane(options launchOptions, inPane bool) launchOptions {
	if !inPane {
		return options
	}
	return mergedOptions(options, paneOptions)
}

type processArguments struct {
	argv   []string
	line   string
	isArgv bool
}

func (r *Run) commandLine(ctx context.Context, pid int) *processArguments {
	if raw, err := os.ReadFile(filepath.Join(r.ProcRoot, strconv.Itoa(pid), "cmdline")); err == nil {
		return &processArguments{argv: strings.Split(string(raw), "\x00"), isArgv: true}
	}
	out, failure := r.PsNow(ctx, "args", pid, commandLinePsBound)
	if failure != "" {
		return nil
	}
	return &processArguments{line: out}
}

type readOption struct {
	names []string
	value *string
	last  optionKind
}

func (o readOption) named(names ...string) bool {
	for _, name := range o.names {
		for _, wanted := range names {
			if name == wanted {
				return true
			}
		}
	}
	return false
}

func readLaunchOption(word string, options launchOptions) (readOption, bool) {
	if strings.HasPrefix(word, "--") {
		name, value, hasValue := strings.Cut(word, "=")
		last, ok := options[name]
		if !ok || (last == optionFlag && hasValue) {
			return readOption{}, false
		}
		option := readOption{last: last, names: []string{name}}
		if hasValue {
			option.value = &value
		}
		return option, true
	}
	var names []string
	for at := 1; at < len(word); at++ {
		name := "-" + word[at:at+1]
		last, ok := options[name]
		if !ok {
			return readOption{}, false
		}
		names = append(names, name)
		if last != optionFlag {
			option := readOption{last: last, names: names}
			if rest := word[at+1:]; rest != "" {
				option.value = &rest
			}
			return option, true
		}
	}
	if len(names) == 0 {
		return readOption{}, false
	}
	return readOption{last: optionFlag, names: names}, true
}

func readLaunchOptions(argv []string, options launchOptions) ([]readOption, bool) {
	found := []readOption{}
	for at := 1; at < len(argv); at++ {
		word := argv[at]
		if word == "--" {
			break
		}
		if !strings.HasPrefix(word, "-") || word == "-" {
			continue
		}
		option, ok := readLaunchOption(word, options)
		if !ok {
			return nil, false
		}
		takesNext := false
		if option.value == nil && at+1 < len(argv) {
			next := argv[at+1]
			takesNext = option.last == optionValue || (option.last == optionOptional && !strings.HasPrefix(next, "-"))
			if takesNext {
				option.value = &next
			}
		}
		found = append(found, option)
		if takesNext {
			at++
		}
	}
	return found, true
}

func resumedBy(options []readOption) []readOption {
	var out []readOption
	for _, option := range options {
		if option.named("--resume", "-r") {
			out = append(out, option)
		}
	}
	return out
}

func holdsOnly(args *processArguments, options launchOptions) bool {
	if args == nil {
		return false
	}
	if args.isArgv {
		if len(args.argv) == 0 || args.argv[0] == "" {
			return false
		}
		_, ok := readLaunchOptions(args.argv, options)
		return ok
	}
	line := hookkit.TrimJS(args.line)
	if line == "" || hookkit.UTF16Len(line) >= psLineMaxUnits {
		return false
	}
	for _, word := range hookkit.SplitJSSpace(line) {
		if !strings.HasPrefix(word, "-") {
			continue
		}
		if _, ok := readLaunchOption(word, options); !ok {
			return false
		}
	}
	return true
}

func opensNoConversation(args *processArguments, inPane bool) bool {
	return holdsOnly(args, withPane(harmlessOptions, inPane))
}

func resumesFile(args *processArguments, options launchOptions) bool {
	if !args.isArgv {
		for _, word := range hookkit.SplitJSSpace(args.line) {
			if strings.HasSuffix(word, transcriptSuffix) {
				return true
			}
		}
		return false
	}
	read, _ := readLaunchOptions(args.argv, options)
	for _, option := range read {
		if option.named(forkOption) {
			return false
		}
	}
	for _, option := range resumedBy(read) {
		if option.value != nil && strings.HasSuffix(*option.value, transcriptSuffix) {
			return true
		}
	}
	return false
}

func addsOnlyItsOwnWords(args *processArguments, inPane bool) bool {
	options := withPane(laterStartOptions, inPane)
	return args != nil && holdsOnly(args, options) && !resumesFile(args, options)
}

func forkedConversation(args *processArguments) *string {
	if args == nil || !args.isArgv {
		return nil
	}
	options, _ := readLaunchOptions(args.argv, forkOptions)
	forks := false
	for _, option := range options {
		if option.named(forkOption) {
			forks = true
		}
	}
	resumed := resumedBy(options)
	if !forks || len(resumed) != 1 {
		return nil
	}
	return resumed[0].value
}
