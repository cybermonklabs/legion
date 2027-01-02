package compat

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Class is the class of a migration row (parent R5).
type Class string

const (
	// Unchanged means the old form still runs.
	Unchanged Class = "unchanged"
	// Retired means the old form exits 2 and names its new form.
	Retired Class = "retired"
	// Split means the old form exits 2 and names each new form.
	Split Class = "split"
	// RetiredName means the old form is a call of an executable that no longer ships; its new
	// forms name the program's calls that do its work.
	RetiredName Class = "retired name"
)

// Row is one row of a program's migration table.
type Row struct {
	Old   string
	Class Class
	New   []string
	Note  string
	Names []Key
}

// TableOf returns the migration table that the catalogue lists, with the changes each row names.
func TableOf(c *Catalogue) []Row {
	if len(c.Migration) == 0 {
		return nil
	}
	rows := make([]Row, 0, len(c.Migration))
	for _, row := range c.Migration {
		var names []Key
		for _, text := range row.Names {
			key, err := ParseKey(text)
			if err != nil {
				key = Key{Kind: Kind(text)}
			}
			names = append(names, key)
		}
		rows = append(rows, Row{Old: row.Old, Class: Class(row.Class), New: slices.Clone(row.New), Note: row.Note, Names: names})
	}
	return rows
}

// CheckTable compares the head's catalogue with the program's migration table, the baseline
// before the program's first Go release. With a nil table it checks the table that the catalogue
// lists, the one the program refuses old forms by; a table given beside a catalogue that lists one
// must hold the same rows. Each new form of a retired or split row must name a command, not a
// group, and be a whole call that the command accepts: each flag exists, a flag with listed values
// gets one of them, each --fields selection is a declared output field, the operands fit, and each
// required flag and operand is given. A form with optional [parts] is checked with and without
// each part. The old form of an unchanged row must still be such a call, or a call of the root's
// own -h, --help or --version. A command that no row names has no baseline yet, so every change to
// it is free. A change that breaks a form is never named by a row: the row itself is what the head
// must keep, so the fix is the head or the row.
func CheckTable(head *Catalogue, table []Row) Report {
	if table == nil {
		table = TableOf(head)
	}
	report := Report{Program: head.Program, Baseline: "the migration table", Head: head.ContractDigest, Rows: len(table)}
	report.Problems = append(rowProblems(head.Program, table), tableProblems(head, table)...)
	for i, row := range table {
		forms := row.New
		if row.Class == Unchanged {
			forms = []string{row.Old}
		}
		var expanded []string
		for _, form := range forms {
			expanded = append(expanded, optionalForms(form)...)
		}
		for _, form := range expanded {
			source := fmt.Sprintf("row %d (%s %q), form %q", i+1, row.Class, row.Old, form)
			changes := checkForm(head.Program, head, form, row.Class != Unchanged)
			verdict := "accepted"
			if words := strings.Fields(form); len(changes) == 0 && len(words) > 1 && strings.HasPrefix(words[1], "-") {
				verdict = "accepted as a flag that clikit gives every root; the catalogue lists no root command"
			}
			if len(changes) > 0 {
				verdict = "NOT ACCEPTED"
			}
			report.Checked = append(report.Checked, source+": "+verdict)
			for _, change := range changes {
				change.Source, change.Row = source, -1
				report.Breaking = append(report.Breaking, change)
			}
		}
	}
	return report
}

func tableProblems(head *Catalogue, table []Row) []string {
	listed := TableOf(head)
	if len(listed) == 0 {
		return nil
	}
	var problems []string
	for i := range max(len(table), len(listed)) {
		switch {
		case i >= len(table):
			problems = append(problems, fmt.Sprintf("row %d (%q): the catalogue's migration table lists it, and the table given does not", i+1, listed[i].Old))
		case i >= len(listed):
			problems = append(problems, fmt.Sprintf("row %d (%q): the table given holds it, and the catalogue's migration table does not", i+1, table[i].Old))
		case table[i].Old != listed[i].Old || table[i].Class != listed[i].Class || !slices.Equal(table[i].New, listed[i].New) || table[i].Note != listed[i].Note:
			problems = append(problems, fmt.Sprintf("row %d (%q): the table given differs from the catalogue's migration table", i+1, table[i].Old))
		}
	}
	return problems
}

func optionalForms(form string) []string {
	start := strings.Index(form, "[")
	end := strings.Index(form, "]")
	if start < 0 || end < start {
		return []string{form}
	}
	var out []string
	for _, rest := range optionalForms(form[end+1:]) {
		out = append(out, strings.Join(strings.Fields(form[:start]+" "+rest), " "), strings.Join(strings.Fields(form[:start]+" "+form[start+1:end]+" "+rest), " "))
	}
	return out
}

var placeholder = regexp.MustCompile(`^[A-Z][A-Z0-9_]*(\.\.\.)?$`)

