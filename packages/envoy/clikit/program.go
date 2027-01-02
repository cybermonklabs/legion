package clikit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Program adds help, completion and exit handling to a single Cobra tree. Retired, when set, gives
// the hidden command that answers a call whose first word (or the word after help) is a form the
// program retired, or nil; Run adds that command to the tree before Cobra finds and parses the
// call, so only that word decides that the call is an old form, and a refusal from it is the root's.
// Tools, when set, is printed as the member tools of the whole catalogue (help --json with no
// path), inside its contract digest; dispatch sets it to the declarations of its tool specs.
type Program struct {
	Root        *cobra.Command
	Version     string
	Build       any
	Environment string
	OutputHelp  string
	Settings    *Settings
	Retired     func(first string) *cobra.Command
	GroupError  func(*cobra.Command, []string) error
	VersionJSON func() any
	Migration   []MigrationRow
	HeldRights  func() (held []Right, known bool)
	Tools       any
	decls       map[*cobra.Command]Declaration
	prepared    bool
	showAll     bool
	helpFailure error
}

// Declare registers metadata for a command already in the tree or about to be added to it.
func (p *Program) Declare(cmd *cobra.Command, decl Declaration) {
	if p.decls == nil {
		p.decls = map[*cobra.Command]Declaration{}
	}
	p.decls[cmd] = decl
	for name, detail := range decl.Flags {
		if len(detail.Values) > 0 {
			_ = cmd.RegisterFlagCompletionFunc(name, cobra.FixedCompletions(detail.Values, cobra.ShellCompDirectiveNoFileComp))
		}
	}
}

// Prepare adds help and completion and connects the validation hooks. It does not read settings.
// Call it after registering commands and setting the root's output streams.
func (p *Program) Prepare() {
	if p.prepared {
		return
	}
	p.prepared = true
	root := p.Root
	root.SilenceErrors, root.SilenceUsage = true, true
	root.Version = p.Version
	root.SetVersionTemplate("{{.Name}} {{.Version}}\n")
	root.InitDefaultVersionFlag()
	root.SetFlagErrorFunc(p.flagError)
	root.SetHelpCommand(p.helpCommand())
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	root.SetHelpFunc(p.help)
	walk(root, func(cmd *cobra.Command) {
		cmd.InitDefaultHelpFlag()
		d, declared := p.decls[cmd]
		if declared {
			p.installLeaf(cmd, d)
			return
		}
		if cmd == root || cmd.HasSubCommands() {
			cmd.Args = p.groupArgs
			cmd.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
			return
		}
		if cmd.Parent().Name() == "completion" && cmd.Parent().Parent() == root {
			cmd.Args = func(_ *cobra.Command, args []string) error {
				if len(args) != 0 {
					return Usage("A shell command takes no arguments.")
				}
				return nil
			}
		}
	})
}

func (p *Program) installLeaf(cmd *cobra.Command, d Declaration) {
	args, run := cmd.Args, cmd.RunE
	cmd.Args = func(cmd *cobra.Command, words []string) error {
		var problems []string
		if err := operandError(cmd, words, d.Arguments); err != nil {
			problems = append(problems, err.Problem.Problems...)
		}
		if flag := cmd.Flag("fields"); flag != nil {
			if err := ValidateFields(flag.Value.String(), d.Fields); err != nil {
				problems = append(problems, problemFor(err).Problem.Problems...)
			}
		}
		if args != nil {
			if err := args(cmd, words); err != nil {
				var refusal *CommandError
				switch {
				case !errors.As(err, &refusal):
					problems = append(problems, err.Error())
				case refusal.Exit != BadUsage:
					return err
				default:
					problems = append(problems, refusal.Problem.Problems...)
				}
			}
		}
		if len(problems) > 0 {
			return Usage(problems...)
		}
		return nil
	}
	if run != nil {
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			p.Settings.endParsing()
			return run(cmd, args)
		}
	}
}

// CheckOperands applies the operand rule by which a leaf refuses its words: a leaf that declares no
// argument takes none, one argument takes at most one word, and an argument with a selector flag
// takes exactly one of the word and the flag. The compatibility check of a migration table applies
// the same rule to each new form.
func CheckOperands(cmd *cobra.Command, words []string, args []Argument) error {
	if err := operandError(cmd, words, args); err != nil {
		return err
	}
	return nil
}

