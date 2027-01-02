package compat

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
)

// Kind names one kind of contract change.
type Kind string

// The breaking kinds are those of parent R6: a removed or renamed path, operand binding or flag; a
// changed flag type or default; a new required flag; a smaller set of accepted values; a removed or
// retyped output field; a changed exit code. ArgumentRequired is the operand form of a new required
// flag, and OperationChanged is the catalogue half of a change to a route-backed command's schemas.
const (
	PathRemoved        Kind = "path-removed"
	ArgumentRemoved    Kind = "argument-removed"
	ArgumentRequired   Kind = "argument-required"
	FlagRemoved        Kind = "flag-removed"
	FlagTypeChanged    Kind = "flag-type-changed"
	FlagDefaultChanged Kind = "flag-default-changed"
	FlagRequired       Kind = "flag-required"
	ValuesNarrowed     Kind = "values-narrowed"
	OutputFieldRemoved Kind = "output-field-removed"
	OutputFieldRetyped Kind = "output-field-retyped"
	ExitCodeChanged    Kind = "exit-code-changed"
	OperationChanged   Kind = "operation-changed"
)

// The additive kinds: a new command, a new optional operand or flag, a new accepted value, a new
// output field, and a requirement that a call no longer has to meet.
const (
	PathAdded        Kind = "path-added"
	ArgumentAdded    Kind = "argument-added"
	FlagAdded        Kind = "flag-added"
	ValuesAdded      Kind = "values-added"
	OutputFieldAdded Kind = "output-field-added"
	Relaxed          Kind = "relaxed"
)

// Breaking reports whether a change of this kind can make a released call fail or an old reader
// misread a result.
func (k Kind) Breaking() bool {
	switch k {
	case PathAdded, ArgumentAdded, FlagAdded, ValuesAdded, OutputFieldAdded, Relaxed:
		return false
	}
	return true
}

// Key identifies one change. Path is the command path without the program name, its words joined
// by one space. Subject is the flag (--name or -x), the value (--name=value), the operand, the output
// field (a name, or a JSON Pointer below the top level), the exit code or the operation. A removed
// or added path has no subject.
type Key struct {
	Kind    Kind
	Path    string
	Subject string
}

// String gives the key as the diff prints it and as a migration row names it.
func (k Key) String() string {
	text := fmt.Sprintf("%s %q", k.Kind, k.Path)
	if k.Subject != "" {
		text += " " + k.Subject
	}
	return text
}

// ParseKey reads a key in the form String gives it, as a migration row of a catalogue names it.
func ParseKey(text string) (Key, error) {
	kind, rest, ok := strings.Cut(text, " ")
	quoted, err := strconv.QuotedPrefix(rest)
	if !ok || err != nil {
		return Key{}, fmt.Errorf("the change key %q has no quoted path", text)
	}
	path, _ := strconv.Unquote(quoted)
	subject, spaced := strings.CutPrefix(rest[len(quoted):], " ")
	if !spaced && subject != "" {
		return Key{}, fmt.Errorf("the change key %q has no space after its path", text)
	}
	return Key{Kind(kind), path, subject}, nil
}

var kinds = []Kind{
	PathRemoved, ArgumentRemoved, ArgumentRequired, FlagRemoved, FlagTypeChanged, FlagDefaultChanged, FlagRequired,
	ValuesNarrowed, OutputFieldRemoved, OutputFieldRetyped, ExitCodeChanged, OperationChanged,
	PathAdded, ArgumentAdded, FlagAdded, ValuesAdded, OutputFieldAdded, Relaxed,
}

// Change is one difference that the diff found.
type Change struct {
	Key
	Detail string
	Source string
	Row    int
}

// Diff compares the head's catalogue with a baseline catalogue, the catalogue of a supported
// release. Each breaking change is named by the first row of the table that lists its Key, or by
// none. A removed path is one change: its flags and outputs are not listed apart.
func Diff(base, head *Catalogue, table []Row) Report {
	report := Report{
		Program: head.Program, Baseline: "the catalogue " + short(base.ContractDigest),
		Base: base.ContractDigest, Head: head.ContractDigest, Rows: len(table),
	}
	if base.Program != head.Program {
		report.Problems = append(report.Problems, fmt.Sprintf("the baseline is a catalogue of %s, not of %s", base.Program, head.Program))
	}
	report.Problems = append(report.Problems, rowProblems(head.Program, table)...)
	heads, bases := index(head), index(base)
	for i := range base.Commands {
		was := &base.Commands[i]
		path := strings.Join(was.Path, " ")
		if now := heads[path]; now != nil {
			report.compare(path, was, now)
			continue
		}
		report.add(PathRemoved, path, "", "the head has no command at this path")
	}
	for i := range head.Commands {
		if path := strings.Join(head.Commands[i].Path, " "); bases[path] == nil {
			report.add(PathAdded, path, "", "a new command")
		}
	}
	report.name(table)
	return report
}

