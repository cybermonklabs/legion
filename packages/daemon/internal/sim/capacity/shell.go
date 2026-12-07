package capacity

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The shell reader of a workflow's `run:` text and the scripts it runs: it parses Bash into its
// commands and reads their words, and never executes anything. The script and cancellation
// inventories read the repository's scripts through it, and a candidate trace's content proof reads
// the scripts each step invokes (InvokedScripts).

var workflowShellExpression = regexp.MustCompile(`(?s)\$\{\{.*?\}\}`)

type shellCommand struct {
	Args     []*syntax.Word
	Source   string
	Function string
	Line     int
}

// Parse, never execute. Walk visits CallExpr nodes in actual command position,
// including substitutions in assignments, double quotes and unquoted heredocs.
// Single-quoted data and quoted heredoc bodies contain no command nodes.
func walkShellCommands(text, name string, workflow bool, visit func(shellCommand)) error {
	input := text
	if workflow {
		// Actions substitutes these before Bash parses a run step. Mask their
		// bytes without changing offsets/lines; original words remain available
		// to diagnose dynamic script names rather than resolving them as literals.
		input = workflowShellExpression.ReplaceAllStringFunc(input, func(expression string) string {
			masked := []byte(expression)
			for i, b := range masked {
				if b != '\n' && b != '\r' {
					masked[i] = '_'
				}
			}
			return string(masked)
		})
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(input), name)
	if err != nil {
		return err
	}
	var walk func(syntax.Node, string)
	walk = func(root syntax.Node, function string) {
		syntax.Walk(root, func(node syntax.Node) bool {
			switch node := node.(type) {
			case *syntax.FuncDecl:
				walk(node.Body, node.Name.Value)
				return false
			case *syntax.CallExpr:
				if len(node.Args) > 0 {
					visit(shellCommand{Args: node.Args, Source: text, Function: function, Line: int(node.Args[0].Pos().Line())})
				}
			}
			return true
		})
	}
	walk(file, "top-level")
	return nil
}

// These commands forward an executable operand. Do not search arbitrary
// arguments for command-looking words: printf 'source x.sh' is not sourcing.
func executableShellArgs(command shellCommand) []*syntax.Word {
	args := command.Args
	for len(args) > 0 {
		name, literal := literalShellWord(args[0], command.Source)
		if !literal {
			return args
		}
		name = path.Base(name)
		options, forwards := shellForwarders[name]
		if !forwards {
			return args
		}
		outer := args
		args = args[1:]
		for len(args) > 0 {
			option := shellWordText(args[0], command.Source)
			if !strings.HasPrefix(option, "-") {
				break
			}
			args = args[1:]
			if option == "--" {
				break
			}
			key, _, inlineValue := strings.Cut(option, "=")
			operands, known := options[key]
			// Query modes such as command -v and env --help do not execute
			// their apparent operands. Only known forwarding options unwrap.
			if !known {
				return outer
			}
			if inlineValue {
				operands = 0
			}
			if len(args) < operands {
				return outer
			}
			args = args[operands:]
		}
		if name == "env" {
			for len(args) > 0 && strings.Contains(shellWordText(args[0], command.Source), "=") {
				args = args[1:]
			}
		}
		if name == "timeout" && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

var shellForwarders = map[string]map[string]int{
	"command":       {"-p": 0},
	"builtin":       {},
	"exec":          {"-c": 0, "-l": 0, "-a": 1},
	"nohup":         {},
	"env":           {"-i": 0, "--ignore-environment": 0, "-u": 1, "--unset": 1, "-C": 1, "--chdir": 1},
	"timeout":       {"--foreground": 0, "--preserve-status": 0, "--verbose": 0, "-k": 1, "--kill-after": 1, "-s": 1, "--signal": 1},
	"gh_read":       {"--stderr": 1},
	"gh_wait_reset": {"--stderr": 1},
}

// Literal performs quote/escape removal only after the AST proves the word has
// no runtime expansion. No environment, filesystem globber or command callback
// is supplied, so this never executes a substitution or consults CI credentials.
func literalShellWord(word *syntax.Word, source string) (string, bool) {
	if strings.Contains(shellNodeText(word, source), "${{") || strings.HasPrefix(word.Lit(), "~") {
		return "", false
	}
	literal := true
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node.(type) {
		case nil, *syntax.Word, *syntax.Lit, *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		default:
			literal = false
			return false
		}
	})
	if !literal {
		return "", false
	}
	fields, err := expand.Fields(&expand.Config{}, word)
	if err != nil || len(fields) != 1 {
		return "", false
	}
	return fields[0], true
}

