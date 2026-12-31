package main

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

const outcomeUnknown = 75

func sessionFilterFlags(cmd *cobra.Command, local bool) {
	machine := "Filter to one machine ID; otherwise include every machine"
	untitled := "Include untitled sessions, which are included by default"
	if local {
		machine = "Filter to one machine ID; otherwise use this machine"
		untitled = "Include untitled sessions"
	}
	cmd.Flags().String("machine", "", machine)
	cmd.Flags().Bool("all-machines", false, "Include sessions on every machine")
	cmd.Flags().String("dir", "", "Select sessions whose working directory contains this text")
	cmd.Flags().String("title", "", "Select sessions whose title contains this text")
	cmd.Flags().Bool("untitled", !local, untitled)
	cmd.Flags().Bool("subagents", false, "Include subagent sessions")
}

func messageFlags(cmd *cobra.Command) {
	cmd.Flags().String("message", "", "Message text, available outside an agent session")
	cmd.Flags().String("message-file", "", "Read message from PATH, or from stdin with -")
}

func messageFlagDetails() map[string]clikit.FlagDetails {
	return map[string]clikit.FlagDetails{
		"message":      {FileForm: "--message-file PATH|-"},
		"message-file": {FileForm: "PATH or - for stdin"},
	}
}

func configFlag(cmd *cobra.Command) {
	cmd.Flags().String("config", "", "Read this one settings file in place of the settings chain")
}

func filterProblems(cmd *cobra.Command) []string {
	machine, _ := cmd.Flags().GetString("machine")
	allMachines, _ := cmd.Flags().GetBool("all-machines")
	switch {
	case cmd.Flags().Changed("machine") && strings.TrimSpace(machine) == "":
		return []string{"--machine needs a machine ID."}
	case machine != "" && allMachines:
		return []string{"Choose --machine or --all-machines."}
	}
	return nil
}

func listArgs(cmd *cobra.Command, _ []string) error {
	problems := filterProblems(cmd)
	limit, _ := cmd.Flags().GetInt("limit")
	if limit < 1 || limit > 1000 {
		problems = append(problems, "--limit must be between 1 and 1000.")
	}
	return usageProblems(problems)
}

func inboxArgs(cmd *cobra.Command, _ []string) error {
	limit, _ := cmd.Flags().GetInt("limit")
	if limit < 1 || limit > 50 {
		return clikit.Usage("--limit must be between 1 and 50.")
	}
	return nil
}

func bodyProblems(cmd *cobra.Command, required bool) []string {
	message, _ := cmd.Flags().GetString("message")
	file, _ := cmd.Flags().GetString("message-file")
	if cmd.Flags().Changed("message") && cmd.Flags().Changed("message-file") || required && message == "" && file == "" {
		return []string{"Supply the body with exactly one of --message or --message-file."}
	}
	return nil
}

func messageArgs(cmd *cobra.Command, _ []string) error {
	problems := bodyProblems(cmd, true)
	if cmd.Flags().Changed("payload-json") {
		payload, _ := cmd.Flags().GetString("payload-json")
		if !json.Valid([]byte(payload)) {
			problems = append(problems, "--payload-json must contain valid JSON.")
		}
	}
	return usageProblems(problems)
}

func broadcastArgs(cmd *cobra.Command, _ []string) error {
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	return usageProblems(append(filterProblems(cmd), bodyProblems(cmd, !dryRun)...))
}

func slackArgs(cmd *cobra.Command, _ []string) error {
	problems := bodyProblems(cmd, true)
	if channel, _ := cmd.Flags().GetString("channel"); channel == "" {
		problems = append(problems, "--channel needs a channel ID.")
	}
	return usageProblems(problems)
}

func usageProblems(problems []string) error {
	if len(problems) > 0 {
		return clikit.Usage(problems...)
	}
	return nil
}