// checkForm parses form with a fresh Cobra tree built from the head's catalogue, as the head parses a
// call: pflag reads each flag by its type, a placeholder value stands for a value the flag accepts,
// and the operands meet the runtime's rule (clikit.CheckOperands).
func checkForm(program string, head *Catalogue, form string, leaf bool) []Change {
	words := strings.Fields(form)
	if len(words) == 0 || words[0] != program {
		return []Change{{Key: Key{PathRemoved, strings.Join(words, " "), ""}, Detail: "the form does not start with " + program}}
	}
	root, commands := formTree(head)
	found, rest, _ := root.Find(words[1:])
	command := commands[found]
	path := strings.TrimSpace(strings.TrimPrefix(found.CommandPath(), root.Name()))
	var changes []Change
	add := func(kind Kind, subject, detail string) {
		changes = append(changes, Change{Key: Key{kind, path, subject}, Detail: detail})
	}
	if err := found.ParseFlags(rest); err != nil {
		add(flagChange(err))
		return changes
	}
	operands := found.Flags().Args()
	switch {
	case found == root || found.Name() == "help" && found.Parent() == root:
		if found == root && len(operands) > 0 {
			return []Change{{Key: Key{PathRemoved, strings.Join(operands, " "), ""}, Detail: "the form names no command of the head"}}
		}
		return nil
	case command == nil || command.Kind == clikit.Group:
		if len(operands) > 0 {
			return []Change{{Key: Key{PathRemoved, path + " " + operands[0], ""}, Detail: "the head's group " + path + " has no command " + operands[0]}}
		}
		if leaf {
			add(PathRemoved, "", "the form names a group of the head, not a command")
		}
		return changes
	}
	if fields := found.Flags().Lookup("fields"); fields != nil && fields.Changed {
		for _, field := range strings.Split(fields.Value.String(), ",") {
			if !placeholder.MatchString(field) && clikit.ValidateFields(field, command.OutputFields) != nil {
				add(OutputFieldRemoved, field, "the form selects a field that the head's output does not declare")
			}
		}
	}
	for _, flag := range command.Flags {
		if flag.Required && !found.Flags().Changed(flag.Name) {
			add(FlagRequired, "--"+flag.Name, "the head requires --"+flag.Name+", and the form does not give it")
		}
	}
	if err := clikit.CheckOperands(found, operands, command.Arguments); err != nil {
		switch {
		case len(command.Arguments) == 0:
			add(ArgumentRemoved, operands[0], err.Error())
		case len(operands) == 0:
			add(ArgumentRequired, command.Arguments[0].Name, err.Error())
		default:
			add(ArgumentRemoved, operands[len(operands)-1], err.Error())
		}
	}
	return changes
}

func flagChange(err error) (Kind, string, string) {
	var unknown *pflag.NotExistError
	var missing *pflag.ValueRequiredError
	var invalid *pflag.InvalidValueError
	var narrowed *narrowedError
	switch {
	case errors.As(err, &unknown) && unknown.GetSpecifiedShortnames() != "":
		return FlagRemoved, "-" + unknown.GetSpecifiedName(), "the form gives -" + unknown.GetSpecifiedName() + ", which the head does not take"
	case errors.As(err, &unknown):
		return FlagRemoved, "--" + unknown.GetSpecifiedName(), "the form gives --" + unknown.GetSpecifiedName() + ", which the head does not take"
	case errors.As(err, &missing):
		name := "--" + missing.GetFlag().Name
		return FlagTypeChanged, name, "the head's " + name + " takes a " + missing.GetFlag().Value.Type() + " value, and the form gives none"
	case errors.As(err, &narrowed):
		return ValuesNarrowed, "--" + narrowed.name + "=" + narrowed.text, "the head accepts only " + strings.Join(narrowed.values, ", ")
	case errors.As(err, &invalid):
		name := "--" + invalid.GetFlag().Name
		return FlagTypeChanged, name, "the head's " + name + " takes a " + invalid.GetFlag().Value.Type() + " value, and the form gives " + invalid.GetValue()
	}
	return FlagRemoved, "", "the head's flags do not parse the form: " + err.Error()
}

type narrowedError struct {
	name, text string
	values     []string
}

func (e *narrowedError) Error() string {
	return fmt.Sprintf("--%s takes one of %s, not %s", e.name, strings.Join(e.values, ", "), e.text)
}

type formValue struct {
	name   string
	typed  pflag.Value
	values []string
	sample string
}

func (v *formValue) String() string { return v.typed.String() }

func (v *formValue) Type() string { return v.typed.Type() }

func (v *formValue) Set(text string) error {
	if placeholder.MatchString(text) {
		text = v.sample
	}
	if err := v.typed.Set(text); err != nil {
		return err
	}
	if len(v.values) > 0 && !slices.Contains(v.values, text) {
		return &narrowedError{name: v.name, text: text, values: v.values}
	}
	return nil
}

