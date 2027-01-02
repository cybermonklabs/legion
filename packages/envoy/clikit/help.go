package clikit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// CatalogueSchema identifies the command contract format.
const CatalogueSchema = "legion-cli-catalogue/v1"

type flagContract struct {
	Name      string   `json:"name"`
	Shorthand string   `json:"shorthand,omitempty"`
	Type      string   `json:"type"`
	Default   string   `json:"default"`
	Required  bool     `json:"required"`
	Values    []string `json:"values,omitempty"`
	FileForm  string   `json:"file_form,omitempty"`
	Help      string   `json:"description"`
}

type commandContract struct {
	Path         []string       `json:"path"`
	Kind         Kind           `json:"kind"`
	Right        Right          `json:"right"`
	Source       string         `json:"source"`
	Summary      string         `json:"summary"`
	Usage        string         `json:"usage"`
	Description  string         `json:"description"`
	Arguments    []Argument     `json:"arguments"`
	Flags        []flagContract `json:"flags"`
	Input        string         `json:"input"`
	Output       string         `json:"output"`
	OutputFields []string       `json:"output_fields,omitempty"`
	OutputSchema map[string]any `json:"output_schema,omitempty"`
	Operation    string         `json:"operation,omitempty"`
	ExitCodes    []Exit         `json:"exit_codes"`
	Authority    string         `json:"authority"`
	Examples     []Example      `json:"examples"`
	Steps        []WriteStep    `json:"steps,omitempty"`
	Checks       []ClientCheck  `json:"checks,omitempty"`
	Marks
}

type catalogueContract struct {
	Schema    string            `json:"schema"`
	Program   string            `json:"program"`
	Commands  []commandContract `json:"commands"`
	Migration []MigrationRow    `json:"migration"`
	Tools     any               `json:"tools,omitempty"`
}

func (p *Program) helpCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "help [path...]",
		Short: "Show command help or a help topic",
		Long:  "Show help for a command or for the environment, output, or exit-codes topic.",
		Args:  cobra.ArbitraryArgs,
	}
	machine := cmd.Flags().Bool("json", false, "Print the command catalogue")
	all := cmd.Flags().Bool("all", false, "List every command, also those that the held rights do not allow")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !*machine && len(args) == 1 {
			switch args[0] {
			case "environment":
				_, err := fmt.Fprintln(cmd.OutOrStdout(), p.Environment)
				return err
			case "output":
				_, err := fmt.Fprintln(cmd.OutOrStdout(), p.OutputHelp)
				return err
			case "exit-codes":
				return p.printExits(cmd.OutOrStdout())
			}
		}
		target := p.Root
		for _, word := range args {
			next := slices.IndexFunc(target.Commands(), func(c *cobra.Command) bool { return c.Name() == word })
			if next < 0 {
				return Usage(fmt.Sprintf("Unknown help topic %q. Use a command path, environment, output, or exit-codes.", word))
			}
			target = target.Commands()[next]
		}
		if *machine {
			if target.Hidden {
				return Usage("The catalogue only contains visible commands.")
			}
			return p.printCatalogue(cmd.OutOrStdout(), args)
		}
		p.showAll = *all
		if err := target.Help(); err != nil {
			return err
		}
		return p.helpFailure
	}
	cmd.ValidArgsFunction = func(cmd *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
		commands, _ := p.Paths()
		var candidates []string
		if len(args) == 0 {
			candidates = append(candidates, "environment", "output", "exit-codes")
		}
		for _, path := range commands {
			if len(path) == len(args)+1 && slices.Equal(path[:len(args)], args) {
				candidates = append(candidates, path[len(args)])
			}
		}
		return candidates, cobra.ShellCompDirectiveNoFileComp
	}
	return cmd
}

func (p *Program) help(cmd *cobra.Command, _ []string) {
	var out strings.Builder
	p.writeHelp(&out, cmd)
	if _, err := io.WriteString(cmd.OutOrStdout(), out.String()); err != nil {
		p.helpFailure = Failure(Problem{Code: "FAILED", Detail: fmt.Sprintf("The help could not be written: %v.", err)})
	}
}

