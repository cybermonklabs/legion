package compat

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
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
	// Old is the form that the row maps, as a command line that starts with the program name.
	Old   string
	Class Class
	// New holds the new forms of a retired or split row, each a whole call that starts with the
	// program name. An operand or a value in capitals, such as SESSION or FILE, is a placeholder.
	New []string
	// Note says what the new forms alone do not, such as where a call with no new form goes.
	Note string
	// Names lists each breaking change, against a released catalogue, that the row accepts. A
	// breaking change passes the diff only when a row lists its Key. Each key's path is a path of
	// the old form, and an unchanged row names nothing.
	Names []Key
}

// TableOf returns the migration table that the catalogue lists, as rows with no Names.
func TableOf(c *Catalogue) []Row {
	if len(c.Migration) == 0 {
		return nil
	}
	rows := make([]Row, 0, len(c.Migration))
	for _, row := range c.Migration {
		rows = append(rows, Row{Old: row.Old, Class: Class(row.Class), New: slices.Clone(row.New), Note: row.Note})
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
	commands := index(head)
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
			changes := checkForm(head.Program, commands, form, row.Class != Unchanged)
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

// tableProblems compares a table with the one the catalogue lists, when it lists one: the old
// form, class, new forms and note of each row, in order.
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

// optionalForms gives a form with and without each optional [part], every mix of them, in the
// order of the parts. A form with no [part] is itself.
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

var rootFlags = []string{"-h", "--help", "--version"}

// checkForm reads a form as cobra and pflag read a call: the longest run of words after the
// program name that is a command path, then flags (--name, --name=value, -x, -xVALUE) and
// operands, with -- ending the flags and a lone - as an operand.
func checkForm(program string, commands map[string]*Command, form string, leaf bool) []Change {
	words := strings.Fields(form)
	if len(words) == 0 || words[0] != program {
		return []Change{{Key: Key{PathRemoved, strings.Join(words, " "), ""}, Detail: "the form does not start with " + program}}
	}
	var command *Command
	end := 0
	for k := 1; k < len(words) && !strings.HasPrefix(words[k], "-"); k++ {
		if found := commands[strings.Join(words[1:k+1], " ")]; found != nil {
			command, end = found, k
		}
	}
	rest := words[end+1:]
	if command == nil {
		for _, word := range rest {
			if !slices.Contains(rootFlags, word) {
				var path []string
				for _, word := range rest {
					if strings.HasPrefix(word, "-") {
						break
					}
					path = append(path, word)
				}
				return []Change{{Key: Key{PathRemoved, strings.Join(path, " "), ""}, Detail: "the form names no command of the head"}}
			}
		}
		return nil
	}
	path := strings.Join(command.Path, " ")
	var changes []Change
	add := func(kind Kind, subject, detail string) {
		changes = append(changes, Change{Key: Key{kind, path, subject}, Detail: detail})
	}
	if command.Kind == clikit.Group && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		return []Change{{Key: Key{PathRemoved, path + " " + rest[0], ""}, Detail: "the head's group " + path + " has no command " + rest[0]}}
	}
	if leaf && command.Kind == clikit.Group {
		add(PathRemoved, "", "the form names a group of the head, not a command")
		return changes
	}
	given := map[string]bool{}
	var operands []string
	value := func(flag *Flag, text string) {
		given[flag.Name] = true
		name := "--" + flag.Name
		if len(flag.Values) > 0 && !placeholder.MatchString(text) && !slices.Contains(flag.Values, text) {
			add(ValuesNarrowed, name+"="+text, "the head accepts only "+strings.Join(flag.Values, ", "))
		}
		if flag.Name == "fields" {
			for _, field := range strings.Split(text, ",") {
				if !placeholder.MatchString(field) && clikit.ValidateFields(field, command.OutputFields) != nil {
					add(OutputFieldRemoved, field, "the form selects a field that the head's output does not declare")
				}
			}
		}
	}
	for i := 0; i < len(rest); i++ {
		word := rest[i]
		switch {
		case word == "--":
			operands = append(operands, rest[i+1:]...)
			i = len(rest)
		case strings.HasPrefix(word, "--"):
			name, text, hasText := strings.Cut(word[2:], "=")
			flag := command.Flag(name)
			if flag == nil {
				add(FlagRemoved, "--"+name, "the form gives --"+name+", which the head does not take")
				continue
			}
			if !hasText && flag.Type != "bool" {
				if i+1 == len(rest) {
					add(FlagTypeChanged, "--"+name, "the head's --"+name+" takes a "+flag.Type+" value, and the form gives none")
					continue
				}
				i++
				text = rest[i]
			}
			value(flag, text)
		case strings.HasPrefix(word, "-") && word != "-":
			for j := 1; j < len(word); j++ {
				flag := shorthand(command, word[j:j+1])
				if flag == nil {
					add(FlagRemoved, "-"+word[j:j+1], "the form gives -"+word[j:j+1]+", which the head does not take")
					break
				}
				if flag.Type == "bool" {
					given[flag.Name] = true
					continue
				}
				text := word[j+1:]
				if text == "" && i+1 < len(rest) {
					i++
					text = rest[i]
				}
				value(flag, text)
				break
			}
		default:
			operands = append(operands, word)
		}
	}
	for _, flag := range command.Flags {
		if flag.Required && !given[flag.Name] {
			add(FlagRequired, "--"+flag.Name, "the head requires --"+flag.Name+", and the form does not give it")
		}
	}
	for i, arg := range command.Arguments {
		if arg.Required && i >= len(operands) {
			add(ArgumentRequired, arg.Name, fmt.Sprintf("the head requires operand %d (%s), and the form does not give it", i+1, arg.Binding))
		}
	}
	variadic := len(command.Arguments) > 0 && strings.HasSuffix(command.Arguments[len(command.Arguments)-1].Name, "...")
	if len(operands) > len(command.Arguments) && !variadic {
		add(ArgumentRemoved, operands[len(command.Arguments)], fmt.Sprintf("the form gives %d operands, and the head takes %d", len(operands), len(command.Arguments)))
	}
	return changes
}

func shorthand(command *Command, letter string) *Flag {
	for i := range command.Flags {
		if command.Flags[i].Shorthand == letter {
			return &command.Flags[i]
		}
	}
	return nil
}

// rowProblems checks the shape of each row: a known class, the count of new forms that the class
// needs, old forms that start with the program name (a retired name names another executable),
// one row for each old form, and names only on a row that is not unchanged and only for a path of
// its old form. A retired row with no new form needs a note that says where the call goes, such
// as "the new form of the rest of the call".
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
			if !name.Kind.Breaking() {
				add(i, row, "it names %s, which is not a breaking change", name)
			}
		}
	}
	return problems
}

// name gives each breaking change the first row that lists its Key.
func (r *Report) name(table []Row) {
	for i := range r.Breaking {
		r.Breaking[i].Row = slices.IndexFunc(table, func(row Row) bool { return slices.Contains(row.Names, r.Breaking[i].Key) })
	}
}