func operandError(cmd *cobra.Command, words []string, args []Argument) *CommandError {
	if len(args) == 0 {
		if len(words) > 0 {
			return Usage("This command takes no positional arguments.")
		}
		return nil
	}
	if len(args) != 1 {
		return nil
	}
	arg := args[0]
	name, variadic := strings.CutSuffix(arg.Name, "...")
	hasOperand := len(words) != 0
	tooMany := !variadic && len(words) > 1
	count := "one "
	if variadic {
		count = "at least one "
	}
	if arg.Selector != "" {
		selected := false
		if f := cmd.Flag(arg.Selector); f != nil {
			selected = f.Changed && f.Value.String() != "false" && f.Value.String() != ""
		}
		if tooMany || hasOperand == selected {
			if !variadic {
				count = "exactly one "
			}
			return Usage("Name " + count + name + " or use --" + arg.Selector + ".")
		}
	} else if tooMany || arg.Required && !hasOperand {
		return Usage("Name " + count + name + ".")
	}
	return nil
}

func (p *Program) groupArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	problem := Usage(fmt.Sprintf("Unknown command %q for %q.", args[0], cmd.CommandPath()))
	if p.GroupError != nil {
		if err := p.GroupError(cmd, args); err != nil {
			var custom *CommandError
			if !errors.As(err, &custom) || custom.Exit != BadUsage {
				return err
			}
			problem.Problem.Problems = append(problem.Problem.Problems, custom.Problem.Problems...)
			problem.Problem.Hint = custom.Problem.Hint
		}
	}
	if names := suggestions(cmd, args[0]); len(names) != 0 {
		if problem.Problem.Hint != "" {
			problem.Problem.Hint += "\n"
		}
		problem.Problem.Hint += "Did you mean this?\n  " + strings.Join(names, "\n  ")
	}
	return problem
}

func suggestions(cmd *cobra.Command, typed string) []string {
	if cmd.DisableSuggestions {
		return nil
	}
	distance := cmd.SuggestionsMinimumDistance
	if distance <= 0 {
		distance = 2
	}
	typed = strings.ToLower(typed)
	var names []string
	for _, child := range cmd.Commands() {
		if child.Hidden || child.Deprecated != "" {
			continue
		}
		name := strings.ToLower(child.Name())
		if editDistance(typed, name) <= distance || strings.HasPrefix(name, typed) || slices.Contains(child.SuggestFor, typed) {
			names = append(names, child.Name())
		}
	}
	return names
}

func editDistance(a, b string) int {
	previous := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(a); i++ {
		current := make([]int, len(b)+1)
		current[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous = current
	}
	return previous[len(b)]
}

func (p *Program) flagError(cmd *cobra.Command, err error) error {
	var missing *pflag.ValueRequiredError
	var invalid *pflag.InvalidValueError
	var unknown *pflag.NotExistError
	switch {
	case errors.As(err, &missing):
		return Usage("--" + missing.GetFlag().Name + " needs a value.")
	case errors.As(err, &invalid):
		return Usage("--" + invalid.GetFlag().Name + " has an invalid value.")
	case errors.As(err, &unknown) && unknown.GetSpecifiedShortnames() != "":
		return Usage("Unknown flag -" + unknown.GetSpecifiedName() + ".")
	case errors.As(err, &unknown) && p.decls[cmd].RefusedFlags[unknown.GetSpecifiedName()] != "":
		name := unknown.GetSpecifiedName()
		return Usage(fmt.Sprintf("--%s is a flag of %s %s, not of %s.", name, p.Root.Name(), p.decls[cmd].RefusedFlags[name], cmd.CommandPath()))
	case errors.As(err, &unknown):
		return Usage("Unknown flag --" + unknown.GetSpecifiedName() + ".")
	default:
		return Usage("Invalid flag syntax.")
	}
}

// Check validates that each product leaf has a command declaration and valid grammar. It also
// refuses the capability check that INFRA-2946's route table (version 23) deletes: no member of the
// catalogue (help --json) and no declared request template (the operation, steps and client checks of
// each declaration, hidden commands included) may hold a step verdict allowed, denied or at-call, as
// a whole value or a member name, or refer to POST /me/capability-checks, with or without /api/v2.
// A program with no command, or whose commands declare no request template, has nothing to refuse
// and passes.
func (p *Program) Check() error {
	p.Prepare()
	var problems []error
	walk(p.Root, func(cmd *cobra.Command) {
		if cmd.Hidden || cmd == p.Root || cmd.HasSubCommands() || builtin(cmd) {
			return
		}
		d, ok := p.decls[cmd]
		if !ok || cmd.RunE == nil {
			problems = append(problems, fmt.Errorf("%s: missing declaration or handler", cmd.CommandPath()))
			return
		}
		problems = append(problems, validatePath(cmd), d.validate(cmd))
	})
	problems = append(problems, p.removedCheckProblems()...)
	return errors.Join(problems...)
}

var removedVerdicts = []string{"allowed", "denied", "at-call"}

const removedRoute = "/me/capability-checks"

func (p *Program) removedCheckProblems() []error {
	var problems []error
	walk(p.Root, func(cmd *cobra.Command) {
		d, ok := p.decls[cmd]
		if !ok {
			return
		}
		request, err := jsonValue(struct {
			Operation string        `json:"operation,omitempty"`
			Steps     []WriteStep   `json:"steps,omitempty"`
			Checks    []ClientCheck `json:"checks,omitempty"`
		}{d.Operation, d.Steps, d.Checks})
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: read the declared request templates: %w", cmd.CommandPath(), err))
			return
		}
		removedCheckRefs(request, "", func(pointer, found string) {
			problems = append(problems, fmt.Errorf("%s: declared request template %s holds %s", cmd.CommandPath(), pointer, found))
		})
	})
	var printed bytes.Buffer
	if err := p.printCatalogue(&printed, nil); err != nil {
		return append(problems, fmt.Errorf("%s help --json: %w", p.Root.Name(), err))
	}
	var catalogue map[string]any
	if err := json.Unmarshal(printed.Bytes(), &catalogue); err != nil {
		return append(problems, fmt.Errorf("%s help --json: %w", p.Root.Name(), err))
	}
	for _, member := range slices.Sorted(maps.Keys(catalogue)) {
		commands, ok := catalogue[member].([]any)
		if member != "commands" || !ok {
			removedCheckRefs(map[string]any{member: catalogue[member]}, "", func(pointer, found string) {
				problems = append(problems, fmt.Errorf("%s help --json: catalogue member %s holds %s", p.Root.Name(), pointer, found))
			})
			continue
		}
		for i, command := range commands {
			name := fmt.Sprintf("%s help --json: commands/%d", p.Root.Name(), i)
			if row, ok := command.(map[string]any); ok {
				if path, ok := row["path"].([]any); ok {
					words := make([]string, 0, len(path))
					for _, word := range path {
						words = append(words, fmt.Sprint(word))
					}
					name = p.Root.Name() + " " + strings.Join(words, " ")
				}
			}
			removedCheckRefs(command, "", func(pointer, found string) {
				problems = append(problems, fmt.Errorf("%s: catalogue entry member %s holds %s", name, pointer, found))
			})
		}
	}
	return problems
}