func index(catalogue *Catalogue) map[string]*Command {
	commands := make(map[string]*Command, len(catalogue.Commands))
	for i := range catalogue.Commands {
		commands[strings.Join(catalogue.Commands[i].Path, " ")] = &catalogue.Commands[i]
	}
	return commands
}

func (r *Report) add(kind Kind, path, subject, detail string) {
	change := Change{Key: Key{kind, path, subject}, Detail: detail, Row: -1}
	if kind.Breaking() {
		if !slices.ContainsFunc(r.Breaking, func(c Change) bool { return c.Key == change.Key }) {
			r.Breaking = append(r.Breaking, change)
		}
		return
	}
	if !slices.ContainsFunc(r.Additive, func(c Change) bool { return c.Key == change.Key }) {
		r.Additive = append(r.Additive, change)
	}
}

func (r *Report) compare(path string, was, now *Command) {
	if was.Kind != now.Kind {
		r.add(OutputFieldRetyped, path, "/", fmt.Sprintf("the command kind, which sets the output's shape, changed from %s to %s", was.Kind, now.Kind))
	}
	r.compareArguments(path, was.Arguments, now.Arguments)
	r.compareFlags(path, was.Flags, now.Flags)
	r.compareOutputs(path, was, now)
	r.compareExits(path, was.ExitCodes, now.ExitCodes)
	if was.Operation != now.Operation {
		r.add(OperationChanged, path, orNone(was.Operation), fmt.Sprintf("the operation whose schemas the command uses changed from %s to %s", orNone(was.Operation), orNone(now.Operation)))
	}
}

func (r *Report) compareArguments(path string, was, now []clikit.Argument) {
	for i, arg := range was {
		if i >= len(now) {
			r.add(ArgumentRemoved, path, arg.Name, fmt.Sprintf("operand %d (%s) is gone", i+1, arg.Binding))
			continue
		}
		if now[i].Binding != arg.Binding {
			r.add(ArgumentRemoved, path, arg.Name, fmt.Sprintf("operand %d binds %q, not %q", i+1, now[i].Binding, arg.Binding))
		}
		switch {
		case !arg.Required && now[i].Required:
			r.add(ArgumentRequired, path, now[i].Name, fmt.Sprintf("operand %d is now required", i+1))
		case arg.Required && !now[i].Required:
			r.add(Relaxed, path, now[i].Name, fmt.Sprintf("operand %d is no longer required", i+1))
		}
	}
	for i := len(was); i < len(now); i++ {
		if now[i].Required {
			r.add(ArgumentRequired, path, now[i].Name, fmt.Sprintf("a new required operand %d (%s)", i+1, now[i].Binding))
		} else {
			r.add(ArgumentAdded, path, now[i].Name, fmt.Sprintf("a new optional operand %d (%s)", i+1, now[i].Binding))
		}
	}
}

func (r *Report) compareFlags(path string, was, now []Flag) {
	heads := map[string]Flag{}
	for _, flag := range now {
		heads[flag.Name] = flag
	}
	bases := map[string]bool{}
	for _, old := range was {
		bases[old.Name] = true
		name := "--" + old.Name
		flag, kept := heads[old.Name]
		if !kept {
			r.add(FlagRemoved, path, name, "the head has no flag "+name)
			continue
		}
		if old.Shorthand != "" && flag.Shorthand != old.Shorthand {
			r.add(FlagRemoved, path, "-"+old.Shorthand, fmt.Sprintf("the shorthand of %s is %s, not -%s", name, orNone(dash(flag.Shorthand)), old.Shorthand))
		}
		if old.Shorthand == "" && flag.Shorthand != "" {
			r.add(FlagAdded, path, "-"+flag.Shorthand, "a new shorthand of "+name)
		}
		if flag.Type != old.Type {
			r.add(FlagTypeChanged, path, name, fmt.Sprintf("the type changed from %s to %s", old.Type, flag.Type))
		}
		if flag.Default != old.Default {
			r.add(FlagDefaultChanged, path, name, fmt.Sprintf("the default changed from %q to %q", old.Default, flag.Default))
		}
		switch {
		case !old.Required && flag.Required:
			r.add(FlagRequired, path, name, "the flag is now required")
		case old.Required && !flag.Required:
			r.add(Relaxed, path, name, "the flag is no longer required")
		}
		r.compareValues(path, name, old.Values, flag.Values)
	}
	for _, flag := range now {
		if bases[flag.Name] {
			continue
		}
		name := "--" + flag.Name
		if flag.Required {
			r.add(FlagRequired, path, name, "a new required flag")
		} else {
			r.add(FlagAdded, path, name, "a new optional flag")
		}
	}
}

