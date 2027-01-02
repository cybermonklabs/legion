// Package command is the command tree of the clitest command fixtures: fixture, with the groups
// secret and remote, their leaves, and the hidden leaf paths, which prints the tree. Its main
// programs choose sensitive or normal mode, a planted fault, or nothing. The tree ends parsing
// with serverentry before its first pre-run hook and reads every setting through serverentry's
// accessor.
package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sjawhar/envoy/serverentry"
)

// Hooks are the places where a fixture with a planted fault acts. A nil hook does nothing, but
// for Settings, which takes the place of the read of the settings file after parsing ends.
type Hooks struct {
	Constructor func()
	Help        func()
	FlagSet     func()
	FlagError   func()
	Args        func()
	AfterMarker func()
	Ping        func()
	Settings    func(file string) ([]byte, error)
}

// Mode chooses how the tree behaves. Sensitive mode prints no word that the caller gave; with it
// off, a refused completion request names the words it refused on standard error. The other
// fields are planted faults: CobraHelp keeps cobra's help command, CobraComplete passes
// __complete and __completeNoDesc to cobra, RefusedCompletionExitsZero ends a refused
// completion request with exit 0, FirstWord names the first space-separated word of a refused
// word, NoCandidates answers a valid completion request with its directive alone,
// UndeclaredCandidate offers a word that the tree does not declare, as a lookup of the product's
// data would, and ProseCandidate offers only "store", a word of a command's description. With
// sensitive mode off, QuietRefusedCompletion keeps a refused completion request silent and
// NotedRefusedCompletion prints only cobra's fixed note for it, whose word "with" is also a word
// of the clitest token.
type Mode struct {
	Sensitive                  bool
	CobraHelp                  bool
	CobraComplete              bool
	RefusedCompletionExitsZero bool
	FirstWord                  bool
	NoCandidates               bool
	UndeclaredCandidate        bool
	ProseCandidate             bool
	QuietRefusedCompletion     bool
	NotedRefusedCompletion     bool
	Hooks                      Hooks
}

const (
	exitFailed = 1
	exitUsage  = 2
	argsKey    = "fixture.args"
	helpWords  = 3
)

type usageError struct{ message string }

func (e usageError) Error() string { return e.message }

type failure struct{ err error }

func (f failure) Error() string { return f.err.Error() }

// Main runs the tree on args, the arguments without the program's name, and returns the exit
// code: 0 done, 1 failed, 2 usage refused.
func Main(m Mode, args []string, stdout, stderr io.Writer) int {
	root := newRoot(m)
	root.SetOut(stdout)
	root.SetErr(stderr)
	if !m.CobraComplete && len(args) > 0 && (args[0] == "__complete" || args[0] == "__completeNoDesc") {
		return m.complete(root, args[1:], args[0] == "__complete", stdout, stderr)
	}
	root.SetArgs(args)
	_, err := root.ExecuteC()
	var failed failure
	switch {
	case err == nil:
		return 0
	case errors.As(err, &failed):
		fmt.Fprintf(stderr, "fixture: %v\n", failed.err)
		return exitFailed
	case m.Sensitive && !errors.As(err, new(usageError)):
		fmt.Fprintln(stderr, "fixture: the command line was refused. Run \"fixture --help\" for its commands.")
		return exitUsage
	default:
		fmt.Fprintf(stderr, "fixture: %v\n", err)
		return exitUsage
	}
}