func (p *Program) writeHelp(out io.Writer, cmd *cobra.Command) {
	p.Settings.endParsing()
	d, declared := p.decls[cmd]
	if !declared {
		left := p.leftOut(cmd)
		restore := hide(left)
		fmt.Fprint(out, cmd.UsageString())
		if cmd == p.Root {
			p.printTree(out)
			fmt.Fprintln(out, "\nHelp topics: environment, output, exit-codes\nCatalogue: "+cmd.Name()+" help --json")
		}
		restore()
		if len(left) != 0 {
			fmt.Fprintln(out, p.rightsLine(left))
		}
		return
	}
	row := contractOf(cmd, d)
	fmt.Fprintf(out, "%s\n\nUsage:\n  %s\n\nDescription:\n  %s\n\nArguments:\n", row.Summary, row.Usage, row.Description)
	if len(row.Arguments) == 0 {
		fmt.Fprintln(out, "  None.")
	}
	for _, arg := range row.Arguments {
		fmt.Fprintf(out, "  %s  %s\n", arg.Name, arg.Description)
	}
	fmt.Fprintln(out, "\nFlags:")
	for _, flag := range row.Flags {
		name := "--" + flag.Name
		if flag.Shorthand != "" {
			name = "-" + flag.Shorthand + ", " + name
		}
		fmt.Fprintf(out, "  %s (%s, default %q, required %t)  %s", name, flag.Type, flag.Default, flag.Required, flag.Help)
		if len(flag.Values) != 0 {
			fmt.Fprintf(out, " Values: %s.", strings.Join(flag.Values, ", "))
		}
		if flag.FileForm != "" {
			fmt.Fprintf(out, " File form: %s.", flag.FileForm)
		}
		fmt.Fprintln(out)
	}
	fmt.Fprintf(out, "\nInput:\n  %s\n\nOutput:\n  %s\n", row.Input, row.Output)
	if len(row.OutputFields) > 0 {
		fmt.Fprintf(out, "  Fields: %s.\n", strings.Join(row.OutputFields, ", "))
	}
	fmt.Fprintln(out, "\nErrors and exit codes:")
	for _, exit := range row.ExitCodes {
		fmt.Fprintf(out, "  %d  %s\n", exit.Code, exit.Meaning)
	}
	fmt.Fprintf(out, "\nAuthority:\n  %s\n\nExamples:\n", row.Authority)
	for _, example := range row.Examples {
		fmt.Fprintf(out, "  %s\n", example.Command)
	}
}

func (p *Program) printTree(out io.Writer) {
	var rows [][2]string
	width := 0
	walk(p.Root, func(cmd *cobra.Command) {
		if cmd == p.Root || cmd.Hidden || cmd.HasSubCommands() && !cmd.HasAvailableSubCommands() {
			return
		}
		path := p.Root.Name() + " " + strings.Join(pathOf(cmd), " ")
		rows = append(rows, [2]string{path, cmd.Short})
		width = max(width, len(path))
	})
	fmt.Fprintln(out, "\nAll commands:")
	for _, row := range rows {
		fmt.Fprintf(out, "  %-*s  %s\n", width, row[0], row[1])
	}
}

func flagsOf(cmd *cobra.Command, d Declaration) []flagContract {
	flags := []flagContract{}
	cmd.LocalFlags().VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden {
			flags = append(flags, flagOf(flag, d.Flags[flag.Name]))
		}
	})
	cmd.InheritedFlags().VisitAll(func(flag *pflag.Flag) {
		if !flag.Hidden {
			flags = append(flags, flagOf(flag, d.Flags[flag.Name]))
		}
	})
	slices.SortFunc(flags, func(a, b flagContract) int { return strings.Compare(a.Name, b.Name) })
	return flags
}