func (r *Report) compareValues(path, name string, was, now []string) {
	switch {
	case len(was) == 0 && len(now) == 0:
	case len(was) == 0:
		r.add(ValuesNarrowed, path, name, fmt.Sprintf("the flag took any value and now takes only %s", strings.Join(now, ", ")))
	case len(now) == 0:
		r.add(Relaxed, path, name, "the flag took only "+strings.Join(was, ", ")+" and now takes any value")
	default:
		for _, value := range was {
			if !slices.Contains(now, value) {
				r.add(ValuesNarrowed, path, name+"="+value, fmt.Sprintf("the head no longer accepts %s; it accepts %s", value, strings.Join(now, ", ")))
			}
		}
		for _, value := range now {
			if !slices.Contains(was, value) {
				r.add(ValuesAdded, path, name+"="+value, "a new accepted value")
			}
		}
	}
}

func (r *Report) compareOutputs(path string, was, now *Command) {
	before, after := outputFields(was), outputFields(now)
	for _, field := range sortedKeys(before) {
		typ, kept := after[field]
		switch {
		case !kept:
			r.add(OutputFieldRemoved, path, field, "the output no longer has this field")
		case before[field] != nil && !reflect.DeepEqual(before[field], typ):
			r.add(OutputFieldRetyped, path, field, fmt.Sprintf("the type changed from %v to %v", before[field], orNone(typ)))
		}
	}
	for _, field := range sortedKeys(after) {
		if _, had := before[field]; !had {
			r.add(OutputFieldAdded, path, field, "a new output field")
		}
	}
}

func outputFields(command *Command) map[string]any {
	fields := map[string]any{}
	for _, field := range command.OutputFields {
		fields[field] = nil
	}
	walkSchema("", command.OutputSchema, fields)
	return fields
}

func walkSchema(prefix string, schema map[string]any, fields map[string]any) {
	if properties, ok := schema["properties"].(map[string]any); ok {
		for name, value := range properties {
			pointer := prefix + "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(name)
			field := pointer
			if prefix == "" {
				field = name
			}
			property, _ := value.(map[string]any)
			fields[field] = property["type"]
			walkSchema(pointer, property, fields)
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		walkSchema(prefix+"/*", items, fields)
	}
}

func (r *Report) compareExits(path string, was, now []clikit.Exit) {
	heads := map[int]string{}
	for _, exit := range now {
		heads[exit.Code] = exit.Meaning
	}
	bases := map[int]bool{}
	for _, exit := range was {
		bases[exit.Code] = true
		code := strconv.Itoa(exit.Code)
		meaning, kept := heads[exit.Code]
		switch {
		case !kept:
			r.add(ExitCodeChanged, path, code, fmt.Sprintf("the head no longer declares exit %d (%s)", exit.Code, exit.Meaning))
		case exit.Code > clikit.BadUsage && meaning != exit.Meaning:
			r.add(ExitCodeChanged, path, code, fmt.Sprintf("exit %d meant %q and now means %q", exit.Code, exit.Meaning, meaning))
		}
	}
	for _, exit := range now {
		if !bases[exit.Code] {
			r.add(ExitCodeChanged, path, strconv.Itoa(exit.Code), fmt.Sprintf("the head newly declares exit %d (%s)", exit.Code, exit.Meaning))
		}
	}
}

func sortedKeys(fields map[string]any) []string {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func orNone(value any) string {
	if value == nil || value == "" {
		return "none"
	}
	return fmt.Sprint(value)
}

func dash(shorthand string) string {
	if shorthand == "" {
		return ""
	}
	return "-" + shorthand
}

func short(digest string) string {
	if len(digest) > 12 {
		return digest[:12]
	}
	return orNone(digest)
}