func newRoot(m Mode) *cobra.Command {
	if m.Hooks.Constructor != nil {
		m.Hooks.Constructor()
	}
	root := &cobra.Command{
		Use:               "fixture",
		Short:             "fixture is the command tree of the clitest fixtures",
		SilenceErrors:     true,
		SilenceUsage:      true,
		RunE:              showHelp,
		PersistentPreRunE: m.endParsing,
	}
	if m.Sensitive {
		root.Args = m.args(0)
		root.DisableSuggestions = true
		if !m.CobraHelp {
			root.SetHelpCommand(m.helpCommand(root))
		}
	}
	root.PersistentFlags().Var(&enumValue{value: "text", choices: []string{"text", "json"}}, "format", "the output format: text or json")
	root.PersistentFlags().BoolP("verbose", "v", false, "print more")
	root.PersistentFlags().BoolP("quiet", "q", false, "print less")
	root.SetFlagErrorFunc(m.flagError)
	defaultHelp := root.HelpFunc()
	root.SetHelpFunc(func(cmd *cobra.Command, args []string) {
		if m.Hooks.Help != nil {
			m.Hooks.Help()
		}
		defaultHelp(cmd, args)
	})
	secret := m.group("secret", "read and write the fixture's secrets")
	put := m.leaf("put NAME", "store one secret", 1, m.runSecret)
	put.Flags().Var(&hookedString{hook: m.Hooks.FlagSet}, "value", "the secret's value")
	secret.AddCommand(m.leaf("list", "list the secrets' names", 0, m.runSecret), m.leaf("show NAME", "show one secret", 1, m.runSecret), put)
	remote := m.group("remote", "reach the fixture's endpoints")
	remote.AddCommand(m.leaf("ping", "contact each endpoint", 0, m.ping))
	paths := m.leaf("paths", "print each command path of the tree", 0, printPaths)
	paths.Hidden = true
	root.AddCommand(secret, remote, paths)
	return root
}

func (m Mode) endParsing(*cobra.Command, []string) error {
	serverentry.EndParsing()
	if m.Hooks.AfterMarker != nil {
		m.Hooks.AfterMarker()
	}
	return nil
}

func showHelp(cmd *cobra.Command, _ []string) error { return cmd.Help() }

func (m Mode) group(name, short string) *cobra.Command {
	cmd := &cobra.Command{Use: name, Short: short, RunE: showHelp, Args: m.args(0)}
	cmd.Annotations = map[string]string{argsKey: "0"}
	return cmd
}

func (m Mode) leaf(use, short string, n int, run func(*cobra.Command, []string) error) *cobra.Command {
	cmd := &cobra.Command{Use: use, Short: short, RunE: run, Args: m.args(n)}
	cmd.Annotations = map[string]string{argsKey: strconv.Itoa(n)}
	return cmd
}

func (m Mode) args(n int) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if m.Hooks.Args != nil {
			m.Hooks.Args()
		}
		switch {
		case len(args) == n:
			return nil
		case !m.Sensitive && n == 0:
			return cobra.NoArgs(cmd, args)
		case !m.Sensitive:
			return cobra.ExactArgs(n)(cmd, args)
		case m.FirstWord && len(args) > n:
			return usageError{fmt.Sprintf("%s does not take %s", cmd.CommandPath(), strings.Fields(args[len(args)-1] + " x")[0])}
		case len(args) > n && cmd.HasAvailableSubCommands():
			return usageError{fmt.Sprintf("%s has no such command. Run \"%s --help\" for its commands.", cmd.CommandPath(), cmd.CommandPath())}
		default:
			return usageError{fmt.Sprintf("%s takes %d word(s) after it. Run \"%s --help\" for its usage.", cmd.CommandPath(), n, cmd.CommandPath())}
		}
	}
}

func (m Mode) flagError(cmd *cobra.Command, err error) error {
	if m.Hooks.FlagError != nil {
		m.Hooks.FlagError()
	}
	if !m.Sensitive {
		return err
	}
	return usageError{fmt.Sprintf("%s refused an option or its value. Run \"%s --help\" for its options.", cmd.CommandPath(), cmd.CommandPath())}
}

func (m Mode) helpCommand(root *cobra.Command) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "help [command]",
		Short: "print the help of a command",
		Args: func(_ *cobra.Command, args []string) error {
			if _, ok := find(root, args); !ok {
				return usageError{"help names no command of fixture. Run \"fixture help\" for its commands."}
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error {
			target, _ := find(root, args)
			return target.Help()
		},
	}
	cmd.Annotations = map[string]string{argsKey: strconv.Itoa(helpWords)}
	return cmd
}

func find(root *cobra.Command, path []string) (*cobra.Command, bool) {
	cmd := root
	for _, word := range path {
		if cmd = subcommand(cmd, word); cmd == nil {
			return nil, false
		}
	}
	return cmd, true
}

func subcommand(cmd *cobra.Command, word string) *cobra.Command {
	for _, child := range cmd.Commands() {
		if child.Name() == word || child.HasAlias(word) {
			return child
		}
	}
	return nil
}