func typedValue(kind string) (pflag.Value, string) {
	scratch := pflag.NewFlagSet("", pflag.ContinueOnError)
	sample := "0"
	switch kind {
	case "bool":
		scratch.Bool("v", false, "")
		sample = "true"
	case "int":
		scratch.Int("v", 0, "")
	case "int8", "int16", "int32":
		scratch.Int32("v", 0, "")
	case "int64":
		scratch.Int64("v", 0, "")
	case "uint", "uint8", "uint16", "uint32", "uint64":
		scratch.Uint64("v", 0, "")
	case "float32", "float64":
		scratch.Float64("v", 0, "")
	case "duration":
		scratch.Duration("v", 0, "")
		sample = "1s"
	case "count":
		scratch.Count("v", "")
	case "intSlice":
		scratch.IntSlice("v", nil, "")
	case "stringSlice":
		scratch.StringSlice("v", nil, "")
		sample = "x"
	case "stringArray":
		scratch.StringArray("v", nil, "")
		sample = "x"
	default:
		scratch.String("v", "", "")
		sample = "x"
	}
	return scratch.Lookup("v").Value, sample
}

func formTree(head *Catalogue) (*cobra.Command, map[*cobra.Command]*Command) {
	anyArgs := func(*cobra.Command, []string) error { return nil }
	run := func(*cobra.Command, []string) {}
	root := &cobra.Command{Use: head.Program, Args: anyArgs, Run: run}
	root.Flags().BoolP("help", "h", false, "")
	root.Flags().Bool("version", false, "")
	root.AddCommand(&cobra.Command{Use: "help", Args: anyArgs, Run: run})
	commands := map[*cobra.Command]*Command{}
	child := func(parent *cobra.Command, name string) *cobra.Command {
		for _, cmd := range parent.Commands() {
			if cmd.Name() == name {
				return cmd
			}
		}
		cmd := &cobra.Command{Use: name, Args: anyArgs, Run: run}
		parent.AddCommand(cmd)
		return cmd
	}
	for i := range head.Commands {
		command := &head.Commands[i]
		if len(command.Path) == 0 {
			continue
		}
		cmd := root
		for _, word := range command.Path {
			cmd = child(cmd, word)
		}
		commands[cmd] = command
		for _, flag := range command.Flags {
			typed, sample := typedValue(flag.Type)
			if len(flag.Values) > 0 {
				sample = flag.Values[0]
			}
			added := cmd.Flags().VarPF(&formValue{name: flag.Name, typed: typed, values: flag.Values, sample: sample}, flag.Name, flag.Shorthand, "")
			if typed.Type() == "bool" {
				added.NoOptDefVal = "true"
			}
		}
		if cmd.Flags().Lookup("help") == nil {
			cmd.Flags().Bool("help", false, "")
		}
	}
	return root, commands
}

func rowProblems(program string, table []Row) []string {
	var problems []string
	add := func(i int, row Row, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("row %d (%q): ", i+1, row.Old)+fmt.Sprintf(format, args...))
	}
	seen := map[string]int{}
	for i, row := range table {
		old := strings.Fields(row.Old)
		if len(old) == 0 || old[0] != program && row.Class != RetiredName {
			add(i, row, "the old form does not start with %s", program)
		}
		if first, ok := seen[strings.Join(old, " ")]; ok {
			add(i, row, "row %d has the same old form", first+1)
		}
		seen[strings.Join(old, " ")] = i
		switch row.Class {
		case Unchanged:
			if len(row.New) != 0 {
				add(i, row, "an unchanged row names new forms %q", row.New)
			}
			if len(row.Names) != 0 {
				add(i, row, "an unchanged row names breaking changes %v; an unchanged form accepts none", row.Names)
			}
		case Retired:
			if len(row.New) == 0 && strings.TrimSpace(row.Note) == "" {
				add(i, row, "a retired row names no new form and no note")
			}
		case RetiredName:
			if len(row.New) == 0 {
				add(i, row, "a retired-name row names no new form")
			}
		case Split:
			if len(row.New) < 2 {
				add(i, row, "a split row names %d new forms, want at least 2", len(row.New))
			}
		default:
			add(i, row, "unknown class %q", row.Class)
		}
		for _, name := range row.Names {
			path := strings.Fields(name.Path)
			if len(old) < len(path)+1 || !slices.Equal(old[1:len(path)+1], path) {
				add(i, row, "it names %s, but its old form is not a form of %q", name, name.Path)
			}
			if !slices.Contains(kinds, name.Kind) {
				add(i, row, "it names %q, which is no change key", name.String())
			} else if !name.Kind.Breaking() {
				add(i, row, "it names %s, which is not a breaking change", name)
			}
		}
	}
	return problems
}

func (r *Report) name(table []Row) {
	for i := range r.Breaking {
		r.Breaking[i].Row = slices.IndexFunc(table, func(row Row) bool { return slices.Contains(row.Names, r.Breaking[i].Key) })
	}
}
