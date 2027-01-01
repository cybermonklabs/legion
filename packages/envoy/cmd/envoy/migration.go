package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

const (
	unchanged   = clikit.MigrationUnchanged
	retired     = clikit.MigrationRetired
	split       = clikit.MigrationSplit
	retiredName = clikit.MigrationRetiredName
)

const sourceNote = "The new form of the rest of the call, without --source envoy. Every message has source agent."

// migration is the envoy migration table of spec v58 (INFRA-3469, Design "The envoy migration
// table"): one row for each row of the spec, in its order, with its class, its new forms in the
// order a refusal names them, and the rest of the row's text. help --json lists it, and
// refuseOldForm refuses each old form by it.
var migration = []clikit.MigrationRow{
	{Old: "bun packages/claude-envoy/bin/envoy-send.ts [--idempotency-key KEY] SESSION WORD...", Class: retiredName, New: []string{"envoy session send SESSION --message-file - [--idempotency-key KEY]"}, Note: "No executable named envoy-send ships, so a shell answers 127."},
	{Old: "envoy help", Class: unchanged, Note: "Help on stdout, exit 0."},
	{Old: "envoy -h", Class: unchanged, Note: "Help, exit 0."},
	{Old: "envoy --help", Class: unchanged, Note: "Help, exit 0."},
	{Old: "envoy ps", Class: retired, New: []string{"envoy session list"}},
	{Old: "envoy ps --json", Class: retired, New: []string{"envoy session list --json"}, Note: "One page keeps the bare JSON array."},
	{Old: "envoy ps --local", Class: retired, New: []string{"envoy session list --local"}},
	{Old: "envoy ps --sub-agents", Class: retired, New: []string{"envoy session list --subagents"}},
	{Old: "envoy ps --subagents", Class: retired, New: []string{"envoy session list --subagents"}},
	{Old: "envoy ps WORD", Class: retired, New: []string{"envoy session list"}},
	{Old: "envoy send SESSION WORD...", Class: split, New: []string{"envoy session send SESSION --message TEXT", "envoy topic publish TOPIC --message TEXT"}},
	{Old: "envoy send TOPIC WORD...", Class: split, New: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}},
	{Old: "envoy send --message-file PATH SESSION", Class: split, New: []string{"envoy session send SESSION --message-file PATH", "envoy topic publish TOPIC --message-file PATH"}},
	{Old: "envoy send --message-file PATH TOPIC", Class: split, New: []string{"envoy topic publish TOPIC --message-file PATH", "envoy session send SESSION --message-file PATH"}},
	{Old: "envoy send --message-file - SESSION", Class: split, New: []string{"envoy session send SESSION --message-file -", "envoy topic publish TOPIC --message-file -"}},
	{Old: "envoy send --message-file - TOPIC", Class: split, New: []string{"envoy topic publish TOPIC --message-file -", "envoy session send SESSION --message-file -"}},
	{Old: "envoy send --source envoy", Class: retired, Note: sourceNote},
	{Old: "envoy notify SESSION WORD...", Class: split, New: []string{"envoy session send SESSION --message TEXT", "envoy topic publish TOPIC --message TEXT"}},
	{Old: "envoy notify TOPIC WORD...", Class: split, New: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}},
	{Old: "envoy notify --message-file PATH SESSION", Class: split, New: []string{"envoy session send SESSION --message-file PATH", "envoy topic publish TOPIC --message-file PATH"}},
	{Old: "envoy notify --message-file PATH TOPIC", Class: split, New: []string{"envoy topic publish TOPIC --message-file PATH", "envoy session send SESSION --message-file PATH"}},
	{Old: "envoy notify --message-file - SESSION", Class: split, New: []string{"envoy session send SESSION --message-file -", "envoy topic publish TOPIC --message-file -"}},
	{Old: "envoy notify --message-file - TOPIC", Class: split, New: []string{"envoy topic publish TOPIC --message-file -", "envoy session send SESSION --message-file -"}},
	{Old: "envoy broadcast WORD...", Class: retired, New: []string{"envoy session broadcast --message TEXT"}},
	{Old: "envoy broadcast -- WORD...", Class: retired, New: []string{"envoy session broadcast --message TEXT"}},
	{Old: "envoy broadcast --message-file PATH", Class: retired, New: []string{"envoy session broadcast --message-file PATH"}},
	{Old: "envoy broadcast --message-file -", Class: retired, New: []string{"envoy session broadcast --message-file -"}},
	{Old: "envoy broadcast --all-machines", Class: retired, New: []string{"envoy session broadcast --all-machines"}},
	{Old: "envoy broadcast --machine ID", Class: retired, New: []string{"envoy session broadcast --machine ID"}},
	{Old: "envoy broadcast --untitled", Class: retired, New: []string{"envoy session broadcast --untitled"}},
	{Old: "envoy broadcast --dir SUBSTR", Class: retired, New: []string{"envoy session broadcast --dir SUBSTR"}},
	{Old: "envoy broadcast --dry-run", Class: retired, New: []string{"envoy session broadcast --dry-run"}},
	{Old: "envoy broadcast -n", Class: retired, New: []string{"envoy session broadcast --dry-run"}},
	{Old: "envoy role ROLE", Class: retired, New: []string{"envoy role view ROLE"}},
	{Old: "envoy role --json ROLE", Class: retired, New: []string{"envoy role view ROLE --json"}},
	{Old: "envoy config-path", Class: retired, New: []string{"envoy config view --fields path"}},
	{Old: "envoy config-check FILE", Class: retired, New: []string{"envoy config check --config FILE"}},
	{Old: "envoy bearer-check FILE", Class: retired, New: []string{"envoy config view --config FILE --fields bearer"}},
	{Old: "envoy seed-check FILE", Class: retired, New: []string{"envoy config view --config FILE --fields seed"}},
}

