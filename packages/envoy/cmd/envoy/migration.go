package main

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	unchanged   = clikit.MigrationUnchanged
	retired     = clikit.MigrationRetired
	split       = clikit.MigrationSplit
	retiredName = clikit.MigrationRetiredName
)

const sourceNote = "The new form of the rest of the call, without --source envoy. Every message has source agent."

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

var sessionTarget = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type oldCall struct {
	table map[string]clikit.MigrationRow
	rows  []clikit.MigrationRow
	rest  *clikit.MigrationRow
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

func retiredCommand(table []clikit.MigrationRow) func(string) *cobra.Command {
	return func(first string) *cobra.Command {
		plantRead("retired")
		var rows func(*oldCall, []string) error
		switch first {
		case "ps":
			rows = psRows
		case "send", "notify":
			rows = func(call *oldCall, words []string) error { return sendRows(call, first, words) }
		case "broadcast":
			rows = broadcastRows
		case "config-path", "config-check", "bearer-check", "seed-check":
			rows = func(call *oldCall, _ []string) error { return plainRows(call, table, first) }
		default:
			return nil
		}
		return &cobra.Command{
			Use: first, Short: "A retired form of the old envoy; the call names its new form", DisableFlagParsing: true,
			Args: func(_ *cobra.Command, words []string) error {
				plantRead("migration")
				call := newOldCall(table)
				if err := rows(&call, words); err != nil {
					return err
				}
				return call.refusal(first)
			},
			RunE: func(*cobra.Command, []string) error { return nil },
		}
	}
}

func psRows(call *oldCall, words []string) error {
	flags := pflag.NewFlagSet("ps", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.ParseErrorsAllowlist.UnknownFlags = true
	for _, name := range []string{"json", "local", "sub-agents", "subagents"} {
		flags.Bool(name, false, "")
	}
	call.take("envoy ps")
	err := flags.ParseAll(words, func(flag *pflag.Flag, value string) error {
		if value == "true" {
			call.take("envoy ps --" + flag.Name)
		}
		return flags.Set(flag.Name, value)
	})
	if err != nil || flags.NArg() > 0 {
		call.take("envoy ps WORD")
	}
	return nil
}

const sourceRefusal = "Remove --source. Envoy sends every message as source agent."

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

func broadcastRows(call *oldCall, words []string) error {
	flags := pflag.NewFlagSet("broadcast", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.SetInterspersed(false)
	flags.Bool("all-machines", false, "")
	flags.String("machine", "", "")
	flags.Bool("untitled", false, "")
	flags.String("dir", "", "")
	flags.BoolP("dry-run", "n", false, "")
	flags.String("message-file", "", "")
	machine := -1
	selectMachine := func(old string) {
		if machine >= 0 {
			call.rows = slices.Delete(call.rows, machine, machine+1)
		}
		machine = len(call.rows)
		call.take(old)
	}
	err := flags.ParseAll(words, func(flag *pflag.Flag, value string) error {
		switch flag.Name {
		case "all-machines":
			selectMachine("envoy broadcast --all-machines")
		case "machine":
			selectMachine("envoy broadcast --machine ID")
		case "dir":
			call.take("envoy broadcast --dir SUBSTR")
		case "message-file":
			if value == "-" {
				call.take("envoy broadcast --message-file -")
			} else {
				call.take("envoy broadcast --message-file PATH")
			}
		default:
			call.take("envoy broadcast --" + flag.Name)
		}
		return flags.Set(flag.Name, value)
	})
	if err != nil {
		return clikit.Usage("The old envoy broadcast refused an option of this call as unknown.", "Run envoy session broadcast --help for the flags of its new form.")
	}
	switch {
	case flags.NArg() > 0 && flags.ArgsLenAtDash() == 0:
		call.take("envoy broadcast -- WORD...")
	case flags.NArg() > 0 || len(call.rows) == 0:
		call.take("envoy broadcast WORD...")
	}
	return nil
}

func roleRows(call *oldCall, asJSON bool, args []string) {
	switch {
	case len(args) != 1:
	case asJSON:
		call.take("envoy role --json ROLE")
	default:
		call.take("envoy role ROLE")
	}
}

const noRole = "envoy role names no ROLE. Use envoy role view ROLE to look up a role, or envoy help role for the role commands."

func groupRefusal(root *cobra.Command, table []clikit.MigrationRow) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if cmd.Parent() != root || cmd.Name() != "role" {
			return nil
		}
		call := newOldCall(table)
		asJSON, _ := cmd.Flags().GetBool("json")
		roleRows(&call, asJSON, args)
		if len(call.rows) == 0 {
			return nil
		}
		return call.refusal("role")
	}
}

func plainRows(call *oldCall, table []clikit.MigrationRow, first string) error {
	for _, row := range table {
		if words := strings.Fields(row.Old); row.Class != retiredName && len(words) > 1 && words[0] == "envoy" && words[1] == first {
			call.rows = append(call.rows, row)
			return nil
		}
	}
	return nil
}

func retireSource(cmd *cobra.Command, table []clikit.MigrationRow) {
	cmd.Flags().String("source", "", "")
	_ = cmd.Flags().MarkHidden("source")
	args := cmd.Args
	cmd.Args = func(cmd *cobra.Command, words []string) error {
		if source := cmd.Flags().Lookup("source"); source.Changed {
			if source.Value.String() != "envoy" {
				return clikit.Usage("Unknown flag --source. Envoy sends every message as source agent.")
			}
			return clikit.Usage("Remove --source envoy: every message has source agent. Use: " + formWithoutSource(cmd, words, table))
		}
		if args != nil {
			return args(cmd, words)
		}
		return nil
	}
}

func formWithoutSource(cmd *cobra.Command, words []string, table []clikit.MigrationRow) string {
	form := []string{cmd.CommandPath()}
	operands := strings.Fields(cmd.Use)[1:]
	for i := range min(len(words), len(operands)) {
		form = append(form, operands[i])
	}
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		if flag.Name == "source" {
			return
		}
		form = append(form, "--"+flag.Name)
		if flag.Value.Type() != "bool" {
			form = append(form, valuePlaceholder(flag, table))
		}
	})
	return strings.Join(form, " ")
}

func valuePlaceholder(flag *pflag.Flag, table []clikit.MigrationRow) string {
	if flag.Value.String() == "-" {
		return "-"
	}
	for _, row := range table {
		for _, form := range row.New {
			words := strings.Fields(form)
			if at := slices.Index(words, "--"+flag.Name); at >= 0 && at+1 < len(words) && placeholderWord.MatchString(words[at+1]) {
				return words[at+1]
			}
		}
	}
	return "VALUE"
}

var placeholderWord = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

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

func splitForm(form string) (string, []string) {
	words := strings.Fields(form)
	end := 0
	for end < len(words) && !strings.HasPrefix(words[end], "-") && strings.ToUpper(words[end]) != words[end] {
		end++
	}
	return strings.Join(words[:end], " "), words[end:]
}
