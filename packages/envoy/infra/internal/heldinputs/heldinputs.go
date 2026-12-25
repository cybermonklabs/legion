// Package heldinputs reads the inputs of a held command from the file --inputs names, and prints
// their names for --list-inputs. Both read the command's flag set, so an input is declared once: it
// is a flag, named without its dashes, or a name with no flag that FileVar or EnvVar declares.
//
// The file holds one name=value per line, read as data: a value is every byte between the first "="
// and the newline, never trimmed, unquoted or expanded. A value with a carriage return is refused.
// The command that writes the file ends each line with a newline alone and no input holds a
// carriage return, so one shows a file that something rewrote; kept, it would reach a commit, a
// name or a URL unseen, and cut, the value would not be the file's.
//
// A flag that takes no value on the command line is on as name=on and off as name=, and any other
// value is refused.
//
// No refusal prints a value. A line that names no input is named by its number alone, since its
// text can be the rest of a value broken across lines.
package heldinputs

import (
	"github.com/sjawhar/envoy/internal/mutant"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	fileFlag    = "inputs"
	listFlag    = "list-inputs"
	commandLine = "the command line"
)

// Inputs is a command's flag set and its inputs with no flag. An input is repeated, zero or more,
// where its flag is a flagerr.StringList, required where Required names it, and optional otherwise.
type Inputs struct {
	flags, unflagged   *flag.FlagSet
	environment        []string
	required, argvOnly map[string]bool
	file               string
}

// New defines --inputs and --list-inputs on flags. Every other flag of flags is an input, whether
// it is defined before New or after, unless ArgvOnly names it.
func New(flags *flag.FlagSet) *Inputs {
	in := &Inputs{
		flags: flags, unflagged: flag.NewFlagSet("", flag.ContinueOnError),
		required: map[string]bool{}, argvOnly: map[string]bool{},
	}
	flags.StringVar(&in.file, fileFlag, "", "a file of the command's inputs, one name=value per line")
	flags.Bool(listFlag, false, "print the name of each input --"+fileFlag+" takes, with required, optional or repeated, and do nothing else")
	in.ArgvOnly(fileFlag, listFlag)
	return in
}

// FileVar declares name, an input with no flag that only the file gives, and stores its value in p.
func (in *Inputs) FileVar(p *string, name string) {
	if in.flags.Lookup(name) != nil {
		panic("heldinputs: " + name + " is a flag already")
	}
	in.unflagged.StringVar(p, name, "", "")
}

// EnvVar declares name as FileVar does. A run with no --inputs reads it from the environment
// variable of that name.
func (in *Inputs) EnvVar(p *string, name string) {
	in.FileVar(p, name)
	in.environment = append(in.environment, name)
}

// Required marks inputs that a run is refused without, wherever they would come from; an empty
// value is none. Each is declared already, and none is repeated.
func (in *Inputs) Required(names ...string) {
	for _, name := range names {
		if _, f := in.lookup(name); f == nil || repeated(f) {
			panic("heldinputs: " + name + " is no input that can be required")
		}
		in.required[name] = true
	}
}

// ArgvOnly marks flags that only the command line gives: they are not listed, and the file is
// refused for naming one. Each is defined already.
func (in *Inputs) ArgvOnly(names ...string) {
	for _, name := range names {
		if in.flags.Lookup(name) == nil {
			panic("heldinputs: " + name + " is no flag")
		}
		in.argvOnly[name] = true
	}
}

// Parse parses args as flagerr.Parse does, then fills the inputs from the file, and answers -1 when
// the run goes on or its exit code: 0 for --help and for --list-inputs, whose list goes to stdout,
// 1 when that list cannot be written, and 2 for a refusal. With --list-inputs it opens no file and
// judges no other flag's value.
func (in *Inputs) Parse(args []string, word, usage string, stdout, stderr io.Writer) int {
	program := in.flags.Name()
	if in.listAsked(args) && !mutant.On("list-late") {
		if _, err := io.WriteString(stdout, in.list()); err != nil {
			fmt.Fprintf(stderr, "%s: --%s: %v\n", program, listFlag, err)
			return 1
		}
		return 0
	}
	if code := flagerr.Parse(in.flags, args, word, usage, stderr); code >= 0 {
		return code
	}
	if problems := in.fill(); len(problems) > 0 {
		fmt.Fprintf(stderr, "%s: %s\n%s", program, strings.Join(problems, "; "), usage)
		return 2
	}
	return -1
}

