package clikit

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// Kind identifies a command's output contract.
type Kind string

const (
	// Resource returns one server object.
	Resource Kind = "resource"
	// List returns a collection of objects.
	List Kind = "list"
	// Composite returns a command-defined object.
	Composite Kind = "composite"
	// Stream emits JSON Lines.
	Stream Kind = "stream"
	// Bytes emits a byte stream to a selected destination.
	Bytes Kind = "bytes"
	// Execution passes a child process's streams and exit code through.
	Execution Kind = "execution"
	// Protocol emits a protocol's own bytes.
	Protocol Kind = "protocol"
	// Interactive returns the final result of an interactive operation.
	Interactive Kind = "interactive"
	// Check returns whether a check passed and its reasons.
	Check Kind = "check"
	// EntryPoint starts a process that logs to stderr.
	EntryPoint Kind = "entry point"
	// Group prints help when called without a command word.
	Group Kind = "group"
)

// Argument describes an operand and the input it binds.
type Argument struct {
	Name        string `json:"name"`
	Binding     string `json:"binding"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
	Selector    string `json:"selector,omitempty"`
}

// FlagDetails adds accepted values and an alternate input form to a Cobra flag.
type FlagDetails struct {
	Values   []string
	FileForm string
}

// Exit describes one exit code for a particular command.
type Exit struct {
	Code    int    `json:"code"`
	Meaning string `json:"meaning"`
}

// Example gives a runnable invocation and its test class. A syntax example needs a reason.
type Example struct {
	Command string `json:"command"`
	Class   string `json:"class"`
	Reason  string `json:"reason,omitempty"`
}

// Marks describes a command's writes, idempotence, entry point, AskGate class and going entry.
// An empty AskGate is written as never, since no command is gated (decision d-askgate). Going is
// the command's exclusion from the going catalogue or its relations there, as JSON, and is left
// out of a command that has neither.
type Marks struct {
	Writes     bool            `json:"writes"`
	Idempotent bool            `json:"idempotent"`
	EntryPoint bool            `json:"entry_point"`
	AskGate    string          `json:"askgate"`
	Going      json.RawMessage `json:"going,omitempty"`
}

// Declaration adds help and contract details to the flags and path already registered on a Cobra command.
type Declaration struct {
	Kind         Kind
	Source       string
	Description  string
	Arguments    []Argument
	Flags        map[string]FlagDetails
	Input        string
	Output       string
	Fields       []string
	Errors       string
	ExitCodes    []Exit
	Authority    string
	Right        Right
	Examples     []Example
	Marks        Marks
	OutputSchema map[string]any
	Operation    string
	Steps        []WriteStep
	Checks       []ClientCheck
	RefusedFlags map[string]string
}

// MigrationClass is the class of a row of a program's migration table (parent R5 and R14).
type MigrationClass string

const (
	// MigrationUnchanged means the old form still runs.
	MigrationUnchanged MigrationClass = "unchanged"
	// MigrationRetired means the old form exits 2 before any request and names its new form.
	MigrationRetired MigrationClass = "retired"
	// MigrationSplit means the old form exits 2 before any request and names each new form, first
	// the one that matches its target.
	MigrationSplit MigrationClass = "split"
	// MigrationRetiredName means the old form runs an executable that the release no longer ships.
	MigrationRetiredName MigrationClass = "retired name"
)

// MigrationRow is one row of a program's migration table, as help --json lists it: the old form,
// its class, the new forms in the order a refusal names them, the rest of the row's text, and the
// breaking changes the row names, each as the compatibility diff prints its key.
type MigrationRow struct {
	Old   string         `json:"old"`
	Class MigrationClass `json:"class"`
	New   []string       `json:"new"`
	Note  string         `json:"note,omitempty"`
	Names []string       `json:"names,omitempty"`
}

// WriteStep declares one operation in a compound command. Role is main for the command's own act
// and support for a step that serves it.
type WriteStep struct {
	Name          string `json:"name"`
	Role          string `json:"role"`
	Condition     string `json:"condition,omitempty"`
	BuiltFromRead bool   `json:"built_from_read"`
}

// ClientCheck describes a condition checked before a declared write step.
type ClientCheck struct {
	Description string `json:"description"`
	Step        string `json:"step"`
}

var verbs = strings.Fields("list create record upload suggest import broadcast send publish view check update set delete edit claim release resolve reopen accept reject answer decline approve review revoke retract cancel restore retry follow unfollow reply pause resume suspend close compact forget prune renew sync replay discard redeliver rebuild transfer run serve start stop restart login register install sign tail merge render export measure plan finish pack unpack take wait report")

var rootVerbs = map[string][]string{
	"dispatch": {"read", "search", "related", "api", "report"},
	"cipher":   {"run"},
}

// CheckPath returns nil when path, the words of a command after the program's name, has the shape
// of a command path: a grouping noun and a verb with an optional namespace before them, or one of
// the program's root verbs alone. A word before the verb may itself be a verb only in a path of
// two words, such as check in dispatch check create, and only when it is no root verb of the
// program.
func CheckPath(program string, path []string) error {
	if len(path) == 1 && (slices.Contains(rootVerbs[program], path[0]) || program == "legion-vcs") {
		return nil
	}
	if program == "cipher" && slices.Equal(path, []string{"ci", "run"}) {
		return nil
	}
	name := strings.Join(append([]string{program}, path...), " ")
	if len(path) < 2 || len(path) > 3 || !slices.Contains(verbs, path[len(path)-1]) {
		return fmt.Errorf("%s: want an entity and a verb, with an optional namespace", name)
	}
	for _, word := range path[:len(path)-1] {
		if slices.Contains(verbs, word) && (len(path) != 2 || slices.Contains(rootVerbs[program], word)) {
			return fmt.Errorf("%s: %s must be a fixed grouping noun", name, word)
		}
	}
	return nil
}

func validatePath(cmd *cobra.Command) error {
	if err := CheckPath(cmd.Root().Name(), pathOf(cmd)); err != nil {
		return err
	}
	for parent := cmd.Parent(); parent.HasParent(); parent = parent.Parent() {
		if parent.Use != parent.Name() {
			return fmt.Errorf("%s: %s must be a fixed grouping noun", cmd.CommandPath(), parent.Name())
		}
	}
	return nil
}

func (d Declaration) validate(cmd *cobra.Command) error {
	switch d.Kind {
	case Resource, List, Composite, Stream, Interactive, Check, Bytes, Execution, Protocol, EntryPoint:
	default:
		return fmt.Errorf("%s: command kind %q is missing or unrecognized", cmd.CommandPath(), d.Kind)
	}
	if d.Right == "" {
		return fmt.Errorf("%s: declares no right; declare the right it needs, or NoRight", cmd.CommandPath())
	}
	for _, section := range []struct{ name, text string }{
		{"summary", cmd.Short}, {"usage", cmd.Use}, {"description", d.Description}, {"input", d.Input},
		{"output", d.Output}, {"errors", d.Errors}, {"authority", d.Authority}, {"source", d.Source},
	} {
		if strings.TrimSpace(section.text) == "" {
			return fmt.Errorf("%s: missing %s", cmd.CommandPath(), section.name)
		}
	}
	if len(d.Examples) == 0 {
		return fmt.Errorf("%s: missing examples", cmd.CommandPath())
	}
	for _, example := range d.Examples {
		if strings.TrimSpace(example.Command) == "" || (example.Class != "fake" && example.Class != "dry-run" &&
			(example.Class != "syntax" || strings.TrimSpace(example.Reason) == "")) {
			return fmt.Errorf("%s: invalid example %q", cmd.CommandPath(), example.Command)
		}
	}
	exits := map[int]bool{Done: true, Failed: true, BadUsage: true}
	for _, exit := range d.ExitCodes {
		if exits[exit.Code] || exit.Meaning == "" || exit.Code < 0 || exit.Code > 255 {
			return fmt.Errorf("%s: invalid declaration for exit %d", cmd.CommandPath(), exit.Code)
		}
		exits[exit.Code] = true
	}
	for name, owner := range d.RefusedFlags {
		if cmd.Flags().Lookup(name) != nil || strings.TrimSpace(owner) == "" {
			return fmt.Errorf("%s: refused flag --%s is a flag of the command or names no command that takes it", cmd.CommandPath(), name)
		}
	}
	return nil
}

func pathOf(c *cobra.Command) []string {
	words := strings.Fields(c.CommandPath())
	return words[1:]
}

func (d Declaration) exits() []Exit {
	return append([]Exit{{Done, "Completed"}, {Failed, d.Errors}, {BadUsage, "Invalid usage before any request"}}, d.ExitCodes...)
}