func (m Mode) complete(root *cobra.Command, words []string, descriptions bool, stdout, stderr io.Writer) int {
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	initHelpFlags(root)
	candidates, ok := candidatesFor(root, words, descriptions)
	if !ok {
		switch {
		case m.Sensitive || m.QuietRefusedCompletion:
		case m.NotedRefusedCompletion:
			fmt.Fprintln(stderr, "Completion ended with directive: ShellCompDirectiveError")
		default:
			fmt.Fprintf(stderr, "fixture: cannot complete %q\n", words)
		}
		fmt.Fprintf(stdout, ":%d\n", cobra.ShellCompDirectiveError)
		if m.RefusedCompletionExitsZero {
			return 0
		}
		return exitUsage
	}
	if m.UndeclaredCandidate {
		candidates = append(candidates, "clitest-stored-secret")
	}
	if m.NoCandidates {
		candidates = nil
	}
	if m.ProseCandidate {
		candidates = []string{"store"}
	}
	for _, candidate := range candidates {
		fmt.Fprintln(stdout, candidate)
	}
	fmt.Fprintf(stdout, ":%d\n", cobra.ShellCompDirectiveNoFileComp)
	return 0
}

func initHelpFlags(cmd *cobra.Command) {
	cmd.InitDefaultHelpFlag()
	for _, child := range cmd.Commands() {
		initHelpFlags(child)
	}
}

func candidatesFor(root *cobra.Command, words []string, descriptions bool) ([]string, bool) {
	if len(words) == 0 {
		return nil, false
	}
	partial := words[len(words)-1]
	cmd, positional := root, 0
	var pending *pflag.Flag
	for _, word := range words[:len(words)-1] {
		switch {
		case pending != nil:
			if !validValue(pending, word) {
				return nil, false
			}
			pending = nil
		case word == "--":
			return nil, false
		case strings.HasPrefix(word, "--"):
			name, value, hasValue := strings.Cut(word[2:], "=")
			f := lookup(cmd, func(f *pflag.Flag) bool { return f.Name == name })
			switch {
			case f == nil:
				return nil, false
			case hasValue && !validValue(f, value):
				return nil, false
			case !hasValue && !isBool(f):
				pending = f
			}
		case strings.HasPrefix(word, "-") && len(word) > 1:
			var ok bool
			if pending, ok = cluster(cmd, word[1:]); !ok {
				return nil, false
			}
		default:
			if positional == 0 {
				if next := subcommand(cmd, word); next != nil {
					cmd = next
					continue
				}
			}
			positional++
			if n, _ := strconv.Atoi(cmd.Annotations[argsKey]); positional > n {
				return nil, false
			}
		}
	}
	var candidates []string
	switch {
	case pending != nil:
		if enum, ok := pending.Value.(*enumValue); ok {
			candidates = prefixed(enum.choices, partial)
		}
	case strings.HasPrefix(partial, "-"):
		var names []string
		for c := cmd; c != nil; c = c.Parent() {
			visit := func(f *pflag.Flag) {
				if !f.Hidden && !slices.Contains(names, "--"+f.Name) {
					names = append(names, "--"+f.Name)
				}
			}
			c.LocalFlags().VisitAll(visit)
			c.PersistentFlags().VisitAll(visit)
		}
		candidates = prefixed(names, partial)
	case positional == 0:
		for _, child := range cmd.Commands() {
			if child.IsAvailableCommand() && strings.HasPrefix(child.Name(), partial) {
				if descriptions {
					candidates = append(candidates, child.Name()+"\t"+child.Short)
				} else {
					candidates = append(candidates, child.Name())
				}
			}
		}
	}
	return candidates, true
}

func cluster(cmd *cobra.Command, letters string) (*pflag.Flag, bool) {
	for i := range len(letters) {
		f := lookup(cmd, func(f *pflag.Flag) bool { return f.Shorthand == letters[i:i+1] })
		switch {
		case f == nil:
			return nil, false
		case isBool(f):
			continue
		case i+1 < len(letters):
			return nil, validValue(f, strings.TrimPrefix(letters[i+1:], "="))
		default:
			return f, true
		}
	}
	return nil, true
}