func (in *Inputs) listAsked(args []string) bool {
	unjudged := flag.NewFlagSet("", flag.ContinueOnError)
	unjudged.SetOutput(io.Discard)
	asked := unjudged.Bool(listFlag, false, "")
	take := func(string) error { return nil }
	in.flags.VisitAll(func(f *flag.Flag) {
		switch {
		case f.Name == listFlag:
		case boolean(f):
			unjudged.BoolFunc(f.Name, "", take)
		default:
			unjudged.Func(f.Name, "", take)
		}
	})
	return unjudged.Parse(args) == nil && unjudged.NArg() == 0 && *asked
}

func (in *Inputs) list() string {
	var lines strings.Builder
	add := func(f *flag.Flag) {
		kind := "optional"
		switch {
		case in.argvOnly[f.Name]:
			return
		case repeated(f):
			kind = "repeated"
		case in.required[f.Name]:
			kind = "required"
		}
		fmt.Fprintf(&lines, "%s %s\n", f.Name, kind)
	}
	in.flags.VisitAll(add)
	in.unflagged.VisitAll(add)
	return lines.String()
}

func (in *Inputs) fill() []string {
	var problems []string
	given, filled := map[string]string{}, map[string]bool{}
	in.flags.Visit(func(f *flag.Flag) {
		given[f.Name], filled[f.Name] = commandLine, f.Value.String() != ""
	})
	if given[fileFlag] != "" {
		text, err := os.ReadFile(in.file)
		if err != nil {
			return []string{fmt.Sprintf("--%s: %v", fileFlag, redact.File(err))}
		}
		number := 0
		for line := range strings.Lines(string(text)) {
			number++
			where := fmt.Sprintf("line %d", number)
			if problem := in.take(strings.TrimSuffix(line, "\n"), where, given, filled); problem != "" {
				problems = append(problems, fmt.Sprintf("--%s %s: %s", fileFlag, where, problem))
			}
		}
	}
	if given[fileFlag] == "" || mutant.On("env-beside-file") {
		for _, name := range in.environment {
			value := os.Getenv(name)
			filled[name] = value != ""
			if problem := in.set(name, value); problem != "" {
				problems = append(problems, "the environment: "+problem)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(in.required)) {
		if !filled[name] {
			problems = append(problems, in.label(name)+" is required")
		}
	}
	return problems
}

func (in *Inputs) take(line, where string, given map[string]string, filled map[string]bool) string {
	name, value, found := strings.Cut(line, "=")
	_, f := in.lookup(name)
	switch {
	case !found:
		return "it is not name=value (not echoed)"
	case f == nil:
		return "it names no input of this command (not echoed: it can be the rest of a value)"
	case in.argvOnly[name] && !mutant.On("take-unlisted"):
		return in.label(name) + " is given on the command line alone"
	case given[name] == commandLine, given[name] != "" && !repeated(f):
		return in.label(name) + " is given on " + given[name] + " too"
	}
	given[name], filled[name] = where, value != ""
	if strings.Contains(value, "\r") {
		return in.label(name) + ": a carriage return in its value (not echoed)"
	}
	return in.set(name, value)
}

func (in *Inputs) set(name, value string) string {
	set, f := in.lookup(name)
	switch {
	case bus.HoldsSeed(value):
		return in.label(name) + ": an nkey seed, which is never an input (not echoed)"
	case !boolean(f):
	case value == "on":
		value = "true"
	case value == "":
		value = "false"
	default:
		return in.label(name) + ": a value that is neither on nor empty (not echoed)"
	}
	if set.Set(name, value) != nil {
		return in.label(name) + ": a malformed value (not echoed)"
	}
	return ""
}

func (in *Inputs) lookup(name string) (*flag.FlagSet, *flag.Flag) {
	for _, set := range []*flag.FlagSet{in.flags, in.unflagged} {
		if f := set.Lookup(name); f != nil {
			return set, f
		}
	}
	return nil, nil
}

func (in *Inputs) label(name string) string {
	if in.flags.Lookup(name) != nil {
		return "--" + name
	}
	return name
}

func repeated(f *flag.Flag) bool {
	_, list := f.Value.(*flagerr.StringList)
	return list
}

func boolean(f *flag.Flag) bool {
	b, is := f.Value.(interface{ IsBoolFlag() bool })
	return is && b.IsBoolFlag()
}