// sessionTarget is the script's test of a target: a lower-case UUID is a session, and any other
// target is a topic.
var sessionTarget = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// oldCall is the rows of the table that one call of an old form takes.
type oldCall struct {
	table map[string]clikit.MigrationRow
	rows  []clikit.MigrationRow
	// rest is the row whose new forms the refusal names for send and notify; the other rows of
	// the call add only their notes. With no rest, the new form combines the rows.
	rest *clikit.MigrationRow
}

func newOldCall(table []clikit.MigrationRow) oldCall {
	call := oldCall{table: map[string]clikit.MigrationRow{}}
	for _, row := range table {
		call.table[row.Old] = row
	}
	return call
}

func (c *oldCall) take(old string) {
	if row, ok := c.table[old]; ok {
		c.rows = append(c.rows, row)
	}
}

// refuseOldForm refuses a call of an old form that the table retires or splits, before any
// request: exit 2, each new form on its own line in the order of its row, then each note. A call
// of a form the table keeps, or of no old command, is not its business. The plain form envoy
// role ROLE is refused by groupRefusal instead.
func refuseOldForm(root *cobra.Command, table []clikit.MigrationRow, args []string) error {
	if len(args) == 0 {
		return nil
	}
	call := newOldCall(table)
	switch args[0] {
	case "ps":
		psRows(&call, args[1:])
	case "send", "notify":
		if err := sendRows(&call, args[0], args[1:]); err != nil {
			return err
		}
	case "broadcast":
		if err := broadcastRows(&call, args[1:]); err != nil {
			return err
		}
	case "role":
		// envoy role with no ROLE stays invalid and exits 2 (spec v58 line 1837), so the bare group
		// is refused rather than shown as help.
		if len(args) == 1 {
			return clikit.Usage("envoy role names no ROLE. Use envoy role view ROLE to look up a role, or envoy role --help for the role commands.")
		}
		// Without --json the call reaches the role group as a word it does not know, and
		// groupRefusal refuses it there; --json is no flag of the group, so that form is refused
		// here, before the flag reader refuses the flag alone.
		if !slices.Contains(args[1:], "--json") {
			return nil
		}
		roleRows(&call, root, args[1:])
	default:
		plainRows(&call, table, args)
	}
	if len(call.rows) == 0 && call.rest == nil {
		return nil
	}
	return call.refusal(args[0])
}

