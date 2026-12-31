package main

import (
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

const outcomeUnknown = 75

// thisMachineHelp says where both commands read this machine's name (spec v58 line 2031).
const thisMachineHelp = "ENVOY_MACHINE_ID, else HOSTNAME, else the host name"

// listFilterFlags are the filter flags of session list (spec v58, Design "Lists and the
// listener's pages"): every machine unless --machine or --local selects one.
func listFilterFlags(cmd *cobra.Command) {
	cmd.Flags().String("machine", "", "Select sessions on this machine ID; otherwise list every machine")
	cmd.Flags().Bool("local", false, "Select sessions on this machine: "+thisMachineHelp)
	cmd.Flags().String("dir", "", "Select sessions whose working directory contains this text")
	cmd.Flags().String("title", "", "Select sessions whose title contains this text")
	cmd.Flags().Bool("untitled", false, "Accepted for the shape of session broadcast; untitled sessions are listed with it and without it")
	cmd.Flags().Bool("subagents", false, "Include subagent sessions")
}

// broadcastFilterFlags are the filter flags of session broadcast: this machine unless --machine
// or --all-machines selects others. Subagent sessions are always left out.
func broadcastFilterFlags(cmd *cobra.Command) {
	cmd.Flags().String("machine", "", "Select sessions on this machine ID; otherwise this machine")
	cmd.Flags().Bool("local", false, "Select sessions on this machine, the default: "+thisMachineHelp)
	cmd.Flags().Bool("all-machines", false, "Select sessions on every machine")
	cmd.Flags().String("dir", "", "Select sessions whose working directory contains this text")
	cmd.Flags().String("title", "", "Select sessions whose title contains this text")
	cmd.Flags().Bool("untitled", false, "Include untitled sessions")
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
	local, _ := cmd.Flags().GetBool("local")
	switch {
	case cmd.Flags().Changed("machine") && strings.TrimSpace(machine) == "":
		return []string{"--machine needs a machine ID."}
	case machine != "" && allMachines:
		return []string{"Choose --machine or --all-machines."}
	case local && machine != "":
		return []string{"Choose --local or --machine."}
	case local && allMachines:
		return []string{"Choose --local or --all-machines."}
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

func usageProblems(problems []string) error {
	if len(problems) > 0 {
		return clikit.Usage(problems...)
	}
	return nil
}