func shellNodeText(node syntax.Node, source string) string {
	return source[node.Pos().Offset():node.End().Offset()]
}

// Preserve unresolved expansions for source-path diagnostics while removing
// quote nodes through the AST, not by reparsing strings as shell syntax.
func shellWordText(word *syntax.Word, source string) string {
	if value, literal := literalShellWord(word, source); literal {
		return value
	}
	var text strings.Builder
	var parts func([]syntax.WordPart)
	parts = func(words []syntax.WordPart) {
		for _, part := range words {
			switch part := part.(type) {
			case *syntax.DblQuoted:
				parts(part.Parts)
			case *syntax.SglQuoted:
				text.WriteString(part.Value)
			default:
				text.WriteString(shellNodeText(part, source))
			}
		}
	}
	parts(word.Parts)
	return text.String()
}

// scriptInterpreters are the programs whose first operand is a script they run.
var scriptInterpreters = []string{"bash", "sh", "source", ".", "python", "python3", "node", "bun", "ruby", "perl"}

// workspaceRoots are the prefixes that name the repository's own root in a step: GitHub's workspace,
// where the job checked the repository out.
var workspaceRoots = []string{"$GITHUB_WORKSPACE/", "${GITHUB_WORKSPACE}/"}

// InvokedScripts is each repository file a `run:` text invokes as a script, by its path from the
// repository's root, in order and each once: the operand an interpreter (bash, sh, python and the
// like) runs, and a command named by a path. A path under actionPath ("" for a job's own step) is
// read as the composite action's own directory, $GITHUB_ACTION_PATH. An absolute path is the
// runner's own program, and a plain command name no file of the repository. Each invocation whose
// program or script is not a literal the text fixes (an expansion, an Actions expression) is named
// among the unresolved, never skipped.
func InvokedScripts(run, name, actionPath string) ([]string, []string, error) {
	var scripts, unresolved []string
	err := walkShellCommands(run, name, true, func(command shellCommand) {
		args := executableShellArgs(command)
		if len(args) == 0 {
			return
		}
		word := args[0]
		program, literal := literalShellWord(word, command.Source)
		switch {
		case literal && slices.Contains(scriptInterpreters, path.Base(program)):
			args = args[1:]
			for len(args) > 0 && strings.HasPrefix(shellWordText(args[0], command.Source), "-") {
				option := shellWordText(args[0], command.Source)
				if option == "-c" || option == "-m" || option == "-e" {
					return // its operand is code or a module, not a file
				}
				args = args[1:]
				if option == "-o" && len(args) > 0 {
					args = args[1:]
				}
			}
			if len(args) == 0 {
				return
			}
			word = args[0]
		case literal && !strings.Contains(program, "/"):
			return
		}
		text := shellWordText(word, command.Source)
		file, literal := literalShellWord(word, command.Source)
		for _, root := range append(slices.Clone(workspaceRoots), "$GITHUB_ACTION_PATH/", "${GITHUB_ACTION_PATH}/") {
			if relative, held := strings.CutPrefix(text, root); held && !strings.ContainsAny(relative, "$`") {
				file, literal = relative, true
				if strings.Contains(root, "ACTION_PATH") {
					if actionPath == "" {
						literal = false
						break
					}
					file = path.Join(actionPath, relative)
				}
				break
			}
		}
		switch {
		case !literal:
			unresolved = append(unresolved, fmt.Sprintf("%s:%d: %q", name, command.Line, text))
		case strings.HasPrefix(file, "/"):
		default:
			if clean := path.Clean(strings.TrimPrefix(file, "./")); !strings.HasPrefix(clean, "../") && clean != ".." {
				scripts = append(scripts, clean)
			} else {
				unresolved = append(unresolved, fmt.Sprintf("%s:%d: %q leaves the repository", name, command.Line, text))
			}
		}
	})
	if err != nil {
		return nil, nil, err
	}
	slices.Sort(scripts)
	return slices.Compact(scripts), unresolved, nil
}