func jsonValue(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var value any
	err = json.Unmarshal(data, &value)
	return value, err
}

func removedCheckRefs(value any, pointer string, found func(pointer, what string)) {
	switch v := value.(type) {
	case string:
		if what := removedCheckRef(v); what != "" {
			found(pointer, what)
		}
	case []any:
		for i, item := range v {
			removedCheckRefs(item, fmt.Sprintf("%s/%d", pointer, i), found)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			child := pointer + "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(key)
			if what := removedCheckRef(key); what != "" {
				found(child, "as a member name "+what)
			}
			removedCheckRefs(v[key], child, found)
		}
	}
}

func removedCheckRef(text string) string {
	if slices.Contains(removedVerdicts, strings.ToLower(strings.TrimSpace(text))) {
		return fmt.Sprintf("the verdict %q of the removed capability check", text)
	}
	if strings.Contains(strings.ToLower(text), removedRoute) {
		return fmt.Sprintf("a reference to POST %s, the route that INFRA-2946's route table deletes: %q", removedRoute, text)
	}
	return ""
}

// Paths lists registered command paths, split into visible and hidden lists.
func (p *Program) Paths() (visible, hidden [][]string) {
	p.Prepare()
	walk(p.Root, func(cmd *cobra.Command) {
		if cmd == p.Root {
			return
		}
		if cmd.Hidden {
			hidden = append(hidden, pathOf(cmd))
		} else {
			visible = append(visible, pathOf(cmd))
		}
	})
	return visible, hidden
}

func walk(cmd *cobra.Command, visit func(*cobra.Command)) {
	visit(cmd)
	for _, child := range cmd.Commands() {
		walk(child, visit)
	}
}

func builtin(cmd *cobra.Command) bool {
	path := pathOf(cmd)
	return len(path) > 0 && (path[0] == "help" || path[0] == "completion")
}