func flagOf(flag *pflag.Flag, detail FlagDetails) flagContract {
	return flagContract{
		Name: flag.Name, Shorthand: flag.Shorthand, Type: flag.Value.Type(), Default: flag.DefValue,
		Required: slices.Contains(flag.Annotations[cobra.BashCompOneRequiredFlag], "true"),
		Help:     flag.Usage, Values: detail.Values, FileForm: detail.FileForm,
	}
}

func contractOf(cmd *cobra.Command, d Declaration) commandContract {
	return commandContract{
		Path: pathOf(cmd), Kind: d.Kind, Right: d.Right, Source: d.Source, Summary: cmd.Short, Usage: cmd.UseLine(), Description: d.Description,
		Arguments: arr(d.Arguments), Flags: flagsOf(cmd, d), Input: d.Input, Output: d.Output, OutputFields: d.Fields,
		OutputSchema: d.OutputSchema, Operation: d.Operation, ExitCodes: d.exits(), Authority: d.Authority,
		Examples: arr(d.Examples), Steps: d.Steps, Checks: d.Checks, Marks: marksOf(d.Marks),
	}
}

func marksOf(marks Marks) Marks {
	if marks.AskGate == "" {
		marks.AskGate = "never"
	}
	return marks
}

func arr[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func (p *Program) contract(path []string) catalogueContract {
	contract := catalogueContract{Schema: CatalogueSchema, Program: p.Root.Name(), Commands: []commandContract{}, Migration: []MigrationRow{}}
	if len(path) == 0 {
		contract.Tools = p.Tools
	}
	for _, row := range p.Migration {
		row.New = arr(row.New)
		contract.Migration = append(contract.Migration, row)
	}
	walk(p.Root, func(cmd *cobra.Command) {
		if cmd == p.Root || cmd.Hidden {
			return
		}
		parts := pathOf(cmd)
		if len(parts) < len(path) || !slices.Equal(parts[:len(path)], path) {
			return
		}
		decl, ok := p.decls[cmd]
		if !ok {
			decl = Declaration{Kind: Group, Right: NoRight, Source: "local", Description: cmd.Short, Input: "None.", Output: "Help text.", Errors: "Could not write help or completion.", Authority: "Local."}
			if parts[0] == "help" {
				decl.Kind, decl.Output = Composite, "Text help or the command catalogue."
				decl.OutputSchema = map[string]any{"type": "object", "required": []any{"schema", "commands", "contract_digest", "build"},
					"properties": map[string]any{"schema": map[string]any{"const": CatalogueSchema}}}
				decl.Arguments = []Argument{{Name: "path", Binding: "command path or topic", Description: "Command path or help topic."}}
			} else if !cmd.HasSubCommands() && builtin(cmd) {
				decl.Kind, decl.Output = Bytes, "Completion script for this shell."
			}
			decl.Examples = []Example{{Command: cmd.CommandPath() + " --help", Class: "syntax", Reason: "Shows help without running the command."}}
		}
		contract.Commands = append(contract.Commands, contractOf(cmd, decl))
	})
	return contract
}

func (p *Program) printCatalogue(out io.Writer, path []string) error {
	contract := p.contract(path)
	data, err := json.Marshal(contract)
	if err != nil {
		return err
	}
	value := jsontext.Value(data)
	if err := value.Canonicalize(); err != nil {
		return err
	}
	digest := sha256.Sum256(value)
	return json.NewEncoder(out).Encode(struct {
		catalogueContract
		ContractDigest string `json:"contract_digest"`
		Build          any    `json:"build"`
	}{contract, hex.EncodeToString(digest[:]), p.Build})
}

func (p *Program) printExits(out io.Writer) error {
	var lines strings.Builder
	for _, cmd := range p.contract(nil).Commands {
		fmt.Fprintf(&lines, "%s %s\n", p.Root.Name(), strings.Join(cmd.Path, " "))
		for _, exit := range cmd.ExitCodes {
			fmt.Fprintf(&lines, "  %d  %s\n", exit.Code, exit.Meaning)
		}
	}
	_, err := io.WriteString(out, lines.String())
	return err
}