// psRows: ps takes any mix and order of --json, --local, and --sub-agents or --subagents, and
// ignores other words (spec line 1777).
func psRows(call *oldCall, args []string) {
	call.take("envoy ps")
	for _, arg := range args {
		switch arg {
		case "--json", "--local", "--sub-agents", "--subagents":
			call.take("envoy ps " + arg)
		default:
			call.take("envoy ps WORD")
		}
	}
}

// sourceRefusal refuses --source as an unknown flag: every message has source agent (spec v58
// R5), and line 1834 gives the old --source with a value other than envoy no row.
const sourceRefusal = "Remove --source. Envoy sends every message as source agent."

// sendRows: send takes --source envoy and --message-file P in any order before the target, and
// notify --message-file P (spec lines 1778 and 1779). The rest of the call picks the row whose
// forms the refusal names: its target, a session or a topic, and its body, a file, stdin or
// words. Any other --source is refused as an unknown flag (line 1834).
func sendRows(call *oldCall, command string, args []string) error {
	file := ""
	i := 0
flags:
	for i < len(args) {
		switch args[i] {
		case "--source":
			if command != "send" || i+1 >= len(args) || args[i+1] != "envoy" {
				return clikit.Usage(sourceRefusal)
			}
			call.take("envoy send --source envoy")
		case "--message-file":
			if i+1 < len(args) {
				file = args[i+1]
			}
		default:
			break flags
		}
		i += 2
	}
	target := "SESSION"
	if i < len(args) && !sessionTarget.MatchString(args[i]) {
		target = "TOPIC"
	}
	rest := "envoy " + command + " " + target + " WORD..."
	switch file {
	case "":
	case "-":
		rest = "envoy " + command + " --message-file - " + target
	default:
		rest = "envoy " + command + " --message-file PATH " + target
	}
	if row, ok := call.table[rest]; ok {
		call.rest = &row
	}
	return nil
}

// broadcastRows reads broadcast as the script's _envoy_broadcast does (spec line 1780): flags in
// any order, then -- and the words, or the words with no --; the first word that does not start
// with - ends the flags, and another word that starts with - before -- is an unknown option. Of
// --all-machines and --machine, the last one counts, as in the script.
func broadcastRows(call *oldCall, args []string) error {
	machine := -1
	selectMachine := func(old string) {
		if machine >= 0 {
			call.rows = slices.Delete(call.rows, machine, machine+1)
		}
		before := len(call.rows)
		call.take(old)
		machine = -1
		if len(call.rows) > before {
			machine = before
		}
	}
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--all-machines":
			selectMachine("envoy broadcast --all-machines")
		case arg == "--machine":
			selectMachine("envoy broadcast --machine ID")
			i++
		case arg == "--untitled", arg == "--dry-run", arg == "-n":
			call.take("envoy broadcast " + arg)
		case arg == "--dir":
			call.take("envoy broadcast --dir SUBSTR")
			i++
		case arg == "--message-file":
			if i+1 < len(args) && args[i+1] == "-" {
				call.take("envoy broadcast --message-file -")
			} else {
				call.take("envoy broadcast --message-file PATH")
			}
			i++
		case arg == "--":
			if i+1 < len(args) {
				call.take("envoy broadcast -- WORD...")
			}
			return nil
		case strings.HasPrefix(arg, "-"):
			return clikit.Usage(fmt.Sprintf("%s is no option of the old envoy broadcast, which refused it as an unknown option.", arg), "Run envoy session broadcast --help for the flags of its new form.")
		default:
			call.take("envoy broadcast WORD...")
			return nil
		}
	}
	return nil
}