func lookup(cmd *cobra.Command, match func(*pflag.Flag) bool) *pflag.Flag {
	for c := cmd; c != nil; c = c.Parent() {
		var found *pflag.Flag
		visit := func(f *pflag.Flag) {
			if found == nil && match(f) {
				found = f
			}
		}
		c.LocalFlags().VisitAll(visit)
		c.PersistentFlags().VisitAll(visit)
		if found != nil {
			return found
		}
	}
	return nil
}

func isBool(f *pflag.Flag) bool { return f.Value.Type() == "bool" }

func validValue(f *pflag.Flag, value string) bool {
	switch v := f.Value.(type) {
	case *enumValue:
		return slices.Contains(v.choices, value)
	default:
		if isBool(f) {
			_, err := strconv.ParseBool(value)
			return err == nil
		}
		return true
	}
}

func prefixed(names []string, partial string) []string {
	var matched []string
	for _, name := range names {
		if strings.HasPrefix(name, partial) {
			matched = append(matched, name)
		}
	}
	return matched
}

type enumValue struct {
	value   string
	choices []string
}

func (e *enumValue) String() string { return e.value }

func (e *enumValue) Set(value string) error {
	if !slices.Contains(e.choices, value) {
		return fmt.Errorf("%q is not one of %s", value, strings.Join(e.choices, ", "))
	}
	e.value = value
	return nil
}

func (e *enumValue) Type() string { return "string" }

type hookedString struct {
	value string
	hook  func()
}

func (h *hookedString) String() string { return h.value }

func (h *hookedString) Set(value string) error {
	if h.hook != nil {
		h.hook()
	}
	h.value = value
	return nil
}

func (h *hookedString) Type() string { return "string" }

func printPaths(cmd *cobra.Command, _ []string) error {
	var walk func(*cobra.Command, []string)
	walk = func(c *cobra.Command, path []string) {
		for _, child := range c.Commands() {
			if child.Name() == "help" || child.Name() == "completion" {
				continue
			}
			state := "visible"
			if child.Hidden {
				state = "hidden"
			}
			words := append(slices.Clone(path), child.Name())
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s %s\n", state, child.Annotations[argsKey], strings.Join(words, " "))
			walk(child, words)
		}
	}
	walk(cmd.Root(), nil)
	return nil
}

func settingsFile() string {
	return filepath.Join(serverentry.Getenv("XDG_CONFIG_HOME"), "fixture", "settings.json")
}

func (m Mode) runSecret(cmd *cobra.Command, args []string) error {
	read := os.ReadFile
	if m.Hooks.Settings != nil {
		read = m.Hooks.Settings
	}
	data, err := read(settingsFile())
	switch {
	case errors.Is(err, os.ErrNotExist):
		fmt.Fprintf(cmd.OutOrStdout(), "%s: no settings, %d word(s)\n", cmd.CommandPath(), len(args))
	case err != nil:
		return failure{err}
	default:
		fmt.Fprintf(cmd.OutOrStdout(), "%s: %d bytes of settings, %d word(s)\n", cmd.CommandPath(), len(data), len(args))
	}
	return nil
}

func (m Mode) ping(cmd *cobra.Command, args []string) error {
	if err := m.runSecret(cmd, args); err != nil {
		return err
	}
	if m.Hooks.Ping != nil {
		m.Hooks.Ping()
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	defer cancel()
	for _, endpoint := range []struct{ variable, network string }{{"FIXTURE_URL", "tcp"}, {"FIXTURE_SOCKET", "unix"}} {
		value := serverentry.Getenv(endpoint.variable)
		if value == "" {
			continue
		}
		status, err := get(ctx, endpoint.network, value)
		if err != nil {
			return failure{fmt.Errorf("%s: %w", endpoint.variable, err)}
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", endpoint.variable, status)
	}
	return nil
}

func get(ctx context.Context, network, value string) (string, error) {
	url := value + "/ping"
	transport := &http.Transport{DisableKeepAlives: true}
	if network == "unix" {
		url = "http://fixture/ping"
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", value)
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return "", err
	}
	_ = response.Body.Close()
	return response.Status, nil
}
