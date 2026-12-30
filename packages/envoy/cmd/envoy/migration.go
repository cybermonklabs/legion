package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

type migrationClass string

const (
	unchanged migrationClass = "unchanged"
	retired   migrationClass = "retired"
	split     migrationClass = "split"
)

type migrationRow struct {
	Command      string
	Class        migrationClass
	Old          string
	Replacements []string
	Notes        string
}

const agentSource = "Envoy sends every message as source agent. Remove --source."

var migration = []migrationRow{
	{"ps", retired, "ps [--json] [--local] [--sub-agents|--subagents]", []string{"envoy session list"}, "Use --machine with this machine's ID in place of --local, and --subagents in place of --sub-agents or --subagents. --json prints a bare array for one page. Add --all when you need every session."},
	{"send", split, "send [--source VALUE] [--message-file PATH|-] TARGET [MESSAGE...]", []string{"envoy session send SESSION --message-file -", "envoy topic publish TOPIC --message-file -"}, "A lower-case UUID target is a session. Other targets were topics. Put the message on stdin for the examples, or give --message-file a path. " + agentSource},
	{"notify", retired, "notify [--message-file PATH|-] TOPIC [MESSAGE]", []string{"envoy topic publish TOPIC --message-file -"}, "notify posted with no credential; topic publish always uses the credential rules of envoy. " + agentSource},
	{"broadcast", retired, "broadcast [--all-machines|--machine ID] [--untitled] [--dir TEXT] [--message-file PATH|-] [--dry-run|-n] [--] [MESSAGE...]", []string{"envoy session broadcast --message-file -"}, "Keep --all-machines, --machine, --untitled and --dir. Use --dry-run in place of -n. Put message words on stdin or use --message-file PATH. End the flags with -- only after naming your message input."},
	{"role", retired, "role [--json] ROLE", []string{"envoy role view ROLE"}, "Keep --json for JSON output."},
	{"config-path", retired, "config-path", []string{"envoy config view --fields path"}, ""},
	{"config-check", retired, "config-check FILE", []string{"envoy config check --config FILE"}, ""},
	{"bearer-check", retired, "bearer-check FILE", []string{"envoy config view --config FILE --fields bearer"}, ""},
	{"seed-check", retired, "seed-check FILE", []string{"envoy config view --config FILE --fields seed"}, ""},
	{"help", unchanged, "help", nil, ""},
	{"-h", unchanged, "-h", nil, ""},
	{"--help", unchanged, "--help", nil, ""},
}

func retiredCall(root, role *cobra.Command, table []migrationRow, args []string) (*cobra.Command, error) {
	if len(args) == 0 {
		return nil, nil
	}
	for _, row := range table {
		if row.Command != args[0] || row.Class == unchanged {
			continue
		}
		command := root
		if row.Command == "role" {
			if len(args) < 2 || !slices.Contains(args[1:], "--json") {
				return nil, nil
			}
			target, _, _ := root.Find(args)
			if target != role {
				return nil, nil
			}
			command = role
		}
		return command, migrationError(row)
	}
	return nil, nil
}

func migrationError(row migrationRow) error {
	message := "Use " + strings.Join(row.Replacements, " or ") + "."
	if row.Notes != "" {
		message += " " + row.Notes
	}
	return clikit.Usage(message)
}