// roleRows: role [--json] ROLE, --json before or after ROLE. Any other flag (--help among them),
// more than one word, no word, or a word that names a command of the role group is no form of
// the old role, so the new tree reads the call.
func roleRows(call *oldCall, root *cobra.Command, args []string) {
	asJSON := false
	var words []string
	for _, arg := range args {
		switch {
		case arg == "--json":
			asJSON = true
		case strings.HasPrefix(arg, "-"):
			return
		default:
			words = append(words, arg)
		}
	}
	if len(words) != 1 {
		return
	}
	if group, _, err := root.Find([]string{"role"}); err == nil {
		for _, child := range group.Commands() {
			if child.Name() == words[0] || slices.Contains(child.Aliases, words[0]) {
				return
			}
		}
	}
	if asJSON {
		call.take("envoy role --json ROLE")
	} else {
		call.take("envoy role ROLE")
	}
}

// groupRefusal is the program's GroupError. A word the role group does not know is the old form
// envoy role ROLE; clikit puts its refusal after the unknown-command problem and keeps cobra's
// suggestion, so a misspelt role subcommand still names the subcommand it may mean.
func groupRefusal(root *cobra.Command, table []clikit.MigrationRow) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if cmd.Parent() != root || cmd.Name() != "role" {
			return nil
		}
		call := newOldCall(table)
		roleRows(&call, root, args)
		if len(call.rows) == 0 {
			return nil
		}
		return call.refusal("role")
	}
}

// plainRows reads the rows with no form rule: the call's first word picks the row, the one whose
// words fit the call when several do. A placeholder fits any word.
func plainRows(call *oldCall, table []clikit.MigrationRow, args []string) {
	var picked *clikit.MigrationRow
	for i, row := range table {
		words := strings.Fields(row.Old)
		if row.Class == retiredName || len(words) < 2 || words[0] != "envoy" || words[1] != args[0] {
			continue
		}
		if picked == nil || len(words)-1 == len(args) {
			picked = &table[i]
		}
	}
	if picked != nil && picked.Class != unchanged {
		call.rows = append(call.rows, *picked)
	}
}

// refusal names the new forms of the call and the notes of its rows. A combined call's new form
// is the command path its rows share, then the further words of each row in the order of the
// call, each once (spec line 1775).
func (c *oldCall) refusal(command string) error {
	var forms, notes []string
	note := func(row clikit.MigrationRow) {
		if row.Note != "" && !slices.Contains(notes, row.Note) {
			notes = append(notes, row.Note)
		}
	}
	if c.rest != nil {
		forms = c.rest.New
		note(*c.rest)
		for _, row := range c.rows {
			note(row)
		}
	} else {
		path := ""
		var parts []string
		for _, row := range c.rows {
			note(row)
			if len(row.New) == 0 {
				continue
			}
			if len(c.rows) == 1 {
				forms = row.New
				break
			}
			rowPath, rest := splitForm(row.New[0])
			if path == "" {
				path = rowPath
			}
			if part := strings.Join(rest, " "); part != "" && !slices.Contains(parts, part) {
				parts = append(parts, part)
			}
		}
		if path != "" {
			forms = []string{strings.Join(append([]string{path}, parts...), " ")}
		}
	}
	header := fmt.Sprintf("The old command envoy %s is retired. Use its new form:", command)
	if len(forms) > 1 {
		header = fmt.Sprintf("The old command envoy %s is split. Use the new form for your target, named first:", command)
	}
	refusal := clikit.Usage(header)
	refusal.Problem.Hint = strings.Join(slices.Concat(forms, notes), "\n")
	return refusal
}

// splitForm splits a new form into its command path and the words after it: the path ends at the
// first flag or placeholder.
func splitForm(form string) (string, []string) {
	words := strings.Fields(form)
	end := 0
	for end < len(words) && !strings.HasPrefix(words[end], "-") && strings.ToUpper(words[end]) != words[end] {
		end++
	}
	return strings.Join(words[:end], " "), words[end:]
}