// Run executes the tree and writes a single refusal to stderr on failure. NAME --version --json
// prints the version object as one JSON line; --version with any other word, and --json at the root
// without --version, are usage errors that name the right form. A completion request writes no
// file: Run removes BASH_COMP_DEBUG_FILE from the process environment first, so Cobra's debug and
// error lines go to no file.
func (p *Program) Run(ctx context.Context, args []string) int {
	p.Prepare()
	if exit, handled := p.versionCall(args); handled {
		return exit
	}
	if len(args) > 0 && (args[0] == cobra.ShellCompRequestCmd || args[0] == cobra.ShellCompNoDescRequestCmd) {
		_ = os.Unsetenv("BASH_COMP_DEBUG_FILE")
		defer hide(p.completionLeftOut(args[1:]))()
	}
	var retired *cobra.Command
	if p.Retired != nil && len(args) > 0 {
		first := args[0]
		if first == "help" && len(args) > 1 {
			first = args[1]
		}
		if retired = p.Retired(first); retired != nil {
			retired.Hidden = true
			p.Root.AddCommand(retired)
		}
	}
	p.Root.SetArgs(append([]string{}, args...))
	cmd, err := p.Root.ExecuteContextC(ctx)
	if err == nil {
		err = p.helpFailure
	}
	if err != nil {
		if slices.ContainsFunc([]string{"required flag(s)", "if any flags in the group", "none of the flags in the group"}, func(prefix string) bool {
			return strings.HasPrefix(err.Error(), prefix)
		}) {
			err = Usage(err.Error())
		}
		if cmd == retired {
			cmd = p.Root
		}
		return p.refuse(cmd, args, err)
	}
	p.Settings.endParsing()
	return Done
}

func (p *Program) versionCall(args []string) (int, bool) {
	plantRead("version-scan")
	if len(args) == 0 || !strings.HasPrefix(args[0], "-") {
		return 0, false
	}
	version, machine, flagsOnly, others := false, false, true, 0
	for i, arg := range args {
		if arg == "--" {
			others, flagsOnly = others+len(args)-i, false
			break
		}
		switch arg {
		case "--version", "-v":
			version = true
		case "--json":
			machine = true
		default:
			others++
			flagsOnly = flagsOnly && strings.HasPrefix(arg, "-")
		}
	}
	name := p.Root.Name()
	switch {
	case version && others == 0 && machine:
		return p.printVersionJSON(args), true
	case version && others != 0:
		return p.refuse(nil, args, Usage("--version takes no other flag or argument. Use "+name+" --version, or "+name+" --version --json.")), true
	case machine && !version && flagsOnly:
		return p.refuse(nil, args, Usage("--json at the root needs --version. Use "+name+" --version --json, or "+name+" help --json for the command catalogue.")), true
	}
	return 0, false
}

func (p *Program) printVersionJSON(args []string) int {
	var value any = struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}{p.Root.Name(), p.Version}
	if p.VersionJSON != nil {
		value = p.VersionJSON()
	}
	data, err := json.Marshal(value)
	if err != nil {
		return p.refuse(nil, args, Failure(Problem{Code: "FAILED", Detail: "The version could not be encoded."}))
	}
	p.Settings.endParsing()
	if _, err := p.Root.OutOrStdout().Write(append(data, '\n')); err != nil {
		return Failed
	}
	return Done
}

func (p *Program) refuse(cmd *cobra.Command, args []string, err error) int {
	if cmd == nil {
		cmd = p.Root
	}
	failure := problemFor(err)
	if failure.Exit == BadUsage {
		problem := &failure.Problem
		problem.Title = "Invalid command usage"
		count, noun := len(problem.Problems), "problems"
		if count == 1 {
			noun = "problem"
		}
		problem.Detail = fmt.Sprintf("%s was not called: %d %s", cmd.CommandPath(), count, noun)
		if !failure.Bare {
			var flags []string
			for _, flag := range flagsOf(cmd, p.decls[cmd]) {
				flags = append(flags, "--"+flag.Name)
			}
			example := cmd.CommandPath() + " --help"
			if cmd.DisableFlagParsing {
				example = p.Root.Name() + " help " + strings.TrimPrefix(cmd.CommandPath(), p.Root.Name()+" ")
			}
			if examples := p.decls[cmd].Examples; len(examples) != 0 {
				example = examples[0].Command
			}
			if problem.Hint != "" {
				problem.Hint += "\n"
			}
			problem.Hint += "Allowed flags: " + strings.Join(flags, ", ") + "\nExample: " + example
		}
	}
	_ = WriteProblem(cmd.ErrOrStderr(), jsonRequested(cmd, args), failure.Problem)
	return failure.Exit
}

func jsonRequested(cmd *cobra.Command, args []string) bool {
	plantRead("json-scan")
	var json bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			name, value, inline := strings.Cut(arg[2:], "=")
			if name == "json" {
				if !inline {
					json = true
				} else if parsed, err := strconv.ParseBool(value); err == nil {
					json = parsed
				}
			} else if flag := cmd.Flag(name); !inline && flag != nil && flag.NoOptDefVal == "" {
				i++
			}
		} else if len(arg) > 1 && arg[0] == '-' {
			for index, shorthand := range arg[1:] {
				flag := cmd.Flags().ShorthandLookup(string(shorthand))
				if flag != nil && flag.NoOptDefVal == "" {
					if index == len(arg)-2 {
						i++
					}
					break
				}
			}
		}
	}
	return json
}
